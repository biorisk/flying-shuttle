package mlx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ModelSpec identifies a locally stored MLX model directory. No function in
// this package ever performs network or HuggingFace Hub calls.
type ModelSpec struct {
	Name          string   // directory name under ~/.shuttle/models/, e.g. "embeddinggemma-300m-bf16"
	EnvVar        string   // explicit override env var, e.g. "SHUTTLE_EMBED_MODEL_DIR"
	RequiredFiles []string // files that must exist inside the directory
	FallbackGlobs []string // local-only cache globs relative to $HOME
}

// DefaultEmbedModel describes the local embeddinggemma-300m-bf16 model.
var DefaultEmbedModel = ModelSpec{
	Name:          "embeddinggemma-300m-bf16",
	EnvVar:        "SHUTTLE_EMBED_MODEL_DIR",
	RequiredFiles: []string{"model.safetensors", "tokenizer.json"},
	FallbackGlobs: []string{
		".cache/huggingface/hub/models--mlx-community--embeddinggemma-300m-bf16/snapshots/*",
	},
}

// DefaultLLMModel describes the local gemma-4-E2B-it-qat-4bit model.
var DefaultLLMModel = ModelSpec{
	Name:          "gemma-4-E2B-it-qat-4bit",
	EnvVar:        "SHUTTLE_LLM_MODEL_DIR",
	RequiredFiles: []string{"model.safetensors", "tokenizer.json"},
	FallbackGlobs: []string{
		"ai/reverb/models/hub/models--mlx-community--gemma-4-E2B-it-qat-4bit/snapshots/*",
		".cache/huggingface/hub/models--mlx-community--gemma-4-E2B-it-qat-4bit/snapshots/*",
	},
}

// ResolveModelDir finds a complete model directory strictly on local disk:
//  1. Explicit spec.EnvVar (must exist and contain RequiredFiles; no fallback)
//  2. $SHUTTLE_HOME/models/<Name> (or ~/.shuttle/models/<Name>)
//  3. Local cache paths listed in spec.FallbackGlobs
//
// It never makes network requests.
func ResolveModelDir(spec ModelSpec) (string, error) {
	if spec.EnvVar != "" {
		if dir := strings.TrimSpace(os.Getenv(spec.EnvVar)); dir != "" {
			if err := validateModelDir(dir, spec.RequiredFiles); err != nil {
				return "", fmt.Errorf("mlx: %s=%q invalid: %w", spec.EnvVar, dir, err)
			}
			return dir, nil
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("mlx: resolve home dir: %w", err)
	}
	shuttleHome := os.Getenv("SHUTTLE_HOME")
	if shuttleHome == "" {
		shuttleHome = filepath.Join(home, ".shuttle")
	}

	preferred := filepath.Join(shuttleHome, "models", spec.Name)
	candidates := []string{preferred}
	for _, g := range spec.FallbackGlobs {
		matches, _ := filepath.Glob(filepath.Join(home, g))
		candidates = append(candidates, matches...)
	}

	for _, dir := range candidates {
		if validateModelDir(dir, spec.RequiredFiles) == nil {
			return dir, nil
		}
	}
	return "", fmt.Errorf(
		"mlx: model %q not found locally (checked %s and %d fallback cache path(s)). Place %s in %s or set %s",
		spec.Name, preferred, len(spec.FallbackGlobs),
		strings.Join(spec.RequiredFiles, ", "), preferred, spec.EnvVar,
	)
}

func validateModelDir(dir string, required []string) error {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("directory does not exist")
	}
	for _, f := range required {
		p := filepath.Join(dir, f)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 {
			return fmt.Errorf("missing required file %s", f)
		}
	}
	return nil
}
