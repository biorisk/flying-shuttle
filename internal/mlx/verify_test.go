//go:build integration && darwin && arm64 && cgo

package mlx_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/biorisk/flying-shuttle/internal/ingest"
	"github.com/biorisk/flying-shuttle/internal/mlx"
	"github.com/biorisk/flying-shuttle/internal/mlx/embed"
	"github.com/biorisk/flying-shuttle/internal/mlx/gemma"
	_ "modernc.org/sqlite"
)

func TestEmbedParityAndLLMCompleter(t *testing.T) {
	eng := mlx.NewEngine(2_500_000_000)
	defer eng.Shutdown()

	embedDir, err := mlx.ResolveModelDir(mlx.DefaultEmbedModel)
	if err != nil {
		t.Fatalf("resolve embed model: %v", err)
	}
	llmDir, err := mlx.ResolveModelDir(mlx.DefaultLLMModel)
	if err != nil {
		t.Fatalf("resolve llm model: %v", err)
	}
	t.Logf("embedDir=%s", embedDir)
	t.Logf("llmDir=%s", llmDir)

	home, _ := os.UserHomeDir()
	dbPath := filepath.Join(home, ".shuttle", "corpora", "default", "corpus.db")
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open corpus.db: %v", err)
	}
	defer db.Close()

	rows, err := db.Query(`SELECT id, content, embedding_vec FROM chunks WHERE embedding_vec IS NOT NULL AND length(embedding_vec) = 3072 LIMIT 5`)
	if err != nil {
		t.Fatalf("query chunks: %v", err)
	}
	defer rows.Close()

	var ids, texts []string
	var stored [][]float32
	for rows.Next() {
		var id, content string
		var blob []byte
		if err := rows.Scan(&id, &content, &blob); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		texts = append(texts, content)
		stored = append(stored, ingest.BytesToFloat32s(blob))
	}
	if len(texts) == 0 {
		t.Fatal("no embedded chunks found in corpus.db")
	}

	emb := embed.NewMLXEmbedder(eng, embedDir)
	start := time.Now()
	got, err := emb.EmbedBatch(context.Background(), texts)
	if err != nil {
		t.Fatalf("EmbedBatch: %v", err)
	}
	t.Logf("embedded %d chunks in %s", len(got), time.Since(start))

	for i := range got {
		cos := ingest.CosineSimilarity(got[i], stored[i])
		t.Logf("chunk %d (%s): dim=%d cosine=%.6f", i, ids[i], len(got[i]), cos)
		if math.IsNaN(cos) || cos < 0.995 {
			t.Errorf("chunk %d cosine %.6f < 0.995", i, cos)
		}
	}

	comp := &gemma.MLXCompleter{
		Engine:      eng,
		ModelDir:    llmDir,
		MaxTokens:   160,
		IdleTimeout: 5 * time.Second,
	}
	start = time.Now()
	out, err := comp.Complete(
		context.Background(),
		"You label a cluster of transcript passages. Reply with EXACTLY three lines:\nTITLE: <=6 words\nABSTRACT: <=3 sentences\nKEYWORDS: comma-separated, <=8",
		texts[0],
	)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	t.Logf("LLM completed in %s:\n%s", time.Since(start), fmt.Sprint(out))
}
