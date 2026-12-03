package search

import (
	"slices"
	"sort"
)

// RediSearch 8.12 keeps an inverted index (a term's, a tag value's) in
// blocks: a document goes to the last block until it holds a block's
// worth of entries, then opens a new one, and the garbage collector
// rewrites a block that lost documents from its survivors, in place, or
// drops it when none survive. FT.INFO counts the blocks.
const (
	termBlockEntries = 100
	tagBlockEntries  = 1000
)

// ivBlock is a block: the highest document id it was given and how many
// entries it holds.
type ivBlock struct {
	last int64
	n    int32
}

// ivBlocks are an inverted index's blocks, in document id order.
type ivBlocks []ivBlock

// add files document id, higher than any the blocks hold.
func (b ivBlocks) add(id int64, size int32) ivBlocks {
	if len(b) == 0 || b[len(b)-1].n >= size {
		return append(b, ivBlock{last: id, n: 1})
	}
	l := &b[len(b)-1]
	l.n++
	l.last = id
	return b
}

// drop takes document id out of its block, the garbage collector's way.
// A block keeps the id it was last given: the ids it holds stay above
// the block's before it and at or below its own.
func (b ivBlocks) drop(id int64) ivBlocks {
	i := sort.Search(len(b), func(i int) bool { return b[i].last >= id })
	if i == len(b) {
		return b
	}
	if b[i].n--; b[i].n > 0 {
		return b
	}
	return slices.Delete(b, i, i+1)
}

// blocksAdd files d's terms and tag values in their inverted indexes'
// blocks.
func (c *docCache) blocksAdd(idx *Index, d *Document) {
	for t := range d.terms {
		c.termBlocks[t] = c.termBlocks[t].add(d.id, termBlockEntries)
	}
	c.eachTag(idx, d, func(m map[string]ivBlocks, t string) {
		m[t] = m[t].add(d.id, tagBlockEntries)
	})
}

// blocksGC takes a deleted document out of its inverted indexes' blocks.
func (c *docCache) blocksGC(idx *Index, d *Document) {
	for t := range d.terms {
		if b := c.termBlocks[t].drop(d.id); len(b) > 0 {
			c.termBlocks[t] = b
		} else {
			delete(c.termBlocks, t)
		}
	}
	c.eachTag(idx, d, func(m map[string]ivBlocks, t string) {
		if b := m[t].drop(d.id); len(b) > 0 {
			m[t] = b
		} else {
			delete(m, t)
		}
	})
}

// eachTag calls fn with each distinct tag value of d's TAG fields and the
// blocks of the field's values.
func (c *docCache) eachTag(idx *Index, d *Document, fn func(map[string]ivBlocks, string)) {
	for i := range idx.Fields {
		if idx.Fields[i].Type != FieldTag {
			continue
		}
		strs := d.field(i).strs
		if len(strs) == 0 {
			continue
		}
		m := c.tagBlocks[i]
		if m == nil {
			m = make(map[string]ivBlocks)
			c.tagBlocks[i] = m
		}
		var seen map[string]bool
		if len(strs) > 16 {
			seen = make(map[string]bool, len(strs))
		}
		for j, t := range strs {
			switch {
			case seen != nil && seen[t], seen == nil && slices.Contains(strs[:j], t):
				continue
			case seen != nil:
				seen[t] = true
			}
			fn(m, t)
		}
	}
}
