// Package sparsearray holds strings at uint64 indexes, for arrays whose
// indexes may be a filled run, a scatter or anything between.
//
// It is a trie over the index's bits, six at a time. A node keeps a 64-bit
// map of the slots in use and packs only those, so a gap costs one bit, and a
// level where every index agrees is left out, so a lone element needs one
// node however large its index. Slots are in index order, which makes scans
// and range deletes a walk over the elements they touch.
package sparsearray

import (
	"math"
	"math/bits"
)

const (
	// SliceSizeDefault is the window Info groups elements by.
	SliceSizeDefault = 4096
	// InsertIdxNone marks an array nothing was inserted into yet.
	InsertIdxNone = math.MaxUint64

	fanBits    = 6
	fanMask    = 1<<fanBits - 1
	nodeBytes  = 64
	kidBytes   = 8
	valueBytes = 16
)

// node covers the 64<<shift indexes from base on. Its key is base with shift
// in the low six bits, which are always zero in a base. A leaf (shift 0) has
// vals, one per bit set in used; a branch has kids, always two or more.
type node struct {
	key  uint64
	used uint64
	kids []*node
	vals []string
}

func (n *node) shift() uint64 { return n.key & fanMask }
func (n *node) base() uint64  { return n.key &^ fanMask }
func (n *node) last() uint64  { return n.base() | span(n.shift()) }

func (n *node) covers(idx uint64) bool {
	return (idx^n.key)>>n.shift()>>fanBits == 0
}

// slot returns idx's bit in used and its position among the packed slots.
func (n *node) slot(idx uint64) (bit uint64, pos int) {
	bit = 1 << (idx >> n.shift() & fanMask)
	return bit, bits.OnesCount64(n.used & (bit - 1))
}

func (n *node) footprint() int64 {
	return nodeBytes + int64(cap(n.kids))*kidBytes + int64(cap(n.vals))*valueBytes
}

// span is the offset of the last index a node of this shift covers.
func span(shift uint64) uint64 { return 1<<(shift+fanBits) - 1 }

func insertAt[T any](s []T, pos int, v T) []T {
	s = append(s, v)
	if pos < len(s)-1 {
		copy(s[pos+1:], s[pos:])
		s[pos] = v
	}
	return s
}

// removeAt drops s[pos], and moves s to a smaller backing array once three
// quarters of it are unused.
func removeAt[T any](s []T, pos int) []T {
	copy(s[pos:], s[pos+1:])
	clear(s[len(s)-1:])
	return trim(s[:len(s)-1])
}

func trim[T any](s []T) []T {
	if cap(s) < 8 || len(s)*4 > cap(s) {
		return s
	}
	return append(make([]T, 0, len(s)*2), s...)
}

// Array is a sparse array of strings. The largest index is MaxUint64-1. It is
// not safe for concurrent use, except for reads alone.
type Array struct {
	// InsertIdx is the caller's insert cursor; Dup copies it.
	InsertIdx uint64

	root      *node
	recent    *node
	count     uint64
	bytes     int64
	sliceSize uint32
}

// New returns an empty array. sliceSize, a power of two no smaller than 64, is
// only the window Info reports by; 0 selects SliceSizeDefault.
func New(sliceSize uint32) *Array {
	if sliceSize == 0 {
		sliceSize = SliceSizeDefault
	}
	return &Array{InsertIdx: InsertIdxNone, sliceSize: sliceSize}
}

// Count returns the number of elements.
func (a *Array) Count() uint64 { return a.count }

// SizeOf returns the approximate memory use in bytes.
func (a *Array) SizeOf() int64 { return 64 + a.bytes }

// Len returns the highest index in use plus one, or 0 for an empty array.
func (a *Array) Len() uint64 {
	n := a.root
	if n == nil {
		return 0
	}
	for n.shift() != 0 {
		n = n.kids[len(n.kids)-1]
	}
	return n.base() + uint64(bits.Len64(n.used))
}

// Get returns the value at idx and whether there is one.
func (a *Array) Get(idx uint64) (string, bool) {
	for n := a.root; n != nil && n.covers(idx); {
		bit, pos := n.slot(idx)
		if n.used&bit == 0 {
			break
		}
		if n.shift() == 0 {
			return n.vals[pos], true
		}
		n = n.kids[pos]
	}
	return "", false
}

// Set stores v at idx, which must not be MaxUint64.
func (a *Array) Set(idx uint64, v string) {
	if idx == math.MaxUint64 {
		panic("sparsearray: index out of range")
	}
	leaf := a.recent
	if leaf == nil || !leaf.covers(idx) {
		leaf = a.leafFor(idx)
		a.recent = leaf
	}
	bit, pos := leaf.slot(idx)
	a.bytes += int64(len(v))
	if leaf.used&bit != 0 {
		a.bytes -= int64(len(leaf.vals[pos]))
		leaf.vals[pos] = v
		return
	}
	a.bytes -= leaf.footprint()
	leaf.vals = insertAt(leaf.vals, pos, v)
	leaf.used |= bit
	a.bytes += leaf.footprint()
	a.count++
}

// leafFor returns the leaf covering idx, adding it if there is none. The
// caller puts an element in it.
func (a *Array) leafFor(idx uint64) *node {
	link := &a.root
	for *link != nil {
		n := *link
		if !n.covers(idx) {
			leaf := a.newLeaf(idx)
			*link = a.join(n, leaf)
			return leaf
		}
		if n.shift() == 0 {
			return n
		}
		bit, pos := n.slot(idx)
		if n.used&bit == 0 {
			leaf := a.newLeaf(idx)
			a.bytes -= n.footprint()
			n.kids = insertAt(n.kids, pos, leaf)
			n.used |= bit
			a.bytes += n.footprint()
			return leaf
		}
		link = &n.kids[pos]
	}
	*link = a.newLeaf(idx)
	return *link
}

func (a *Array) newLeaf(idx uint64) *node {
	n := &node{key: idx &^ fanMask}
	a.bytes += n.footprint()
	return n
}

// join returns a branch over two nodes neither of which covers the other, at
// the lowest level that tells them apart.
func (a *Array) join(x, y *node) *node {
	if x.key > y.key {
		x, y = y, x
	}
	top := uint64(bits.Len64(x.base()^y.base()) - 1)
	shift := top / fanBits * fanBits
	n := &node{key: x.base()&^span(shift) | shift, kids: []*node{x, y}}
	xb, _ := n.slot(x.base())
	yb, _ := n.slot(y.base())
	n.used = xb | yb
	a.bytes += n.footprint()
	return n
}

// Del removes the element at idx and reports whether there was one.
func (a *Array) Del(idx uint64) bool {
	var parent *node
	var parentLink *(*node)
	link := &a.root
	for *link != nil && (*link).covers(idx) {
		n := *link
		bit, pos := n.slot(idx)
		if n.used&bit == 0 {
			return false
		}
		if n.shift() != 0 {
			parent, parentLink = n, link
			link = &n.kids[pos]
			continue
		}
		a.count--
		a.bytes -= int64(len(n.vals[pos])) + n.footprint()
		if n.used == bit {
			a.recent = nil
			if parent == nil {
				a.root = nil
			} else {
				*parentLink = a.dropKid(parent, idx)
			}
			return true
		}
		n.vals = removeAt(n.vals, pos)
		n.used &^= bit
		a.bytes += n.footprint()
		return true
	}
	return false
}

// dropKid takes the kid holding idx out of a branch and returns what stands in
// the branch's place: itself, or the only kid it has left.
func (a *Array) dropKid(n *node, idx uint64) *node {
	bit, pos := n.slot(idx)
	a.bytes -= n.footprint()
	if len(n.kids) == 2 {
		return n.kids[1-pos]
	}
	n.kids = removeAt(n.kids, pos)
	n.used &^= bit
	a.bytes += n.footprint()
	return n
}

// DeleteRange removes the elements in [lo, hi] and returns how many there
// were.
func (a *Array) DeleteRange(lo, hi uint64) uint64 {
	if a.root == nil || lo > hi {
		return 0
	}
	before := a.count
	a.recent = nil
	a.root = a.prune(a.root, lo, hi)
	return before - a.count
}

// Truncate removes the elements at limit and above.
func (a *Array) Truncate(limit uint64) { a.DeleteRange(limit, math.MaxUint64) }

// prune removes [lo, hi] from n's subtree and returns what is left of it.
func (a *Array) prune(n *node, lo, hi uint64) *node {
	if n.base() > hi || n.last() < lo {
		return n
	}
	a.bytes -= n.footprint()
	keep, used := 0, uint64(0)
	left := n.used
	if n.shift() == 0 {
		for i, v := range n.vals {
			bit := left & -left
			left ^= bit
			if idx := n.base() + uint64(bits.TrailingZeros64(bit)); idx >= lo && idx <= hi {
				a.count--
				a.bytes -= int64(len(v))
				continue
			}
			n.vals[keep] = n.vals[i]
			keep++
			used |= bit
		}
		clear(n.vals[keep:])
		n.vals = n.vals[:keep]
	} else {
		for _, kid := range n.kids {
			bit := left & -left
			left ^= bit
			if kid = a.prune(kid, lo, hi); kid != nil {
				n.kids[keep] = kid
				keep++
				used |= bit
			}
		}
		clear(n.kids[keep:])
		n.kids = n.kids[:keep]
		if keep == 1 {
			return n.kids[0]
		}
	}
	if keep == 0 {
		return nil
	}
	n.used = used
	n.vals, n.kids = trim(n.vals), trim(n.kids)
	a.bytes += n.footprint()
	return n
}

// Scan calls fn for the elements between start and end, both included, from
// start towards end, until fn returns false. fn must not change the array.
func (a *Array) Scan(start, end uint64, fn func(idx uint64, v string) bool) {
	switch {
	case a.root == nil:
	case start <= end:
		ascend(a.root, start, end, fn)
	default:
		descend(a.root, end, start, fn)
	}
}

func ascend(n *node, lo, hi uint64, fn func(uint64, string) bool) bool {
	if n.base() > hi || n.last() < lo {
		return true
	}
	for _, kid := range n.kids {
		if !ascend(kid, lo, hi, fn) {
			return false
		}
	}
	left := n.used
	for _, v := range n.vals {
		idx := n.base() + uint64(bits.TrailingZeros64(left))
		left &= left - 1
		if idx > hi {
			break
		}
		if idx >= lo && !fn(idx, v) {
			return false
		}
	}
	return true
}

func descend(n *node, lo, hi uint64, fn func(uint64, string) bool) bool {
	if n.base() > hi || n.last() < lo {
		return true
	}
	for i := len(n.kids) - 1; i >= 0; i-- {
		if !descend(n.kids[i], lo, hi, fn) {
			return false
		}
	}
	left := n.used
	for i := len(n.vals) - 1; i >= 0; i-- {
		top := bits.Len64(left) - 1
		left &^= 1 << top
		idx := n.base() + uint64(top)
		if idx < lo {
			break
		}
		if idx <= hi && !fn(idx, n.vals[i]) {
			return false
		}
	}
	return true
}

// Dup returns a copy that shares nothing mutable with a.
func (a *Array) Dup() *Array {
	d := &Array{InsertIdx: a.InsertIdx, count: a.count, sliceSize: a.sliceSize}
	if a.root != nil {
		d.root = d.copyNode(a.root)
	}
	return d
}

func (a *Array) copyNode(n *node) *node {
	c := &node{key: n.key, used: n.used}
	if n.shift() == 0 {
		c.vals = append(make([]string, 0, len(n.vals)), n.vals...)
		for _, v := range c.vals {
			a.bytes += int64(len(v))
		}
	} else {
		c.kids = make([]*node, len(n.kids))
		for i, kid := range n.kids {
			c.kids[i] = a.copyNode(kid)
		}
	}
	a.bytes += c.footprint()
	return c
}

// Info describes how the elements are spread. A slice is an aligned window of
// SliceSize indexes with an element in it, and it is dense when it has more
// than the number of elements Info was asked about.
type Info struct {
	SliceSize     uint32
	Slices        uint64
	DirectorySize uint64 // slots allocated for links between nodes

	DenseSlices   uint64
	DenseElements uint64
	SparseSlices  uint64
	SparseSlots   uint64 // slots allocated in sparse slices
}

// Info walks the nodes, not the elements, to describe the array.
func (a *Array) Info(denseAbove uint64) Info {
	in := Info{SliceSize: a.sliceSize}
	var window, elems, slots uint64
	flush := func() {
		switch {
		case elems == 0:
			return
		case elems > denseAbove:
			in.DenseSlices++
			in.DenseElements += elems
		default:
			in.SparseSlices++
			in.SparseSlots += slots
		}
		in.Slices++
		elems, slots = 0, 0
	}
	var walk func(n *node)
	walk = func(n *node) {
		in.DirectorySize += uint64(cap(n.kids))
		for _, kid := range n.kids {
			walk(kid)
		}
		if n.shift() == 0 {
			if w := n.base() / uint64(a.sliceSize); w != window {
				flush()
				window = w
			}
			elems += uint64(len(n.vals))
			slots += uint64(cap(n.vals))
		}
	}
	if a.root != nil {
		walk(a.root)
	}
	flush()
	return in
}
