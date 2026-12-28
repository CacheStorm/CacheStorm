package search

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"

	"golang.org/x/sys/cpu"

	"github.com/cachestorm/cachestorm/internal/store"
)

// VectorSpec is a VECTOR field's definition.
type VectorSpec struct {
	Algorithm string
	Type      string
	Dim       int
	Metric    string
	// Params are the other algorithm parameters, in order.
	Params [][2]string
}

var vectorTypeSizes = map[string]int{"FLOAT32": 4, "FLOAT64": 8, "FLOAT16": 2, "BFLOAT16": 2, "INT8": 1, "UINT8": 1}

// blobSize is the size of a vector blob of the field.
func (v *VectorSpec) blobSize() int { return v.Dim * vectorTypeSizes[v.Type] }

func float16ToFloat32(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff
	switch {
	case exp == 0 && frac == 0:
		return math.Float32frombits(sign)
	case exp == 0:
		for frac&0x400 == 0 {
			frac <<= 1
			exp--
		}
		exp++
		frac &= 0x3ff
	case exp == 0x1f:
		return math.Float32frombits(sign | 0x7f800000 | frac<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
}

// decode reads a blob into the field's values, as single or double
// precision numbers; ok is false when its size is wrong.
func (v *VectorSpec) decode(b []byte) ([]float64, bool) {
	if len(b) != v.blobSize() {
		return nil, false
	}
	out := make([]float64, v.Dim)
	for i := range out {
		switch v.Type {
		case "FLOAT32":
			out[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		case "FLOAT64":
			out[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[8*i:]))
		case "FLOAT16":
			out[i] = float64(float16ToFloat32(binary.LittleEndian.Uint16(b[2*i:])))
		case "BFLOAT16":
			out[i] = float64(math.Float32frombits(uint32(binary.LittleEndian.Uint16(b[2*i:])) << 16))
		case "INT8":
			out[i] = float64(int8(b[i]))
		case "UINT8":
			out[i] = float64(b[i])
		}
	}
	if v.Metric == "COSINE" {
		v.normalize(out)
	}
	return out, true
}

// jsonVectorErr is jsonVector with the error of a value that is no vector.
func (v *VectorSpec) jsonVectorErr(n *store.JNode) ([]float64, error) {
	if n.Kind != store.JArray {
		if err := jsonTypeError(FieldVector, n); err != nil {
			return nil, err
		}
		return nil, errJSONString
	}
	if len(n.Arr()) == 0 {
		return nil, CodedError("SEARCH_VALUE_BAD ", "Empty array for vector field on JSON document")
	}
	if n.Arr()[0].Kind == store.JArray {
		// RediSearch's reply for an array of arrays.
		return nil, CodedError("", "Success (not an error)")
	}
	if len(n.Arr()) != v.Dim {
		return nil, CodedError("SEARCH_VECTOR_LEN_BAD ", "Invalid vector length. Expected "+strconv.Itoa(v.Dim)+", got "+strconv.Itoa(len(n.Arr())))
	}
	for i, e := range n.Arr() {
		if e.Kind != store.JInt && e.Kind != store.JUint && e.Kind != store.JFloat {
			return nil, CodedError("SEARCH_GENERIC ", "Invalid vector element at index "+strconv.Itoa(i))
		}
	}
	vec, ok := v.jsonVector(n)
	if !ok {
		return nil, CodedError("SEARCH_GENERIC ", "Invalid vector element at index 0")
	}
	return vec, nil
}

// jsonVector reads a JSON array of numbers as a vector.
func (v *VectorSpec) jsonVector(n *store.JNode) ([]float64, bool) {
	if n.Kind != store.JArray || len(n.Arr()) != v.Dim {
		return nil, false
	}
	out := make([]float64, v.Dim)
	for i, e := range n.Arr() {
		f, err := strconv.ParseFloat(string(store.AppendJSON(nil, e)), 64)
		if err != nil {
			return nil, false
		}
		if v.Type != "FLOAT64" {
			f = float64(float32(f))
		}
		out[i] = f
	}
	if v.Metric == "COSINE" {
		v.normalize(out)
	}
	return out, true
}

// normalize scales a vector to unit length as the vector library stores
// vectors for cosine distance: the squared length summed in double
// precision, the division in the field's precision.
func (v *VectorSpec) normalize(x []float64) {
	var sum float64
	for _, f := range x {
		sum += f * f
	}
	if v.Type == "FLOAT64" {
		norm := math.Sqrt(sum)
		for i := range x {
			x[i] /= norm
		}
		return
	}
	norm := float32(math.Sqrt(sum))
	for i := range x {
		x[i] = float64(float32(x[i]) / norm)
	}
}

// The vector kernels the vector library picks for this CPU.
var (
	vecAVX512 = cpu.X86.HasAVX512F
	vecAVX    = cpu.X86.HasAVX
)

// distance is the field's metric between two of its vectors, computed as
// RediSearch's vector library computes it on this CPU: squared L2, or one
// minus the inner product (of unit vectors, for cosine).
func (v *VectorSpec) distance(a, b []float64) float64 {
	l2 := v.Metric == "L2"
	var sum float64
	if v.Type == "FLOAT64" {
		sum = kernel64(a, b, l2)
	} else {
		sum = float64(kernel32(a, b, l2))
	}
	if l2 {
		return sum
	}
	if v.Type == "FLOAT64" {
		return 1 - sum
	}
	return float64(1 - float32(sum))
}

func term32(a, b float64, l2 bool) float32 {
	if l2 {
		d := float32(a) - float32(b)
		return d * d
	}
	return float32(a) * float32(b)
}

func fma32(x, y, z float32) float32 { return float32(math.FMA(float64(x), float64(y), float64(z))) }

// kernel32 sums a single-precision inner product or squared distance as
// RediSearch 8.12's vector library does: in order below 8 dimensions, else
// with its AVX kernel (four 8-lane sums, no fused multiply-add) or its
// AVX-512 one (two 16-lane sums, fused). Either reads the dimensions past
// a multiple of 32 first: a partial vector, then whole ones into the sums
// after the first.
func kernel32(a, b []float64, l2 bool) float32 {
	dim := len(a)
	if dim < 8 || !vecAVX && !vecAVX512 {
		var sum float32
		for i := range a {
			sum += term32(a[i], b[i], l2)
		}
		return sum
	}
	r := dim % 32
	if vecAVX512 {
		var sums [2][16]float32
		p := r % 16
		for i := range p {
			sums[0][i] = term32(a[i], b[i], l2)
		}
		step := func(k int) {
			for j := range 16 {
				x, y := float32(a[p+j]), float32(b[p+j])
				if l2 {
					x -= y
					y = x
				}
				sums[k][j] = fma32(x, y, sums[k][j])
			}
			p += 16
		}
		if r >= 16 {
			step(1)
		}
		for p < dim {
			step(0)
			step(1)
		}
		var lanes [16]float32
		for i := range lanes {
			lanes[i] = sums[0][i] + sums[1][i]
		}
		var t [8]float32
		for i := range t {
			t[i] = lanes[i+8] + lanes[i]
		}
		var u [4]float32
		for i := range u {
			u[i] = t[i+4] + t[i]
		}
		return (u[0] + u[2]) + (u[1] + u[3])
	}
	var sums [4][8]float32
	p := r % 8
	for i := range p {
		sums[0][i] = term32(a[i], b[i], l2)
	}
	step := func(k int) {
		for j := range 8 {
			sums[k][j] += term32(a[p+j], b[p+j], l2)
		}
		p += 8
	}
	for k := 1; k <= r/8; k++ {
		step(k)
	}
	for p < dim {
		step(0)
		step(1)
		step(2)
		step(3)
	}
	sum := (sums[0][0] + sums[1][0]) + (sums[2][0] + sums[3][0])
	for i := 1; i < 8; i++ {
		sum += (sums[0][i] + sums[1][i]) + (sums[2][i] + sums[3][i])
	}
	return sum
}

func term64(a, b float64, l2 bool) float64 {
	if l2 {
		d := a - b
		return d * d
	}
	return a * b
}

// kernel64 is kernel32's double-precision counterpart: in order below 4
// dimensions, else two 4-lane AVX sums or two 8-lane AVX-512 ones, past a
// multiple of 8 or 16 dimensions first.
func kernel64(a, b []float64, l2 bool) float64 {
	dim := len(a)
	if dim < 4 || !vecAVX && !vecAVX512 {
		var sum float64
		for i := range a {
			sum += term64(a[i], b[i], l2)
		}
		return sum
	}
	width := 4
	if vecAVX512 {
		width = 8
	}
	var sums [2][8]float64
	r := dim % (2 * width)
	p := r % width
	for i := range p {
		sums[0][i] = term64(a[i], b[i], l2)
	}
	step := func(k int) {
		for j := range width {
			if vecAVX512 {
				x, y := a[p+j], b[p+j]
				if l2 {
					x -= y
					y = x
				}
				sums[k][j] = math.FMA(x, y, sums[k][j])
			} else {
				sums[k][j] += term64(a[p+j], b[p+j], l2)
			}
		}
		p += width
	}
	if r >= width {
		step(1)
	}
	for p < dim {
		step(0)
		step(1)
	}
	var lanes [8]float64
	for i := range width {
		lanes[i] = sums[0][i] + sums[1][i]
	}
	if vecAVX512 {
		var t [4]float64
		for i := range t {
			t[i] = lanes[i+4] + lanes[i]
		}
		return (t[0] + t[2]) + (t[1] + t[3])
	}
	return ((lanes[0] + lanes[1]) + lanes[2]) + lanes[3]
}

// FormatDistance prints a distance as RediSearch replies with it.
func FormatDistance(d float64) string {
	if math.IsNaN(d) {
		if math.Signbit(d) {
			return "-nan"
		}
		return "nan"
	}
	return FormatNumber(d)
}

// vectorQuery checks a vector node: the query vector's size, a range's radius,
// then the query parameters for the kind of search. It returns the field's
// definition and the query vector.
func (idx *Index) vectorQuery(n *qnode, qt VecQueryType) (*VectorSpec, []float64, error) {
	f := idx.Field(n.field)
	if f == nil || f.Vector == nil {
		return nil, nil, CodedError("SEARCH_QUERY_BAD ", "Error parsing vector similarity query: field is not a vector field")
	}
	spec := f.Vector
	q, ok := spec.decode([]byte(n.blob))
	if !ok {
		return nil, nil, CodedError("SEARCH_QUERY_BAD ", fmt.Sprintf("Error parsing vector similarity query: query vector blob size (%d) does not match index's expected size (%d).", len(n.blob), spec.blobSize()))
	}
	if !n.knn && n.radius < 0 {
		return nil, nil, CodedError("SEARCH_QUERY_BAD ", "Error parsing vector similarity query: negative radius ("+FormatCG(n.radius)+") given in a range query")
	}
	if _, err := ResolveVectorParams(spec, n.vecAttrs, qt); err != nil {
		return nil, nil, err
	}
	return spec, q, nil
}

// checkVectors validates the vector nodes of a query as its iterators are
// built, a node's children first, and fills in their query vectors. A KNN
// whose filter evaluates to no iterator builds no vector iterator, so its
// vector and parameters go unchecked.
func (idx *Index) checkVectors(st *store.Store, n *qnode, opts QueryOptions, out map[*qnode][]float64) error {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if err := idx.checkVectors(st, c, opts, out); err != nil {
			return err
		}
	}
	if n.typ != qVector {
		return nil
	}
	qt := VecRange
	if n.knn {
		qt = VecKNN
		if len(n.children) > 0 {
			if idx.HybridFilterEmpty(st, n.children[0], opts) {
				return nil
			}
			qt = VecHybrid
		}
	}
	_, q, err := idx.vectorQuery(n, qt)
	if err != nil {
		return err
	}
	if n.yield != "" && idx.fieldByName(n.yield) != nil {
		return CodedError("SEARCH_INDEX_EXISTS ", "Property `"+n.yield+"` already exists in schema")
	}
	out[n] = q
	return nil
}

// CheckVectors validates a query's vector nodes, as FT.EXPLAIN builds the
// query's iterators before it describes them.
func (idx *Index) CheckVectors(st *store.Store, n Node, opts QueryOptions) error {
	return idx.checkVectors(st, n, opts, make(map[*qnode][]float64))
}

// knn picks the k documents among hits whose field vectors are nearest to
// q, nearest first; each gets its distance as the node's yield.
func (idx *Index) knn(n *qnode, q []float64, hits []Hit) []Hit {
	near := idx.Field(n.field).distances(q, hits)
	if !n.byScore {
		near = numbered(near)
	}
	out := nearest(near, n.k)
	for i := range out {
		out[i].Yields = append(out[i].Yields, [2]string{n.yield, FormatDistance(out[i].Distance)})
	}
	return out
}

// rangeYields adds the distances of the vector ranges that matched d.
func (e *scoreEngine) rangeYields(m *match, d *Document, out [][2]string) [][2]string {
	if m == nil {
		return out
	}
	if n := m.vector; n != nil && n.yield != "" {
		f := e.idx.Field(n.field)
		distance := f.Vector.distance(d.field(f.pos).vec, e.vectors[n])
		out = append(out, [2]string{n.yield, FormatDistance(distance)})
	}
	for _, c := range m.children {
		out = e.rangeYields(c, d, out)
	}
	return out
}

// SetVectorKernels makes distances sum as the library's kernels for a CPU
// with the given features do, and returns a function that restores the
// detected ones; tests use it to reproduce distances recorded elsewhere.
func SetVectorKernels(avx, avx512 bool) (restore func()) {
	oldAVX, oldAVX512 := vecAVX, vecAVX512
	vecAVX, vecAVX512 = avx, avx512
	return func() { vecAVX, vecAVX512 = oldAVX, oldAVX512 }
}
