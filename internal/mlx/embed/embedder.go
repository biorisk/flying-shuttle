package embed

import (
	"context"
	"sync"

	"github.com/biorisk/flying-shuttle/internal/ingest"
	"github.com/biorisk/flying-shuttle/internal/mlx"
)

const defaultBatchSize = 16

var (
	_ ingest.Embedder      = (*MLXEmbedder)(nil)
	_ ingest.QueryEmbedder = (*MLXEmbedder)(nil)
)

// MLXEmbedder runs embeddinggemma-300m-bf16 on a shared *mlx.Engine, lazily
// loading weights on first use and clearing the MLX cache after each batch.
type MLXEmbedder struct {
	engine    *mlx.Engine
	modelDir  string
	batchSize int

	mu    sync.Mutex
	model *Model
}

// NewMLXEmbedder returns an embedder backed by engine reading weights from
// modelDir. Model weights are loaded lazily on the first embed call and
// released automatically when engine shuts down.
func NewMLXEmbedder(engine *mlx.Engine, modelDir string) *MLXEmbedder {
	e := &MLXEmbedder{
		engine:    engine,
		modelDir:  modelDir,
		batchSize: defaultBatchSize,
	}
	if engine != nil {
		engine.OnClose(e.releaseLocked)
	}
	return e
}

// Ready reports whether the model weights are currently loaded.
func (e *MLXEmbedder) Ready() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.model != nil
}

// releaseLocked must be called on the dedicated MLX OS thread.
func (e *MLXEmbedder) releaseLocked() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.model != nil {
		e.model.Close()
		e.model = nil
	}
}

// ensureLoaded must be called on the dedicated MLX OS thread.
func (e *MLXEmbedder) ensureLoaded() error {
	e.mu.Lock()
	loaded := e.model != nil
	e.mu.Unlock()
	if loaded {
		return nil
	}
	m, err := Load(e.modelDir)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.model = m
	e.mu.Unlock()
	return nil
}

// Embed computes a document embedding for text.
func (e *MLXEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := e.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedBatch computes document embeddings for texts, running in bounded chunks
// on the MLX engine thread.
func (e *MLXEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	bs := e.batchSize
	if bs <= 0 {
		bs = defaultBatchSize
	}

	out := make([][]float32, len(texts))
	for start := 0; start < len(texts); start += bs {
		end := start + bs
		if end > len(texts) {
			end = len(texts)
		}
		chunk := texts[start:end]
		var vecs [][]float32
		err := e.engine.Do(ctx, func() error {
			if err := e.ensureLoaded(); err != nil {
				return err
			}
			var err error
			vecs, err = e.model.EmbedTexts(chunk, PrefixDocument)
			mlx.ClearCache()
			return err
		})
		if err != nil {
			return nil, err
		}
		copy(out[start:end], vecs)
	}
	return out, nil
}

// EmbedQuery computes a query embedding for text using the query task prefix.
func (e *MLXEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	var vecs [][]float32
	err := e.engine.Do(ctx, func() error {
		if err := e.ensureLoaded(); err != nil {
			return err
		}
		var err error
		vecs, err = e.model.EmbedTexts([]string{text}, PrefixQuery)
		mlx.ClearCache()
		return err
	})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}
