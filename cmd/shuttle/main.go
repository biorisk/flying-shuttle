package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/biorisk/flying-shuttle/internal/api"
	"github.com/biorisk/flying-shuttle/internal/atlas"
	"github.com/biorisk/flying-shuttle/internal/corpus"
	"github.com/biorisk/flying-shuttle/internal/doc"
	"github.com/biorisk/flying-shuttle/internal/indexer"
	"github.com/biorisk/flying-shuttle/internal/ingest"
	"github.com/biorisk/flying-shuttle/internal/project"
	"github.com/biorisk/flying-shuttle/internal/search"
	"github.com/biorisk/flying-shuttle/internal/stitch"
	"github.com/biorisk/flying-shuttle/internal/web"
	"github.com/biorisk/flying-shuttle/internal/workingdocs"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "migrate":
			if err := runMigrate(os.Args[2:]); err != nil {
				log.Fatal(err)
			}
			return
		case "doctor":
			if err := runDoctor(os.Args[2:]); err != nil {
				log.Fatal(err)
			}
			return
		}
	}
	// A project switch re-execs this binary; loop so the process image is
	// replaced cleanly rather than nested.
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	addr := env("SHUTTLE_ADDR", ":8080")

	bind, err := project.Resolve()
	if err != nil {
		return err
	}
	pp := bind.Project
	corpusName := ""
	if bind.Corpus != nil {
		corpusName = bind.Corpus.Name
		log.Printf("project %q  corpus %q  (%s)", pp.Name, bind.Corpus.Name, bind.Home)
	} else {
		log.Printf("project %q  (unbound — no corpus; evidence/atlas/ingest hidden)", pp.Name)
	}

	s, err := doc.Open(pp.DB)
	if err != nil {
		return err
	}
	defer s.Close()

	// The corpus half: a separate corpus.db. nil when the project is unbound
	// or its corpus directory is missing. The first session to open a corpus
	// holds its writer lock (ingest, backfill, index snapshots, atlas
	// rebuilds); later sessions open it read-only.
	var cs corpus.Store
	var corpusLock *project.CorpusLock
	corpusRW := false
	corpusHolder := ""
	if bind.Corpus != nil {
		lk, held, info, lerr := project.AcquireCorpusLock(bind.Corpus.Lock, pp.Name)
		if lerr != nil {
			return lerr
		}
		corpusLock, corpusRW = lk, held
		if held {
			defer corpusLock.Release()
		} else {
			corpusHolder = info.Project
			log.Printf("corpus %q is READ-ONLY — writer lock held by project %q (pid %d)",
				bind.Corpus.Name, info.Project, info.PID)
		}

		cs, err = corpus.Open(bind.Corpus.DB, !corpusRW)
		if err != nil {
			return err
		}
		defer cs.Close()
		if corpusRW {
			if err := reconcileEmbeddingModel(cs, bind.Corpus.HNSW); err != nil {
				return err
			}
		}
	}

	// Recovery: a fresh DB but a working-doc state.json present -> re-import it.
	if empty, _ := storeIsEmpty(s); empty {
		if st, err := workingdocs.LoadState(pp.StateJSON); err == nil && st.Data != nil {
			if err := s.ImportState(st.Data); err != nil {
				log.Printf("recovery: import state.json: %v", err)
			} else {
				n, _ := s.ListNodes()
				log.Printf("recovery: restored %d nodes from %s", len(n), pp.StateJSON)
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	restart := make(chan string, 1) // carries the project to switch to

	// Local in-process MLX models (embeddinggemma-300m-bf16 + gemma-4-E2B-it-qat-4bit).
	// Models are resolved strictly from local disk (zero network calls) and run
	// single-flight on one locked OS thread.
	embedder, atlasSummariser, atlasLabeller, shutdownMLX := initLocalMLX()
	defer shutdownMLX()

	clusterEmbedder := &ingest.StubEmbedder{}

	idx := search.NewHybridIndex(embedder)
	if v := os.Getenv("SHUTTLE_RRF_K"); v != "" {
		if k, err := strconv.ParseFloat(v, 64); err == nil && k > 0 {
			idx.RRFk = k
			log.Printf("RRF k set to %.1f", k)
		}
	}

	var wg sync.WaitGroup
	spawn := func(fn func(context.Context)) {
		wg.Add(1)
		go func() { defer wg.Done(); fn(ctx) }()
	}

	previewReload := web.NewBroadcaster()
	docs := &workingdocs.Flusher{
		Store: s, Project: pp.Name,
		OutlineMD: pp.OutlineMD, StateJSON: pp.StateJSON,
		OnWrite: previewReload.Notify,
	}
	spawn(docs.Run)

	// Corpus-backed subsystems: the search index, its snapshotter, and the
	// embedding backfiller only exist when a corpus is bound.
	afterIngest := func() {}
	if cs != nil {
		// Loading + reconciling the in-memory index is read-only against the
		// corpus, so every session does it.
		if err := indexer.LoadAndReconcile(cs, idx, bind.Corpus.BM25, bind.Corpus.HNSW); err != nil {
			return err
		}
		log.Printf("index ready: %d docs (BM25), %d vectors (HNSW)", idx.BM25.Len(), idx.Vector.Len())

		// Only the lock holder persists snapshots and runs the backfiller.
		if corpusRW {
			snap := indexer.NewSnapshotter(idx, bind.Corpus.BM25, bind.Corpus.HNSW, 15*time.Second)
			spawn(snap.Run)

			if embedder != nil {
				bf := indexer.NewBackfiller(cs, embedder, idx, 16, 30*time.Second)
				spawn(bf.Run)
				afterIngest = bf.Trigger
			}
		}
	}

	// Source Atlas: a derived network over the transcript corpus (see
	// source_atlas_plan.md). Rebuilds run on demand via POST /atlas/rebuild;
	// nothing runs in the background here. A nil embedder means digest search
	// / bullet affinity are unavailable but browsing still works. A nil
	// summariser (or an unreachable LLM) falls back to extractive digests.
	var atlasSvc *atlas.Service
	uploadDir := ""
	if cs != nil {
		uploadDir = bind.Corpus.UploadDir
		atlasSvc = &atlas.Service{
			BaseCtx:  ctx,
			Embedder: embedder,
			ReadOnly: !corpusRW,
			Builder: &atlas.Builder{
				Store:      atlas.NewStore(cs.DB()),
				Corpus:     func() ([]atlas.CorpusChunk, error) { return loadAtlasCorpus(cs) },
				Embedder:   embedder,
				Summariser: atlasSummariser,
				Labeller:   atlasLabeller,
			},
		}
		if err := atlasSvc.LoadCurrent(); err != nil {
			log.Printf("atlas: load current build: %v", err)
		}
	}

	deps := api.Deps{
		Store:           s,
		Corpus:          cs,
		CorpusName:      corpusName,
		CorpusReadOnly:  bind.Corpus != nil && !corpusRW,
		CorpusHolder:    corpusHolder,
		Atlas:           atlasSvc,
		UploadDir:       uploadDir,
		ClusterEmbedder: clusterEmbedder,
		Index:           idx,
		Stitcher:        &stitch.StubStitcher{},
		AfterIngest:     afterIngest,
		ProjectName:     pp.Name,
		OutlineMDPath:   pp.OutlineMD,
		PreviewReload:   previewReload,
		Restart:         func(name string) { trySend(restart, name) },
	}

	srv := &http.Server{
		Addr:         addr,
		Handler:      api.NewRouter(deps),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	go func() {
		log.Printf("shuttle listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}()

	var switchTo string
	select {
	case <-ctx.Done():
	case switchTo = <-restart:
	}
	log.Println("shutting down...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	stop() // stop catching signals so workers see ctx.Done via the parent
	wg.Wait()
	shutdownMLX()

	if switchTo != "" {
		home, _ := project.Home()
		if err := project.SetCurrent(home, switchTo); err != nil {
			return err
		}
		s.Close()
		if cs != nil {
			cs.Close()
		}
		corpusLock.Release() // nil-safe; the new image re-acquires
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		log.Printf("switching to project %q — restarting", switchTo)
		return syscall.Exec(exe, os.Args, os.Environ())
	}
	log.Println("done")
	return nil
}

// embedModelID identifies the current embedding model / vector space. Bump it
// whenever the model or its dimension changes so stale vectors are dropped.
const embedModelID = "embeddinggemma-300m-768"

// reconcileEmbeddingModel clears stored embeddings and the HNSW snapshot when
// the embedding model has changed since the last run (or when a pre-marker DB
// holds vectors of the wrong dimension). The backfiller then re-embeds.
func reconcileEmbeddingModel(s corpus.Store, hnswPath string) error {
	prev, err := s.GetMeta("embed_model")
	if err != nil {
		return err
	}
	stale := prev != "" && prev != embedModelID
	if prev == "" {
		if dim, err := s.SampleEmbeddingDim(); err != nil {
			return err
		} else if dim != 0 && dim != 768 {
			stale = true
		}
	}
	if stale {
		n, err := s.ClearAllEmbeddings()
		if err != nil {
			return err
		}
		_ = os.Remove(hnswPath)
		log.Printf("embedding model changed (%q -> %q): cleared %d stale vectors, dropped %s",
			prev, embedModelID, n, filepath.Base(hnswPath))
	}
	return s.SetMeta("embed_model", embedModelID)
}

// loadAtlasCorpus pulls every embedded chunk (content + vector) for an Atlas
// build.
func loadAtlasCorpus(s corpus.Store) ([]atlas.CorpusChunk, error) {
	ids, err := s.ListChunkIDsWithEmbedding()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	chunks, err := s.GetChunksByIDs(ids)
	if err != nil {
		return nil, err
	}
	out := make([]atlas.CorpusChunk, 0, len(chunks))
	for _, c := range chunks {
		if len(c.EmbeddingVec) == 0 {
			continue
		}
		out = append(out, atlas.CorpusChunk{
			ID:          c.ID,
			Content:     c.Content,
			Vec:         ingest.BytesToFloat32s(c.EmbeddingVec),
			SourceFile:  c.SourceFile,
			StartOffset: c.StartOffset,
		})
	}
	return out, nil
}

func storeIsEmpty(s doc.Store) (bool, error) {
	n, err := s.ListNodes()
	if err != nil {
		return false, err
	}
	return len(n) == 0, nil
}

func trySend(ch chan string, v string) {
	select {
	case ch <- v:
	default:
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
