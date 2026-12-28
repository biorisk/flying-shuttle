// A thin cgo wrapper over mlx-c (after go-moss's): only the operations needed.
//
// MLX streams belong to a thread, so everything here must run on one locked OS thread.
// An operation that fails ends the process through mlx-c's default error handler.
package mlx

/*
#cgo CFLAGS: -I/opt/homebrew/include
#cgo LDFLAGS: -L/opt/homebrew/lib -lmlxc
#include <stdlib.h>
#include "mlx/c/mlx.h"
*/
import "C"

import (
	"fmt"
	"os"
	"unsafe"
)

type Array = C.mlx_array
type DType = C.mlx_dtype

const (
	BF16 DType = C.MLX_BFLOAT16
	F32  DType = C.MLX_FLOAT32
)

var gpu, cpu C.mlx_stream

// Start initialises MLX. The caller locks the OS thread first.
func Start() {
	gpu = C.mlx_default_gpu_stream_new()
	cpu = C.mlx_default_cpu_stream_new()
	// MLX keeps freed buffers for reuse. The codec's stages all use different sizes, so without a cap they pile up
	// to gigabytes on a long sentence, and capping them costs no measurable speed.
	var previous C.size_t
	check(C.mlx_set_cache_limit(&previous, 128e6))
}

// Scope owns the handles made while it is live; Free releases them.
type Scope struct{ arrays []Array }

func (s *Scope) keep(a Array) Array {
	s.arrays = append(s.arrays, a)
	return a
}

func (s *Scope) Free() {
	for _, a := range s.arrays {
		C.mlx_array_free(a)
	}
	s.arrays = nil
}

func check(status C.int) {
	if status != 0 {
		panic("mlx call failed")
	}
}

// Weights is a safetensors file's arrays by name.
type Weights map[string]Array

func (w Weights) Get(name string) Array {
	a, ok := w[name]
	if !ok {
		panic(fmt.Sprintf("the weights have no tensor %s", name))
	}
	return a
}

func (s *Scope) Load(path string) (Weights, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	tensors := C.mlx_map_string_to_array_new()
	metadata := C.mlx_map_string_to_string_new()
	defer C.mlx_map_string_to_array_free(tensors)
	defer C.mlx_map_string_to_string_free(metadata)
	check(C.mlx_load_safetensors(&tensors, &metadata, cpath, cpu))
	out := Weights{}
	it := C.mlx_map_string_to_array_iterator_new(tensors)
	defer C.mlx_map_string_to_array_iterator_free(it)
	for {
		var key *C.char
		var a Array
		if C.mlx_map_string_to_array_iterator_next(&key, &a, it) != 0 {
			break
		}
		out[C.GoString(key)] = s.keep(a)
	}
	return out, nil
}

func vector(arrays []Array) C.mlx_vector_array {
	v := C.mlx_vector_array_new()
	for _, a := range arrays {
		check(C.mlx_vector_array_append_value(v, a))
	}
	return v
}

func Eval(arrays ...Array) {
	v := vector(arrays)
	defer C.mlx_vector_array_free(v)
	check(C.mlx_eval(v))
}

func ClearCache() { check(C.mlx_clear_cache()) }

func PeakMemory() int {
	var peak C.size_t
	check(C.mlx_get_peak_memory(&peak))
	return int(peak)
}

func cints(values []int) []C.int {
	out := make([]C.int, len(values))
	for i, v := range values {
		out[i] = C.int(v)
	}
	return out
}

func Shape(a Array) []int {
	n := int(C.mlx_array_ndim(a))
	dims := unsafe.Slice(C.mlx_array_shape(a), n)
	out := make([]int, n)
	for i, d := range dims {
		out[i] = int(d)
	}
	return out
}

func (s *Scope) unary(a Array, f func(*Array, Array) C.int) Array {
	var r Array
	check(f(&r, a))
	return s.keep(r)
}

func (s *Scope) Add(a, b Array) Array {
	var r Array
	check(C.mlx_add(&r, a, b, gpu))
	return s.keep(r)
}

func (s *Scope) Sub(a, b Array) Array {
	var r Array
	check(C.mlx_subtract(&r, a, b, gpu))
	return s.keep(r)
}

func (s *Scope) Mul(a, b Array) Array {
	var r Array
	check(C.mlx_multiply(&r, a, b, gpu))
	return s.keep(r)
}

func (s *Scope) Div(a, b Array) Array {
	var r Array
	check(C.mlx_divide(&r, a, b, gpu))
	return s.keep(r)
}

func (s *Scope) MatMul(a, b Array) Array {
	var r Array
	check(C.mlx_matmul(&r, a, b, gpu))
	return s.keep(r)
}

func (s *Scope) Sigmoid(a Array) Array {
	return s.unary(a, func(r *Array, a Array) C.int { return C.mlx_sigmoid(r, a, gpu) })
}
func (s *Scope) Sqrt(a Array) Array {
	return s.unary(a, func(r *Array, a Array) C.int { return C.mlx_sqrt(r, a, gpu) })
}

func (s *Scope) AsType(a Array, t DType) Array {
	var r Array
	check(C.mlx_astype(&r, a, t, gpu))
	return s.keep(r)
}

func (s *Scope) AsTypeLike(a, like Array) Array {
	return s.AsType(a, C.mlx_array_dtype(like))
}

func (s *Scope) Contiguous(a Array) Array {
	var r Array
	check(C.mlx_contiguous(&r, a, false, gpu))
	return s.keep(r)
}

// Scalar has the given array's dtype.
func (s *Scope) Scalar(value float32, like Array) Array {
	return s.AsType(s.keep(C.mlx_array_new_float32(C.float(value))), C.mlx_array_dtype(like))
}

func (s *Scope) Reshape(a Array, shape ...int) Array {
	c := cints(shape)
	var r Array
	check(C.mlx_reshape(&r, a, &c[0], C.size_t(len(c)), gpu))
	return s.keep(r)
}

func (s *Scope) Transpose(a Array, axes ...int) Array {
	c := cints(axes)
	var r Array
	check(C.mlx_transpose_axes(&r, a, &c[0], C.size_t(len(c)), gpu))
	return s.keep(r)
}

// Narrow keeps [start, stop) of one axis, every step-th entry.
func (s *Scope) Narrow(a Array, axis, start, stop, step int) Array {
	shape := Shape(a)
	b, e, st := make([]int, len(shape)), shape, make([]int, len(shape))
	for i := range st {
		st[i] = 1
	}
	b[axis], e[axis], st[axis] = start, stop, step
	cb, ce, cs := cints(b), cints(e), cints(st)
	n := C.size_t(len(b))
	var r Array
	check(C.mlx_slice(&r, a, &cb[0], n, &ce[0], n, &cs[0], n, gpu))
	return s.keep(r)
}

func (s *Scope) Concat(axis int, arrays ...Array) Array {
	v := vector(arrays)
	defer C.mlx_vector_array_free(v)
	var r Array
	check(C.mlx_concatenate_axis(&r, v, C.int(axis), gpu))
	return s.keep(r)
}

func (s *Scope) Take(a, indices Array, axis int) Array {
	var r Array
	check(C.mlx_take_axis(&r, a, indices, C.int(axis), gpu))
	return s.keep(r)
}

func (s *Scope) ArgMax(a Array, axis int) Array {
	var r Array
	check(C.mlx_argmax_axis(&r, a, C.int(axis), false, gpu))
	return s.keep(r)
}

func (s *Scope) Sum(a Array, axis int, keepDims bool) Array {
	var r Array
	check(C.mlx_sum_axis(&r, a, C.int(axis), C.bool(keepDims), gpu))
	return s.keep(r)
}

func (s *Scope) RMSNorm(x, weight Array, eps float32) Array {
	var r Array
	check(C.mlx_fast_rms_norm(&r, x, weight, C.float(eps), gpu))
	return s.keep(r)
}

func (s *Scope) Rope(x Array, dims int, base float32, offset int) Array {
	var r, noFreqs Array
	check(C.mlx_fast_rope(&r, x, C.int(dims), false, C.mlx_optional_float{value: C.float(base), has_value: true}, 1, C.int(offset), noFreqs, gpu))
	return s.keep(r)
}

// Attention takes a mask that is added to the scores, or none.
func (s *Scope) Attention(q, k, v Array, scale float32, mask *Array) Array {
	name := ""
	var m, noSinks Array
	if mask != nil {
		name, m = "array", *mask
	}
	mode := C.CString(name)
	defer C.free(unsafe.Pointer(mode))
	var r Array
	check(C.mlx_fast_scaled_dot_product_attention(&r, q, k, v, C.float(scale), mode, m, noSinks, false, gpu))
	return s.keep(r)
}

// Conv1d takes (batch, length, channels) input and (out, kernel, in/groups) weights.
func (s *Scope) Conv1d(x, weight Array, stride, padding, dilation, groups int) Array {
	var r Array
	check(C.mlx_conv1d(&r, x, weight, C.int(stride), C.int(padding), C.int(dilation), C.int(groups), gpu))
	return s.keep(r)
}

// Conv2d takes NHWC input and (out, height, width, in) weights, with the same stride and padding on both axes.
func (s *Scope) Conv2d(x, weight Array, stride, padding, groups int) Array {
	var r Array
	st, p := C.int(stride), C.int(padding)
	check(C.mlx_conv2d(&r, x, weight, st, st, p, p, 1, 1, C.int(groups), gpu))
	return s.keep(r)
}

func (s *Scope) FromFloats(values []float32, shape ...int) Array {
	c := cints(shape)
	return s.keep(C.mlx_array_new_data(unsafe.Pointer(&values[0]), &c[0], C.int(len(c)), C.MLX_FLOAT32))
}

func (s *Scope) FromInts(values []int32, shape ...int) Array {
	c := cints(shape)
	return s.keep(C.mlx_array_new_data(unsafe.Pointer(&values[0]), &c[0], C.int(len(c)), C.MLX_INT32))
}

// Floats evaluates the array and copies it out in row-major order.
func (s *Scope) Floats(a Array) []float32 {
	var r Array
	check(C.mlx_contiguous(&r, s.AsType(a, F32), false, gpu))
	s.keep(r)
	Eval(r)
	data := C.mlx_array_data_float32(r)
	return append([]float32(nil), unsafe.Slice((*float32)(unsafe.Pointer(data)), int(C.mlx_array_size(r)))...)
}

func (s *Scope) Ints(a Array) []int32 {
	var r Array
	check(C.mlx_contiguous(&r, s.AsType(a, C.MLX_INT32), false, gpu))
	s.keep(r)
	Eval(r)
	data := C.mlx_array_data_int32(r)
	return append([]int32(nil), unsafe.Slice((*int32)(unsafe.Pointer(data)), int(C.mlx_array_size(r)))...)
}

const U32 DType = C.MLX_UINT32

// SetMemoryLimit sets the size in bytes at which MLX waits for running work before allocating more.
func SetMemoryLimit(bytes int) {
	var previous C.size_t
	check(C.mlx_set_memory_limit(&previous, C.size_t(bytes)))
}

// Clone is a handle that no Scope owns; release it with Release.
func Clone(a Array) Array {
	r := C.mlx_array_new()
	check(C.mlx_array_set(&r, a))
	return r
}

func Release(a Array) { C.mlx_array_free(a) }

// FromBytes copies little-endian data of the given type into a new array.
func (s *Scope) FromBytes(data []byte, t DType, shape ...int) Array {
	c := cints(shape)
	return s.keep(C.mlx_array_new_data(unsafe.Pointer(&data[0]), &c[0], C.int(len(c)), t))
}

func optional(v int) C.mlx_optional_int { return C.mlx_optional_int{value: C.int(v), has_value: true} }

var affine = C.CString("affine")

// QuantizedMatMul is x times the transpose of an affine-quantized matrix.
func (s *Scope) QuantizedMatMul(x, w, scales, biases Array, groupSize, bits int) Array {
	var r Array
	check(C.mlx_quantized_matmul(&r, x, w, scales, biases, true, optional(groupSize), optional(bits), affine, gpu))
	return s.keep(r)
}

func (s *Scope) Dequantize(w, scales, biases Array, groupSize, bits int) Array {
	var r, noScale Array
	check(C.mlx_dequantize(&r, w, scales, biases, optional(groupSize), optional(bits), affine, noScale, C.mlx_optional_dtype{}, gpu))
	return s.keep(r)
}

func (s *Scope) Tanh(a Array) Array {
	return s.unary(a, func(r *Array, a Array) C.int { return C.mlx_tanh(r, a, gpu) })
}

// RMSNormNoScale is RMSNorm without a weight.
func (s *Scope) RMSNormNoScale(x Array, eps float32) Array {
	var r, noWeight Array
	check(C.mlx_fast_rms_norm(&r, x, noWeight, C.float(eps), gpu))
	return s.keep(r)
}

// RopeFreqs is Rope with explicit inverse frequencies instead of a base.
func (s *Scope) RopeFreqs(x Array, dims int, freqs Array, offset int) Array {
	var r Array
	check(C.mlx_fast_rope(&r, x, C.int(dims), false, C.mlx_optional_float{}, 1, C.int(offset), freqs, gpu))
	return s.keep(r)
}

// Bytes evaluates the array and copies out its data in row-major order.
func (s *Scope) Bytes(a Array) []byte {
	var c, r Array
	check(C.mlx_contiguous(&c, a, false, gpu))
	s.keep(c)
	check(C.mlx_view(&r, c, C.MLX_UINT8, gpu))
	s.keep(r)
	Eval(r)
	return append([]byte(nil), unsafe.Slice((*byte)(C.mlx_array_data_uint8(r)), int(C.mlx_array_size(r)))...)
}

// Version is the version of the MLX library in use.
func Version() string {
	str := C.mlx_string_new()
	defer C.mlx_string_free(str)
	check(C.mlx_version(&str))
	return C.GoString(C.mlx_string_data(str))
}
