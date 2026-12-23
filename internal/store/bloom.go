package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
)

// BloomValue is a scalable Bloom filter (Almeida et al., "Scalable Bloom
// Filters"): when the newest layer holds its capacity, a larger one with a
// tighter error rate is added, unless Expansion is 0. Sizes and hashing are
// those of Redis' filters, so filters move between the two.
type BloomValue struct {
	mu        sync.RWMutex
	Filters   []*BloomLayer
	ErrorRate float64
	Expansion uint32
}

// BloomLayer is one fixed-size filter of a BloomValue.
type BloomLayer struct {
	Bits     []uint64
	NBits    uint64
	Hashes   uint32
	Capacity uint64
	Count    uint64
}

var (
	// ErrBloomFull is returned when a non-scaling filter holds its capacity.
	ErrBloomFull = errors.New("ERR non scaling filter is full")
	// ErrBloomTooLarge is returned when a filter would outgrow
	// sketchMaxBytes.
	ErrBloomTooLarge = errors.New("ERR Insufficient memory to expand filter")
)

const (
	// sketchMaxBytes bounds the memory of one filter, whose layers grow
	// exponentially.
	sketchMaxBytes = 512 << 20
	// BloomTightening is the ratio of a layer's error rate to the one
	// before it. A scaling filter starts one step below the rate asked for,
	// so that the rates of all layers add up to it.
	BloomTightening = 0.5
	// bloomMaxErrorRate caps the error rate a filter is made with.
	bloomMaxErrorRate = 0.25

	// ln2 and ln2Squared have the digits Redis sizes its filters with; a
	// last digit more could give another size.
	ln2        = 0.693147180559945
	ln2Squared = 0.480453013918201
)

// BloomBitsPerEntry is the optimal number of bits per item for an error
// rate, -ln(rate)/ln(2)^2.
func BloomBitsPerEntry(errorRate float64) float64 {
	return math.Abs(math.Log(errorRate) / ln2Squared)
}

// BloomLayerErrorRate is the error rate of layer i of a filter made with
// errorRate.
func BloomLayerErrorRate(errorRate float64, i int, scaling bool) float64 {
	if scaling {
		i++
	}
	return errorRate * math.Pow(BloomTightening, float64(i))
}

// bloomLayerBits is the size of a layer, in whole 64-bit words.
func bloomLayerBits(capacity uint64, errorRate float64) float64 {
	return math.Ceil(max(math.Floor(float64(capacity)*BloomBitsPerEntry(errorRate)), 1)/64) * 64
}

func newBloomLayer(capacity uint64, errorRate float64) *BloomLayer {
	nbits := uint64(bloomLayerBits(capacity, errorRate))
	return &BloomLayer{
		Bits:     make([]uint64, nbits/64),
		NBits:    nbits,
		Hashes:   uint32(math.Ceil(ln2 * BloomBitsPerEntry(errorRate))),
		Capacity: capacity,
	}
}

func NewBloomValue(capacity uint64, errorRate float64, expansion uint32) *BloomValue {
	b := &BloomValue{ErrorRate: min(errorRate, bloomMaxErrorRate), Expansion: expansion}
	b.Filters = []*BloomLayer{newBloomLayer(capacity, BloomLayerErrorRate(b.ErrorRate, 0, expansion > 0))}
	return b
}

// bloomKey is an item's pair of hashes, from which the bits of every layer
// follow by double hashing (Kirsch and Mitzenmacher).
type bloomKey struct{ first, step uint64 }

func newBloomKey(item []byte) bloomKey {
	first := murmur64(item, 0xc6a4a7935bd1e995)
	return bloomKey{first, murmur64(item, first)}
}

func (l *BloomLayer) has(k bloomKey) bool {
	h := k.first
	for range l.Hashes {
		if bit := h % l.NBits; l.Bits[bit/64]&(1<<(bit%64)) == 0 {
			return false
		}
		h += k.step
	}
	return true
}

func (l *BloomLayer) add(k bloomKey) {
	h := k.first
	for range l.Hashes {
		bit := h % l.NBits
		l.Bits[bit/64] |= 1 << (bit % 64)
		h += k.step
	}
	l.Count++
}

func (b *BloomValue) has(k bloomKey) bool {
	for i := len(b.Filters) - 1; i >= 0; i-- {
		if b.Filters[i].has(k) {
			return true
		}
	}
	return false
}

// Exists reports whether item may have been added.
func (b *BloomValue) Exists(item []byte) bool {
	k := newBloomKey(item)
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.has(k)
}

// Add adds item and reports whether it was not there yet.
func (b *BloomValue) Add(item []byte) (bool, error) {
	k := newBloomKey(item)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.has(k) {
		return false, nil
	}
	newest := b.Filters[len(b.Filters)-1]
	if newest.Count >= newest.Capacity {
		if err := b.grow(newest.Capacity); err != nil {
			return false, err
		}
		newest = b.Filters[len(b.Filters)-1]
	}
	newest.add(k)
	return true, nil
}

// grow adds a layer after one of the given capacity.
func (b *BloomValue) grow(capacity uint64) error {
	if b.Expansion == 0 {
		return ErrBloomFull
	}
	rate := BloomLayerErrorRate(b.ErrorRate, len(b.Filters), true)
	var words uint64
	for _, l := range b.Filters {
		words += uint64(len(l.Bits))
	}
	if capacity > math.MaxInt64/uint64(b.Expansion) || float64(words*8)+bloomLayerBits(capacity*uint64(b.Expansion), rate)/8 > sketchMaxBytes {
		return ErrBloomTooLarge
	}
	b.Filters = append(b.Filters, newBloomLayer(capacity*uint64(b.Expansion), rate))
	return nil
}

// BloomInfo is what BF.INFO reports.
type BloomInfo struct {
	Capacity, Size, Filters, Items uint64
	Expansion                      uint32
}

func (b *BloomValue) Info() BloomInfo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	info := BloomInfo{Filters: uint64(len(b.Filters)), Expansion: b.Expansion, Size: 32}
	for _, l := range b.Filters {
		info.Capacity += l.Capacity
		info.Items += l.Count
		info.Size += uint64(len(l.Bits))*8 + 64
	}
	return info
}

func (b *BloomValue) Type() DataType { return DataTypeBloom }
func (b *BloomValue) String() string { return "bloom" }
func (b *BloomValue) SizeOf() int64  { return int64(b.Info().Size) }
func (b *BloomValue) ExtensionType() byte {
	return ExtensionBloom
}

func (b *BloomValue) Clone() Value {
	b.mu.RLock()
	defer b.mu.RUnlock()
	c := &BloomValue{ErrorRate: b.ErrorRate, Expansion: b.Expansion}
	for _, l := range b.Filters {
		cl := *l
		cl.Bits = append([]uint64(nil), l.Bits...)
		c.Filters = append(c.Filters, &cl)
	}
	return c
}

func (b *BloomValue) MarshalBinary() ([]byte, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	w := &binWriter{}
	w.f64(b.ErrorRate)
	w.u32(b.Expansion)
	w.u64(uint64(len(b.Filters)))
	for _, l := range b.Filters {
		w.u64(l.NBits)
		w.u32(l.Hashes)
		w.u64(l.Capacity)
		w.u64(l.Count)
		for _, word := range l.Bits {
			w.u64(word)
		}
	}
	return w.b, nil
}

func decodeBloom(data []byte) (Value, error) {
	r := &binReader{b: data}
	b := &BloomValue{ErrorRate: r.f64(), Expansion: r.u32()}
	n := r.count(28)
	for i := uint64(0); i < n && r.err == nil; i++ {
		l := &BloomLayer{NBits: r.u64(), Hashes: r.u32(), Capacity: r.u64(), Count: r.u64()}
		if l.NBits == 0 || l.NBits%64 != 0 || l.NBits/8 > uint64(len(r.b)) || l.Hashes == 0 || l.Capacity == 0 {
			return nil, ErrExtensionFormat
		}
		l.Bits = make([]uint64, l.NBits/64)
		for j := range l.Bits {
			l.Bits[j] = r.u64()
		}
		b.Filters = append(b.Filters, l)
	}
	if err := r.done(); err != nil || len(b.Filters) == 0 || !(b.ErrorRate > 0 && b.ErrorRate < 1) {
		return nil, ErrExtensionFormat
	}
	return b, nil
}

// ScanDumpChunkMax is the largest chunk SCANDUMP returns.
const ScanDumpChunkMax = 16 << 20

//nolint:staticcheck // the texts of Redis' replies
var (
	ErrBloomBadData = errors.New("ERR received bad data")
	ErrBloomNoLink  = errors.New("ERR invalid offset - no link found")
	ErrBloomTooBig  = errors.New("ERR invalid chunk - Too big for current filter")
)

// The first chunk of BF.SCANDUMP is a header, all little-endian and without
// padding: the item count (u64), the number of layers, options and expansion
// (u32 each), and for every layer its bytes, bits and items (u64), error rate
// and bits per item (f64), number of hashes (u32), capacity (u64) and the
// base-2 logarithm of its size (u8), 0 as sizes are not rounded to a power of
// two. The layers' bits follow in chunks, numbered from 1.
const (
	bloomHeaderSize = 20
	bloomLayerSize  = 53

	bloomOptions    = 1 | 4 // sizes not rounded, 64-bit hashes
	bloomNonScaling = 8
)

// ScanDumpHeader returns the first chunk.
func (b *BloomValue) ScanDumpHeader() []byte {
	b.mu.RLock()
	defer b.mu.RUnlock()
	le := binary.LittleEndian
	options, growth := uint32(bloomOptions), b.Expansion
	if growth == 0 {
		options, growth = options|bloomNonScaling, 2
	}
	out := make([]byte, 0, bloomHeaderSize+bloomLayerSize*len(b.Filters))
	out = le.AppendUint64(out, b.items())
	out = le.AppendUint32(out, uint32(len(b.Filters))) //nolint:gosec // few layers
	out = le.AppendUint32(out, options)
	out = le.AppendUint32(out, growth)
	for i, l := range b.Filters {
		rate := BloomLayerErrorRate(b.ErrorRate, i, b.Expansion > 0)
		for _, v := range []uint64{l.NBits / 8, l.NBits, l.Count, math.Float64bits(rate), math.Float64bits(BloomBitsPerEntry(rate))} {
			out = le.AppendUint64(out, v)
		}
		out = le.AppendUint32(out, l.Hashes)
		out = le.AppendUint64(out, l.Capacity)
		out = append(out, 0)
	}
	return out
}

func (b *BloomValue) items() uint64 {
	var n uint64
	for _, l := range b.Filters {
		n += l.Count
	}
	return n
}

// BloomFromScanDumpHeader makes the filter a header describes, with no bit
// set. Options CacheStorm's filters do not have are bad data.
func BloomFromScanDumpHeader(buf []byte) (*BloomValue, error) {
	le := binary.LittleEndian
	if len(buf) < bloomHeaderSize+bloomLayerSize || (len(buf)-bloomHeaderSize)%bloomLayerSize != 0 ||
		uint64(le.Uint32(buf[8:])) != uint64((len(buf)-bloomHeaderSize)/bloomLayerSize) {
		return nil, ErrBloomBadData
	}
	b := &BloomValue{Expansion: le.Uint32(buf[16:])}
	switch le.Uint32(buf[12:]) {
	case bloomOptions:
	case bloomOptions | bloomNonScaling:
		b.Expansion = 0
	default:
		return nil, ErrBloomBadData
	}
	var size uint64
	for at := buf[bloomHeaderSize:]; len(at) > 0; at = at[bloomLayerSize:] {
		l := &BloomLayer{NBits: le.Uint64(at[8:]), Count: le.Uint64(at[16:]), Hashes: le.Uint32(at[40:]), Capacity: le.Uint64(at[44:])}
		rate, bytes := math.Float64frombits(le.Uint64(at[24:])), le.Uint64(at)
		if size += bytes; bytes == 0 || bytes > sketchMaxBytes || size > sketchMaxBytes || bytes%8 != 0 || l.NBits != bytes*8 ||
			l.Hashes == 0 || l.Capacity == 0 || at[52] != 0 || !(rate > 0 && rate < 1) {
			return nil, ErrBloomBadData
		}
		if len(b.Filters) == 0 {
			if b.ErrorRate = rate; b.Expansion > 0 {
				b.ErrorRate /= BloomTightening
			}
		}
		b.Filters = append(b.Filters, l)
	}
	if b.items() != le.Uint64(buf) || !(b.ErrorRate < 1) {
		return nil, ErrBloomBadData
	}
	for _, l := range b.Filters {
		l.Bits = make([]uint64, l.NBits/64)
	}
	return b, nil
}

// layerAt finds the layer that byte off of all layers' bits belongs to, and
// the offset in it.
func (b *BloomValue) layerAt(off uint64) (*BloomLayer, uint64) {
	for _, l := range b.Filters {
		if off < l.NBits/8 {
			return l, off
		}
		off -= l.NBits / 8
	}
	return nil, 0
}

// ScanDumpChunk returns the bytes from position iter to the end of their
// layer, at most limit, and the position after them; 0 when there are none.
func (b *BloomValue) ScanDumpChunk(iter int64, limit int) (next int64, chunk []byte) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if iter < 1 {
		return 0, nil
	}
	l, off := b.layerAt(uint64(iter - 1))
	if l == nil {
		return 0, nil
	}
	chunk = make([]byte, min(l.NBits/8-off, uint64(limit))) //nolint:gosec // positive
	for i := range chunk {
		at := off + uint64(i) //nolint:gosec // positive
		chunk[i] = byte(l.Bits[at/8] >> (at % 8 * 8))
	}
	return iter + int64(len(chunk)), chunk
}

// LoadChunk stores a chunk; iter is the position after it.
func (b *BloomValue) LoadChunk(iter int64, buf []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	start := iter - int64(len(buf)) - 1
	if len(buf) == 0 || start < -1 {
		return ErrBloomBadData
	}
	l, off := b.layerAt(uint64(start)) //nolint:gosec // -1 is past every layer
	switch {
	case l == nil:
		return ErrBloomNoLink
	case uint64(len(buf)) > l.NBits/8-off:
		return ErrBloomTooBig
	}
	for i, c := range buf {
		at := off + uint64(i) //nolint:gosec // positive
		shift := at % 8 * 8
		l.Bits[at/8] = l.Bits[at/8]&^(0xff<<shift) | uint64(c)<<shift
	}
	return nil
}

// DebugLines is BF.DEBUG's reply.
func (b *BloomValue) DebugLines() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	lines := []string{fmt.Sprintf("size:%d", b.items())}
	for i, l := range b.Filters {
		rate := BloomLayerErrorRate(b.ErrorRate, i, b.Expansion > 0)
		lines = append(lines, fmt.Sprintf("bytes:%d bits:%d hashes:%d hashwidth:64 capacity:%d size:%d ratio:%s",
			l.NBits/8, l.NBits, l.Hashes, l.Capacity, l.Count, strconv.FormatFloat(rate, 'g', 6, 64)))
	}
	return lines
}
