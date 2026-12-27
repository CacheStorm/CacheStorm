package search

import (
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

// SortRowsTopByScore returns the keep rows of the highest scores, the highest
// first, ties going to the lower document id.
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

// HybridFilterEmpty reports whether RediSearch 8.12 evaluates a vector
// subquery's filter to no iterator at all (a term without an inverted
// index, a numeric range beyond the field's values, a tag value no
// document has), when it makes no vector iterator for it. A query of
// stopwords alone is the null iterator, which is one.
func (idx *Index) HybridFilterEmpty(st *store.Store, filter Node, opts QueryOptions) bool {
	var empty func(n Node) bool
	empty = func(n Node) bool {
		switch {
		case n == nil:
			return false
		case n.typ == qPhrase && len(n.children) == 1:
			// A phrase of one term is that term.
			return empty(n.children[0])
		case n.typ == qNumeric:
			// A numeric range reads nothing when no value of the field
			// falls between its bounds' hull.
			f := idx.Field(n.field)
			if f == nil {
				return true
			}
			c := idx.cache(st)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.syncLocked(idx, st)
			lo, hi, any := c.values[f.pos].bounds()
			return !any || hi < n.lo || lo > n.hi
		case n.typ == qToken:
			// A term no stem expanded (a number) whose reader the index
			// cannot open.
			c := idx.cache(st)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.syncLocked(idx, st)
			var mask uint64
			if p := c.terms[n.str]; p != nil {
				for i, d := range p.docs {
					mask |= d.terms.list[p.spots[i].at].mask
				}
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
