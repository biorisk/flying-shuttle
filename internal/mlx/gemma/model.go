// Package gemma runs Gemma 4 E2B, text only, on MLX.
//
// Nothing here locks a thread or initialises MLX: the caller calls mlx.Start on a locked OS thread and makes every
// call into this package from that thread.
package gemma

import (
	"context"
	"math"
	"path/filepath"
	"strconv"

	"github.com/biorisk/flying-shuttle/internal/mlx"
	"github.com/biorisk/flying-shuttle/internal/mlx/bpe"
)

const (
	numLayers    = 35
	numKVLayers  = 15 // the remaining layers reuse the keys and values of the last of these of their type
	hidden       = 1536
	perLayerDim  = 256
	heads        = 8
	window       = 512
	eps          = 1e-6
	softcap      = 30
	groupSize    = 64
	prefillChunk = 256
)

func isFull(layer int) bool { return layer%5 == 4 }

type Model struct {
	// Yield, if set, is called between pieces of GPU work: before each token and between the layers of a prefill
	// chunk. It is called on the MLX thread, may use MLX for other work, and must not use the model.
	Yield func()

	w         mlx.Weights
	rows      *rowReader
	tok       *bpe.Tokenizer
	fullFreqs mlx.Array
}

// Load reads the model from a directory holding model.safetensors and tokenizer.json.
func Load(dir string) (*Model, error) {
	tok, err := bpe.Load(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "model.safetensors")
	rows, err := openRows(path)
	if err != nil {
		return nil, err
	}
	w, err := loadWeights(path)
	if err != nil {
		rows.file.Close()
		return nil, err
	}
	// Full-attention layers rotate the first quarter of each 512-wide head; infinite periods leave the rest still.
	freqs := make([]float32, 256)
	for i := range freqs {
		if i < 64 {
			freqs[i] = float32(math.Pow(1e6, float64(2*i)/512))
		} else {
			freqs[i] = float32(math.Inf(1))
		}
	}
	var s mlx.Scope
	defer s.Free()
	return &Model{w: w, rows: rows, tok: tok, fullFreqs: mlx.Clone(s.FromFloats(freqs, 256))}, nil
}

// cache is the keys and values of the tokens seen so far. MLX arrays are immutable, so a clone shares their memory
// and stays valid while the original moves on.
type cache struct {
	offset int
	k, v   [numKVLayers]mlx.Array
}

func (c *cache) free() {
	for i := range c.k {
		mlx.Release(c.k[i])
		mlx.Release(c.v[i])
	}
	*c = cache{}
}

func (m *Model) linear(s *mlx.Scope, x mlx.Array, name string) mlx.Array {
	w, scales := m.w.Get(name+".weight"), m.w.Get(name+".scales")
	bits := mlx.Shape(w)[1] * 32 / (mlx.Shape(scales)[1] * groupSize)
	return s.QuantizedMatMul(x, w, scales, m.w.Get(name+".biases"), groupSize, bits)
}

func (m *Model) norm(s *mlx.Scope, x mlx.Array, name string) mlx.Array {
	return s.RMSNorm(x, m.w.Get(name+".weight"), eps)
}

func gelu(s *mlx.Scope, x mlx.Array) mlx.Array {
	f := s.AsType(x, mlx.F32)
	cube := s.Mul(f, s.Mul(f, f))
	t := s.Tanh(s.Mul(s.Scalar(0.7978845608, f), s.Add(f, s.Mul(s.Scalar(0.044715, f), cube))))
	return s.AsType(s.Mul(s.Mul(s.Scalar(0.5, f), f), s.Add(s.Scalar(1, f), t)), mlx.BF16)
}

// causalMask lets query i see the keys up to its own position and, if limit is set, fewer than limit back.
func causalMask(s *mlx.Scope, queries, keys, limit int) mlx.Array {
	values := make([]float32, queries*keys)
	for i := range queries {
		q := keys - queries + i
		for k := range keys {
			if k > q || limit > 0 && q-k >= limit {
				values[i*keys+k] = -1e9
			}
		}
	}
	return s.AsType(s.FromFloats(values, 1, 1, queries, keys), mlx.BF16)
}

// forward runs ids after the tokens already in c, adds them to c and returns the token the model predicts next.
// After an error c is incomplete and must be discarded.
func (m *Model) forward(ctx context.Context, c *cache, ids []int32) (int32, error) {
	for len(ids) > prefillChunk {
		if _, err := m.step(ctx, c, ids[:prefillChunk], false); err != nil {
			return 0, err
		}
		ids = ids[prefillChunk:]
	}
	return m.step(ctx, c, ids, true)
}

func (m *Model) step(ctx context.Context, c *cache, ids []int32, predict bool) (int32, error) {
	var s mlx.Scope
	defer s.Free()
	n := len(ids)

	tokens := s.FromInts(ids, 1, n)
	const embed = "embed_tokens"
	h := s.Dequantize(s.Take(m.w.Get(embed+".weight"), tokens, 0), s.Take(m.w.Get(embed+".scales"), tokens, 0),
		s.Take(m.w.Get(embed+".biases"), tokens, 0), groupSize, 4)
	h = s.Mul(h, s.Scalar(float32(math.Sqrt(hidden)), h))

	rows, err := m.rows.lookup(&s, ids)
	if err != nil {
		return 0, err
	}
	rows = s.Reshape(s.Mul(rows, s.Scalar(float32(math.Sqrt(perLayerDim)), rows)), 1, n, numLayers, perLayerDim)
	proj := m.linear(&s, h, "per_layer_model_projection")
	proj = s.Reshape(s.Mul(proj, s.Scalar(float32(1/math.Sqrt(hidden)), proj)), 1, n, numLayers, perLayerDim)
	perLayer := s.Add(m.norm(&s, proj, "per_layer_projection_norm"), rows)
	perLayer = s.Mul(perLayer, s.Scalar(float32(1/math.Sqrt2), perLayer))

	var fullMask, slidingMask *mlx.Array
	if n > 1 {
		full := causalMask(&s, n, c.offset+n, 0)
		sliding := causalMask(&s, n, min(c.offset, window-1)+n, window)
		fullMask, slidingMask = &full, &sliding
	}

	// What attention sees for each layer that owns keys and values. The cache may keep less.
	var keys, values [numKVLayers]mlx.Array
	defer func() {
		for i := range keys {
			mlx.Release(keys[i])
			mlx.Release(values[i])
		}
	}()

	h = mlx.Clone(h)
	defer func() { mlx.Release(h) }()
	for i := range numLayers {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// Layers of a single token are only evaluated together, at the end.
		if m.Yield != nil && (i == 0 || n > 1) {
			m.Yield()
		}
		// A scope per layer: a handle held until the end would keep every layer's activations alive at once.
		var ls mlx.Scope
		full := isFull(i)
		dim, mask, source := 256, slidingMask, 13
		if full {
			dim, mask, source = 512, fullMask, 14
		}
		rope := func(x mlx.Array) mlx.Array {
			if full {
				return ls.RopeFreqs(x, dim, m.fullFreqs, c.offset)
			}
			return ls.Rope(x, dim, 10000, c.offset)
		}
		p := "layers." + strconv.Itoa(i) + "."

		x := m.norm(&ls, h, p+"input_layernorm")
		q := ls.Reshape(m.linear(&ls, x, p+"self_attn.q_proj"), 1, n, heads, dim)
		q = rope(ls.Transpose(m.norm(&ls, q, p+"self_attn.q_norm"), 0, 2, 1, 3))
		if i < numKVLayers {
			source = i
			k := ls.Reshape(m.linear(&ls, x, p+"self_attn.k_proj"), 1, n, 1, dim)
			k = rope(ls.Transpose(m.norm(&ls, k, p+"self_attn.k_norm"), 0, 2, 1, 3))
			v := ls.Reshape(m.linear(&ls, x, p+"self_attn.v_proj"), 1, n, 1, dim)
			v = ls.Transpose(ls.RMSNormNoScale(v, eps), 0, 2, 1, 3)
			if c.offset > 0 {
				k, v = ls.Concat(2, c.k[i], k), ls.Concat(2, c.v[i], v)
			}
			keys[i], values[i] = mlx.Clone(k), mlx.Clone(v)
			if length := mlx.Shape(k)[2]; !full && length > window-1 {
				k = ls.Contiguous(ls.Narrow(k, 2, length-(window-1), length, 1))
				v = ls.Contiguous(ls.Narrow(v, 2, length-(window-1), length, 1))
			}
			mlx.Release(c.k[i])
			mlx.Release(c.v[i])
			c.k[i], c.v[i] = mlx.Clone(k), mlx.Clone(v)
		}
		a := ls.Attention(q, keys[source], values[source], 1, mask)
		a = m.linear(&ls, ls.Reshape(ls.Transpose(a, 0, 2, 1, 3), 1, n, heads*dim), p+"self_attn.o_proj")
		x = ls.Add(h, m.norm(&ls, a, p+"post_attention_layernorm"))

		y := m.norm(&ls, x, p+"pre_feedforward_layernorm")
		y = m.linear(&ls, ls.Mul(gelu(&ls, m.linear(&ls, y, p+"mlp.gate_proj")), m.linear(&ls, y, p+"mlp.up_proj")), p+"mlp.down_proj")
		x = ls.Add(x, m.norm(&ls, y, p+"post_feedforward_layernorm"))

		input := ls.Reshape(ls.Narrow(perLayer, 2, i, i+1, 1), 1, n, perLayerDim)
		g := ls.Mul(gelu(&ls, m.linear(&ls, x, p+"per_layer_input_gate")), input)
		x = ls.Add(x, m.norm(&ls, m.linear(&ls, g, p+"per_layer_projection"), p+"post_per_layer_input_norm"))
		x = ls.Mul(x, m.w.Get(p+"layer_scalar"))

		next := mlx.Clone(x)
		mlx.Release(h)
		h = next
		if n > 1 {
			if i < numKVLayers {
				mlx.Eval(h, c.k[i], c.v[i])
			} else {
				mlx.Eval(h)
			}
		}
		ls.Free()
	}
	c.offset += n

	if !predict {
		return 0, nil
	}
	last := m.norm(&s, s.Narrow(h, 1, n-1, n, 1), "norm")
	logits := m.linear(&s, last, embed)
	cap := s.Scalar(softcap, logits)
	logits = s.Mul(s.Tanh(s.Div(logits, cap)), cap)
	best := s.ArgMax(logits, -1)
	mlx.Eval(append(append(c.k[:], c.v[:]...), best)...)
	return s.Ints(best)[0], nil
}
