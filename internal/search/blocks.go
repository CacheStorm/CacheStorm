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

// tagKey names the list of a value of the TAG field at a place in the schema.
type tagKey struct {
	field int
	value string
}

// blockCount holds the lists of an index's TAG values, and those of terms no
// document has any more. The other terms' are with their postings.
type blockCount struct {
	tags map[tagKey]blockList
	left map[string]blockList
}

// blockTotal is how many blocks there are.
func (c *docCache) blockTotal() int {
	n := 0
	for _, p := range c.terms {
		n += len(p.blocks)
	}
	for _, list := range c.blocks.tags {
		n += len(list)
	}
	for _, list := range c.blocks.left {
		n += len(list)
	}
	return n
}

// eachTag calls visit with every tag a document has, once each.
func eachTag(idx *Index, d *Document, visit func(key tagKey)) {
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
			visit(tagKey{i, value})
		}
	}
}

// add files a document, whose id is above those there are, in a list whose
// blocks take room of them.
func (list blockList) add(id int64, room int) blockList {
	if n := len(list); n > 0 && list[n-1].holds < room {
		list[n-1].holds++
		list[n-1].upTo = id
		return list
	}
	return append(list, block{upTo: id, holds: 1})
}

// remove takes out a document that was filed.
func (list blockList) remove(id int64) blockList {
	at := sort.Search(len(list), func(i int) bool { return list[i].upTo >= id })
	if at == len(list) {
		return list
	}
	if list[at].holds--; list[at].holds > 0 {
		return list
	}
	return slices.Delete(list, at, at+1)
}

// add files a document of the cache in the lists it is in.
func (c *docCache) addBlocks(idx *Index, d *Document) {
	for i := range d.terms.list {
		p := c.list.at(d.terms.list[i].in)
		p.blocks = p.blocks.add(d.id, termsPerBlock)
	}
	eachTag(idx, d, func(key tagKey) { c.blocks.tags[key] = c.blocks.tags[key].add(d.id, tagsPerBlock) })
}

// remove takes out a document that was filed.
func (c *docCache) removeBlocks(idx *Index, d *Document) {
	for i := range d.terms.list {
		p := c.list.at(d.terms.list[i].in)
		p.blocks = p.blocks.remove(d.id)
	}
	eachTag(idx, d, func(key tagKey) {
		if list := c.blocks.tags[key].remove(d.id); len(list) > 0 {
			c.blocks.tags[key] = list
		} else {
			delete(c.blocks.tags, key)
		}
	})
}
