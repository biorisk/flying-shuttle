//go:build !darwin || !arm64 || !cgo

package main

import (
	"log"

	"github.com/biorisk/flying-shuttle/internal/atlas"
	"github.com/biorisk/flying-shuttle/internal/ingest"
)

func initLocalMLX() (ingest.Embedder, atlas.Summariser, *atlas.ChunkLabeller, func()) {
	log.Printf("mlx: disabled on this platform/build; using BM25 + extractive digests")
	return nil, nil, nil, func() {}
}
