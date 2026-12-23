package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sync"
)

// CuckooValue is a cuckoo filter (Fan et al., "Cuckoo Filter: Practically
// Better Than Bloom"): one-byte fingerprints, each in one of two buckets of
// BucketSize slots. When the filter is full another layer is added, unless
// Expansion is 0. Hashing and sizes are those of Redis' filters, so filters
// move between the two.
type CuckooValue struct {
	mu            sync.RWMutex
	Filters       []*CuckooLayer
	BucketSize    uint8
	MaxIterations uint16
	Expansion     uint16
	Inserted      uint64
	Deleted       uint64
}

// CuckooLayer is one filter of a CuckooValue: NumBuckets (a power of two)
// buckets of fingerprints, 0 marking a free slot.
type CuckooLayer struct {
	NumBuckets uint64
	Slots      []byte
}

var (
	// ErrCuckooFull is returned when a filter that does not expand is full.
	ErrCuckooFull = errors.New("Filter is full") //nolint:staticcheck // Redis' reply text
	// ErrCuckooTooLarge is returned when a filter would outgrow
	// sketchMaxBytes.
	ErrCuckooTooLarge = errors.New("ERR Insufficient memory to expand filter")
)

// roundUpPow2 is the least power of two that is at least n, and 0 for 0.
func roundUpPow2(n uint64) uint64 {
	if n == 0 {
		return 0
	}
	return 1 << bits.Len64(n-1)
}

// CuckooBuckets is the number of buckets of a filter for capacity items.
func CuckooBuckets(capacity uint64, bucketSize uint8) uint64 {
	return max(roundUpPow2(capacity/uint64(bucketSize)), 1)
}

// NewCuckooValue returns an empty filter. Expansion is rounded up to a power
// of two.
func NewCuckooValue(capacity uint64, bucketSize uint8, maxIterations, expansion uint16) *CuckooValue {
	return &CuckooValue{
		Filters:       []*CuckooLayer{newCuckooLayer(CuckooBuckets(capacity, bucketSize), bucketSize)},
		BucketSize:    bucketSize,
		MaxIterations: maxIterations,
		Expansion:     uint16(min(roundUpPow2(uint64(expansion)), 1<<15)),
	}
}

func newCuckooLayer(buckets uint64, bucketSize uint8) *CuckooLayer {
	return &CuckooLayer{NumBuckets: buckets, Slots: make([]byte, buckets*uint64(bucketSize))}
}

// cuckooKey is an item's fingerprint and the hashes of its two buckets. Each
// hash gives the other one with the fingerprint alone, so an item can move
// without being known.
type cuckooKey struct {
	print byte
	home  [2]uint64
}

func newCuckooKey(item []byte) cuckooKey {
	h := murmur64(item, 0)
	print := byte(h%255 + 1)
	return cuckooKey{print, [2]uint64{h, otherBucket(h, print)}}
}

func otherBucket(h uint64, print byte) uint64 { return h ^ uint64(print)*0x5bd1e995 }

func (l *CuckooLayer) bucket(h uint64, size uint8) []byte {
	at := h & (l.NumBuckets - 1) * uint64(size)
	return l.Slots[at : at+uint64(size)]
}

// swapSlot changes the first slot of a bucket that holds from.
func swapSlot(bucket []byte, from, to byte) bool {
	for i, have := range bucket {
		if have == from {
			bucket[i] = to
			return true
		}
	}
	return false
}

// replace changes the first slot of the item's buckets that holds from.
func (l *CuckooLayer) replace(k cuckooKey, size uint8, from, to byte) bool {
	return swapSlot(l.bucket(k.home[0], size), from, to) || swapSlot(l.bucket(k.home[1], size), from, to)
}

// count is how many slots hold the item's fingerprint. One bucket that is
// both of the item's counts twice, as it does in Redis.
func (l *CuckooLayer) count(k cuckooKey, size uint8) uint64 {
	var n uint64
	for _, h := range k.home {
		for _, have := range l.bucket(h, size) {
			if have == k.print {
				n++
			}
		}
	}
	return n
}

// relocate makes room by moving fingerprints to their other bucket, at most
// limit times: the item takes a slot, whose fingerprint takes one of its
// other bucket, and so on, the slots tried in turn. When the last one finds
// no room everything goes back.
func (l *CuckooLayer) relocate(k cuckooKey, size uint8, limit uint16) bool {
	moved := make([]*byte, 0, limit)
	print, h := k.print, k.home[0]
	for i := range int(limit) {
		slot := &l.bucket(h, size)[i%int(size)]
		print, *slot = *slot, print
		moved = append(moved, slot)
		h = otherBucket(h, print)
		if swapSlot(l.bucket(h, size), 0, print) {
			return true
		}
	}
	for i := len(moved) - 1; i >= 0; i-- {
		print, *moved[i] = *moved[i], print
	}
	return false
}

func (c *CuckooValue) has(k cuckooKey) bool {
	for _, l := range c.Filters {
		for _, h := range k.home {
			for _, have := range l.bucket(h, c.BucketSize) {
				if have == k.print {
					return true
				}
			}
		}
	}
	return false
}

func (c *CuckooValue) count(k cuckooKey) uint64 {
	var n uint64
	for _, l := range c.Filters {
		n += l.count(k, c.BucketSize)
	}
	return n
}

// Count is how many times item may have been added.
func (c *CuckooValue) Count(item []byte) uint64 {
	k := newCuckooKey(item)
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.count(k)
}

// Exists reports whether item may have been added.
func (c *CuckooValue) Exists(item []byte) bool {
	k := newCuckooKey(item)
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.has(k)
}

// Add adds item once more or, with nx, only when it is not there. It reports
// whether it added it.
func (c *CuckooValue) Add(item []byte, nx bool) (bool, error) {
	k := newCuckooKey(item)
	c.mu.Lock()
	defer c.mu.Unlock()
	if nx && c.has(k) {
		return false, nil
	}
	if err := c.insert(k); err != nil {
		return false, err
	}
	c.Inserted++
	return true, nil
}

func (c *CuckooValue) insert(k cuckooKey) error {
	for i := len(c.Filters) - 1; i >= 0; i-- {
		if c.Filters[i].replace(k, c.BucketSize, 0, k.print) {
			return nil
		}
	}
	if c.Filters[len(c.Filters)-1].relocate(k, c.BucketSize, c.MaxIterations) {
		return nil
	}
	if err := c.grow(); err != nil {
		return err
	}
	c.Filters[len(c.Filters)-1].replace(k, c.BucketSize, 0, k.print)
	return nil
}

// grow adds a layer, Expansion times as large for every layer there is.
func (c *CuckooValue) grow() error {
	if c.Expansion == 0 {
		return ErrCuckooFull
	}
	size := uint64(c.BucketSize)
	buckets, limit := c.Filters[0].NumBuckets, sketchMaxBytes/size
	for _, l := range c.Filters {
		limit -= min(limit, l.NumBuckets)
	}
	for range c.Filters {
		if buckets > limit {
			return ErrCuckooTooLarge
		}
		buckets *= uint64(c.Expansion)
	}
	if buckets > limit {
		return ErrCuckooTooLarge
	}
	c.Filters = append(c.Filters, newCuckooLayer(buckets, c.BucketSize))
	return nil
}

// Delete removes item once and reports whether it was there. When a tenth
// of the items were deleted the layers are compacted.
func (c *CuckooValue) Delete(item []byte) bool {
	k := newCuckooKey(item)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.Filters) - 1; i >= 0; i-- {
		if c.Filters[i].replace(k, c.BucketSize, k.print, 0) {
			c.Inserted--
			c.Deleted++
			if len(c.Filters) > 1 && float64(c.Deleted) > float64(c.Inserted)*0.1 {
				c.compact(false)
			}
			return true
		}
	}
	return false
}

// Compact moves fingerprints to older layers and drops the layers it
// empties.
func (c *CuckooValue) Compact() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compact(true)
}

// compact empties layers from the newest on. Unless all is set it stops at
// one that cannot be emptied.
func (c *CuckooValue) compact(all bool) {
	for i := len(c.Filters) - 1; i > 0; i-- {
		if !c.empty(i) && !all {
			break
		}
	}
	c.Deleted = 0
}

// empty moves the fingerprints of layer i to older layers. It drops the
// layer when none is left and it is the newest.
func (c *CuckooValue) empty(i int) bool {
	l, size, left := c.Filters[i], uint64(c.BucketSize), false
	for at, print := range l.Slots {
		if print == 0 {
			continue
		}
		h := uint64(at) / size //nolint:gosec // not negative
		k := cuckooKey{print, [2]uint64{h, otherBucket(h, print)}}
		moved := false
		for _, older := range c.Filters[:i] {
			if moved = older.replace(k, c.BucketSize, 0, print); moved {
				l.Slots[at] = 0
				break
			}
		}
		left = left || !moved
	}
	if left || i != len(c.Filters)-1 {
		return !left
	}
	c.Filters = c.Filters[:i]
	return true
}

// NumFilters is the number of layers.
func (c *CuckooValue) NumFilters() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.Filters)
}

// Items is the number of items the filter holds.
func (c *CuckooValue) Items() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Inserted
}

// CuckooInfo is what CF.INFO reports.
type CuckooInfo struct {
	Size, Buckets, Filters, Inserted, Deleted uint64
	BucketSize                                uint8
	Expansion, MaxIterations                  uint16
}

func (c *CuckooValue) Info() CuckooInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	info := CuckooInfo{Filters: uint64(len(c.Filters)), Inserted: c.Inserted, Deleted: c.Deleted,
		BucketSize: c.BucketSize, Expansion: c.Expansion, MaxIterations: c.MaxIterations, Size: 40}
	for _, l := range c.Filters {
		info.Size += 16 + uint64(len(l.Slots))
	}
	info.Buckets = c.Filters[0].NumBuckets
	return info
}

func (c *CuckooValue) Type() DataType { return DataTypeCuckoo }
func (c *CuckooValue) String() string { return "cuckoo" }
func (c *CuckooValue) SizeOf() int64  { return int64(c.Info().Size) }
func (c *CuckooValue) ExtensionType() byte {
	return ExtensionCuckoo
}

func (c *CuckooValue) Clone() Value {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := &CuckooValue{BucketSize: c.BucketSize, MaxIterations: c.MaxIterations, Expansion: c.Expansion, Inserted: c.Inserted, Deleted: c.Deleted}
	for _, l := range c.Filters {
		n.Filters = append(n.Filters, &CuckooLayer{NumBuckets: l.NumBuckets, Slots: append([]byte(nil), l.Slots...)})
	}
	return n
}

func (c *CuckooValue) MarshalBinary() ([]byte, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	w := &binWriter{}
	w.u8(c.BucketSize)
	w.u32(uint32(c.MaxIterations))
	w.u32(uint32(c.Expansion))
	w.u64(c.Inserted)
	w.u64(c.Deleted)
	w.u64(uint64(len(c.Filters)))
	for _, l := range c.Filters {
		w.u64(l.NumBuckets)
		w.bytes(l.Slots)
	}
	return w.b, nil
}

func decodeCuckoo(data []byte) (Value, error) {
	r := &binReader{b: data}
	c := &CuckooValue{BucketSize: r.u8()}
	iter, exp := r.u32(), r.u32()
	c.Inserted, c.Deleted = r.u64(), r.u64()
	if iter == 0 || iter > math.MaxUint16 || exp > math.MaxUint16 || c.BucketSize == 0 {
		return nil, ErrExtensionFormat
	}
	c.MaxIterations, c.Expansion = uint16(iter), uint16(exp)
	n := r.count(16)
	for i := uint64(0); i < n && r.err == nil; i++ {
		l := &CuckooLayer{NumBuckets: r.u64(), Slots: r.bytes()}
		if l.NumBuckets == 0 || l.NumBuckets&(l.NumBuckets-1) != 0 || uint64(len(l.Slots)) != l.NumBuckets*uint64(c.BucketSize) {
			return nil, ErrExtensionFormat
		}
		c.Filters = append(c.Filters, l)
	}
	if err := r.done(); err != nil || len(c.Filters) == 0 {
		return nil, ErrExtensionFormat
	}
	return c, nil
}

// cuckooHeaderSize is the size of CF.SCANDUMP's first chunk, little-endian
// and without padding: items, buckets of the first layer, deletions and
// layers (u64 each), bucket size, iterations and expansion (u16 each). The
// layers' slots follow in chunks, numbered from 1.
const cuckooHeaderSize = 38

// ScanDumpHeader returns the first chunk.
func (c *CuckooValue) ScanDumpHeader() []byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	le := binary.LittleEndian
	out := make([]byte, 0, cuckooHeaderSize)
	for _, v := range []uint64{c.Inserted, c.Filters[0].NumBuckets, c.Deleted, uint64(len(c.Filters))} {
		out = le.AppendUint64(out, v)
	}
	for _, v := range []uint16{uint16(c.BucketSize), c.MaxIterations, c.Expansion} {
		out = le.AppendUint16(out, v)
	}
	return out
}

// CuckooFromScanDumpHeader makes the filter a header describes, with its
// slots free; nil when it describes none.
func CuckooFromScanDumpHeader(buf []byte) *CuckooValue {
	if len(buf) != cuckooHeaderSize {
		return nil
	}
	le := binary.LittleEndian
	buckets, layers, size := le.Uint64(buf[8:]), le.Uint64(buf[24:]), le.Uint16(buf[32:])
	c := &CuckooValue{Inserted: le.Uint64(buf), Deleted: le.Uint64(buf[16:]), MaxIterations: le.Uint16(buf[34:]), Expansion: le.Uint16(buf[36:])}
	if buckets == 0 || buckets&(buckets-1) != 0 || layers == 0 || layers > math.MaxUint16 || size == 0 || size > math.MaxUint8 || c.MaxIterations == 0 ||
		c.Expansion > 1<<15 || layers > 1 && c.Expansion == 0 {
		return nil
	}
	c.BucketSize = uint8(size)
	limit := sketchMaxBytes / uint64(size)
	sizes := make([]uint64, 0, 8)
	for range layers {
		if buckets > limit {
			return nil
		}
		limit -= buckets
		sizes = append(sizes, buckets)
		buckets *= uint64(c.Expansion)
	}
	for _, n := range sizes {
		c.Filters = append(c.Filters, newCuckooLayer(n, c.BucketSize))
	}
	return c
}

// ScanDumpChunk returns the slots from position pos to the end of their
// layer, at most limit, and the position after them; 0 when there are none.
func (c *CuckooValue) ScanDumpChunk(pos int64, limit int) (next int64, chunk []byte) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	slots := c.slotsAt(pos - 1)
	if len(slots) == 0 {
		return 0, nil
	}
	chunk = bytes.Clone(slots[:min(len(slots), limit)])
	return pos + int64(len(chunk)), chunk
}

// LoadChunk stores a chunk; pos is the position after it.
func (c *CuckooValue) LoadChunk(pos int64, data []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	slots := c.slotsAt(pos - int64(len(data)) - 1)
	if len(data) == 0 || len(data) > len(slots) {
		return false
	}
	copy(slots, data)
	return true
}

// slotsAt returns the slots from offset off of all layers to the end of the
// layer it falls in.
func (c *CuckooValue) slotsAt(off int64) []byte {
	if off < 0 {
		return nil
	}
	for _, l := range c.Filters {
		if off < int64(len(l.Slots)) {
			return l.Slots[off:]
		}
		off -= int64(len(l.Slots))
	}
	return nil
}

// Debug is CF.DEBUG's reply.
func (c *CuckooValue) Debug() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return fmt.Sprintf("bktsize:%d buckets:%d items:%d deletes:%d filters:%d max_iterations:%d expansion:%d",
		c.BucketSize, c.Filters[0].NumBuckets, c.Inserted, c.Deleted, len(c.Filters), c.MaxIterations, c.Expansion)
}
