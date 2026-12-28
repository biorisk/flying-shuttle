package mlx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveModelDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("SHUTTLE_HOME", tmp)
	t.Setenv("SHUTTLE_TEST_MODEL_DIR", "")

	spec := ModelSpec{
		Name:          "test-model",
		EnvVar:        "SHUTTLE_TEST_MODEL_DIR",
		RequiredFiles: []string{"model.safetensors", "tokenizer.json"},
	}

	// Missing everywhere -> actionable error.
	if _, err := ResolveModelDir(spec); err == nil {
		t.Fatal("expected error when model dir is missing")
	}

	// Present under $SHUTTLE_HOME/models/<name>.
	preferred := filepath.Join(tmp, "models", spec.Name)
	if err := os.MkdirAll(preferred, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range spec.RequiredFiles {
		if err := os.WriteFile(filepath.Join(preferred, f), []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ResolveModelDir(spec)
	if err != nil || got != preferred {
		t.Fatalf("got (%q, %v), want (%q, nil)", got, err, preferred)
	}

	// Explicit env var wins (and fails fast if incomplete).
	bad := filepath.Join(tmp, "bad")
	_ = os.MkdirAll(bad, 0o755)
	t.Setenv("SHUTTLE_TEST_MODEL_DIR", bad)
	if _, err := ResolveModelDir(spec); err == nil {
		t.Fatal("expected error for incomplete explicit env dir")
	}

	t.Setenv("SHUTTLE_TEST_MODEL_DIR", preferred)
	got, err = ResolveModelDir(spec)
	if err != nil || got != preferred {
		t.Fatalf("explicit env: got (%q, %v), want (%q, nil)", got, err, preferred)
	}
}
