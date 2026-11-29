package search

import (
	"encoding/binary"
	"math"
	"math/bits"
	"sort"

	"github.com/cachestorm/cachestorm/internal/store"
)

// This file holds what FT.HYBRID needs from the index: its vector
// subquery, run as RediSearch's vector iterators yield their results, and
// the orders of its merger and sorter.

// ID returns the document's id: the order in which its key was last
// indexed.
func (d *Document) ID() int64 { return d.id }

// DocID returns the id SetDocID gave the row.
func (r *Row) DocID() int64 { return r.docID }

// SetScore gives the row the score a sorter by score reads.
func (r *Row) SetScore(f float64) { r.score = f }

// Score returns the row's score.
func (r *Row) Score() float64 { return r.score }

// Detach stops the row falling back to its document's fields: it holds
// only the values set on it.
func (r *Row) Detach() { r.doc = nil }

// Remove drops a row value.
func (r *Row) Remove(name string) {
	for i, n := range r.Names {
		if n == name {
			r.Names = append(r.Names[:i], r.Names[i+1:]...)
			r.Values = append(r.Values[:i], r.Values[i+1:]...)
			delete(r.numv, name)
			return
		}
	}
}

// SortRowsTopStrict is SortRowsTop that reports, as RediSearch 8.10's
// sorter does with an error, whether it compared a number with a string
// that is not one.
func SortRowsTopStrict(rows []*Row, keys []SortKey, keep int) ([]*Row, bool) {
	failed := false
	out := sortRowsTop(rows, keep, func(a, b *sortItem) int {
		for i, k := range keys {
			if i >= 8 {
				break
			}
			ca, cb := a.row.cell(k.Field), b.row.cell(k.Field)
			if !ca.present || !cb.present || ca.null || cb.null || ca.isArr || cb.isArr || ca.num == cb.num {
				continue
			}
			if _, ok := ca.number(); !ok {
				failed = true
			}
			if _, ok := cb.number(); !ok {
				failed = true
			}
		}
		return cmpByFields(a, b, keys)
	})
	return out, failed
}

// SortRowsTopByScore orders rows as RediSearch's sorter by score does:
// the keep best in its min-max heap, higher scores first, ties going to
// the lower document id.
func SortRowsTopByScore(rows []*Row, keep int) []*Row {
	return sortRowsTop(rows, keep, cmpByScore)
}

func cmpByScore(a, b *sortItem) int {
	switch {
	case a.row.score < b.row.score:
		return -1
	case a.row.score > b.row.score:
		return 1
	}
	if a.docID > b.docID {
		return -1
	}
	return 1
}

// HybridCheck reports whether a query has a vector clause and whether a
// node of it has a $weight attribute, which FT.HYBRID refuses.
func HybridCheck(n Node) (vector, weight bool) {
	if n == nil {
		return false, false
	}
	vector, weight = n.typ == qVector, n.weighted
	for _, c := range n.children {
		v, w := HybridCheck(c)
		vector, weight = vector || v, weight || w
	}
	return vector, weight
}

// HybridFilterEmpty reports whether RediSearch's iterators reduce a
// vector subquery's filter to the empty iterator (a numeric range beyond
// the field's values, a tag value no document has), when it makes no
// vector iterator for it.
func (idx *Index) HybridFilterEmpty(st *store.Store, filter Node, opts QueryOptions) bool {
	empty := func(n Node) bool {
		switch {
		case n == nil:
			return true
		case n.typ == qNumeric:
			// A numeric range reads nothing when no value of the field
			// falls between its bounds' hull.
			f := idx.Field(n.field)
			if f == nil {
				return true
			}
			lo, hi, any := math.Inf(1), math.Inf(-1), false
			c := idx.cache(st)
			c.mu.Lock()
			c.syncLocked(idx, st)
			for _, d := range c.docs {
				for _, v := range d.field(f.pos).nums {
					lo, hi, any = min(lo, v), max(hi, v), true
				}
			}
			c.mu.Unlock()
			return !any || hi < n.lo || lo > n.hi
		case n.typ == qToken:
			// A term no stem expanded (a number) whose reader the index
			// cannot open.
			c := idx.cache(st)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.syncLocked(idx, st)
			var mask uint64
			for _, d := range c.terms[n.str] {
				mask |= d.terms[n.str].mask
			}
			return mask&n.mask == 0
		case n.typ == qTag && len(n.children) == 1:
			hits, err := idx.Search(st, n, opts)
			return err == nil && len(hits) == 0
		}
		return false
	}
	return empty(filter)
}

// HybridWildcardFilter reports whether RediSearch's iterators reduce a
// filter to the wildcard iterator, which makes a filtered KNN a plain
// one: "*", or a NOT of a query that matches nothing.
func (idx *Index) HybridWildcardFilter(st *store.Store, n Node, opts QueryOptions) bool {
	switch {
	case n == nil:
		return false
	case n.typ == qWildcard:
		return true
	case n.typ == qNot:
		if len(n.children) == 0 || n.children[0] == nil {
			return true
		}
		hits, err := idx.Search(st, n.children[0], opts)
		return err == nil && len(hits) == 0
	}
	return false
}

// HybridVectorQuery is FT.HYBRID's VSIM clause.
type HybridVectorQuery struct {
	Field  string
	Vector []float64
	// Range is a RANGE query (Radius) rather than KNN (K).
	Range  bool
	K      int
	Radius float64
	// Filter is the FILTER clause's query; Filtered is false without one
	// (or for a lone wildcard), when the vector index is searched alone.
	Filter   Node
	Filtered bool
	// Batches is POLICY BATCHES, with BatchSize (0 for RediSearch's own).
	Batches   bool
	BatchSize int
}

// VectorSpecOf returns a VECTOR field's definition, or nil.
func (idx *Index) VectorSpecOf(name string) *VectorSpec {
	if f := idx.Field(name); f != nil {
		return f.Vector
	}
	return nil
}

// DecodeVector decodes a query blob for a vector field, reporting whether
// its size fits.
func (v *VectorSpec) DecodeVector(blob []byte) ([]float64, bool) {
	return v.decode(blob)
}

// BlobSize is the size a query vector's blob must have.
func (v *VectorSpec) BlobSize() int { return v.blobSize() }

// HybridVector runs the vector subquery and returns its hits in the order
// RediSearch's iterator yields them, each with its distance: a KNN alone
// nearest first, ties by document id; a filtered KNN from its top-k heap,
// as nearest; a range alone nearest first, and a filtered range in
// document id order.
func (idx *Index) HybridVector(st *store.Store, q HybridVectorQuery, opts QueryOptions) ([]Hit, error) {
	if q.Vector == nil {
		return nil, nil
	}
	f := idx.Field(q.Field)
	var cands []Hit
	if q.Filter != nil {
		hits, err := idx.Search(st, q.Filter, opts)
		if err != nil {
			return nil, err
		}
		cands = hits
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Doc.id < cands[j].Doc.id })
	var out []Hit
	for _, h := range cands {
		vec := h.Doc.field(f.pos).vec
		if vec == nil {
			continue
		}
		out = append(out, Hit{Doc: h.Doc, Distance: f.Vector.distance(vec, q.Vector)})
	}
	nearest := func(hs []Hit) {
		sort.SliceStable(hs, func(i, j int) bool {
			a, b := hs[i].Distance, hs[j].Distance
			if a != b && !(math.IsNaN(a) && math.IsNaN(b)) {
				return a < b || math.IsNaN(b)
			}
			return hs[i].Doc.id < hs[j].Doc.id
		})
	}
	if q.Range {
		kept := out[:0]
		for _, h := range out {
			if h.Distance <= q.Radius {
				kept = append(kept, h)
			}
		}
		if !q.Filtered {
			nearest(kept)
		}
		return kept, nil
	}
	if q.K <= 0 {
		return nil, nil
	}
	if !q.Filtered {
		nearest(out)
		if len(out) > q.K {
			out = out[:q.K]
		}
		return out, nil
	}
	if q.Batches {
		all, err := idx.Search(st, newNode(qWildcard), opts)
		if err != nil {
			return nil, err
		}
		var vecs []Hit
		for _, h := range all {
			if vec := h.Doc.field(f.pos).vec; vec != nil {
				vecs = append(vecs, Hit{Doc: h.Doc, Distance: f.Vector.distance(vec, q.Vector)})
			}
		}
		return hybridBatches(vecs, out, q), nil
	}
	v := newVecHeap(q.K)
	for _, h := range out {
		v.offer(h)
	}
	return v.drain(), nil
}

// VectorCount is how many documents hold a vector in a field.
func (idx *Index) VectorCount(st *store.Store, field string) int {
	f := idx.Field(field)
	if f == nil || f.Vector == nil {
		return 0
	}
	return idx.vectorCount(st, f)
}

// vectorCount is how many documents hold a vector in the field.
func (idx *Index) vectorCount(st *store.Store, f *Field) int {
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	n := 0
	for _, d := range c.docs {
		if d.field(f.pos).vec != nil {
			n++
		}
	}
	return n
}

// cmpVecSim is the hybrid iterator's heap order (cmpVecSimResByScore):
// by distance, and a lower id above an equal distance (an equal one
// otherwise, as RediSearch's comparison has it).
func cmpVecSim(a, b *sortItem) int {
	switch {
	case a.row.score < b.row.score:
		return -1
	case a.row.score > b.row.score:
		return 1
	}
	if a.docID < b.docID {
		return 1
	}
	return 0
}

// vecHeap keeps the k nearest results in the hybrid iterator's min-max
// heap, which yields them by popping its minimum.
type vecHeap struct {
	h     *minMaxHeap
	k     int
	upper float64
	hits  map[*sortItem]Hit
}

func newVecHeap(k int) *vecHeap {
	return &vecHeap{h: &minMaxHeap{cmp: cmpVecSim, data: make([]*sortItem, 1, k+1)}, k: k, upper: math.Inf(1), hits: make(map[*sortItem]Hit)}
}

func (v *vecHeap) offer(h Hit) {
	if math.IsNaN(h.Distance) || (v.h.count() >= v.k && !(h.Distance < v.upper)) {
		return
	}
	item := &sortItem{row: &Row{score: h.Distance}, docID: h.Doc.id}
	v.hits[item] = h
	if v.h.count() < v.k {
		v.h.insert(item)
	} else {
		delete(v.hits, v.h.exchangeMax(item))
	}
	v.upper = v.h.peekMax().row.score
}

func (v *vecHeap) drain() []Hit {
	out := make([]Hit, 0, v.h.count())
	for v.h.count() > 0 {
		out = append(out, v.hits[v.h.popMin()])
	}
	return out
}

func (h *minMaxHeap) peekMax() *sortItem {
	switch n := h.count(); {
	case n > 2:
		if h.gt(2, 3) {
			return h.data[2]
		}
		return h.data[3]
	case n == 2:
		return h.data[2]
	}
	return h.data[1]
}

func (h *minMaxHeap) exchangeMax(v *sortItem) *sortItem {
	switch n := h.count(); {
	case n > 2:
		idx := 2
		if h.lt(2, 3) {
			idx = 3
		}
		old := h.data[idx]
		h.data[idx] = v
		if h.lt(idx, 1) {
			h.swap(idx, 1)
		}
		h.trickleDownMax(idx)
		return old
	case n == 2:
		old := h.data[2]
		h.data[2] = v
		if h.lt(2, 1) {
			h.swap(2, 1)
		}
		return old
	}
	old := h.data[1]
	h.data[1] = v
	return old
}

func (h *minMaxHeap) popMin() *sortItem {
	n := h.count()
	d := h.data[1]
	if n > 1 {
		h.data[1] = h.data[n]
		h.data = h.data[:n]
		h.trickleDownMin(1)
		return d
	}
	h.data = h.data[:1]
	return d
}

// topK keeps the k nearest of the hits as RediSearch 8.10's top-k heap
// does (by distance, then document id; a distance that is not a number
// is not scored) and returns them nearest first.
func topK(hits []Hit, k int) []Hit {
	out := make([]Hit, 0, len(hits))
	for _, h := range hits {
		if !math.IsNaN(h.Distance) {
			out = append(out, h)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Distance != out[j].Distance {
			return out[i].Distance < out[j].Distance
		}
		return out[i].Doc.id < out[j].Doc.id
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}

// hybridBatches is the forced batches search: the vector index yields
// batches of its nearest vectors, and those the filter matches go to the
// heap until it holds k, a batch at a time.
func hybridBatches(vecs, cands []Hit, q HybridVectorQuery) []Hit {
	indexSize := len(vecs)
	match := make(map[*Document]bool, len(cands))
	for _, h := range cands {
		match[h.Doc] = true
	}
	all := topK(vecs, len(vecs))
	v := newVecHeap(q.K)
	left := q.K
	estimate := max(min(len(cands), indexSize), 1)
	for len(all) > 0 {
		size := q.BatchSize
		if size == 0 {
			size = left*indexSize/estimate + 1
		}
		batch := append([]Hit(nil), all[:min(size, len(all))]...)
		all = all[len(batch):]
		sort.Slice(batch, func(i, j int) bool { return batch[i].Doc.id < batch[j].Doc.id })
		before := left
		for _, h := range batch {
			if match[h.Doc] {
				v.offer(h)
			}
		}
		held := v.h.count()
		left = q.K - held
		if held >= q.K {
			break
		}
		if q.BatchSize == 0 {
			found := held - (q.K - before)
			cur := int(float64(found) / float64(before) * float64(indexSize))
			estimate = min((estimate+cur)/2, estimate)
		}
	}
	return v.drain()
}

// HybridOrder returns keys in the order RediSearch's hybrid merger yields
// them: its hash table's, a dict sized for size entries hashing the keys
// with SipHash-1-2 under a zero seed, each bucket's newest key first.
func HybridOrder(keys []string, size int) []string {
	n := uint64(4)
	for n < uint64(size) {
		n *= 2
	}
	type entry struct {
		key    string
		bucket uint64
		seq    int
	}
	es := make([]entry, len(keys))
	for i, k := range keys {
		es[i] = entry{k, sipHash12([]byte(cString(k))) & (n - 1), i}
	}
	sort.Slice(es, func(i, j int) bool {
		if es[i].bucket != es[j].bucket {
			return es[i].bucket < es[j].bucket
		}
		return es[i].seq > es[j].seq
	})
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.key
	}
	return out
}

func sipHash12(data []byte) uint64 {
	v0 := uint64(0x736f6d6570736575)
	v1 := uint64(0x646f72616e646f6d)
	v2 := uint64(0x6c7967656e657261)
	v3 := uint64(0x7465646279746573)
	round := func() {
		v0 += v1
		v1 = bits.RotateLeft64(v1, 13)
		v1 ^= v0
		v0 = bits.RotateLeft64(v0, 32)
		v2 += v3
		v3 = bits.RotateLeft64(v3, 16)
		v3 ^= v2
		v0 += v3
		v3 = bits.RotateLeft64(v3, 21)
		v3 ^= v0
		v2 += v1
		v1 = bits.RotateLeft64(v1, 17)
		v1 ^= v2
		v2 = bits.RotateLeft64(v2, 32)
	}
	n := len(data)
	end := n - n%8
	for i := 0; i < end; i += 8 {
		m := binary.LittleEndian.Uint64(data[i:])
		v3 ^= m
		round()
		v0 ^= m
	}
	b := uint64(n) << 56
	for i := n - 1; i >= end; i-- {
		b |= uint64(data[i]) << (8 * uint(i-end))
	}
	v3 ^= b
	round()
	v0 ^= b
	v2 ^= 0xff
	round()
	round()
	return v0 ^ v1 ^ v2 ^ v3
}
