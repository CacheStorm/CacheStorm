package vectorset

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// Quant is how an index stores vectors. The numbers are those of the RDB
// encoding.
type Quant uint8

const (
	QuantNone Quant = 0 // float32 components
	QuantQ8   Quant = 1 // int8 steps of 1/127 of the largest component
	QuantBin  Quant = 2 // signs, one bit each
)

// chunkVectors is the number of vectors in each chunk of an arena. Only the
// chunk being filled is ever copied to grow.
const chunkVectors = 256

// arena holds equally wide vectors at consecutive slots.
type arena[T any] struct {
	width  int
	chunks [][]T
}

func (a *arena[T]) at(slot uint32) []T {
	from := int(slot%chunkVectors) * a.width
	return a.chunks[slot/chunkVectors][from : from+a.width : from+a.width]
}

func (a *arena[T]) push(v []T) {
	last := len(a.chunks) - 1
	if last < 0 || len(a.chunks[last]) == chunkVectors*a.width {
		a.chunks = append(a.chunks, nil)
		last++
	}
	a.chunks[last] = append(a.chunks[last], v...)
}

func (a *arena[T]) pop() {
	last := len(a.chunks) - 1
	c := a.chunks[last]
	if a.chunks[last] = c[:len(c)-a.width]; len(c) == a.width {
		a.chunks[last] = nil
		a.chunks = a.chunks[:last]
	}
}

func (a *arena[T]) clone() arena[T] {
	c := arena[T]{width: a.width, chunks: make([][]T, len(a.chunks))}
	for i, chunk := range a.chunks {
		c.chunks[i] = append([]T(nil), chunk...)
	}
	return c
}

func (a *arena[T]) capacity() (n int64) {
	for _, c := range a.chunks {
		n += int64(cap(c))
	}
	return n
}

// vector is a vector as an index stores it: one of the slices is set.
type vector struct {
	f32   []float32
	i8    []int8
	sign  []uint64
	scale float32 // the largest component, for Q8
}

func signWords(dim uint32) int { return int(dim+63) / 64 }

// normalize scales v to length 1 and returns the length it had, 1 for the
// zero vector, which stays as it is.
func normalize(v []float32) float32 {
	sum := squares(v)
	if sum == 0 {
		return 1
	}
	length := float32(math.Sqrt(float64(sum)))
	for i := range v {
		v[i] /= length
	}
	return length
}

// quantize returns a normalized vector in the form of quantization q. It may
// keep v.
func quantize(v []float32, q Quant) vector {
	switch q {
	case QuantQ8:
		out := vector{i8: make([]int8, len(v))}
		for _, x := range v {
			out.scale = max(out.scale, x, -x)
		}
		if out.scale != 0 {
			steps := 127 / out.scale
			for i, x := range v {
				out.i8[i] = int8(math.Round(float64(float32(x * steps))))
			}
		}
		return out
	case QuantBin:
		out := vector{sign: make([]uint64, signWords(uint32(len(v))))}
		for i, x := range v {
			if x > 0 {
				out.sign[i/64] |= 1 << (i % 64)
			}
		}
		return out
	}
	return vector{f32: v}
}

// restore undoes quantize and normalize as far as it can: signs have no
// magnitude to give back.
func (v *vector) restore(dim uint32, length float32) []float32 {
	out := make([]float32, dim)
	switch {
	case v.i8 != nil:
		for i, x := range v.i8 {
			out[i] = float32(float32(float32(x)*v.scale)/127) * length
		}
	case v.sign != nil:
		for i := range out {
			out[i] = -1
			if v.sign[i/64]>>(i%64)&1 != 0 {
				out[i] = 1
			}
		}
	default:
		for i, x := range v.f32 {
			out[i] = x * length
		}
	}
	return out
}

// bytes is the vector in the RDB encoding.
func (v *vector) bytes() []byte {
	switch {
	case v.i8 != nil:
		out := make([]byte, len(v.i8))
		for i, x := range v.i8 {
			out[i] = byte(x)
		}
		return out
	case v.sign != nil:
		out := make([]byte, 0, len(v.sign)*8)
		for _, w := range v.sign {
			out = binary.LittleEndian.AppendUint64(out, w)
		}
		return out
	}
	out := make([]byte, 0, len(v.f32)*4)
	for _, x := range v.f32 {
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(x))
	}
	return out
}

func vectorBytes(dim uint32, q Quant) int {
	switch q {
	case QuantQ8:
		return int(dim)
	case QuantBin:
		return signWords(dim) * 8
	}
	return int(dim) * 4
}

func vectorFromBytes(b []byte, q Quant, scale float32) vector {
	switch q {
	case QuantQ8:
		v := vector{i8: make([]int8, len(b)), scale: scale}
		for i, x := range b {
			v.i8[i] = int8(x)
		}
		return v
	case QuantBin:
		v := vector{sign: make([]uint64, len(b)/8)}
		for i := range v.sign {
			v.sign[i] = binary.LittleEndian.Uint64(b[i*8:])
		}
		return v
	}
	v := vector{f32: make([]float32, len(b)/4)}
	for i := range v.f32 {
		v.f32[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

// distance is 1 minus the cosine similarity, from 0 to 2. Between signs it is
// twice the share of components whose signs differ.
func distance(a, b *vector, dim uint32) float32 {
	var dot float32
	switch {
	case a.i8 != nil:
		dot = float32(dotInt8(a.i8, b.i8)) * float32(float32(a.scale/127)*float32(b.scale/127))
	case a.sign != nil:
		differ := 0
		last := len(a.sign) - 1
		for i, w := range a.sign {
			x := w ^ b.sign[i]
			if i == last {
				if rem := dim & 63; rem != 0 {
					x &= (uint64(1) << rem) - 1
				}
			}
			differ += bits.OnesCount64(x)
		}
		return float32(differ*2) / float32(dim)
	default:
		dot = dotFloat(a.f32, b.f32)
	}
	return min(max(1-dot, 0), 2)
}

// The order in which floats are added decides the last bits of the sum. Those
// of the next two functions give the lengths and similarities Redis does.

// squares adds the squares of v in fours, the sum of each four to the total.
func squares(v []float32) float32 {
	var sum float32
	for ; len(v) >= 4; v = v[4:] {
		x := (*[4]float32)(v)
		sum += float32(x[0]*x[0]) + float32(x[1]*x[1]) + float32(x[2]*x[2]) + float32(x[3]*x[3])
	}
	for _, x := range v {
		sum += float32(x * x)
	}
	return sum
}

// dotFloat adds the products of a and b in eights.
func dotFloat(a, b []float32) float32 {
	var sum float32
	b = b[:len(a)]
	for len(a) >= 8 {
		x, y := (*[8]float32)(a), (*[8]float32)(b)
		sum += float32(x[0]*y[0]) + float32(x[1]*y[1]) + float32(x[2]*y[2]) + float32(x[3]*y[3]) +
			float32(x[4]*y[4]) + float32(x[5]*y[5]) + float32(x[6]*y[6]) + float32(x[7]*y[7])
		a, b = a[8:], b[8:]
	}
	for i, x := range a {
		sum += float32(x * b[i])
	}
	return sum
}

func dotInt8(a, b []int8) int32 {
	var s0, s1, s2, s3 int32
	b = b[:len(a)]
	for len(a) >= 8 {
		x, y := (*[8]int8)(a), (*[8]int8)(b)
		s0 += int32(x[0])*int32(y[0]) + int32(x[4])*int32(y[4])
		s1 += int32(x[1])*int32(y[1]) + int32(x[5])*int32(y[5])
		s2 += int32(x[2])*int32(y[2]) + int32(x[6])*int32(y[6])
		s3 += int32(x[3])*int32(y[3]) + int32(x[7])*int32(y[7])
		a, b = a[8:], b[8:]
	}
	for i, x := range a {
		s0 += int32(x) * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}
