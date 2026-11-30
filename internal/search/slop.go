package search

// IndexResult_IsWithinRange, as RediSearch checks an intersection's SLOP
// and INORDER on the result its iterator read: over the children that can
// have positions, a term's merged with its union's or intersection's, in
// uint32 with RediSearch's end-of-list value.

const offsetsEOF = uint32(0xffffffff)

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
		// RS_RESULT_NUMERIC is numeric|metric: a union of numbers alone
		// counts as having positions, and gives none.
		return mask != resVirtual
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
	if len(iters) == 0 {
		return true
	}
	next := make([]int, len(iters))
	read := func(i int) uint32 {
		if next[i] >= len(iters[i]) {
			return offsetsEOF
		}
		next[i]++
		return iters[i][next[i]-1]
	}
	positions := make([]uint32, len(iters))
	if inOrder {
		return withinRangeInOrderC(len(iters), positions, read, slop)
	}
	return withinRangeUnorderedC(len(iters), positions, read, slop)
}

func withinRangeInOrderC(num int, positions []uint32, read func(int) uint32, maxSlop int) bool {
	for {
		span := 0
		for i := 0; i < num; i++ {
			var pos, lastPos uint32
			if i == 0 {
				pos = read(0)
			} else {
				pos, lastPos = positions[i], positions[i-1]
			}
			for pos != offsetsEOF && pos < lastPos {
				pos = read(i)
			}
			if pos == offsetsEOF {
				return false
			}
			positions[i] = pos
			if i > 0 {
				span += int(int32(pos)) - int(int32(lastPos)) - 1
				if span > maxSlop {
					break
				}
			}
		}
		if span <= maxSlop {
			return true
		}
	}
}

func withinRangeUnorderedC(num int, positions []uint32, read func(int) uint32, maxSlop int) bool {
	for i := 0; i < num; i++ {
		positions[i] = read(i)
	}
	maxPos := 0
	for i := 1; i < num; i++ {
		if positions[i] >= positions[maxPos] {
			maxPos = i
		}
	}
	maxV := positions[maxPos]
	for {
		minPos := 0
		for i := 1; i < num; i++ {
			if positions[i] < positions[minPos] {
				minPos = i
			}
		}
		minV := positions[minPos]
		if minV != maxV {
			span := int(int32(maxV)) - int(int32(minV)) - (num - 1)
			if span <= maxSlop {
				return true
			}
		}
		positions[minPos] = read(minPos)
		if positions[minPos] != offsetsEOF && positions[minPos] > maxV {
			maxV = positions[minPos]
		} else if positions[minPos] == offsetsEOF {
			return false
		}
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
