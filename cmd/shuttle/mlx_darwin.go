//go:build darwin && arm64 && cgo

package main

import (
	"log"
	"strconv"
	"time"

	"github.com/biorisk/flying-shuttle/internal/atlas"
	"github.com/biorisk/flying-shuttle/internal/ingest"
	"github.com/biorisk/flying-shuttle/internal/mlx"
	"github.com/biorisk/flying-shuttle/internal/mlx/embed"
	"github.com/biorisk/flying-shuttle/internal/mlx/gemma"
)

const defaultMLXMemoryLimit = 2_500_000_000 // 2.5 GB ceiling on 8 GB M1

func initLocalMLX() (embedder ingest.Embedder, summ atlas.Summariser, labeller *atlas.ChunkLabeller, shutdown func()) {
	wantEmbed := env("SHUTTLE_EMBED_AUTOSTART", "1") != "0"
	wantLLM := env("SHUTTLE_LLM_AUTOSTART", "1") != "0"
	if !wantEmbed && !wantLLM {
		return nil, nil, nil, func() {}
	}

	var embedDir, llmDir string
	if wantEmbed {
		dir, err := mlx.ResolveModelDir(mlx.DefaultEmbedModel)
		if err != nil {
			log.Printf("embedder: disabled (%v)", err)
		} else {
			embedDir = dir
		}
	} else {
		log.Printf("embedder: disabled (SHUTTLE_EMBED_AUTOSTART=0); vector search unavailable")
	}

	if wantLLM {
		dir, err := mlx.ResolveModelDir(mlx.DefaultLLMModel)
		if err != nil {
			log.Printf("llm: disabled (%v); Atlas will use extractive digests", err)
		} else {
			llmDir = dir
		}
	}

	if embedDir == "" && llmDir == "" {
		return nil, nil, nil, func() {}
	}

	eng := mlx.NewEngine(defaultMLXMemoryLimit)
	if embedDir != "" {
		embedder = embed.NewMLXEmbedder(eng, embedDir)
		log.Printf("embedder: MLX ready (lazy, local dir %s)", embedDir)
	}
	if llmDir != "" {
		idle := 180 * time.Second
		if v := env("SHUTTLE_LLM_IDLE", ""); v != "" {
			if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
				idle = time.Duration(secs) * time.Second
			}
		}
		maxTok := 320
		if v := env("SHUTTLE_LLM_MAX_TOKENS", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				maxTok = n
			}
		}
		completer := &gemma.MLXCompleter{
			Engine:      eng,
			ModelDir:    llmDir,
			MaxTokens:   maxTok,
			IdleTimeout: idle,
		}
		llmModel := env("SHUTTLE_LLM_MODEL", "gemma-4-E2B-it-qat-4bit")
		summ = &atlas.LLMSummariser{Complete: completer, ModelName: llmModel}
		labeller = &atlas.ChunkLabeller{Complete: completer, ModelName: llmModel}
		log.Printf("llm: MLX ready (lazy, idle=%s, local dir %s)", idle, llmDir)
	}

	return embedder, summ, labeller, eng.Shutdown
}
