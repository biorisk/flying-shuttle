package gemma

import (
	"context"
	"strings"

	"github.com/biorisk/flying-shuttle/internal/mlx"
)

const defaultMaxTokens = 320

// Complete runs a stateless single-turn generation for system and user, greedily decoding up to maxTokens.
// If maxTokens <= 0, defaultMaxTokens is used.
func (m *Model) Complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	defer mlx.ClearCache()

	ids := m.tok.Encode(systemTurn(system))
	ids = append(ids, userTurn(m.tok, user)...)

	c := &cache{}
	defer c.free()

	stop := map[int32]bool{}
	if id, ok := m.tok.Special("<eos>"); ok {
		stop[id] = true
	}
	if id, ok := m.tok.Special("<turn|>"); ok {
		stop[id] = true
	}

	var text strings.Builder
	for range maxTokens {
		next, err := m.forward(ctx, c, ids)
		if err != nil {
			return "", err
		}
		if stop[next] {
			break
		}
		text.WriteString(m.tok.Decode(next))
		ids = []int32{next}
	}
	return text.String(), nil
}
