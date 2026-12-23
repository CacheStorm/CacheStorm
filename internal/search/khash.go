package search

import (
	"encoding/binary"
	"math"
)

// groupHash is RediSearch's RSValue_Hash of a GROUPBY key: FNV-1a over a
// string's bytes or a number's IEEE bytes, one more for a null, chained
// from the previous property's hash.
func groupHash(h uint64, v string, f float64, isNum, null bool) uint64 {
	switch {
	case null:
		return h + 1
	case isNum:
		bits := math.Float64bits(f)
		if f != f {
			// C's NaNs here are quiet, with no payload: NAN, or the -nan
			// an invalid operation makes on x86. Their sign tells them
			// apart (Go's math.NaN() has a payload).
			bits = cNaN | bits&(1<<63)
		}
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], bits)
		return fnv64a(b[:], h)
	}
	return fnv64a([]byte(v), h)
}

// cNaN is C's NAN, which Go's math.NaN() is not.
const cNaN = 0x7ff8000000000000

func fnv64a(b []byte, h uint64) uint64 {
	for _, c := range b {
		h ^= uint64(c)
		h *= 0x100000001b3
	}
	return h
}
