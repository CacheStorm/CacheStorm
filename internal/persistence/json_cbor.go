package persistence

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// RedisJSON 8.10 saves a document (encoding version 4) as the CBOR its
// ijson crate writes: null, booleans, integers, floats (ciborium writes a
// float in the narrowest width that holds it exactly), text, arrays, maps
// with text keys, and homogeneous numeric arrays as RFC 8746 typed arrays
// (a tag and the elements' little-endian bytes; bf16 under tag 0x10000).
// cborJSON turns such a document into JSON text that reads back as the
// document RedisJSON holds: a float keeps a decimal point, an element of a
// float16 or bfloat16 array is written with the fewest decimal places that
// identify it in its own precision and a float32 one with the fewest digits
// (as RedisJSON prints them), and a float that is not finite becomes null,
// as ijson decodes it.

var errCBOR = errors.New("invalid CBOR document")

const cborMaxDepth = 128

// The typed array tags ijson reads.
const (
	cborTagU8    = 64
	cborTagU16LE = 69
	cborTagU32LE = 70
	cborTagU64LE = 71
	cborTagI8    = 72
	cborTagI16LE = 77
	cborTagI32LE = 78
	cborTagI64LE = 79
	cborTagF16LE = 84
	cborTagF32LE = 85
	cborTagF64LE = 86
	cborTagBF16  = 0x10000
)

type cborReader struct {
	data []byte
	pos  int
	out  []byte
}

func cborJSON(data []byte) ([]byte, error) {
	r := &cborReader{data: data, out: make([]byte, 0, len(data)*2)}
	if err := r.value(0); err != nil {
		return nil, err
	}
	if r.pos != len(r.data) {
		return nil, errCBOR
	}
	return r.out, nil
}

// head reads an item's major type and argument.
func (r *cborReader) head() (major byte, arg uint64, info byte, err error) {
	if r.pos >= len(r.data) {
		return 0, 0, 0, errCBOR
	}
	b := r.data[r.pos]
	r.pos++
	major, info = b>>5, b&31
	switch {
	case info < 24:
		return major, uint64(info), info, nil
	case info <= 27:
		n := 1 << (info - 24)
		if len(r.data)-r.pos < n {
			return 0, 0, 0, errCBOR
		}
		for _, c := range r.data[r.pos : r.pos+n] {
			arg = arg<<8 | uint64(c)
		}
		r.pos += n
		return major, arg, info, nil
	}
	// Indefinite lengths and reserved values: ciborium writes neither.
	return 0, 0, 0, errCBOR
}

func (r *cborReader) bytesOf(n uint64) ([]byte, error) {
	if n > uint64(len(r.data)-r.pos) {
		return nil, errCBOR
	}
	b := r.data[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return b, nil
}

func (r *cborReader) value(depth int) error {
	if depth >= cborMaxDepth {
		return errCBOR
	}
	major, arg, info, err := r.head()
	if err != nil {
		return err
	}
	switch major {
	case 0:
		r.out = strconv.AppendUint(r.out, arg, 10)
	case 1:
		if arg > math.MaxInt64 {
			// Below -2^63: ijson has no such number.
			return errCBOR
		}
		r.out = strconv.AppendInt(r.out, -1-int64(arg), 10)
	case 3:
		s, err := r.bytesOf(arg)
		if err != nil || !utf8.Valid(s) {
			return errCBOR
		}
		r.out = appendJSONString(r.out, s)
	case 4:
		if arg > uint64(len(r.data)-r.pos) {
			return errCBOR
		}
		r.out = append(r.out, '[')
		for i := uint64(0); i < arg; i++ {
			if i > 0 {
				r.out = append(r.out, ',')
			}
			if err := r.value(depth + 1); err != nil {
				return err
			}
		}
		r.out = append(r.out, ']')
	case 5:
		if arg > uint64(len(r.data)-r.pos) {
			return errCBOR
		}
		r.out = append(r.out, '{')
		for i := uint64(0); i < arg; i++ {
			if i > 0 {
				r.out = append(r.out, ',')
			}
			kmajor, klen, _, err := r.head()
			if err != nil || kmajor != 3 {
				return errCBOR
			}
			k, err := r.bytesOf(klen)
			if err != nil || !utf8.Valid(k) {
				return errCBOR
			}
			r.out = append(appendJSONString(r.out, k), ':')
			if err := r.value(depth + 1); err != nil {
				return err
			}
		}
		r.out = append(r.out, '}')
	case 6:
		return r.typedArray(arg)
	case 7:
		switch info {
		case 20:
			r.out = append(r.out, "false"...)
		case 21:
			r.out = append(r.out, "true"...)
		case 22:
			r.out = append(r.out, "null"...)
		case 25:
			r.out = appendJSONFloat(r.out, halfToFloat(uint16(arg)), 64)
		case 26:
			r.out = appendJSONFloat(r.out, float64(math.Float32frombits(uint32(arg))), 64)
		case 27:
			r.out = appendJSONFloat(r.out, math.Float64frombits(arg), 64)
		default:
			return errCBOR
		}
	default:
		// Byte strings stand alone nowhere in an ijson document.
		return errCBOR
	}
	return nil
}

func (r *cborReader) typedArray(tag uint64) error {
	major, n, _, err := r.head()
	if err != nil || major != 2 {
		return errCBOR
	}
	b, err := r.bytesOf(n)
	if err != nil {
		return err
	}
	size := map[uint64]int{
		cborTagU8: 1, cborTagI8: 1, cborTagU16LE: 2, cborTagI16LE: 2, cborTagF16LE: 2, cborTagBF16: 2,
		cborTagU32LE: 4, cborTagI32LE: 4, cborTagF32LE: 4, cborTagU64LE: 8, cborTagI64LE: 8, cborTagF64LE: 8,
	}[tag]
	if size == 0 || len(b)%size != 0 {
		return errCBOR
	}
	r.out = append(r.out, '[')
	for i := 0; i < len(b); i += size {
		if i > 0 {
			r.out = append(r.out, ',')
		}
		e := b[i : i+size]
		switch tag {
		case cborTagU8:
			r.out = strconv.AppendUint(r.out, uint64(e[0]), 10)
		case cborTagI8:
			r.out = strconv.AppendInt(r.out, int64(int8(e[0])), 10)
		case cborTagU16LE:
			r.out = strconv.AppendUint(r.out, uint64(binary.LittleEndian.Uint16(e)), 10)
		case cborTagI16LE:
			r.out = strconv.AppendInt(r.out, int64(int16(binary.LittleEndian.Uint16(e))), 10)
		case cborTagU32LE:
			r.out = strconv.AppendUint(r.out, uint64(binary.LittleEndian.Uint32(e)), 10)
		case cborTagI32LE:
			r.out = strconv.AppendInt(r.out, int64(int32(binary.LittleEndian.Uint32(e))), 10)
		case cborTagU64LE:
			r.out = strconv.AppendUint(r.out, binary.LittleEndian.Uint64(e), 10)
		case cborTagI64LE:
			r.out = strconv.AppendInt(r.out, int64(binary.LittleEndian.Uint64(e)), 10)
		case cborTagF16LE:
			h := binary.LittleEndian.Uint16(e)
			r.out = appendShortest(r.out, halfToFloat(h), func(f float64) bool { return floatToHalf(f) == h })
		case cborTagBF16:
			h := binary.LittleEndian.Uint16(e)
			r.out = appendShortest(r.out, bf16ToFloat(h), func(f float64) bool { return floatToBF16(f) == h })
		case cborTagF32LE:
			r.out = appendJSONFloat(r.out, float64(math.Float32frombits(binary.LittleEndian.Uint32(e))), 32)
		case cborTagF64LE:
			r.out = appendJSONFloat(r.out, math.Float64frombits(binary.LittleEndian.Uint64(e)), 64)
		}
	}
	r.out = append(r.out, ']')
	return nil
}

// appendJSONFloat writes f with the fewest digits that identify it at the
// given bit size, keeping it a float in JSON; not finite becomes null.
func appendJSONFloat(out []byte, f float64, bits int) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(out, "null"...)
	}
	start := len(out)
	out = strconv.AppendFloat(out, f, 'g', -1, bits)
	return floatMarker(out, start)
}

// appendShortest writes f, a value of a 16-bit float type, as RedisJSON
// prints one: with the fewest decimal places (rounding half away from zero)
// that same reads back as it; the integer part is never shortened.
func appendShortest(out []byte, f float64, same func(float64) bool) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(out, "null"...)
	}
	// A 16-bit float is a short binary fraction, so this is its exact value.
	exact := new(big.Float).SetFloat64(f).Text('f', 64)
	start := len(out)
	for places := 0; places <= 64; places++ {
		out = append(out[:start], roundDecimal(exact, places)...)
		if g, err := strconv.ParseFloat(string(out[start:]), 64); err == nil && same(g) {
			break
		}
	}
	return floatMarker(out, start)
}

// roundDecimal rounds the decimal number s (as big.Float's 'f' format writes
// it) to places fractional digits, half away from zero.
func roundDecimal(s string, places int) string {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	for len(frac) <= places {
		frac += "0"
	}
	digits := []byte(intPart + frac[:places])
	if frac[places] >= '5' {
		i := len(digits) - 1
		for ; i >= 0; i-- {
			if digits[i] == '9' {
				digits[i] = '0'
				continue
			}
			digits[i]++
			break
		}
		if i < 0 {
			digits = append([]byte{'1'}, digits...)
		}
	}
	n := len(digits) - places
	res := string(digits[:n])
	if places > 0 {
		res += "." + string(digits[n:])
	}
	if neg {
		res = "-" + res
	}
	return res
}

// floatMarker gives a whole number written from a float its ".0".
func floatMarker(out []byte, start int) []byte {
	for _, c := range out[start:] {
		if c == '.' || c == 'e' || c == 'E' {
			return out
		}
	}
	return append(out, ".0"...)
}

func appendJSONString(out, s []byte) []byte {
	out = append(out, '"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c < 0x20:
			out = append(out, `\u00`...)
			out = append(out, "0123456789abcdef"[c>>4], "0123456789abcdef"[c&15])
		default:
			out = append(out, c)
		}
	}
	return append(out, '"')
}

func halfToFloat(h uint16) float64 {
	sign := 1.0
	if h&0x8000 != 0 {
		sign = -1
	}
	exp, frac := int(h>>10&31), float64(h&1023)
	switch exp {
	case 0:
		return sign * math.Ldexp(frac, -24)
	case 31:
		if frac == 0 {
			return math.Inf(int(sign))
		}
		return math.NaN()
	}
	return sign * math.Ldexp(1024+frac, exp-25)
}

// floatToHalf rounds f to the nearest float16, ties to even.
func floatToHalf(f float64) uint16 {
	var sign uint16
	if math.Signbit(f) {
		sign, f = 0x8000, -f
	}
	switch {
	case math.IsNaN(f):
		return 0x7e00
	case f >= 65520:
		return sign | 0x7c00
	case f < math.Ldexp(1, -14):
		// Subnormal: a multiple of 2^-24.
		return sign | uint16(math.RoundToEven(math.Ldexp(f, 24)))
	}
	frac, exp := math.Frexp(f) // f = frac * 2^exp, frac in [0.5, 1)
	m := math.RoundToEven(math.Ldexp(frac, 11))
	if m == 2048 {
		m, exp = 1024, exp+1
	}
	e := exp + 14
	if e >= 31 {
		return sign | 0x7c00
	}
	return sign | uint16(e)<<10 | uint16(m-1024)
}

func bf16ToFloat(h uint16) float64 {
	return float64(math.Float32frombits(uint32(h) << 16))
}

// floatToBF16 rounds f to the nearest bfloat16 (through float32), ties to
// even, as the half crate converts.
func floatToBF16(f float64) uint16 {
	b := math.Float32bits(float32(f))
	if b&0x7fffffff > 0x7f800000 {
		return uint16(b>>16) | 0x40
	}
	round := uint32(0x7fff) + (b>>16)&1
	return uint16((b + round) >> 16)
}
