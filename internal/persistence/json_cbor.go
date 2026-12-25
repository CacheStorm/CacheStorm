package persistence

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Redis 8.10 saves a JSON document as CBOR (RFC 8949), with arrays of numbers
// of one type as typed arrays (RFC 8746).

var errCBOR = errors.New("malformed CBOR document")

// cborMaxDepth is how deep items may nest.
const cborMaxDepth = 128

const (
	cborUint = iota
	cborNegative
	cborBytes
	cborText
	cborArray
	cborMap
	cborTag
	cborSimple
)

// cborElement is the type of a typed array's elements: how many bytes one
// takes, and the value they stand for.
type cborElement struct {
	size int
	read func(b []byte) *store.JNode
}

var cborElements = map[uint64]cborElement{
	64: {1, func(b []byte) *store.JNode { return cborUnsigned(uint64(b[0])) }},
	69: {2, func(b []byte) *store.JNode { return cborUnsigned(uint64(binary.LittleEndian.Uint16(b))) }},
	70: {4, func(b []byte) *store.JNode { return cborUnsigned(uint64(binary.LittleEndian.Uint32(b))) }},
	71: {8, func(b []byte) *store.JNode { return cborUnsigned(binary.LittleEndian.Uint64(b)) }},
	72: {1, func(b []byte) *store.JNode { return cborSigned(int64(int8(b[0]))) }},
	77: {2, func(b []byte) *store.JNode { return cborSigned(int64(int16(binary.LittleEndian.Uint16(b)))) }},
	78: {4, func(b []byte) *store.JNode { return cborSigned(int64(int32(binary.LittleEndian.Uint32(b)))) }},
	79: {8, func(b []byte) *store.JNode { return cborSigned(int64(binary.LittleEndian.Uint64(b))) }},
	84: {2, func(b []byte) *store.JNode {
		return cborShortFloat(halfToFloat(binary.LittleEndian.Uint16(b)), floatToHalf)
	}},
	85: {4, func(b []byte) *store.JNode {
		f := float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
		return cborDecimal(f, strconv.FormatFloat(f, 'e', -1, 32))
	}},
	86: {8, func(b []byte) *store.JNode {
		return cborFloat(math.Float64frombits(binary.LittleEndian.Uint64(b)))
	}},
	// Not a registered tag: bfloat16, which only Redis writes so.
	0x10000: {2, func(b []byte) *store.JNode {
		return cborShortFloat(bf16ToFloat(binary.LittleEndian.Uint16(b)), floatToBF16)
	}},
}

func cborSigned(n int64) *store.JNode { return &store.JNode{Kind: store.JInt, Int: n} }

func cborUnsigned(n uint64) *store.JNode {
	if n > math.MaxInt64 {
		return &store.JNode{Kind: store.JUint, Uint: n}
	}
	return cborSigned(int64(n))
}

// cborFloat is f, or null when it is not finite, which JSON cannot say.
func cborFloat(f float64) *store.JNode {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return &store.JNode{Kind: store.JNull}
	}
	return &store.JNode{Kind: store.JFloat, Float: f}
}

// cborDecimal is the float a decimal text of f stands for. An element of a
// narrow type is what its shortest text says, as a client sees it in Redis:
// 0.1 and not 0.10000000149011612.
func cborDecimal(f float64, text string) *store.JNode {
	n := cborFloat(f)
	if short, err := strconv.ParseFloat(text, 64); err == nil && n.Kind == store.JFloat {
		n.Float = short
	}
	return n
}

// cborShortFloat is the element f of a 16-bit type, which narrow converts to.
// Its text has the fewest decimal places that still tell it from the others
// of the type.
func cborShortFloat(f float64, narrow func(float64) uint16) *store.JNode {
	n := cborFloat(f)
	if n.Kind != store.JFloat || f == math.Trunc(f) {
		return n
	}
	for places := 0; ; places++ {
		scale := tenTo(places)
		if short := math.Round(f*scale) / scale; narrow(short) == narrow(f) {
			n.Float = short
			return n
		}
	}
}

// tenTo is 10 to the power of n by repeated squaring. Past 1e22 that is not
// always the nearest double, and the last digit of a tiny element in Redis
// shows it.
func tenTo(n int) float64 {
	r := 1.0
	for b := 10.0; n > 0; n >>= 1 {
		if n&1 == 1 {
			r *= b
		}
		b *= b
	}
	return r
}

// halfToFloat widens a float16: a sign, 5 bits of exponent and 10 of fraction.
func halfToFloat(h uint16) float64 {
	fraction, exponent := float64(h&0x3ff), int(h>>10&0x1f)
	var f float64
	switch exponent {
	case 0:
		f = math.Ldexp(fraction, -24)
	case 0x1f:
		f = math.Inf(1)
		if fraction != 0 {
			f = math.NaN()
		}
	default:
		f = math.Ldexp(1024+fraction, exponent-25)
	}
	if h>>15 != 0 {
		f = -f
	}
	return f
}

// floatToHalf is the float16 nearest to f, the even one of two.
func floatToHalf(f float64) uint16 {
	sign := uint16(math.Float64bits(f) >> 48 & 0x8000)
	f = math.Abs(f)
	switch {
	case math.IsNaN(f):
		return sign | 0x7e00
	case f >= 65520: // halfway from the largest one to what would be next
		return sign | 0x7c00
	case f < 0x1p-14:
		return sign | uint16(math.RoundToEven(f*0x1p24))
	}
	fraction, exponent := math.Frexp(f)
	// A fraction that rounds up to 2048 carries into the exponent.
	return sign | (uint16(exponent+13)<<10 + uint16(math.RoundToEven(fraction*2048)))
}

// bf16ToFloat widens a bfloat16, the upper half of a float32.
func bf16ToFloat(h uint16) float64 { return float64(math.Float32frombits(uint32(h) << 16)) }

// floatToBF16 is the bfloat16 nearest to f, by way of float32, the even one
// of two.
func floatToBF16(f float64) uint16 {
	bits := math.Float32bits(float32(f))
	upper, lower := uint16(bits>>16), bits&0xffff
	switch {
	case f != f:
		return upper | 0x40
	case lower > 0x8000 || lower == 0x8000 && upper&1 == 1:
		return upper + 1
	}
	return upper
}

// cborReader reads the items of data from the front.
type cborReader struct {
	data []byte
}

// cborJSON reads a document that data is all of.
func cborJSON(data []byte) (*store.JNode, error) {
	r := cborReader{data}
	n, err := r.value(1)
	if err == nil && len(r.data) > 0 {
		err = errCBOR
	}
	if err != nil {
		return nil, err
	}
	return n, nil
}

func (r *cborReader) take(n uint64) ([]byte, error) {
	if n > uint64(len(r.data)) {
		return nil, errCBOR
	}
	b := r.data[:n]
	r.data = r.data[n:]
	return b, nil
}

// head reads what an item starts with: its major type and argument, and in
// size how many bytes that took, 0 when it was in the first byte. Items of
// no given length are refused, as Redis writes none.
func (r *cborReader) head() (major int, arg uint64, size int, err error) {
	first, err := r.take(1)
	if err != nil {
		return 0, 0, 0, err
	}
	major, arg = int(first[0]>>5), uint64(first[0]&0x1f)
	if arg < 24 {
		return major, arg, 0, nil
	}
	if arg > 27 {
		return 0, 0, 0, errCBOR
	}
	size = 1 << (arg - 24)
	b, err := r.take(uint64(size))
	if err != nil {
		return 0, 0, 0, err
	}
	arg = 0
	for _, c := range b {
		arg = arg<<8 | uint64(c)
	}
	return major, arg, size, nil
}

func (r *cborReader) text(n uint64) (string, error) {
	b, err := r.take(n)
	if err == nil && !utf8.Valid(b) {
		err = errCBOR
	}
	return string(b), err
}

func (r *cborReader) value(depth int) (*store.JNode, error) {
	if depth > cborMaxDepth {
		return nil, errCBOR
	}
	major, arg, size, err := r.head()
	if err != nil {
		return nil, err
	}
	switch major {
	case cborUint:
		return cborUnsigned(arg), nil
	case cborNegative:
		if arg > math.MaxInt64 {
			return nil, errCBOR
		}
		return cborSigned(-1 - int64(arg)), nil
	case cborText:
		s, err := r.text(arg)
		if err != nil {
			return nil, err
		}
		return &store.JNode{Kind: store.JString, Str: s}, nil
	case cborArray, cborMap:
		// Each element takes a byte at least.
		if arg > uint64(len(r.data)) {
			return nil, errCBOR
		}
		if major == cborMap {
			return r.object(arg, depth)
		}
		n := &store.JNode{Kind: store.JArray, Arr: make([]*store.JNode, arg)}
		for i := range n.Arr {
			if n.Arr[i], err = r.value(depth + 1); err != nil {
				return nil, err
			}
		}
		return n, nil
	case cborTag:
		return r.typedArray(arg)
	case cborSimple:
		return cborSimpleValue(arg, size)
	}
	return nil, errCBOR
}

func (r *cborReader) object(members uint64, depth int) (*store.JNode, error) {
	b := store.NewJObjectBuilder(int(members))
	for range members {
		major, arg, _, err := r.head()
		if err != nil {
			return nil, err
		}
		if major != cborText {
			return nil, errCBOR
		}
		key, err := r.text(arg)
		if err != nil {
			return nil, err
		}
		v, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		b.Put(key, v)
	}
	return b.Node(), nil
}

func (r *cborReader) typedArray(tag uint64) (*store.JNode, error) {
	element, ok := cborElements[tag]
	if !ok {
		return nil, errCBOR
	}
	major, arg, _, err := r.head()
	if err != nil {
		return nil, err
	}
	b, err := r.take(arg)
	if err != nil || major != cborBytes || len(b)%element.size != 0 {
		return nil, errCBOR
	}
	n := &store.JNode{Kind: store.JArray, Arr: make([]*store.JNode, 0, len(b)/element.size)}
	for ; len(b) > 0; b = b[element.size:] {
		n.Arr = append(n.Arr, element.read(b))
	}
	return n, nil
}

func cborSimpleValue(arg uint64, size int) (*store.JNode, error) {
	switch {
	case size == 2:
		return cborFloat(halfToFloat(uint16(arg))), nil
	case size == 4:
		return cborFloat(float64(math.Float32frombits(uint32(arg)))), nil
	case size == 8:
		return cborFloat(math.Float64frombits(arg)), nil
	case size == 0 && (arg == 20 || arg == 21):
		return &store.JNode{Kind: store.JBool, Bool: arg == 21}, nil
	case size == 0 && arg == 22:
		return &store.JNode{Kind: store.JNull}, nil
	}
	return nil, errCBOR
}
