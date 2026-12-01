package search

import "math"

// IndexResult_IsWithinRange, as RediSearch checks an intersection's SLOP
// and INORDER on the result its iterator read: over the children that can
// have positions, a term's merged with its union's or intersection's, in
// uint32 with RediSearch's end-of-list value.

// resultHasOffsets is RSIndexResult_HasOffsets: a term with positions, or an
// aggregate that is not only virtual results.
func resultHasOffsets(r *rsResult) bool {
	switch {
	case r.typ == resTerm:
		return r.tagDocs == 0 && r.term != "" && r.freq > 0
	case r.typ&(resUnion|resIntersect) != 0:
		var mask int
		for _, c := range r.children {
			mask |= c.typ
		}
		// An aggregate of virtual records alone, or of numbers alone, has
		// none (RediSearch 8.10's has_offsets).
		return mask != resVirtual && mask != resNumeric
	}
	return false
}

// withinRange reports whether an intersection's result keeps its terms
// within slop of each other (in order when inOrder).
func (e *scoreEngine) withinRange(r *rsResult, slop int, inOrder bool) bool {
	if r.typ&(resTerm|resVirtual|resNumeric) != 0 || len(r.children) <= 1 {
		return true
	}
	d := e.doc(r.docID)
	if d == nil {
		return true
	}
	stream := e.idx.wordStream(d)
	var iters [][]uint32
	for _, c := range r.children {
		if !resultHasOffsets(c) {
			continue
		}
		var list []uint32
		for _, t := range e.offsetStream(c, stream) {
			list = append(list, uint32(t.pos))
		}
		iters = append(iters, list)
	}
	if len(iters) <= 1 {
		return true
	}
	return withinRangeLists(iters, slop, inOrder)
}

// withinRangeLists runs RediSearch 8.10's range check over position lists.
func withinRangeLists(iters [][]uint32, slop int, inOrder bool) bool {
	next := make([]int, len(iters))
	read := func(i int) (uint32, bool) {
		if next[i] >= len(iters[i]) {
			return 0, false
		}
		next[i]++
		return iters[i][next[i]-1], true
	}
	maxSlop := uint32(math.MaxUint32)
	if slop >= 0 && slop < math.MaxInt32 {
		maxSlop = uint32(slop)
	}
	if inOrder {
		return withinRangeInOrderRS(len(iters), read, maxSlop)
	}
	return withinRangeUnorderedRS(len(iters), read, maxSlop)
}

// withinRangeInOrderRS is within_range_in_order: each term at or after
// the one before it, the gaps between them adding up to no more than the
// slop.
func withinRangeInOrderRS(n int, read func(int) (uint32, bool), maxSlop uint32) bool {
	positions := make([]uint32, n)
	for {
		var span int32
		over := false
		for i := 0; i < n; i++ {
			pos := positions[i]
			if i == 0 {
				p, ok := read(0)
				if !ok {
					return false
				}
				pos = p
			}
			var last uint32
			if i > 0 {
				last = positions[i-1]
			}
			for pos < last {
				p, ok := read(i)
				if !ok {
					return false
				}
				pos = p
			}
			positions[i] = pos
			if i > 0 {
				span += int32(pos) - int32(last) - 1
				if span > 0 && uint32(span) > maxSlop {
					over = true
					break
				}
			}
		}
		if !over {
			return true
		}
	}
}

// withinRangeUnorderedRS is within_range_unordered: the span from the
// lowest to the highest current position, less the terms between, no more
// than the slop.
func withinRangeUnorderedRS(n int, read func(int) (uint32, bool), maxSlop uint32) bool {
	positions := make([]uint32, n)
	for i := range positions {
		p, ok := read(i)
		if !ok {
			return false
		}
		positions[i] = p
	}
	var maxPos uint32
	for _, v := range positions {
		if v >= maxPos {
			maxPos = v
		}
	}
	for {
		minIdx := 0
		for i, v := range positions {
			if v < positions[minIdx] {
				minIdx = i
			}
		}
		if minPos := positions[minIdx]; minPos != maxPos {
			span := int32(maxPos) - int32(minPos) - int32(n-1)
			if span < 0 || uint32(span) <= maxSlop {
				return true
			}
		}
		p, ok := read(minIdx)
		if !ok {
			return false
		}
		positions[minIdx] = p
		maxPos = max(maxPos, p)
	}
}

// hasSlopPhrase reports whether a query has an intersection SLOP or
// INORDER applies to.
func hasSlopPhrase(n *qnode) bool {
	if n == nil {
		return false
	}
	if n.typ == qPhrase && !n.exact && (n.hasSlop || n.inOrder) && len(n.children) > 1 {
		return true
	}
	for _, c := range n.children {
		if hasSlopPhrase(c) {
			return true
		}
	}
	return false
}

// matchedDocs are the documents the query's iterators return.
func (e *scoreEngine) matchedDocs(root *qnode) map[*Document]bool {
	out := make(map[*Document]bool)
	it := e.build(root, allFields)
	if it == nil {
		return out
	}
	for {
		rc, r := it.read()
		if rc == readEOF {
			return out
		}
		if rc != readOK || r == nil {
			continue
		}
		if d := e.doc(r.docID); d != nil {
			out[d] = true
		}
	}
}
