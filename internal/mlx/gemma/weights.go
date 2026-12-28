package gemma

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/biorisk/flying-shuttle/internal/mlx"
)

const perLayerTable = "language_model.model.embed_tokens_per_layer."

// loadWeights materialises the text model's tensors. mlx loads a safetensors file lazily, so the vision and audio
// towers and the per-layer embedding tables, which are never evaluated here, are never read.
func loadWeights(path string) (mlx.Weights, error) {
	var file mlx.Scope
	defer file.Free()
	all, err := file.Load(path)
	if err != nil {
		return nil, err
	}
	out := mlx.Weights{}
	for name, a := range all {
		if !strings.HasPrefix(name, "language_model.") || strings.HasPrefix(name, perLayerTable) {
			continue
		}
		out[strings.TrimPrefix(name, "language_model.model.")] = mlx.Clone(a)
	}
	file.Free()
	for _, a := range out {
		mlx.Eval(a)
	}
	return out, nil
}

// column is one of the per-layer embedding table's three tensors, left on disk.
type column struct {
	offset   int64 // of row 0, from the start of the file
	rowBytes int
	cols     int
}

type rowReader struct {
	file                    *os.File
	weight, scales, biases  column
	vocab, groupSize, nbits int
}

func openRows(path string) (*rowReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var size [8]byte
	if _, err := f.ReadAt(size[:], 0); err != nil {
		f.Close()
		return nil, err
	}
	raw := make([]byte, binary.LittleEndian.Uint64(size[:]))
	if _, err := f.ReadAt(raw, 8); err != nil {
		f.Close()
		return nil, err
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw, &header); err != nil {
		f.Close()
		return nil, err
	}
	r := &rowReader{file: f, groupSize: 64}
	for _, t := range []struct {
		name, dtype string
		size        int
		into        *column
	}{{"weight", "U32", 4, &r.weight}, {"scales", "BF16", 2, &r.scales}, {"biases", "BF16", 2, &r.biases}} {
		var info struct {
			DType   string   `json:"dtype"`
			Shape   []int    `json:"shape"`
			Offsets [2]int64 `json:"data_offsets"`
		}
		if err := json.Unmarshal(header[perLayerTable+t.name], &info); err != nil || info.DType != t.dtype || len(info.Shape) != 2 {
			f.Close()
			return nil, fmt.Errorf("%s: unexpected tensor %s%s", path, perLayerTable, t.name)
		}
		r.vocab = info.Shape[0]
		*t.into = column{offset: 8 + int64(len(raw)) + info.Offsets[0], rowBytes: info.Shape[1] * t.size, cols: info.Shape[1]}
	}
	r.nbits = r.weight.cols * 32 / (r.scales.cols * r.groupSize)
	return r, nil
}

// lookup returns the dequantized rows of the given tokens, shaped [1, len(ids), width].
func (r *rowReader) lookup(s *mlx.Scope, ids []int32) (mlx.Array, error) {
	read := func(c column, t mlx.DType) (mlx.Array, error) {
		buf := make([]byte, c.rowBytes*len(ids))
		for i, id := range ids {
			if id < 0 || int(id) >= r.vocab {
				return mlx.Array{}, fmt.Errorf("token %d is outside the embedding table", id)
			}
			if _, err := r.file.ReadAt(buf[i*c.rowBytes:(i+1)*c.rowBytes], c.offset+int64(id)*int64(c.rowBytes)); err != nil {
				return mlx.Array{}, err
			}
		}
		return s.FromBytes(buf, t, 1, len(ids), c.cols), nil
	}
	w, err := read(r.weight, mlx.U32)
	if err != nil {
		return w, err
	}
	scales, err := read(r.scales, mlx.BF16)
	if err != nil {
		return scales, err
	}
	biases, err := read(r.biases, mlx.BF16)
	if err != nil {
		return biases, err
	}
	return s.Dequantize(w, scales, biases, r.groupSize, r.nbits), nil
}
