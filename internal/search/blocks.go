package search

import (
	"slices"
	"sort"
)

// FT.INFO counts the blocks an index's terms and TAG values take. A list of
// documents fills its last block and then starts another. A document that
// leaves the list leaves its place empty: the others stay in their blocks,
// and a block goes with its last document.
const (
	termsPerBlock = 100
	tagsPerBlock  = 1000
)

// block is a run of a list's documents: how many it holds, none with an id
// above upTo.
type block struct {
	upTo  int64
	holds int
}

// blockList are the blocks of a term or a TAG value, by document id.
type blockList []block

// blockKey names a list: a term, or a value of the TAG field at a place in
// the schema.
type blockKey struct {
	field int
	value string
}

// termField is the field of a term's list, which every TEXT field shares.
const termField = -1

// blockCount holds the lists of an index.
type blockCount map[blockKey]blockList

// total is how many blocks there are.
func (c blockCount) total() int {
	n := 0
	for _, list := range c {
		n += len(list)
	}
	return n
}

// eachList calls visit with every list a document is in, once each, and with
// how many documents a block of it takes.
func eachList(idx *Index, d *Document, visit func(key blockKey, room int)) {
	for i := range d.terms.list {
		visit(blockKey{termField, d.terms.list[i].term}, termsPerBlock)
	}
	for i := range idx.Fields {
		if idx.Fields[i].Type != FieldTag {
			continue
		}
		values := d.field(i).strs
		if len(values) > 1 {
			// A list value may name a tag twice.
			values = slices.Compact(slices.Sorted(slices.Values(values)))
		}
		for _, value := range values {
			visit(blockKey{i, value}, tagsPerBlock)
		}
	}
}

// add files a document, whose id is above those there are.
func (c blockCount) add(idx *Index, d *Document) {
	eachList(idx, d, func(key blockKey, room int) {
		list := c[key]
		if n := len(list); n > 0 && list[n-1].holds < room {
			list[n-1].holds++
			list[n-1].upTo = d.id
			return
		}
		c[key] = append(list, block{upTo: d.id, holds: 1})
	})
}

// remove takes out a document that was filed.
func (c blockCount) remove(idx *Index, d *Document) {
	eachList(idx, d, func(key blockKey, _ int) {
		list := c[key]
		at := sort.Search(len(list), func(i int) bool { return list[i].upTo >= d.id })
		if at == len(list) {
			return
		}
		if list[at].holds--; list[at].holds > 0 {
			return
		}
		if list = slices.Delete(list, at, at+1); len(list) == 0 {
			delete(c, key)
			return
		}
		c[key] = list
	})
}
