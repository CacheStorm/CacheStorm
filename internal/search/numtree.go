package search

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
)

// This file ports RediSearch 8.12's numeric range tree (the Rust
// numeric_range_tree crate): a NUMERIC field's values in ranges that split
// at their median as they gain distinct values, which its queries read one
// iterator per range and FT.INFO counts the blocks of.

// nrHLL is the tree's HyperLogLog: 6 bits of index (64 registers) over a
// 32-bit WyHash of a value.
type nrHLL [64]uint8

const (
	wyP0 = 0xa0761d6478bd642f
	wyP1 = 0xe7037ed1a0b428db
	wyP5 = 0xeb44accab455d165
)

func wymum(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

// wyWrite8 is the wyhash crate's Hasher::write of 8 bytes.
func wyWrite8(seed, word uint64) uint64 {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], word)
	swapped := uint64(binary.LittleEndian.Uint32(b[:4]))<<32 | uint64(binary.LittleEndian.Uint32(b[4:]))
	return wymum(seed^wyP0, swapped^wyP1)
}

// nrHash is what the tree's HyperLogLog hashes a value to: Rust's Hash of
// its bytes (an 8-byte array: its length, then the bytes) into a WyHash
// seeded 0, cut to 32 bits.
func nrHash(v float64) uint32 {
	h := wyWrite8(wyWrite8(0, 8), math.Float64bits(v))
	return uint32(wymum(h, 16^wyP5))
}

func (h *nrHLL) add(v float64) {
	hash := nrHash(v)
	rank := uint8(min(bits.TrailingZeros32(hash), 26)) + 1
	if i := hash >> 26; rank > h[i] {
		h[i] = rank
	}
}

func (h *nrHLL) count() int {
	sum, zeros := 0.0, 0
	for _, r := range h {
		sum += 1 / float64(uint32(1)<<r)
		if r == 0 {
			zeros++
		}
	}
	est := 0.709 * 64 * 64 / sum
	if est <= 2.5*64 {
		if zeros > 0 {
			est = 64 * math.Log(64/float64(zeros))
		}
	} else if est > 4294967296.0/30 {
		est = -4294967296.0 * math.Log(1-est/4294967296.0)
	}
	return int(est)
}

// nrEntry is a document's value in a range's inverted index.
type nrEntry struct {
	doc int64
	val float64
}

// nrBlockEntries is how many entries a numeric inverted index block takes
// before the next document opens a new one.
const nrBlockEntries = 100

// nrRange is a range: its values' bounds and cardinality estimate, and an
// inverted index of its entries in blocks.
type nrRange struct {
	min, max float64
	hll      nrHLL
	entries  []nrEntry
	blocks   []int
	// docs counts the documents the index holds, as RediSearch counts
	// them.
	docs int
}

func newNRRange() *nrRange {
	return &nrRange{min: math.Inf(1), max: math.Inf(-1)}
}

// addEntry adds an entry to the inverted index: a document's further
// values go to the block its first went to.
func (r *nrRange) addEntry(e nrEntry) {
	same := len(r.entries) > 0 && r.entries[len(r.entries)-1].doc == e.doc
	if len(r.blocks) == 0 || !same && r.blocks[len(r.blocks)-1] >= nrBlockEntries {
		r.blocks = append(r.blocks, 0)
	}
	r.entries = append(r.entries, e)
	r.blocks[len(r.blocks)-1]++
	if !same {
		r.docs++
	}
}

func (r *nrRange) add(doc int64, v float64, cardinality bool) {
	if cardinality {
		r.hll.add(v)
	}
	r.min, r.max = min(r.min, v), max(r.max, v)
	r.addEntry(nrEntry{doc, v})
}

// nrNode is a leaf (with a range) or an internal node (split value,
// children, and a range kept only up to search-_numeric-ranges-parents
// levels above the leaves).
type nrNode struct {
	leaf        bool
	split       float64
	depth       int
	left, right *nrNode
	rng         *nrRange
}

// nrTree is a NUMERIC field's range tree.
type nrTree struct {
	root    *nrNode
	lastDoc int64
	started bool
}

func newNRTree() *nrTree {
	return &nrTree{root: &nrNode{leaf: true, rng: newNRRange()}}
}

const (
	nrMinCardinality = 16
	nrMaxCardinality = 2500
	nrMaxRangeSize   = 10000
	nrMaxImbalance   = 2
)

// nrSplitCardinality is the cardinality at which a leaf at depth splits:
// 16, growing 4 times a level, 2500 from depth 4 on.
func nrSplitCardinality(depth int) int {
	if depth > 3 {
		return nrMaxCardinality
	}
	return nrMinCardinality << (2 * depth)
}

// add files a document's value, documents in id order (a document's
// further values when multi is set), keeping internal ranges up to
// parents levels.
func (t *nrTree) add(doc int64, v float64, multi bool, parents int) {
	if t.started && (doc < t.lastDoc || doc == t.lastDoc && !multi) {
		return
	}
	t.started, t.lastDoc = true, doc
	if v == 0 {
		// The inverted index writes -0 as the integer 0.
		v = 0
	}
	t.root.add(doc, v, 0, parents)
}

// add adds below n and reports whether the tree's shape changed.
func (n *nrNode) add(doc int64, v float64, depth, parents int) bool {
	if !n.leaf {
		child := n.right
		if v < n.split {
			child = n.left
		}
		changed := child.add(doc, v, depth+1, parents)
		if n.rng != nil {
			n.rng.add(doc, v, false)
		}
		if changed {
			n.depth = n.balance()
			if n.depth > parents {
				n.rng = nil
			}
		}
		return changed
	}
	n.rng.add(doc, v, true)
	card := n.rng.hll.count()
	if card >= nrSplitCardinality(depth) || len(n.rng.entries) > nrMaxRangeSize && card > 1 {
		n.splitLeaf()
		if n.depth > parents {
			n.rng = nil
		}
		return true
	}
	return false
}

// splitLeaf splits a leaf at its values' median (just above it when that
// is the least value) into two leaves that take its entries, keeping its
// range on the new internal node.
func (n *nrNode) splitLeaf() {
	parent := n.rng
	split := parent.median()
	if split == parent.min {
		split = math.Nextafter(split, math.Inf(1))
	}
	left := &nrNode{leaf: true, rng: newNRRange()}
	right := &nrNode{leaf: true, rng: newNRRange()}
	for _, e := range parent.entries {
		if e.val < split {
			left.rng.add(e.doc, e.val, true)
		} else {
			right.rng.add(e.doc, e.val, true)
		}
	}
	*n = nrNode{split: split, depth: 1, left: left, right: right, rng: parent}
}

// nrTotalCmp orders as Rust's f64::total_cmp.
func nrTotalCmp(a, b float64) int {
	key := func(f float64) int64 {
		x := int64(math.Float64bits(f))
		return x ^ int64(uint64(x>>63)>>1)
	}
	ka, kb := key(a), key(b)
	switch {
	case ka < kb:
		return -1
	case ka > kb:
		return 1
	}
	return 0
}

func (r *nrRange) median() float64 {
	if len(r.entries) == 0 {
		return 0
	}
	vals := make([]float64, len(r.entries))
	for i, e := range r.entries {
		vals[i] = e.val
	}
	slices.SortFunc(vals, nrTotalCmp)
	return vals[len(vals)/2]
}

// balance rotates n when one side is more than two levels deeper than the
// other, and returns n's depth. A rotation drops the two nodes' ranges.
func (n *nrNode) balance() int {
	if n.leaf {
		return 0
	}
	l, r := n.left.depth, n.right.depth
	switch {
	case r > l+nrMaxImbalance && !n.right.leaf:
		n.rotateLeft()
	case l > r+nrMaxImbalance && !n.left.leaf:
		n.rotateRight()
	default:
		return max(l, r) + 1
	}
	return n.depth
}

func (n *nrNode) rotateLeft() {
	r := n.right
	x, y, z := n.left, r.left, r.right
	demoted := nrNode{split: n.split, left: x, right: y, depth: max(x.depth, y.depth) + 1}
	promoted := r.split
	*r = demoted
	*n = nrNode{split: promoted, left: r, right: z, depth: max(r.depth, z.depth) + 1}
}

func (n *nrNode) rotateRight() {
	l := n.left
	x, y, z := l.left, l.right, n.right
	demoted := nrNode{split: n.split, left: y, right: z, depth: max(y.depth, z.depth) + 1}
	promoted := l.split
	*l = demoted
	*n = nrNode{split: promoted, left: x, right: l, depth: max(x.depth, l.depth) + 1}
}

// find lists the ranges a query of [lo, hi] reads, lowest first: a range
// the bounds hold whole, else the leaves under it that overlap them.
func (t *nrTree) find(lo, hi float64) []*nrRange {
	var out []*nrRange
	var walk func(n *nrNode)
	walk = func(n *nrNode) {
		if r := n.rng; r != nil {
			if r.docs == 0 {
				return
			}
			if r.min >= lo && r.max <= hi {
				out = append(out, r)
				return
			}
			if lo > r.max || hi < r.min {
				return
			}
		}
		if n.leaf {
			out = append(out, n.rng)
			return
		}
		if lo <= n.split {
			walk(n.left)
		}
		if hi >= n.split {
			walk(n.right)
		}
	}
	walk(t.root)
	return out
}

// gc is the fork GC run after a write took document doc away: its
// entries (filed under vals) are dropped, each range that lost some has
// its blocks rewritten and its cardinality and bounds taken again from what
// is left, and when half the leaves are empty they are trimmed away. Only
// the ranges on the values' paths can hold its entries.
func (t *nrTree) gc(doc int64, vals []float64) {
	dead := func(d int64) bool { return d == doc }
	seen := make(map[*nrRange]bool)
	collected := false
	for _, v := range vals {
		for n := t.root; n != nil; {
			if r := n.rng; r != nil && !seen[r] {
				seen[r] = true
				collected = r.collect(dead) || collected
			}
			switch {
			case n.leaf:
				n = nil
			case v < n.split:
				n = n.left
			default:
				n = n.right
			}
		}
	}
	if !collected {
		return
	}
	leaves, empty := 0, 0
	var count func(n *nrNode)
	count = func(n *nrNode) {
		if n.leaf {
			leaves++
			if n.rng.docs == 0 {
				empty++
			}
			return
		}
		count(n.left)
		count(n.right)
	}
	count(t.root)
	if empty*2 >= leaves {
		changed := false
		t.root.trimEmpty(&changed)
	}
}

// collect drops r's dead entries block by block and reports whether any
// went.
func (r *nrRange) collect(dead func(int64) bool) bool {
	changed := false
	for _, e := range r.entries {
		if dead(e.doc) {
			changed = true
			break
		}
	}
	if !changed {
		return false
	}
	old, oldBlocks := r.entries, r.blocks
	r.entries, r.blocks = make([]nrEntry, 0, len(old)), nil
	r.hll = nrHLL{}
	r.min, r.max = math.Inf(1), math.Inf(-1)
	pos := 0
	for _, n := range oldBlocks {
		block := old[pos : pos+n]
		pos += n
		blockDead := false
		for _, e := range block {
			blockDead = blockDead || dead(e.doc)
		}
		if !blockDead {
			r.entries = append(r.entries, block...)
			r.blocks = append(r.blocks, n)
		} else {
			// The block is written again from its survivors, in blocks
			// of their own.
			var read, written int
			var tmp nrRange
			for i, e := range block {
				first := i == 0 || block[i-1].doc != e.doc
				if first {
					read++
				}
				if dead(e.doc) {
					continue
				}
				if first {
					written++
				}
				tmp.addEntry(e)
			}
			r.docs -= read - written
			r.entries = append(r.entries, tmp.entries...)
			r.blocks = append(r.blocks, tmp.blocks...)
		}
	}
	for _, e := range r.entries {
		r.hll.add(e.val)
		r.min, r.max = min(r.min, e.val), max(r.max, e.val)
	}
	return true
}

// trimEmpty is remove_empty_children: it reports whether n's subtree holds
// no document, replaces an internal node with its child when the other
// is empty (unless the node keeps a range with documents), and balances
// the nodes above once anything changed.
func (n *nrNode) trimEmpty(changed *bool) bool {
	if n.leaf {
		return n.rng.docs == 0
	}
	rightEmpty := n.right.trimEmpty(changed)
	leftEmpty := n.left.trimEmpty(changed)
	if !rightEmpty && !leftEmpty {
		if *changed {
			n.depth = n.balance()
		}
		return false
	}
	if n.rng != nil && n.rng.docs != 0 {
		return false
	}
	*changed = true
	if rightEmpty {
		*n = *n.left
	} else {
		*n = *n.right
	}
	return rightEmpty && leftEmpty
}

// stats counts the tree's entries and blocks.
func (t *nrTree) stats() (records, blocks int) {
	var walk func(n *nrNode)
	walk = func(n *nrNode) {
		if n.rng != nil {
			records += len(n.rng.entries)
			blocks += len(n.rng.blocks)
		}
		if !n.leaf {
			walk(n.left)
			walk(n.right)
		}
	}
	walk(t.root)
	return records, blocks
}
