package gemma

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/biorisk/flying-shuttle/internal/mlx"
)

const defaultIdleTimeout = 180 * time.Second

// MLXCompleter lazily loads a Gemma 4 E2B model on an mlx.Engine, runs stateless
// single-turn completions, and unloads the model after IdleTimeout of inactivity.
type MLXCompleter struct {
	Engine      *mlx.Engine
	ModelDir    string
	MaxTokens   int
	IdleTimeout time.Duration

	mu          sync.Mutex
	model       *Model
	idleTimer   *time.Timer
	inFlight    int
	gen         uint64
	onCloseOnce sync.Once
}

func (c *MLXCompleter) maxTokens() int {
	if c.MaxTokens > 0 {
		return c.MaxTokens
	}
	return defaultMaxTokens
}

func (c *MLXCompleter) idleTimeout() time.Duration {
	if c.IdleTimeout > 0 {
		return c.IdleTimeout
	}
	return defaultIdleTimeout
}

func (c *MLXCompleter) registerOnClose() {
	c.onCloseOnce.Do(func() {
		c.Engine.OnClose(func() {
			c.mu.Lock()
			if c.idleTimer != nil {
				c.idleTimer.Stop()
				c.idleTimer = nil
			}
			m := c.model
			c.model = nil
			c.mu.Unlock()
			if m != nil {
				m.Close()
			}
		})
	})
}

// Complete implements atlas.LLMSummariser and stitch.Completer.
func (c *MLXCompleter) Complete(ctx context.Context, system, user string) (string, error) {
	if c.Engine == nil {
		return "", errors.New("gemma: nil MLX engine")
	}
	c.registerOnClose()

	c.mu.Lock()
	c.inFlight++
	c.gen++
	if c.idleTimer != nil {
		c.idleTimer.Stop()
		c.idleTimer = nil
	}
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.inFlight--
		if c.inFlight == 0 && c.model != nil {
			gen := c.gen
			timeout := c.idleTimeout()
			c.idleTimer = time.AfterFunc(timeout, func() {
				c.unloadIfIdle(gen)
			})
		}
		c.mu.Unlock()
	}()

	var out string
	err := c.Engine.Do(ctx, func() error {
		c.mu.Lock()
		m := c.model
		c.mu.Unlock()
		if m == nil {
			loaded, err := Load(c.ModelDir)
			if err != nil {
				return err
			}
			c.mu.Lock()
			c.model = loaded
			c.mu.Unlock()
			m = loaded
		}
		res, err := m.Complete(ctx, system, user, c.maxTokens())
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	return out, err
}

func (c *MLXCompleter) unloadIfIdle(gen uint64) {
	c.mu.Lock()
	if c.inFlight > 0 || c.gen != gen || c.model == nil {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	_ = c.Engine.Do(context.Background(), func() error {
		c.mu.Lock()
		if c.inFlight > 0 || c.gen != gen || c.model == nil {
			c.mu.Unlock()
			return nil
		}
		m := c.model
		c.model = nil
		c.idleTimer = nil
		c.mu.Unlock()
		m.Close()
		mlx.ClearCache()
		return nil
	})
}
