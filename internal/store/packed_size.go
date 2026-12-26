package store

// How many bytes an element takes in the packed form Redis keeps small
// collections and the entries of streams in: what a list or a node of a stream
// takes in it decides about the encoding of the one and the end of the other.
// An element is a head that tells its kind and length, its bytes, and the
// length of both once more, for reading backwards. Small numbers are part of
// the head.

// packedHeader is what an empty block takes: its length, the number of its
// elements, and an end mark.
const packedHeader = 4 + 2 + 1

func packedIntSize(n int64) int {
	size := 9
	switch {
	case n >= 0 && n < 1<<7:
		size = 1
	case fitsBits(n, 13):
		size = 2
	case fitsBits(n, 16):
		size = 3
	case fitsBits(n, 24):
		size = 4
	case fitsBits(n, 32):
		size = 5
	}
	return size + 1
}

// fitsBits reports whether n is a two's complement number of so many bits.
func fitsBits(n int64, bits uint) bool {
	return n>>(bits-1) == 0 || n>>(bits-1) == -1
}

// packedElemSize is the size of a string, which is packed as a number when it
// is the text of one.
func packedElemSize[T string | []byte](s T) int {
	if len(s) <= longestInteger {
		if n, ok := setInteger(string(s)); ok {
			return packedIntSize(n)
		}
	}
	size := len(s)
	switch {
	case size < 1<<6:
		size++
	case size < 1<<12:
		size += 2
	default:
		size += 5
	}
	back := 1
	for rest := size >> 7; rest > 0 && back < 5; rest >>= 7 {
		back++
	}
	return size + back
}
