package search

import "math"

// fewTerms is up to how many lists are compared without an allocation.
const fewTerms = 8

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
	var few [fewTerms]int
	next := few[:]
	if len(lists) > len(few) {
		next = make([]int, len(lists))
	}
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
	var few [fewTerms]int
	at := few[:]
	if len(lists) > len(few) {
		at = make([]int, len(lists))
	}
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

// nearness keeps the lists of positions read for one document for the next.
type nearness struct{ lists [][]int }

// within reports whether the terms an intersection found in a document
// lie within slop of each other, in order with inOrder. Children without
// positions, such as a number's or a tag's, do not count.
func (n *nearness) within(e *scoreEngine, r *match, d *Document, slop int, inOrder bool) bool {
	if len(r.children) <= 1 {
		return true
	}
	for len(n.lists) < len(r.children) {
		n.lists = append(n.lists, nil)
	}
	used := 0
	for _, child := range r.children {
		n.lists[used] = e.positions(child, d, n.lists[used][:0])
		if len(n.lists[used]) > 0 {
			used++
		}
	}
	return withinSlop(n.lists[:used], slop, inOrder)
}
