package search

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// sip13 is Rust's DefaultHasher, SipHash-1-3, which RediSearch's
// hash_stable keys with zeros: COUNT_DISTINCTISH feeds it every value, so
// its estimates are the same on every server.
type sip13 struct {
	v0, v1, v2, v3 uint64
	tail           [8]byte
	ntail          int
	length         int
}

func newSip13(k0, k1 uint64) *sip13 {
	return &sip13{
		v0: k0 ^ 0x736f6d6570736575,
		v1: k1 ^ 0x646f72616e646f6d,
		v2: k0 ^ 0x6c7967656e657261,
		v3: k1 ^ 0x7465646279746573,
	}
}

func (s *sip13) round() {
	s.v0 += s.v1
	s.v1 = bits.RotateLeft64(s.v1, 13)
	s.v1 ^= s.v0
	s.v0 = bits.RotateLeft64(s.v0, 32)
	s.v2 += s.v3
	s.v3 = bits.RotateLeft64(s.v3, 16)
	s.v3 ^= s.v2
	s.v0 += s.v3
	s.v3 = bits.RotateLeft64(s.v3, 21)
	s.v3 ^= s.v0
	s.v2 += s.v1
	s.v1 = bits.RotateLeft64(s.v1, 17)
	s.v1 ^= s.v2
	s.v2 = bits.RotateLeft64(s.v2, 32)
}

func (s *sip13) block(m uint64) {
	s.v3 ^= m
	s.round()
	s.v0 ^= m
}

func (s *sip13) write(b []byte) {
	s.length += len(b)
	if s.ntail > 0 {
		n := copy(s.tail[s.ntail:], b)
		s.ntail += n
		b = b[n:]
		if s.ntail < 8 {
			return
		}
		s.block(binary.LittleEndian.Uint64(s.tail[:]))
		s.ntail = 0
	}
	for len(b) >= 8 {
		s.block(binary.LittleEndian.Uint64(b))
		b = b[8:]
	}
	s.ntail = copy(s.tail[:], b)
}

// u64 is Rust's write_u64, and write_usize on a 64-bit server.
func (s *sip13) u64(x uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], x)
	s.write(b[:])
}

func (s *sip13) finish() uint64 {
	b := uint64(s.length&0xff) << 56
	for i := 0; i < s.ntail; i++ {
		b |= uint64(s.tail[i]) << (8 * i)
	}
	s.block(b)
	s.v2 ^= 0xff
	s.round()
	s.round()
	s.round()
	return s.v0 ^ s.v1 ^ s.v2 ^ s.v3
}

// The tags RediSearch's value hash writes, as Rust hashes a fieldless
// enum: its discriminant as an isize.
const (
	rsTagNull   = 1
	rsTagNumber = 2
	rsTagString = 3
	rsTagArray  = 4
)

// writeRS feeds a value to the hasher as RediSearch's hash_value does:
// its tag, then a number's eight bytes or a string's, each with a length
// before it, or a list's items in turn. A JSON pair is its first value.
func (c cell) writeRS(s *sip13) {
	switch {
	case c.isArr:
		s.u64(rsTagArray)
		for _, item := range c.arr {
			item.writeRS(s)
		}
	case c.sduo:
		s.u64(rsTagString)
		s.u64(uint64(len(c.ds)))
		s.write([]byte(c.ds))
	case c.dnull || c.null || !c.present:
		s.u64(rsTagNull)
	case c.num:
		s.u64(rsTagNumber)
		s.u64(8)
		s.u64(rsNumberBits(c.f))
	default:
		s.u64(rsTagString)
		s.u64(uint64(len(c.v)))
		s.write([]byte(c.v))
	}
}

// rsNumberBits are a number's bytes as RediSearch holds it: a NaN is C's,
// quiet with no payload, and keeps only its sign.
func rsNumberBits(f float64) uint64 {
	b := math.Float64bits(f)
	if f != f {
		b = cNaN | b&(1<<63)
	}
	return b
}

// stableHash is RediSearch's hash_stable of a value, chained from seed.
func (c cell) stableHash(seed uint64) uint64 {
	s := newSip13(0, 0)
	s.u64(seed)
	c.writeRS(s)
	return s.finish()
}

// rsKey is a value's identity under RediSearch 8.12's hash: two values
// share it exactly when they hash the same, whatever the per-process key.
func (c cell) rsKey(b []byte) []byte {
	switch {
	case c.isArr:
		b = append(b, 'a', byte(len(c.arr)>>24), byte(len(c.arr)>>16), byte(len(c.arr)>>8), byte(len(c.arr)))
		for _, item := range c.arr {
			b = item.rsKey(b)
		}
		return b
	case c.sduo:
		return appendRSString(b, c.ds)
	case c.dnull || c.null || !c.present:
		return append(b, 'n')
	case c.num:
		return binary.LittleEndian.AppendUint64(append(b, 'f'), rsNumberBits(c.f))
	}
	return appendRSString(b, c.v)
}

func appendRSString(b []byte, v string) []byte {
	b = binary.LittleEndian.AppendUint64(append(b, 's'), uint64(len(v)))
	return append(b, v...)
}
