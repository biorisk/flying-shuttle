package mlx

import (
	"context"
	"errors"
	"runtime"
	"sync"
)

// ErrEngineClosed is returned when a job is submitted after Shutdown begins.
var ErrEngineClosed = errors.New("mlx: engine closed")

type job struct {
	fn   func() error
	done chan error
}

// Engine owns a single locked OS thread initialized with MLX. All MLX calls
// must be submitted through Do so Metal streams are never accessed across
// threads and heavy jobs run strictly single-flight.
type Engine struct {
	jobs    chan job
	stop    chan struct{}
	stopped chan struct{}
	mu      sync.RWMutex
	closed  bool
	onClose []func()
}

// NewEngine starts the dedicated MLX worker thread. If memoryLimitBytes > 0,
// it sets MLX's memory limit on that thread before accepting jobs.
func NewEngine(memoryLimitBytes int) *Engine {
	e := &Engine{
		jobs:    make(chan job),
		stop:    make(chan struct{}),
		stopped: make(chan struct{}),
	}
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(e.stopped)
		Start()
		if memoryLimitBytes > 0 {
			SetMemoryLimit(memoryLimitBytes)
		}
		close(ready)
		for {
			select {
			case j := <-e.jobs:
				j.done <- j.fn()
			case <-e.stop:
				e.mu.RLock()
				cleanups := append([]func(){}, e.onClose...)
				e.mu.RUnlock()
				for i := len(cleanups) - 1; i >= 0; i-- {
					cleanups[i]()
				}
				ClearCache()
				return
			}
		}
	}()
	<-ready
	return e
}

// OnClose registers a cleanup function that runs on the MLX thread during
// Shutdown (in LIFO order).
func (e *Engine) OnClose(fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.onClose = append(e.onClose, fn)
	}
}

// Do runs fn on the dedicated MLX OS thread and waits for its result.
func (e *Engine) Do(ctx context.Context, fn func() error) error {
	done := make(chan error, 1)
	e.mu.RLock()
	if e.closed {
		e.mu.RUnlock()
		return ErrEngineClosed
	}
	select {
	case e.jobs <- job{fn: fn, done: done}:
		e.mu.RUnlock()
	case <-ctx.Done():
		e.mu.RUnlock()
		return ctx.Err()
	case <-e.stopped:
		e.mu.RUnlock()
		return ErrEngineClosed
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown stops accepting new jobs, runs registered cleanup callbacks on the
// MLX thread, clears the MLX cache, and waits for the worker to exit.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		<-e.stopped
		return
	}
	e.closed = true
	close(e.stop)
	e.mu.Unlock()
	<-e.stopped
}
