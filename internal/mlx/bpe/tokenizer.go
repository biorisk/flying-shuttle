package bpe

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Tokenizer encodes and decodes text using a HuggingFace BPE tokenizer.json.
type Tokenizer struct {
	ids     map[string]int32
	pieces  []string
	ranks   map[uint64]int32 // merge rank of each pair of ids
	special map[string]int32
	bytes   [256]int32
}

// Load reads a tokenizer.json file from disk.
func Load(path string) (*Tokenizer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		AddedTokens []struct {
			ID      int32  `json:"id"`
			Content string `json:"content"`
		} `json:"added_tokens"`
		Model struct {
			Vocab  map[string]int32 `json:"vocab"`
			Merges [][2]string      `json:"merges"`
		} `json:"model"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	t := &Tokenizer{
		ids:     file.Model.Vocab,
		pieces:  make([]string, len(file.Model.Vocab)),
		ranks:   make(map[uint64]int32, len(file.Model.Merges)),
		special: map[string]int32{},
	}
	for piece, id := range t.ids {
		t.pieces[id] = piece
	}
	for rank, m := range file.Model.Merges {
		t.ranks[pair(t.ids[m[0]], t.ids[m[1]])] = int32(rank)
	}
	for _, a := range file.AddedTokens {
		t.special[a.Content] = a.ID
	}
	for b := range t.bytes {
		id, ok := t.ids[fmt.Sprintf("<0x%02X>", b)]
		if !ok {
			return nil, fmt.Errorf("%s: no token for byte %d", path, b)
		}
		t.bytes[b] = id
	}
	return t, nil
}

func pair(a, b int32) uint64 { return uint64(a)<<32 | uint64(uint32(b)) }

// Special returns the token ID for a special token string, if present.
func (t *Tokenizer) Special(token string) (int32, bool) {
	id, ok := t.special[token]
	return id, ok
}

// Encode splits out special tokens written in text and encodes what is between them.
func (t *Tokenizer) Encode(text string) []int32 {
	var out []int32
	plain := 0
	for i := 0; i < len(text); {
		if text[i] == '<' {
			if end := strings.IndexByte(text[i:], '>'); end >= 0 {
				if id, ok := t.special[text[i:i+end+1]]; ok {
					out = append(out, t.EncodePlain(text[plain:i])...)
					out = append(out, id)
					i += end + 1
					plain = i
					continue
				}
			}
		}
		i++
	}
	return append(out, t.EncodePlain(text[plain:])...)
}

// EncodePlain never produces a special token from what text says, so it is safe for user words.
func (t *Tokenizer) EncodePlain(text string) []int32 {
	text = strings.ReplaceAll(text, " ", "▁")
	var ids []int32
	for _, r := range text {
		s := string(r)
		if id, ok := t.ids[s]; ok && t.special[s] == 0 {
			ids = append(ids, id)
			continue
		}
		for _, b := range []byte(s) {
			ids = append(ids, t.bytes[b])
		}
	}
	for len(ids) > 1 {
		best, at := int32(-1), -1
		for i := 0; i+1 < len(ids); i++ {
			if rank, ok := t.ranks[pair(ids[i], ids[i+1])]; ok && (at < 0 || rank < best) {
				best, at = rank, i
			}
		}
		if at < 0 {
			break
		}
		a, b := ids[at], ids[at+1]
		merged := t.ids[t.pieces[a]+t.pieces[b]]
		// Every occurrence of the best pair merges in one pass.
		out := ids[:0]
		for i := 0; i < len(ids); i++ {
			if i+1 < len(ids) && ids[i] == a && ids[i+1] == b {
				out = append(out, merged)
				i++
			} else {
				out = append(out, ids[i])
			}
		}
		ids = out
	}
	return ids
}

// Decode returns the bytes of one token, which may be part of a character.
func (t *Tokenizer) Decode(id int32) string {
	piece := t.pieces[id]
	if len(piece) == 6 && strings.HasPrefix(piece, "<0x") {
		if b, err := strconv.ParseUint(piece[3:5], 16, 8); err == nil {
			return string([]byte{byte(b)})
		}
	}
	return strings.ReplaceAll(piece, "▁", " ")
}
