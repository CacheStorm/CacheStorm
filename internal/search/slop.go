package search

import (
	"math"
	"slices"
)

// withinSlop reports whether one position can be taken from each of the
// lists, which are sorted, so that they lie close enough together: with
// inOrder each no earlier than the one before it, and either way with at most
// slop other words between the first and the last. A list alone always is.
func withinSlop(lists [][]int, slop int, inOrder bool) bool {
	if len(lists) <= 1 {
		return true
	}
	for _, list := range lists {
		if len(list) == 0 {
			return false
		}
	}
	if inOrder {
		return inOrderWithin(lists, slop)
	}
	// The words between are the span less the terms themselves.
	return anyOrderWithin(lists, min(slop, math.MaxInt32-len(lists))+len(lists)-1)
}

// inOrderWithin tries each place for the first term with the nearest places
// after it for the others, which only move forward as the first one does. The
// words between are counted term by term and may pass slop at none of them; a
// term in the same place as the one before takes one off.
func inOrderWithin(lists [][]int, slop int) bool {
	next := make([]int, len(lists))
starts:
	for _, last := range lists[0] {
		between := 0
		for i, list := range lists[1:] {
			at := next[i]
			for at < len(list) && list[at] < last {
				at++
			}
			if at == len(list) {
				return false
			}
			between += list[at] - last - 1
			next[i], last = at, list[at]
			if between > slop {
				continue starts
			}
		}
		return true
	}
	return false
}

// anyOrderWithin moves a window that holds one position of each term over the
// text: the leftmost position gives way to its term's next, until a term has
// none. The same word taken for every term does not count.
func anyOrderWithin(lists [][]int, limit int) bool {
	at := make([]int, len(lists))
	last := 0
	for _, list := range lists {
		last = max(last, list[0])
	}
	for {
		left := 0
		for i := range lists {
			if lists[i][at[i]] < lists[left][at[left]] {
				left = i
			}
		}
		if span := last - lists[left][at[left]]; span > 0 && span <= limit {
			return true
		}
		at[left]++
		if at[left] == len(lists[left]) {
			return false
		}
		last = max(last, lists[left][at[left]])
	}
}

// withinRange reports whether the terms an intersection found in a document
// lie within slop of each other, in order with inOrder. Children without
// positions, such as a number's or a tag's, do not count.
func (e *scoreEngine) withinRange(r *rsResult, slop int, inOrder bool) bool {
	d := e.doc(r.docID)
	if d == nil || len(r.children) <= 1 {
		return true
	}
	stream := e.idx.wordStream(d)
	var lists [][]int
	for _, child := range r.children {
		if at := e.offsets(child, stream); len(at) > 0 {
			lists = append(lists, at)
		}
	}
	return withinSlop(lists, slop, inOrder)
}

// hasSlopPhrase reports whether a query has an intersection SLOP or INORDER
// applies to.
func hasSlopPhrase(n *qnode) bool {
	if n == nil {
		return false
	}
	return n.typ == qPhrase && !n.exact && (n.hasSlop || n.inOrder) || slices.ContainsFunc(n.children, hasSlopPhrase)
}

// matchedDocs are the documents a query's iterators return.
func (e *scoreEngine) matchedDocs(root *qnode) map[*Document]bool {
	docs := make(map[*Document]bool)
	it := e.build(root, allFields)
	if it == nil {
		return docs
	}
	for status, r := it.read(); status == readOK; status, r = it.read() {
		if d := e.doc(r.docID); d != nil {
			docs[d] = true
		}
	}
	return docs
}
