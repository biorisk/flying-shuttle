package embed

import (
	"fmt"
	"math"
	"path/filepath"

	"github.com/biorisk/flying-shuttle/internal/mlx"
	"github.com/biorisk/flying-shuttle/internal/mlx/bpe"
)

const (
	numLayers        = 24
	hiddenSize       = 768
	intermediateSize = 1152
	numHeads         = 3
	numKVHeads       = 1
	headDim          = 256
	attnScale        = float32(1.0 / 16.0) // 1 / sqrt(query_pre_attn_scalar=256)
	rmsNormEps       = float32(1e-6)
	slidingWindow    = 512
	fullAttnEvery    = 6 // full_attention on layers 5, 11, 17, 23 (i%6 == 5)
	ropeThetaFull    = float32(1000000.0)
	ropeThetaSliding = float32(10000.0)
	maxSeqLen        = 2048

	defaultBOSID = int32(2)
	defaultEOSID = int32(1)
	defaultPadID = int32(0)

	// PrefixDocument is prepended to passage/chunk texts before tokenization.
	PrefixDocument = "title: none | text: "
	// PrefixQuery is prepended to search query texts before tokenization.
	PrefixQuery = "task: search result | query: "
)

var (
	embedScale  = float32(math.Sqrt(hiddenSize))
	sqrt2OverPi = float32(math.Sqrt(2.0 / math.Pi))
)

type layerWeights struct {
	inputNorm    mlx.Array
	qProj, kProj mlx.Array
	vProj, oProj mlx.Array
	qNorm, kNorm mlx.Array
	postAttnNorm mlx.Array
	preFFNNorm   mlx.Array
	gateProj     mlx.Array
	upProj       mlx.Array
	downProj     mlx.Array
	postFFNNorm  mlx.Array
	isFull       bool
}

// Model holds an unquantized Gemma3TextModel (embeddinggemma-300m-bf16) loaded
// into MLX memory. All methods except Close on a nil Model must be called on
// the dedicated MLX OS thread via *mlx.Engine.
type Model struct {
	tok   *bpe.Tokenizer
	bosID int32
	eosID int32
	padID int32

	embed     mlx.Array
	layers    [numLayers]layerWeights
	finalNorm mlx.Array
	dense0    mlx.Array
	dense1    mlx.Array

	owned []mlx.Array
}

// Load reads tokenizer.json and model.safetensors from dir. Must be called on
// the dedicated MLX OS thread.
func Load(dir string) (*Model, error) {
	tok, err := bpe.Load(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		return nil, fmt.Errorf("embed: load tokenizer: %w", err)
	}

	bosID := defaultBOSID
	if id, ok := tok.Special("<bos>"); ok {
		bosID = id
	}
	eosID := defaultEOSID
	if id, ok := tok.Special("<eos>"); ok {
		eosID = id
	}
	padID := defaultPadID
	if id, ok := tok.Special("<pad>"); ok {
		padID = id
	}

	var s mlx.Scope
	defer s.Free()

	weights, err := s.Load(filepath.Join(dir, "model.safetensors"))
	if err != nil {
		return nil, fmt.Errorf("embed: load safetensors: %w", err)
	}

	m := &Model{
		tok:   tok,
		bosID: bosID,
		eosID: eosID,
		padID: padID,
	}

	clone := func(name string) (mlx.Array, error) {
		a, ok := weights[name]
		if !ok {
			return mlx.Array{}, fmt.Errorf("embed: missing tensor %s", name)
		}
		c := mlx.Clone(a)
		m.owned = append(m.owned, c)
		return c, nil
	}

	fail := func(err error) (*Model, error) {
		m.Close()
		return nil, err
	}

	if m.embed, err = clone("model.embed_tokens.weight"); err != nil {
		return fail(err)
	}

	for i := 0; i < numLayers; i++ {
		p := fmt.Sprintf("model.layers.%d.", i)
		lw := &m.layers[i]
		lw.isFull = i%fullAttnEvery == fullAttnEvery-1

		if lw.inputNorm, err = clone(p + "input_layernorm.weight"); err != nil {
			return fail(err)
		}
		if lw.qProj, err = clone(p + "self_attn.q_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.kProj, err = clone(p + "self_attn.k_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.vProj, err = clone(p + "self_attn.v_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.oProj, err = clone(p + "self_attn.o_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.qNorm, err = clone(p + "self_attn.q_norm.weight"); err != nil {
			return fail(err)
		}
		if lw.kNorm, err = clone(p + "self_attn.k_norm.weight"); err != nil {
			return fail(err)
		}
		if lw.postAttnNorm, err = clone(p + "post_attention_layernorm.weight"); err != nil {
			return fail(err)
		}
		if lw.preFFNNorm, err = clone(p + "pre_feedforward_layernorm.weight"); err != nil {
			return fail(err)
		}
		if lw.gateProj, err = clone(p + "mlp.gate_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.upProj, err = clone(p + "mlp.up_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.downProj, err = clone(p + "mlp.down_proj.weight"); err != nil {
			return fail(err)
		}
		if lw.postFFNNorm, err = clone(p + "post_feedforward_layernorm.weight"); err != nil {
			return fail(err)
		}
	}

	if m.finalNorm, err = clone("model.norm.weight"); err != nil {
		return fail(err)
	}
	if m.dense0, err = clone("dense.0.weight"); err != nil {
		return fail(err)
	}
	if m.dense1, err = clone("dense.1.weight"); err != nil {
		return fail(err)
	}

	return m, nil
}

// Close releases all MLX arrays owned by the model. Must be called on the
// dedicated MLX OS thread.
func (m *Model) Close() {
	if m == nil {
		return
	}
	for _, a := range m.owned {
		mlx.Release(a)
	}
	m.owned = nil
}

func (m *Model) tokenize(text string) []int32 {
	content := m.tok.EncodePlain(text)
	if len(content) > maxSeqLen-2 {
		content = content[:maxSeqLen-2]
	}
	ids := make([]int32, 0, len(content)+2)
	ids = append(ids, m.bosID)
	ids = append(ids, content...)
	ids = append(ids, m.eosID)
	return ids
}

// EmbedTexts computes L2-normalized 768-dim embeddings for texts with prefix
// prepended to each text. Must be called on the dedicated MLX OS thread.
func (m *Model) EmbedTexts(texts []string, prefix string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}

	batch := len(texts)
	seqs := make([][]int32, batch)
	lengths := make([]int, batch)
	maxLen := 0
	for i, text := range texts {
		ids := m.tokenize(prefix + text)
		seqs[i] = ids
		lengths[i] = len(ids)
		if len(ids) > maxLen {
			maxLen = len(ids)
		}
	}

	tokenIDs := make([]int32, batch*maxLen)
	poolMask := make([]float32, batch*maxLen)
	poolCounts := make([]float32, batch)
	hasPadding := false
	for b := 0; b < batch; b++ {
		l := lengths[b]
		poolCounts[b] = float32(l)
		if l < maxLen {
			hasPadding = true
		}
		base := b * maxLen
		copy(tokenIDs[base:base+l], seqs[b])
		for j := l; j < maxLen; j++ {
			tokenIDs[base+j] = m.padID
		}
		for j := 0; j < l; j++ {
			poolMask[base+j] = 1.0
		}
	}

	var s mlx.Scope
	defer s.Free()

	ids := s.FromInts(tokenIDs, batch, maxLen)

	// Token embeddings scaled by sqrt(hidden_size). Cast activations to F32 so
	// F16 model weights never overflow during the 24-layer residual stream.
	h := s.AsType(s.Take(m.embed, ids, 0), mlx.F32)
	h = s.Mul(h, s.Scalar(embedScale, h))

	// Bidirectional attention masks (no causal mask).
	// For full attention layers we only mask padding tokens.
	var maskFull *mlx.Array
	if hasPadding {
		vals := make([]float32, batch*maxLen)
		for b := 0; b < batch; b++ {
			base := b * maxLen
			for k := lengths[b]; k < maxLen; k++ {
				vals[base+k] = -1e4
			}
		}
		mf := s.AsTypeLike(s.FromFloats(vals, batch, 1, 1, maxLen), h)
		maskFull = &mf
	}

	// For sliding attention layers, mask |q - k| >= slidingWindow as well as padding.
	// When maxLen <= slidingWindow, the distance condition never triggers so we
	// reuse maskFull directly.
	maskSliding := maskFull
	if maxLen > slidingWindow {
		vals := make([]float32, batch*maxLen*maxLen)
		for b := 0; b < batch; b++ {
			l := lengths[b]
			bOff := b * maxLen * maxLen
			for q := 0; q < maxLen; q++ {
				qOff := bOff + q*maxLen
				for k := 0; k < maxLen; k++ {
					dist := q - k
					if dist < 0 {
						dist = -dist
					}
					if k >= l || dist >= slidingWindow {
						vals[qOff+k] = -1e4
					}
				}
			}
		}
		ms := s.AsTypeLike(s.FromFloats(vals, batch, 1, maxLen, maxLen), h)
		maskSliding = &ms
	}

	for i := 0; i < numLayers; i++ {
		lw := &m.layers[i]

		// Self-attention block.
		normed := rmsNorm(&s, h, lw.inputNorm, rmsNormEps)
		q := linear(&s, normed, lw.qProj)
		k := linear(&s, normed, lw.kProj)
		v := linear(&s, normed, lw.vProj)

		q = s.Transpose(s.Reshape(q, batch, maxLen, numHeads, headDim), 0, 2, 1, 3)
		k = s.Transpose(s.Reshape(k, batch, maxLen, numKVHeads, headDim), 0, 2, 1, 3)
		v = s.Transpose(s.Reshape(v, batch, maxLen, numKVHeads, headDim), 0, 2, 1, 3)

		q = rmsNorm(&s, q, lw.qNorm, rmsNormEps)
		k = rmsNorm(&s, k, lw.kNorm, rmsNormEps)

		theta := ropeThetaSliding
		mask := maskSliding
		if lw.isFull {
			theta = ropeThetaFull
			mask = maskFull
		}
		q = s.Rope(q, headDim, theta, 0)
		k = s.Rope(k, headDim, theta, 0)

		attn := s.Attention(q, k, v, attnScale, mask)
		attn = s.Reshape(s.Transpose(attn, 0, 2, 1, 3), batch, maxLen, numHeads*headDim)
		attn = linear(&s, attn, lw.oProj)
		attn = rmsNorm(&s, attn, lw.postAttnNorm, rmsNormEps)
		h = s.Add(h, attn)

		// GeGLU feedforward block.
		normed = rmsNorm(&s, h, lw.preFFNNorm, rmsNormEps)
		gate := geluTanh(&s, linear(&s, normed, lw.gateProj))
		up := linear(&s, normed, lw.upProj)
		ff := linear(&s, s.Mul(gate, up), lw.downProj)
		ff = rmsNorm(&s, ff, lw.postFFNNorm, rmsNormEps)
		h = s.Add(h, ff)
	}

	h = rmsNorm(&s, h, m.finalNorm, rmsNormEps)

	// Post-transformer pipeline in F32: mean pool -> dense.0 -> dense.1 -> L2 norm.
	h = s.AsType(h, mlx.F32)
	w := s.FromFloats(poolMask, batch, maxLen, 1)
	summed := s.Sum(s.Mul(h, w), 1, false)
	counts := s.FromFloats(poolCounts, batch, 1)
	pooled := s.Div(summed, counts)

	d0 := linear(&s, pooled, s.AsType(m.dense0, mlx.F32))
	d1 := linear(&s, d0, s.AsType(m.dense1, mlx.F32))

	flat := s.Floats(d1)
	out := make([][]float32, batch)
	for b := 0; b < batch; b++ {
		vec := make([]float32, hiddenSize)
		copy(vec, flat[b*hiddenSize:(b+1)*hiddenSize])
		l2Normalize(vec)
		out[b] = vec
	}
	return out, nil
}

func linear(s *mlx.Scope, x, w mlx.Array) mlx.Array {
	return s.MatMul(x, s.Transpose(s.AsTypeLike(w, x), 1, 0))
}

// rmsNorm applies Gemma 3 RMSNorm in the activation dtype.
func rmsNorm(s *mlx.Scope, x, weight mlx.Array, eps float32) mlx.Array {
	w := s.AsTypeLike(weight, x)
	return s.RMSNorm(x, s.Add(s.Scalar(1.0, w), w), eps)
}

func geluTanh(s *mlx.Scope, x mlx.Array) mlx.Array {
	f := s.AsType(x, mlx.F32)
	f2 := s.Mul(f, f)
	f3 := s.Mul(f2, f)
	inner := s.Mul(s.Scalar(sqrt2OverPi, f), s.Add(f, s.Mul(s.Scalar(0.044715, f), f3)))
	out := s.Mul(s.Mul(s.Scalar(0.5, f), f), s.Add(s.Scalar(1.0, f), s.Tanh(inner)))
	return s.AsTypeLike(out, x)
}

func l2Normalize(vec []float32) {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	norm := math.Sqrt(sum)
	if norm == 0 {
		return
	}
	inv := float32(1.0 / norm)
	for i := range vec {
		vec[i] *= inv
	}
}
