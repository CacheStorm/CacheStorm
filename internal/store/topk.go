package store

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
)

// TopKValue tracks the K heaviest items with HeavyKeeper (Gong et al.):
// Depth rows of Width counters, each with the fingerprint of the item it
// counts, which decays when others meet it, and a min-heap of the heaviest
// items. Hashing and layout are those of Redis' top-k.
type TopKValue struct {
	mu      sync.RWMutex
	K       uint32
	Width   uint32
	Depth   uint32
	Decay   float64
	Buckets []TopKBucket
	Top     []TopKItem
}

// TopKBucket is a counter and the fingerprint of the item it counts.
type TopKBucket struct {
	Fp    uint32
	Count uint32
}

// TopKItem is one item of the heap. A slot not in Used is free.
type TopKItem struct {
	Item  string
	Count uint32
	Used  bool
}

func NewTopKValue(k, width, depth uint32, decay float64) *TopKValue {
	return &TopKValue{K: k, Width: width, Depth: depth, Decay: decay, Buckets: make([]TopKBucket, uint64(width)*uint64(depth))}
}

// topKSeed is the hash seed of fingerprints.
const topKSeed = 1919

// TopKFingerprint is the fingerprint of an item.
func TopKFingerprint(item string) uint32 { return murmur32([]byte(item), topKSeed) }

func (t *TopKValue) bucket(row uint32, item []byte) *TopKBucket {
	return &t.Buckets[int(row)*int(t.Width)+int(murmur32(item, row)%t.Width)]
}

// meet counts incr more of the item with fingerprint fp in the bucket and
// returns its count there, 0 when another item keeps the bucket. Each one
// lowers another item's count with probability decay^count, and takes the
// bucket over at 0.
func (b *TopKBucket) meet(fp, incr uint32, decay float64) uint32 {
	if b.Count == 0 || b.Fp == fp {
		b.Fp = fp
		b.Count += min(incr, math.MaxUint32-b.Count)
		return b.Count
	}
	for ; incr > 0; incr-- {
		if decay < 1 && rand.Float64() >= math.Pow(decay, float64(b.Count)) { //nolint:gosec // no secret
			continue
		}
		if b.Count--; b.Count == 0 {
			b.Fp, b.Count = fp, incr
			return incr
		}
	}
	return 0
}

// slots returns the heap with its free slots, which are its lightest.
func (t *TopKValue) slots() []TopKItem {
	if len(t.Top) < int(t.K) {
		t.Top = heapOf(t.Top, int(t.K))
	}
	return t.Top
}

// heapOf returns a heap of k slots that holds items.
func heapOf(items []TopKItem, k int) []TopKItem {
	h := make([]TopKItem, k)
	copy(h, items)
	for i := k/2 - 1; i >= 0; i-- {
		siftDown(h, i)
	}
	return h
}

// siftDown restores the order below slot i, whose count grew. Of equal counts
// the item in slot i goes below its lighter child but not further, which
// decides the order of ties as in Redis.
func siftDown(h []TopKItem, i int) {
	for start := i; ; {
		least := 2*i + 1
		if least >= len(h) {
			return
		}
		if right := least + 1; right < len(h) && h[right].Count < h[least].Count {
			least = right
		}
		if h[i].Count < h[least].Count || h[i].Count == h[least].Count && i != start {
			return
		}
		h[i], h[least] = h[least], h[i]
		i = least
	}
}

func findItem(h []TopKItem, item []byte) int {
	return slices.IndexFunc(h, func(it TopKItem) bool { return it.Used && it.Item == string(item) })
}

// Add counts incr more of item. When that puts it among the top it returns
// the item it dropped from there, if any.
func (t *TopKValue) Add(item []byte, incr uint32) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	fp := murmur32(item, topKSeed)
	var count uint32
	for row := range t.Depth {
		count = max(count, t.bucket(row, item).meet(fp, incr, t.Decay))
	}
	h := t.slots()
	if count < h[0].Count {
		return "", false
	}
	if i := findItem(h, item); i >= 0 {
		h[i].Count = count
		siftDown(h, i)
		return "", false
	}
	dropped := h[0]
	h[0] = TopKItem{Item: string(item), Count: count, Used: true}
	siftDown(h, 0)
	return dropped.Item, dropped.Used
}

// Query reports whether item is among the top.
func (t *TopKValue) Query(item []byte) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return findItem(t.Top, item) >= 0
}

// Count estimates how many times item was added. For an item of the top,
// counters below the lightest of the top do not count, as in Redis: it took
// them over after losing its own.
func (t *TopKValue) Count(item []byte) uint32 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var count, least uint32
	if len(t.Top) == int(t.K) && findItem(t.Top, item) >= 0 {
		least = t.Top[0].Count
	}
	fp := murmur32(item, topKSeed)
	for row := range t.Depth {
		if b := t.bucket(row, item); b.Fp == fp && b.Count >= least {
			count = max(count, b.Count)
		}
	}
	return count
}

// List returns the top items, heaviest first.
func (t *TopKValue) List() []TopKItem {
	t.mu.RLock()
	defer t.mu.RUnlock()
	list := slices.DeleteFunc(slices.Clone(t.Top), func(it TopKItem) bool { return it.Count == 0 })
	slices.SortStableFunc(list, func(a, b TopKItem) int { return cmp.Compare(b.Count, a.Count) })
	return list
}

// RedisHeap returns the heap with its free slots, as Redis saves it.
func (t *TopKValue) RedisHeap() []TopKItem {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if len(t.Top) < int(t.K) {
		return heapOf(t.Top, int(t.K))
	}
	return slices.Clone(t.Top)
}

func (t *TopKValue) Type() DataType { return DataTypeTopK }
func (t *TopKValue) String() string { return "topk" }
func (t *TopKValue) ExtensionType() byte {
	return ExtensionTopK
}

func (t *TopKValue) SizeOf() int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := int64(len(t.Buckets))*8 + 64
	for _, it := range t.Top {
		n += int64(len(it.Item)) + 24
	}
	return n
}

func (t *TopKValue) Clone() Value {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return &TopKValue{K: t.K, Width: t.Width, Depth: t.Depth, Decay: t.Decay,
		Buckets: append([]TopKBucket(nil), t.Buckets...), Top: append([]TopKItem(nil), t.Top...)}
}

func (t *TopKValue) MarshalBinary() ([]byte, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	w := &binWriter{b: make([]byte, 0, 32+8*len(t.Buckets))}
	w.u32(t.K)
	w.u32(t.Width)
	w.u32(t.Depth)
	w.f64(t.Decay)
	for _, b := range t.Buckets {
		w.u32(b.Fp)
		w.u32(b.Count)
	}
	w.u64(uint64(len(t.Top)))
	for _, it := range t.Top {
		w.bytes([]byte(it.Item))
		w.u32(it.Count)
		w.u8(boolByte(it.Used))
	}
	return w.b, nil
}

func decodeTopK(data []byte) (Value, error) {
	r := &binReader{b: data}
	t := &TopKValue{K: r.u32(), Width: r.u32(), Depth: r.u32(), Decay: r.f64()}
	cells := uint64(t.Width) * uint64(t.Depth)
	if r.err != nil || t.K == 0 || cells == 0 || cells*8 > uint64(len(r.b)) || !(t.Decay > 0 && t.Decay <= 1) {
		return nil, ErrExtensionFormat
	}
	t.Buckets = make([]TopKBucket, cells)
	for i := range t.Buckets {
		t.Buckets[i] = TopKBucket{Fp: r.u32(), Count: r.u32()}
	}
	n := r.count(13)
	if n > uint64(t.K) {
		return nil, ErrExtensionFormat
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		t.Top = append(t.Top, TopKItem{Item: string(r.bytes()), Count: r.u32(), Used: r.u8() != 0})
	}
	if err := r.done(); err != nil {
		return nil, err
	}
	return t, nil
}

func init() {
	RegisterExtension(ExtensionBloom, decodeBloom)
	RegisterExtension(ExtensionCuckoo, decodeCuckoo)
	RegisterExtension(ExtensionCMS, decodeCMS)
	RegisterExtension(ExtensionTopK, decodeTopK)
}

// RLock and RUnlock hold the top-k for reading.
func (t *TopKValue) RLock()   { t.mu.RLock() }
func (t *TopKValue) RUnlock() { t.mu.RUnlock() }
