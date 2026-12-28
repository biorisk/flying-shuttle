package bpe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAndRoundTripCachedModels(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	globs := []string{
		filepath.Join(home, "ai/reverb/models/hub/models--mlx-community--gemma-4-E2B-it-qat-4bit/snapshots/*/tokenizer.json"),
		filepath.Join(home, ".cache/huggingface/hub/models--mlx-community--embeddinggemma-300m-bf16/snapshots/*/tokenizer.json"),
	}
	checked := 0
	for _, g := range globs {
		matches, _ := filepath.Glob(g)
		if len(matches) == 0 {
			continue
		}
		tok, err := Load(matches[0])
		if err != nil {
			t.Fatalf("Load(%s): %v", matches[0], err)
		}
		if _, ok := tok.Special("<bos>"); !ok {
			t.Fatalf("%s: missing <bos> special token", matches[0])
		}
		sample := "title: none | text: Hello, world! Flying Shuttle."
		ids := tok.EncodePlain(sample)
		if len(ids) == 0 {
			t.Fatalf("%s: empty encoding", matches[0])
		}
		var b strings.Builder
		for _, id := range ids {
			b.WriteString(tok.Decode(id))
		}
		if b.String() != sample {
			t.Fatalf("%s: roundtrip mismatch:\n got: %q\nwant: %q", matches[0], b.String(), sample)
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no cached tokenizer.json files found")
	}
}
