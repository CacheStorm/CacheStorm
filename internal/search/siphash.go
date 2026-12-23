package search

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// sipHash13 is SipHash with one round per word and three at the end
// (Aumasson and Bernstein, "SipHash: a fast short-input PRF", 2012), under a
// key of zeros.
func sipHash13(data []byte) uint64 {
	// The key goes into the paper's constant, "somepseudorandomlygeneratedbytes".
	a, b := uint64(0x736f6d6570736575), uint64(0x646f72616e646f6d)
	c, d := uint64(0x6c7967656e657261), uint64(0x7465646279746573)
	round := func() {
		a += b
		c += d
		b = bits.RotateLeft64(b, 13) ^ a
		d = bits.RotateLeft64(d, 16) ^ c
		a = bits.RotateLeft64(a, 32)
		c += b
		a += d
		b = bits.RotateLeft64(b, 17) ^ c
		d = bits.RotateLeft64(d, 21) ^ a
		c = bits.RotateLeft64(c, 32)
	}
	absorb := func(word uint64) {
		d ^= word
		round()
		a ^= word
	}
	// The last word holds the bytes left over and, at its top, the length.
	last := uint64(len(data)) << 56
	for ; len(data) >= 8; data = data[8:] {
		absorb(binary.LittleEndian.Uint64(data))
	}
	for i, x := range data {
		last |= uint64(x) << (8 * i)
	}
	absorb(last)
	c ^= 0xff
	round()
	round()
	round()
	return a ^ b ^ c ^ d
}

// The kinds of a value, as its identity starts with them.
const (
	identNull = iota + 1
	identNumber
	identString
	identList
)

// appendIdentity appends bytes two values share exactly when a GROUPBY or a
// distinct count takes them for one. COUNT_DISTINCTISH hashes these bytes, but
// for the lengths of lists, so its estimates are Redis' as long as the layout
// is: the kind, then the length and bytes of a number or a string, or the
// length and items of a list.
func (c cell) appendIdentity(b []byte) []byte { return c.appendValue(b, true) }

func (c cell) appendValue(b []byte, counted bool) []byte {
	word := binary.LittleEndian.AppendUint64
	text := func(s string) []byte {
		return append(word(word(b, identString), uint64(len(s))), s...)
	}
	switch {
	case c.isArr:
		b = word(b, identList)
		if counted {
			b = word(b, uint64(len(c.arr)))
		}
		for _, item := range c.arr {
			b = item.appendValue(b, counted)
		}
		return b
	case c.sduo:
		return text(c.ds)
	case c.dnull, c.null, !c.present:
		return word(b, identNull)
	case c.num:
		number := math.Float64bits(c.f)
		if c.f != c.f {
			// Every NaN is the same but for its sign.
			number = number&(1<<63) | 0x7ff8<<48
		}
		return word(word(word(b, identNumber), 8), number)
	}
	return text(c.v)
}

// distinctHash is the hash COUNT_DISTINCTISH counts a value by.
func (c cell) distinctHash(seed uint64) uint64 {
	return sipHash13(c.appendValue(binary.LittleEndian.AppendUint64(nil, seed), false))
}
