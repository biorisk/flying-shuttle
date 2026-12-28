package gemma

import (
	"strings"

	"github.com/biorisk/flying-shuttle/internal/mlx/bpe"
)

// systemTurn renders what the model's chat template puts ahead of the first user message.
func systemTurn(system string) string {
	var b strings.Builder
	b.WriteString("<bos>")
	if system == "" {
		return b.String()
	}
	b.WriteString("<|turn>system\n")
	b.WriteString(strings.TrimSpace(system))
	b.WriteString("<turn|>\n")
	return b.String()
}

// userTurn tokenizes a user message and the opening of the model's reply.
func userTurn(t *bpe.Tokenizer, text string) []int32 {
	turn, _ := t.Special("<|turn>")
	end, _ := t.Special("<turn|>")
	ids := append([]int32{turn}, t.EncodePlain("user\n"+strings.TrimSpace(text))...)
	ids = append(ids, end)
	ids = append(ids, t.EncodePlain("\n")...)
	ids = append(ids, turn)
	return append(ids, t.EncodePlain("model\n")...)
}
