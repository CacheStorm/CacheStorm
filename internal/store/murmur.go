package store

import "encoding/binary"

// MurmurHash2 and its 64-bit form MurmurHash64A, by Austin Appleby, who put
// them in the public domain. The filters and sketches Redis exchanges are
// addressed with them.

func murmur64(data []byte, seed uint64) uint64 {
	const m = 0xc6a4a7935bd1e995
	h := seed ^ uint64(len(data))*m
	for ; len(data) >= 8; data = data[8:] {
		k := binary.LittleEndian.Uint64(data) * m
		h = (h ^ (k^k>>47)*m) * m
	}
	if len(data) > 0 {
		h = (h ^ littleEndian(data)) * m
	}
	h = (h ^ h>>47) * m
	return h ^ h>>47
}

func murmur32(data []byte, seed uint32) uint32 {
	const m = 0x5bd1e995
	h := seed ^ uint32(len(data)) //nolint:gosec // the hash takes the low bits
	for ; len(data) >= 4; data = data[4:] {
		k := binary.LittleEndian.Uint32(data) * m
		h = h*m ^ (k^k>>24)*m
	}
	if len(data) > 0 {
		h = (h ^ uint32(littleEndian(data))) * m //nolint:gosec // at most 3 bytes
	}
	h = (h ^ h>>13) * m
	return h ^ h>>15
}

// littleEndian reads fewer than 8 bytes as a number.
func littleEndian(data []byte) uint64 {
	var n uint64
	for i := len(data) - 1; i >= 0; i-- {
		n = n<<8 | uint64(data[i])
	}
	return n
}
