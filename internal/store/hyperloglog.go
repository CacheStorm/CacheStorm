package store

import (
	"errors"
	"math"
	"math/bits"
	"sync"
	"sync/atomic"
)

// A HyperLogLog is a string: a header of 16 bytes ("HYLL", the encoding, three
// unused bytes and the last count, little endian, whose top bit says that it
// is out of date) and 16384 registers. The dense encoding packs them in 6 bits
// each, the lowest bits first; for the sparse one see hyperloglog_sparse.go.
const (
	HLLRegisterCount = 1 << hllIndexBits
	HLLDenseSize     = hllHeaderSize + HLLRegisterCount*6/8

	hllIndexBits  = 14
	hllRankBits   = 64 - hllIndexBits // the bits of a hash a register counts zeros in
	hllMaxValue   = 63                // the largest value 6 bits hold
	hllHeaderSize = 16
	hllMagic      = "HYLL"
	hllEncoding   = 4  // offset of the encoding
	hllStale      = 15 // offset of the byte whose top bit marks the count out of date
	hllHashSeed   = 0xadc83b19

	hllDense  = 0
	hllSparse = 1
)

var (
	errNotHLL     = errors.New("WRONGTYPE Key is not a valid HyperLogLog string value.") //nolint:staticcheck // Redis' text
	errCorruptHLL = errors.New("INVALIDOBJ Corrupted HLL object detected")
)

// CorruptHLLError is the error for a HyperLogLog whose registers cannot be
// read.
func CorruptHLLError() error { return errCorruptHLL }

// RedisStringValue is a value of a type of its own that Redis holds as a
// string.
type RedisStringValue interface{ RedisStringBytes() ([]byte, error) }

// hllSlot is the register data belongs to and the value it asks for: one more
// than the zeros its hash has below the first one bit past the index.
func hllSlot(data []byte) (index int, value uint8) {
	h := murmur64(data, hllHashSeed)
	rank := bits.TrailingZeros64(h>>hllIndexBits | 1<<hllRankBits)
	return int(h % HLLRegisterCount), uint8(rank + 1)
}

// HLLState is a HyperLogLog with its registers unpacked. Dense says whether it
// is to be written dense whatever its size; Header is the one it was read
// with.
type HLLState struct {
	Registers [HLLRegisterCount]uint8
	Header    [hllHeaderSize]byte
	Dense     bool

	size int // of the string it was read from
}

// Add counts data and reports whether a register changed.
func (h *HLLState) Add(data []byte) bool {
	index, value := hllSlot(data)
	if h.Registers[index] >= value {
		return false
	}
	h.Registers[index] = value
	return true
}

// Merge makes h count what other counts too.
func (h *HLLState) Merge(other *HLLState) {
	for i, r := range &other.Registers {
		h.Registers[i] = max(h.Registers[i], r)
	}
	h.Dense = h.Dense || other.Dense
}

// Count estimates how many different elements were added.
func (h *HLLState) Count() int64 { return hllEstimate(&h.Registers) }

// hllEstimate is the improved raw estimator of Otmar Ertl, "New cardinality
// estimation algorithms for HyperLogLog sketches" (2017), algorithm 6. It
// depends only on how many registers have each value.
func hllEstimate(registers *[HLLRegisterCount]uint8) int64 {
	var count [256]int
	for _, r := range registers {
		count[r]++
	}
	const m = float64(HLLRegisterCount)
	z := m * hllTau((m-float64(count[hllRankBits+1]))/m)
	for k := hllRankBits; k > 0; k-- {
		z = (z + float64(count[k])) / 2
	}
	z += m * hllSigma(float64(count[0])/m)
	return int64(math.Round(m * m / (2 * math.Ln2) / z))
}

// hllSigma is x + sum over k >= 1 of x^(2^k) * 2^(k-1), summed until the terms
// no longer count.
func hllSigma(x float64) float64 {
	if x == 1 {
		return math.Inf(1)
	}
	sum := x
	for weight := 1.0; ; weight *= 2 {
		x *= x
		next := sum + x*weight
		if next == sum {
			return sum
		}
		sum = next
	}
}

// hllTau is (1 - x - sum over k >= 1 of (1 - x^(2^-k))^2 * 2^-k) / 3, summed
// until the terms no longer count.
func hllTau(x float64) float64 {
	if x == 0 || x == 1 {
		return 0
	}
	sum := 1 - x
	for weight := 0.5; ; weight /= 2 {
		x = math.Sqrt(x)
		next := sum - (1-x)*(1-x)*weight
		if next == sum {
			return sum / 3
		}
		sum = next
	}
}

// ValidateHLL checks what can be told of a HyperLogLog without reading its
// registers.
func ValidateHLL(data []byte) error {
	if len(data) < hllHeaderSize || string(data[:len(hllMagic)]) != hllMagic || data[hllEncoding] > hllSparse {
		return errNotHLL
	}
	if data[hllEncoding] == hllDense && len(data) != HLLDenseSize {
		return errNotHLL
	}
	return nil
}

// DecodeHLL unpacks a HyperLogLog.
func DecodeHLL(data []byte) (*HLLState, error) {
	if err := ValidateHLL(data); err != nil {
		return nil, err
	}
	h := &HLLState{Header: [hllHeaderSize]byte(data), Dense: data[hllEncoding] == hllDense, size: len(data)}
	if !h.Dense {
		return h, hllReadSparse(data[hllHeaderSize:], &h.Registers)
	}
	packed := data[hllHeaderSize:]
	for i := 0; i < HLLRegisterCount; i += 4 {
		four := uint32(packed[0]) | uint32(packed[1])<<8 | uint32(packed[2])<<16
		packed = packed[3:]
		h.Registers[i] = uint8(four & hllMaxValue)
		h.Registers[i+1] = uint8(four >> 6 & hllMaxValue)
		h.Registers[i+2] = uint8(four >> 12 & hllMaxValue)
		h.Registers[i+3] = uint8(four >> 18)
	}
	return h, nil
}

// Encode packs h: sparse when it may be and that is within the limit or no
// larger than what h was read from, or else dense. invalidate marks the count in its header out of date.
func (h *HLLState) Encode(invalidate bool) ([]byte, error) {
	var data []byte
	if !h.Dense {
		data = hllWriteSparse(&h.Registers, h.size)
	}
	if data == nil {
		var err error
		if data, err = hllWriteDense(&h.Registers); err != nil {
			return nil, err
		}
	}
	copy(data[hllEncoding+1:hllHeaderSize], h.Header[hllEncoding+1:])
	if invalidate {
		data[hllStale] |= 0x80
	}
	return data, nil
}

func hllWriteDense(registers *[HLLRegisterCount]uint8) ([]byte, error) {
	data := make([]byte, HLLDenseSize)
	copy(data, hllMagic)
	data[hllEncoding] = hllDense
	packed := data[hllHeaderSize:]
	for i := 0; i < HLLRegisterCount; i += 4 {
		a, b, c, d := registers[i], registers[i+1], registers[i+2], registers[i+3]
		if a|b|c|d > hllMaxValue {
			return nil, errCorruptHLL
		}
		packed[0], packed[1], packed[2] = a|b<<6, b>>2|c<<4, c>>4|d<<2
		packed = packed[3:]
	}
	return data, nil
}

// hllDenseAt finds register index of a dense HyperLogLog: the byte it starts
// in, the bit there, and that byte with the next one, if there is one.
func hllDenseAt(data []byte, index int) (at, shift int, pair uint16) {
	at, shift = hllHeaderSize+index*6/8, index*6%8
	pair = uint16(data[at])
	if at+1 < len(data) {
		pair |= uint16(data[at+1]) << 8
	}
	return at, shift, pair
}

// AddDenseHLL counts elements in a dense HyperLogLog. It returns data itself
// when that changes no register, or else a changed copy.
func AddDenseHLL(data []byte, elements [][]byte) ([]byte, bool, error) {
	if err := ValidateHLL(data); err != nil {
		return nil, false, err
	}
	changed := false
	for _, element := range elements {
		index, value := hllSlot(element)
		at, shift, pair := hllDenseAt(data, index)
		if uint8(pair>>shift)&hllMaxValue >= value {
			continue
		}
		if !changed {
			data, changed = append([]byte(nil), data...), true
			data[hllStale] |= 0x80
		}
		pair = pair&^(hllMaxValue<<shift) | uint16(value)<<shift
		data[at] = byte(pair)
		if at+1 < len(data) {
			data[at+1] = byte(pair >> 8)
		}
	}
	return data, changed, nil
}

// HyperLogLogValue is the form a HyperLogLog had before it was a string. New
// ones are not made, but a store can be given one.
type HyperLogLogValue struct {
	Registers [HLLRegisterCount]uint8
	mu        sync.RWMutex
}

func (v *HyperLogLogValue) Type() DataType { return DataTypeString }

func (v *HyperLogLogValue) SizeOf() int64 { return HLLRegisterCount + 24 }

// Snapshot is a copy of the registers.
func (v *HyperLogLogValue) Snapshot() *HLLState {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return &HLLState{Registers: v.Registers}
}

// RedisStringBytes is the string the value is to clients.
func (v *HyperLogLogValue) RedisStringBytes() ([]byte, error) { return v.Snapshot().Encode(true) }

func (v *HyperLogLogValue) String() string {
	data, err := v.RedisStringBytes()
	if err != nil {
		return ""
	}
	return string(data)
}

func (v *HyperLogLogValue) Clone() Value {
	return &HyperLogLogValue{Registers: v.Snapshot().Registers}
}

func (v *HyperLogLogValue) Add(data []byte) bool {
	index, value := hllSlot(data)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.Registers[index] >= value {
		return false
	}
	v.Registers[index] = value
	return true
}

func (v *HyperLogLogValue) Count() int64 { return v.Snapshot().Count() }

// Merge makes v count what other counts too. It locks one of them at a time.
func (v *HyperLogLogValue) Merge(other *HyperLogLogValue) {
	from := other.Snapshot()
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, r := range &from.Registers {
		v.Registers[i] = max(v.Registers[i], r)
	}
}

var hllSparseLimit atomic.Int64

func init() { hllSparseLimit.Store(3000) }

// SetHLLSparseMaxBytes sets hll-sparse-max-bytes, the most bytes a sparse
// HyperLogLog may grow to.
func SetHLLSparseMaxBytes(n int64) { hllSparseLimit.Store(n) }
