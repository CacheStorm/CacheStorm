package persistence

import (
	"encoding/binary"
	"math/bits"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"
)

// A string in an RDB file or a DUMP payload has one of three forms: a small
// integer, LZF compressed, or its length and bytes.

// rdbCompression is the rdbcompression setting.
var rdbCompression atomic.Bool

func init() { rdbCompression.Store(true) }

// SetRDBCompression applies CONFIG SET rdbcompression.
func SetRDBCompression(on bool) { rdbCompression.Store(on) }

const (
	// packAbove is the longest string never compressed, and packSaves how
	// many bytes compression has to save.
	packAbove = 20
	packSaves = 4
	// packedHeader has room for the form byte and two lengths.
	packedHeader = 1 + 9 + 9
)

// appendRDBRawString appends s in the shortest form it may have.
func appendRDBRawString[T string | []byte](dst []byte, s T) []byte {
	if n, ok := rdbInteger(s); ok {
		switch {
		case n == int32(int8(n)):
			return append(dst, 0xC0, byte(n))
		case n == int32(int16(n)):
			return binary.LittleEndian.AppendUint16(append(dst, 0xC1), uint16(n))
		}
		return binary.LittleEndian.AppendUint32(append(dst, 0xC2), uint32(n))
	}
	if len(s) > packAbove && rdbCompression.Load() {
		// The compressed bytes go where the longest header would end, then
		// move down to where theirs does.
		start := len(dst)
		dst = slices.Grow(dst, packedHeader+len(s))
		room := dst[start+packedHeader : start+packedHeader+len(s)-packSaves]
		if n := packLZF(room, bytesOf(s)); n > 0 {
			dst = append(dst, 0xC3)
			dst = appendDumpLength(dst, uint64(n))
			dst = appendDumpLength(dst, uint64(len(s)))
			return append(dst, room[:n]...)
		}
	}
	return append(appendDumpLength(dst, uint64(len(s))), s...)
}

// rdbInteger is the 32-bit integer s is the decimal text of, when the integer
// written out again gives s.
func rdbInteger[T string | []byte](s T) (int32, bool) {
	digits := s
	if len(s) > 0 && s[0] == '-' {
		digits = s[1:]
	}
	if len(digits) == 0 || len(digits) > 10 || digits[0] == '0' && len(s) > 1 {
		return 0, false
	}
	n := int64(0)
	for i := range len(digits) {
		d := digits[i] - '0'
		if d > 9 {
			return 0, false
		}
		n = n*10 + int64(d)
	}
	if len(digits) < len(s) {
		n = -n
	}
	return int32(n), n == int64(int32(n))
}

// bytesOf is s as bytes, which must not be written to.
func bytesOf[T string | []byte](s T) []byte {
	switch s := any(s).(type) {
	case string:
		return unsafe.Slice(unsafe.StringData(s), len(s))
	case []byte:
		return s
	}
	return nil
}

// LZF data is a series of literals and copies. A first byte below 32 is one
// less than the number of literal bytes behind it. Any other one starts a
// copy of earlier output: its upper three bits are the length less two, with
// 7 for "add the next byte to it", and its lower five bits with the byte that
// follows are the distance less one.
const (
	lzfLiterals  = 32
	lzfShortest  = 3
	lzfLongest   = 2 + 7 + 255
	lzfDistance  = 1 << 13
	lzfTableBits = 13
)

// lzfTable has the last position, plus one, each hash of three bytes was
// seen at.
type lzfTable [1 << lzfTableBits]uint32

var lzfTables = sync.Pool{New: func() any { return new(lzfTable) }}

// packLZF compresses in to out and returns how many bytes that took, or 0
// when out has no room for them.
func packLZF(out, in []byte) int {
	table := lzfTables.Get().(*lzfTable)
	defer lzfTables.Put(table)
	// A short input uses, and clears, only a part of the table. Starting
	// from an empty one gives the same input the same bytes every time.
	width := min(max(bits.Len(uint(len(in)))+1, 6), lzfTableBits)
	clear(table[:1<<width])
	shift := uint(32 - width)

	var (
		size    = 0 // bytes in out
		literal = 0 // where the input not written yet starts
		at      = 0
	)
	for at+4 <= len(in) {
		word := binary.LittleEndian.Uint32(in[at:]) << 8
		slot := &table[(word*0x9E3779B1)>>(shift&31)%(1<<lzfTableBits)]
		from := int(*slot) - 1
		*slot = uint32(at + 1)
		if from < 0 || at-from > lzfDistance || binary.LittleEndian.Uint32(in[from:])<<8 != word {
			// The longer nothing repeats, the larger the steps, up to a point:
			// what comes later may repeat again.
			at += 1 + min((at-literal)>>6, 31)
			continue
		}
		length := lzfShortest + sameBytes(in[from+lzfShortest:], in[at+lzfShortest:], lzfLongest-lzfShortest)
		// The bytes before may be the same too, when steps passed them.
		for at > literal && from > 0 && length < lzfLongest && in[at-1] == in[from-1] {
			at, from, length = at-1, from-1, length+1
		}
		if n := at - literal; n > 0 && n <= 8 && literal+8 <= len(in) && size+1+8 <= len(out) {
			// Eight bytes at once, though only n of them stay.
			out[size] = byte(n - 1)
			binary.LittleEndian.PutUint64(out[size+1:], binary.LittleEndian.Uint64(in[literal:]))
			size += 1 + n
		} else if n > 0 {
			size = putLiterals(out, size, in[literal:at])
		}
		if size < 0 || size+3 > len(out) {
			return 0
		}
		distance := at - from - 1
		if length < 2+7 {
			out[size] = byte((length-2)<<5 | distance>>8)
			size++
		} else {
			out[size], out[size+1] = byte(7<<5|distance>>8), byte(length-2-7)
			size += 2
		}
		out[size] = byte(distance)
		size++
		at += length
		literal = at
		// Two positions inside the copy are enough to find what follows it.
		if at+3 <= len(in) {
			for p := at - 2; p < at; p++ {
				word := binary.LittleEndian.Uint32(in[p:]) << 8
				table[(word*0x9E3779B1)>>(shift&31)%(1<<lzfTableBits)] = uint32(p + 1)
			}
		}
	}
	return max(putLiterals(out, size, in[literal:]), 0)
}

// putLiterals writes b as literals at out[size:] and returns the new size, or
// -1 when they do not fit.
func putLiterals(out []byte, size int, b []byte) int {
	if size+len(b)+(len(b)+lzfLiterals-1)/lzfLiterals > len(out) {
		return -1
	}
	for len(b) > 0 {
		n := min(len(b), lzfLiterals)
		out[size] = byte(n - 1)
		copy(out[size+1:], b[:n])
		size += 1 + n
		b = b[n:]
	}
	return size
}

// sameBytes counts the bytes a and b start with in common, up to limit. b is
// the shorter one.
func sameBytes(a, b []byte, limit int) int {
	limit = min(limit, len(b))
	n := 0
	for ; n < 4; n++ {
		if n >= limit || a[n] != b[n] {
			return n
		}
	}
	for ; n+8 <= limit; n += 8 {
		if x := binary.LittleEndian.Uint64(a[n:]) ^ binary.LittleEndian.Uint64(b[n:]); x != 0 {
			return n + bits.TrailingZeros64(x)/8
		}
	}
	for n < limit && a[n] == b[n] {
		n++
	}
	return n
}

// unpackLZF is the size bytes that in was compressed from.
func unpackLZF(in []byte, size int) ([]byte, error) {
	// No input gives more than a longest copy for every three bytes.
	if size > (len(in)/3+1)*lzfLongest {
		return nil, ErrDumpFormat
	}
	out := make([]byte, 0, size)
	for len(in) > 0 {
		first := int(in[0])
		in = in[1:]
		if first < lzfLiterals {
			n := first + 1
			if n > len(in) || n > size-len(out) {
				return nil, ErrDumpFormat
			}
			out, in = append(out, in[:n]...), in[n:]
			continue
		}
		length := first>>5 + 2
		if length == 7+2 && len(in) > 0 {
			length += int(in[0])
			in = in[1:]
		}
		if len(in) == 0 {
			return nil, ErrDumpFormat
		}
		from := len(out) - (first&31)<<8 - int(in[0]) - 1
		in = in[1:]
		if from < 0 || length > size-len(out) {
			return nil, ErrDumpFormat
		}
		// A copy may reach into the bytes it writes itself: what is there
		// then repeats.
		for length > 0 {
			n := min(length, len(out)-from)
			out = append(out, out[from:from+n]...)
			length -= n
		}
	}
	if len(out) != size {
		return nil, ErrDumpFormat
	}
	return out, nil
}
