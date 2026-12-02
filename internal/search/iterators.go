package search

import (
	"math"
	"sort"
)

// The query iterators of RediSearch 8.12 (its rqe_iterators crate),
// ported to score documents as Redis does. Scores depend on more than what
// a document matches: a union in quick mode keeps the first child it finds
// at a document, and swaps a child that ran out with its last active one,
// so the order it looks at its children in changes as it reads; an
// aggregate keeps pointers to its children's records, which later reads
// overwrite; an intersection sums its children in the order of their
// estimated sizes. Matching stays with Match; these iterators only give
// the scores.

const (
	readOK = iota
	readEOF
	readNotFound
)

const (
	resTerm = 1 << iota
	resVirtual
	resUnion
	resIntersect
	resNumeric
)

// maxDocID is the sentinel a union's search for its lowest child starts
// from (DocId::MAX).
const maxDocID = math.MaxInt64

type rsResult struct {
	// term is a term reader's term, which matched_terms() lists.
	term     string
	children []*rsResult
	docID    int64
	weight   float64
	idf      float64
	// tagDocs is a tag reader's document count, the n of the IDF TFIDF
	// and BM25 take (a text term's comes from the index's term stats).
	tagDocs   int
	fieldMask uint64
	freq      uint32
	typ       int
}

// reset is reset_aggregate.
func (r *rsResult) reset() {
	r.docID = 0
	r.freq = 0
	r.fieldMask = 0
	r.children = r.children[:0]
}

// addChild is push_borrowed.
func (r *rsResult) addChild(c *rsResult) {
	r.children = append(r.children, c)
	r.freq += c.freq
	r.docID = c.docID
	r.fieldMask |= c.fieldMask
}

type rsIter interface {
	read() (int, *rsResult)
	skipTo(id int64) (int, *rsResult)
	lastDocID() int64
	estimate() int
	atEOF() bool
	// current is the iterator's result at its last document, nil at its
	// end.
	current() *rsResult
	base() *iterBase
}

type iterBase struct {
	cur  *rsResult
	kind int
}

func (b *iterBase) base() *iterBase { return b }

const (
	kindRead = iota
	kindUnion
	kindIntersect
	kindOther
)

type postingEntry struct {
	id   int64
	mask uint64
	freq uint32
}

// termReader is an inverted index reader over a term's (or tag value's)
// postings, returning the entries whose field mask meets the query's
// (FilterMaskReader).
type termReader struct {
	iterBase
	profType string
	profTerm string
	entries  []postingEntry
	pos      int
	lastID   int64
	mask     uint64
	atEnd    bool
}

func newTermReader(entries []postingEntry, mask uint64, weight, idf float64) *termReader {
	r := &termReader{entries: entries, mask: mask, profType: "TEXT"}
	r.cur = &rsResult{typ: resTerm, weight: weight, idf: idf}
	r.kind = kindRead
	return r
}

func (r *termReader) next() bool {
	for r.pos < len(r.entries) {
		e := r.entries[r.pos]
		r.pos++
		if e.mask&r.mask == 0 {
			continue
		}
		r.cur.docID, r.cur.freq, r.cur.fieldMask = e.id, e.freq, e.mask
		return true
	}
	return false
}

func (r *termReader) read() (int, *rsResult) {
	if r.atEnd {
		return readEOF, nil
	}
	if !r.next() {
		r.atEnd = true
		return readEOF, nil
	}
	r.lastID = r.cur.docID
	return readOK, r.cur
}

// skipTo is seek_record: the first entry at id or after it that meets the
// mask.
func (r *termReader) skipTo(id int64) (int, *rsResult) {
	if r.atEnd {
		return readEOF, nil
	}
	r.pos += sort.Search(len(r.entries)-r.pos, func(i int) bool { return r.entries[r.pos+i].id >= id })
	if !r.next() {
		r.atEnd = true
		return readEOF, nil
	}
	r.lastID = r.cur.docID
	if r.cur.docID == id {
		return readOK, r.cur
	}
	return readNotFound, r.cur
}

func (r *termReader) lastDocID() int64 { return r.lastID }
func (r *termReader) estimate() int    { return len(r.entries) }
func (r *termReader) atEOF() bool      { return r.atEnd }
func (r *termReader) current() *rsResult {
	if r.atEnd {
		return nil
	}
	return r.cur
}

// listIter walks a sorted list of documents with a fixed record: numeric,
// geo, missing-field and vector-range filters, which score nothing.
type listIter struct {
	termReader
	// hint, when positive, is the estimate of a vector range, which runs
	// its query on its first read: until then RediSearch takes the
	// vector index's size for it.
	hint int
}

func (l *listIter) estimate() int {
	if l.hint > 0 {
		return l.hint
	}
	return l.termReader.estimate()
}

func newListIter(ids []int64) *listIter {
	entries := make([]postingEntry, len(ids))
	for i, id := range ids {
		entries[i] = postingEntry{id: id, mask: math.MaxUint64}
	}
	l := &listIter{termReader: *newTermReader(entries, math.MaxUint64, 1, 0)}
	l.cur.typ = resNumeric
	return l
}

type emptyIter struct{ iterBase }

func (e *emptyIter) read() (int, *rsResult)        { return readEOF, nil }
func (e *emptyIter) skipTo(int64) (int, *rsResult) { return readEOF, nil }
func (e *emptyIter) lastDocID() int64              { return 0 }
func (e *emptyIter) estimate() int                 { return 0 }
func (e *emptyIter) atEOF() bool                   { return true }
func (e *emptyIter) current() *rsResult            { return nil }

// isEmptyIter and isWildcardIter tell the iterator types the reducers
// look for (Empty, Wildcard).
func isEmptyIter(it rsIter) bool {
	if it == nil {
		return true
	}
	_, ok := unwrap(it).(*emptyIter)
	return ok
}

func isWildcardIter(it rsIter) bool {
	if it == nil {
		return false
	}
	_, ok := unwrap(it).(*wildcardIter)
	return ok
}

// unionIter is RediSearch 8.12's union: flat up to UNION_ITERATOR_HEAP
// children, a min-heap on their last ids above; in quick mode it reports
// the first child it finds at a document, else every child there.
type unionIter struct {
	iterBase
	queryType string
	// orig is the children in their first order, for FT.PROFILE; its
	// holds them with the active ones first.
	orig     []rsIter
	its      []rsIter
	active   int
	quick    bool
	useHeap  bool
	heap     []heapEntry
	expected int
	eof      bool
}

type heapEntry struct {
	id  int64
	idx int
}

func newUnionIter(its []rsIter, quick bool, weight float64) *unionIter {
	u := &unionIter{its: append([]rsIter(nil), its...), orig: its, quick: quick, active: len(its)}
	u.kind = kindUnion
	u.cur = &rsResult{typ: resUnion, weight: weight}
	for _, it := range its {
		u.expected += it.estimate()
	}
	u.useHeap = len(its) > unionHeapMin()
	u.eof = len(its) == 0
	return u
}

func (u *unionIter) estimate() int    { return u.expected }
func (u *unionIter) lastDocID() int64 { return u.cur.docID }
func (u *unionIter) atEOF() bool      { return u.eof }
func (u *unionIter) current() *rsResult {
	if u.eof {
		return nil
	}
	return u.cur
}

func (u *unionIter) swapRemove(i int) {
	u.active--
	if i < u.active {
		u.its[i], u.its[u.active] = u.its[u.active], u.its[i]
	}
}

func (u *unionIter) push(it rsIter) {
	if r := it.current(); r != nil {
		u.cur.addChild(r)
	}
}

func (u *unionIter) read() (int, *rsResult) {
	if u.eof {
		return readEOF, nil
	}
	if u.quick {
		rc, r := u.skipTo(u.cur.docID + 1)
		if rc == readEOF {
			return readEOF, nil
		}
		return readOK, r
	}
	if u.useHeap {
		return u.readHeapFull()
	}
	prev := u.cur.docID
	var minID int64 = maxDocID
	if prev == 0 {
		for i := 0; i < u.active; {
			it := u.its[i]
			if it.lastDocID() == 0 {
				if it.atEOF() {
					u.swapRemove(i)
					continue
				}
				if rc, _ := it.read(); rc == readEOF {
					u.swapRemove(i)
					continue
				}
			}
			minID = min(minID, it.lastDocID())
			i++
		}
	} else {
		for i := 0; i < u.active; {
			it := u.its[i]
			if it.lastDocID() == prev {
				if rc, _ := it.read(); rc == readEOF {
					u.swapRemove(i)
					continue
				}
			}
			minID = min(minID, it.lastDocID())
			i++
		}
	}
	if minID == maxDocID {
		u.eof = true
		return readEOF, nil
	}
	u.aggregate(minID)
	return readOK, u.cur
}

// aggregate is build_aggregate_result: every active child at id, in
// their current order.
func (u *unionIter) aggregate(id int64) {
	u.cur.reset()
	u.cur.docID = id
	for _, it := range u.its[:u.active] {
		if it.lastDocID() == id {
			u.push(it)
		}
	}
}

func (u *unionIter) quickSet(i int) {
	it := u.its[i]
	u.cur.reset()
	u.cur.docID = it.lastDocID()
	u.push(it)
}

func (u *unionIter) skipTo(id int64) (int, *rsResult) {
	if u.eof {
		return readEOF, nil
	}
	if u.useHeap {
		return u.skipToHeap(id)
	}
	var minID int64 = maxDocID
	if u.quick {
		minIdx := 0
		for i := 0; i < u.active; {
			it := u.its[i]
			last := it.lastDocID()
			switch {
			case last < id:
				rc, r := it.skipTo(id)
				switch rc {
				case readOK:
					u.quickSet(i)
					return readOK, u.cur
				case readNotFound:
					if r.docID < minID {
						minID, minIdx = r.docID, i
					}
				default:
					u.swapRemove(i)
					continue
				}
			case last == id:
				u.quickSet(i)
				return readOK, u.cur
			default:
				if last < minID {
					minID, minIdx = last, i
				}
			}
			i++
		}
		if minID == maxDocID {
			u.eof = true
			return readEOF, nil
		}
		u.quickSet(minIdx)
		return readNotFound, u.cur
	}
	u.cur.reset()
	for i := 0; i < u.active; {
		it := u.its[i]
		if last := it.lastDocID(); last >= id {
			minID = min(minID, last)
			if last == id {
				u.push(it)
			}
			i++
			continue
		}
		rc, r := it.skipTo(id)
		switch rc {
		case readOK:
			minID = min(minID, r.docID)
			u.push(it)
		case readNotFound:
			minID = min(minID, r.docID)
		default:
			u.swapRemove(i)
			continue
		}
		i++
	}
	if minID == maxDocID {
		u.eof = true
		return readEOF, nil
	}
	if minID == id {
		u.cur.docID = minID
		return readOK, u.cur
	}
	u.aggregate(minID)
	return readNotFound, u.cur
}

// The heap union (union_heap.rs) keeps the active children in
// DocIdMinHeap, by last id.

func (u *unionIter) heapPush(id int64, idx int) {
	u.heap = append(u.heap, heapEntry{id, idx})
	for i := len(u.heap) - 1; i > 0; {
		p := (i - 1) / 2
		if u.heap[i].id >= u.heap[p].id {
			break
		}
		u.heap[i], u.heap[p] = u.heap[p], u.heap[i]
		i = p
	}
}

func (u *unionIter) heapPop() {
	last := len(u.heap) - 1
	if last > 0 {
		u.heap[0], u.heap[last] = u.heap[last], u.heap[0]
		u.heap = u.heap[:last]
		u.heapSiftDown(0)
		return
	}
	u.heap = u.heap[:last]
}

func (u *unionIter) heapReplaceRoot(id int64, idx int) {
	u.heap[0] = heapEntry{id, idx}
	u.heapSiftDown(0)
}

func (u *unionIter) heapSiftDown(i int) {
	n := len(u.heap)
	if n <= 1 {
		return
	}
	e := u.heap[i]
	for {
		l := 2*i + 1
		if l >= n {
			break
		}
		s := l
		if r := l + 1; r < n && u.heap[r].id < u.heap[l].id {
			s = r
		}
		if e.id <= u.heap[s].id {
			break
		}
		u.heap[i] = u.heap[s]
		i = s
	}
	u.heap[i] = e
}

// heapAggregate visits the heap entries at id as for_each_contributor
// does: depth first from the root, right child first.
func (u *unionIter) heapAggregate(id int64) {
	u.cur.reset()
	u.cur.docID = id
	if len(u.heap) == 0 {
		return
	}
	stack := []int{0}
	for len(stack) > 0 {
		hi := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if hi >= len(u.heap) || u.heap[hi].id != id {
			continue
		}
		u.push(u.its[u.heap[hi].idx])
		if l := 2*hi + 1; l < len(u.heap) {
			stack = append(stack, l)
		}
		if r := 2*hi + 2; r < len(u.heap) {
			stack = append(stack, r)
		}
	}
}

func (u *unionIter) readHeapFull() (int, *rsResult) {
	prev := u.cur.docID
	if prev == 0 {
		u.heap = u.heap[:0]
		for idx, it := range u.its {
			if it.lastDocID() == 0 && !it.atEOF() {
				if rc, _ := it.read(); rc != readEOF {
					u.heapPush(it.lastDocID(), idx)
				}
			} else if it.lastDocID() > 0 {
				u.heapPush(it.lastDocID(), idx)
			}
		}
		u.active = len(u.heap)
	} else {
		for len(u.heap) > 0 {
			root := u.heap[0]
			if root.id != prev {
				break
			}
			it := u.its[root.idx]
			if rc, _ := it.read(); rc != readEOF {
				u.heapReplaceRoot(it.lastDocID(), root.idx)
			} else {
				u.heapPop()
				u.active--
			}
		}
	}
	if len(u.heap) == 0 {
		u.eof = true
		return readEOF, nil
	}
	u.heapAggregate(u.heap[0].id)
	return readOK, u.cur
}

// heapAdvance is advance_to: the index of the child a quick union found at
// id, or -1.
func (u *unionIter) heapAdvance(id int64) int {
	if len(u.heap) == 0 && u.cur.docID == 0 {
		for idx, it := range u.its {
			if it.atEOF() {
				continue
			}
			if rc, r := it.skipTo(id); rc != readEOF {
				u.heapPush(r.docID, idx)
			} else {
				u.active--
			}
		}
		return -1
	}
	for len(u.heap) > 0 {
		root := u.heap[0]
		if root.id >= id {
			break
		}
		rc, r := u.its[root.idx].skipTo(id)
		switch rc {
		case readOK:
			u.heapReplaceRoot(r.docID, root.idx)
			if u.quick {
				return root.idx
			}
		case readNotFound:
			u.heapReplaceRoot(r.docID, root.idx)
		default:
			u.heapPop()
			u.active--
		}
	}
	return -1
}

func (u *unionIter) skipToHeap(id int64) (int, *rsResult) {
	if early := u.heapAdvance(id); u.quick && early >= 0 {
		u.quickSet(early)
		return readOK, u.cur
	}
	if len(u.heap) == 0 {
		u.eof = true
		return readEOF, nil
	}
	m := u.heap[0]
	if u.quick {
		u.quickSet(m.idx)
	} else {
		u.heapAggregate(m.id)
	}
	if m.id == id {
		return readOK, u.cur
	}
	return readNotFound, u.cur
}

// intersectIter is RediSearch 8.12's intersection: its children sorted by
// their estimates (unless in order), agreeing on a document by skipping
// the others to the first one's; relevant checks SLOP and INORDER.
type intersectIter struct {
	iterBase
	its      []rsIter
	last     int64
	expected int
	eof      bool
	relevant func(r *rsResult) bool
}

func newIntersectIter(its []rsIter, inOrder bool, weight float64, relevant func(*rsResult) bool) *intersectIter {
	ii := &intersectIter{its: its, relevant: relevant}
	ii.kind = kindIntersect
	ii.cur = &rsResult{typ: resIntersect, weight: weight}
	if !inOrder {
		sort.SliceStable(ii.its, func(a, b int) bool {
			return float64(ii.its[a].estimate())*intersectionSortWeight(ii.its[a]) < float64(ii.its[b].estimate())*intersectionSortWeight(ii.its[b])
		})
	}
	if len(its) == 0 {
		ii.eof = true
		return ii
	}
	ii.expected = math.MaxInt
	for _, it := range ii.its {
		ii.expected = min(ii.expected, it.estimate())
	}
	return ii
}

// intersectionSortWeight weighs a union by its children when
// PRIORITIZE_INTERSECT_UNION_CHILDREN is set.
func intersectionSortWeight(it rsIter) float64 {
	if u, ok := unwrap(it).(*unionIter); ok && prioritizeUnionChildren() {
		return float64(max(len(u.its), 1))
	}
	return 1
}

func (ii *intersectIter) estimate() int    { return ii.expected }
func (ii *intersectIter) lastDocID() int64 { return ii.last }
func (ii *intersectIter) atEOF() bool      { return ii.eof }
func (ii *intersectIter) current() *rsResult {
	if ii.eof {
		return nil
	}
	return ii.cur
}

func (ii *intersectIter) readFirst() (int64, bool) {
	rc, r := ii.its[0].read()
	if rc == readEOF {
		ii.eof = true
		return 0, false
	}
	return r.docID, true
}

// consensus is find_consensus: the first document from target on that
// every child has.
func (ii *intersectIter) consensus(target int64) (int64, bool) {
	for {
		ahead := false
		for _, it := range ii.its {
			if it.lastDocID() == target {
				continue
			}
			rc, r := it.skipTo(target)
			if rc == readEOF {
				ii.eof = true
				return 0, false
			}
			if rc == readNotFound {
				target, ahead = r.docID, true
				break
			}
		}
		if !ahead {
			return target, true
		}
	}
}

func (ii *intersectIter) aggregate(id int64) {
	ii.cur.reset()
	ii.cur.docID = id
	for _, it := range ii.its {
		if r := it.current(); r != nil {
			ii.cur.addChild(r)
		}
	}
}

func (ii *intersectIter) isRelevant() bool { return ii.relevant == nil || ii.relevant(ii.cur) }

func (ii *intersectIter) relevantConsensus(target int64) bool {
	for {
		id, ok := ii.consensus(target)
		if !ok {
			return false
		}
		ii.aggregate(id)
		if ii.isRelevant() {
			ii.last = id
			return true
		}
		if target, ok = ii.readFirst(); !ok {
			return false
		}
	}
}

func (ii *intersectIter) read() (int, *rsResult) {
	if ii.eof {
		return readEOF, nil
	}
	target, ok := ii.readFirst()
	if !ok {
		return readEOF, nil
	}
	if ii.relevant != nil {
		if !ii.relevantConsensus(target) {
			return readEOF, nil
		}
		return readOK, ii.cur
	}
	id, ok := ii.consensus(target)
	if !ok {
		return readEOF, nil
	}
	ii.aggregate(id)
	ii.last = id
	return readOK, ii.cur
}

func (ii *intersectIter) skipTo(id int64) (int, *rsResult) {
	if ii.eof {
		return readEOF, nil
	}
	found, ok := ii.consensus(id)
	if !ok {
		return readEOF, nil
	}
	ii.aggregate(found)
	if ii.relevant == nil {
		ii.last = found
		if found == id {
			return readOK, ii.cur
		}
		return readNotFound, ii.cur
	}
	relevant := ii.isRelevant()
	if relevant {
		ii.last = found
		if found == id {
			return readOK, ii.cur
		}
		return readNotFound, ii.cur
	}
	next, ok := ii.readFirst()
	if !ok || !ii.relevantConsensus(next) {
		return readEOF, nil
	}
	return readNotFound, ii.cur
}

// notIter is RediSearch 8.12's Not: every document id up to the last that
// its child does not hold, as a virtual record.
type notIter struct {
	iterBase
	child   rsIter
	maxID   int64
	pastEnd bool
}

func newNotIter(child rsIter, maxID int64, weight float64) *notIter {
	n := &notIter{child: child, maxID: maxID}
	n.kind = kindOther
	n.cur = &rsResult{typ: resVirtual, weight: weight, fieldMask: math.MaxUint64}
	return n
}

func (n *notIter) estimate() int    { return int(n.maxID) }
func (n *notIter) lastDocID() int64 { return n.cur.docID }
func (n *notIter) atEOF() bool      { return n.pastEnd }
func (n *notIter) current() *rsResult {
	if n.pastEnd {
		return nil
	}
	return n.cur
}

func (n *notIter) read() (int, *rsResult) {
	if n.pastEnd {
		return readEOF, nil
	}
	for n.cur.docID < n.maxID {
		n.cur.docID++
		childEOF := false
		if n.cur.docID > n.child.lastDocID() {
			rc, _ := n.child.read()
			childEOF = rc == readEOF
		}
		if childEOF || n.cur.docID != n.child.lastDocID() {
			return readOK, n.cur
		}
	}
	n.pastEnd = true
	return readEOF, nil
}

func (n *notIter) skipTo(id int64) (int, *rsResult) {
	if n.pastEnd || n.cur.docID >= n.maxID || id > n.maxID {
		n.pastEnd = true
		return readEOF, nil
	}
	if n.child.lastDocID() > id || n.child.atEOF() && id > n.child.lastDocID() {
		n.cur.docID = id
		return readOK, n.cur
	}
	if n.child.lastDocID() < id {
		if rc, _ := n.child.skipTo(id); rc != readOK {
			n.cur.docID = id
			return readOK, n.cur
		}
	}
	resume := n.cur.docID
	n.cur.docID = id
	if rc, _ := n.read(); rc == readEOF {
		n.cur.docID = resume
		return readEOF, nil
	}
	return readNotFound, n.cur
}

// optionalIter is RediSearch 8.12's Optional: every document id up to the
// last, its child's record where it has one (weighted by the node), a
// virtual one of weight 0 elsewhere.
type optionalIter struct {
	iterBase
	child   rsIter
	virt    *rsResult
	maxID   int64
	weight  float64
	pastEnd bool
}

func newOptionalIter(child rsIter, maxID int64, weight float64) *optionalIter {
	o := &optionalIter{child: child, maxID: maxID, weight: weight}
	o.kind = kindOther
	o.virt = &rsResult{typ: resVirtual, freq: 1, fieldMask: math.MaxUint64}
	o.cur = o.virt
	return o
}

func (o *optionalIter) estimate() int    { return int(o.maxID) }
func (o *optionalIter) lastDocID() int64 { return o.virt.docID }
func (o *optionalIter) atEOF() bool      { return o.pastEnd }
func (o *optionalIter) current() *rsResult {
	if o.pastEnd {
		return nil
	}
	if o.child.lastDocID() == o.virt.docID {
		if r := o.child.current(); r != nil {
			return r
		}
	}
	return o.virt
}

func (o *optionalIter) exhausted() bool {
	if o.pastEnd || o.virt.docID >= o.maxID {
		o.pastEnd = true
	}
	return o.pastEnd
}

func (o *optionalIter) read() (int, *rsResult) {
	if o.exhausted() {
		return readEOF, nil
	}
	var real *rsResult
	switch last := o.child.lastDocID(); {
	case last < o.virt.docID+1:
		if rc, r := o.child.read(); rc != readEOF {
			real = r
		}
	case last == o.virt.docID+1:
		real = o.child.current()
	}
	o.virt.docID++
	if real != nil && real.docID == o.virt.docID {
		real.weight = o.weight
		o.cur = real
		return readOK, real
	}
	o.cur = o.virt
	return readOK, o.virt
}

func (o *optionalIter) skipTo(id int64) (int, *rsResult) {
	if o.exhausted() {
		return readEOF, nil
	}
	if id > o.maxID {
		o.pastEnd = true
		return readEOF, nil
	}
	if id > o.child.lastDocID() {
		o.child.skipTo(id)
	}
	if real := o.child.current(); real != nil && real.docID == id {
		real.weight = o.weight
		o.virt.docID = id
		o.cur = real
		return readOK, real
	}
	o.virt.docID = id
	o.cur = o.virt
	return readOK, o.virt
}

// wildcardIter is RediSearch 8.12's Wildcard: every document id up to the
// last, as a virtual record of frequency 1.
type wildcardIter struct {
	iterBase
	top     int64
	pastEnd bool
}

func newWildcardIter(top int64, weight float64) *wildcardIter {
	w := &wildcardIter{top: top}
	w.kind = kindOther
	w.cur = &rsResult{typ: resVirtual, weight: weight, freq: 1, fieldMask: math.MaxUint64}
	return w
}

func (w *wildcardIter) estimate() int    { return int(w.top) }
func (w *wildcardIter) lastDocID() int64 { return w.cur.docID }
func (w *wildcardIter) atEOF() bool      { return w.pastEnd }
func (w *wildcardIter) current() *rsResult {
	if w.pastEnd {
		return nil
	}
	return w.cur
}

func (w *wildcardIter) exhausted() bool {
	if w.pastEnd || w.cur.docID >= w.top {
		w.pastEnd = true
	}
	return w.pastEnd
}

func (w *wildcardIter) read() (int, *rsResult) {
	if w.exhausted() {
		return readEOF, nil
	}
	w.cur.docID++
	return readOK, w.cur
}

func (w *wildcardIter) skipTo(id int64) (int, *rsResult) {
	if w.exhausted() {
		return readEOF, nil
	}
	if id > w.top {
		w.pastEnd = true
		return readEOF, nil
	}
	w.cur.docID = id
	return readOK, w.cur
}

// idListIter is RediSearch 8.12's IdList (INKEYS): sorted document ids
// read as virtual records of weight 1 and frequency 0.
type idListIter struct {
	iterBase
	ids    []int64
	offset int
}

func newIDListIter(ids []int64) *idListIter {
	it := &idListIter{ids: ids}
	it.kind = kindOther
	it.cur = &rsResult{typ: resVirtual, weight: 1}
	return it
}

func (it *idListIter) estimate() int    { return len(it.ids) }
func (it *idListIter) lastDocID() int64 { return it.cur.docID }
func (it *idListIter) atEOF() bool      { return it.offset > len(it.ids) }
func (it *idListIter) current() *rsResult {
	if it.atEOF() {
		return nil
	}
	return it.cur
}

func (it *idListIter) read() (int, *rsResult) {
	if it.offset >= len(it.ids) {
		it.offset = len(it.ids) + 1
		return readEOF, nil
	}
	it.cur.docID = it.ids[it.offset]
	it.offset++
	return readOK, it.cur
}

// skipTo is _skip_to: a binary search no further than the target's
// distance from the last id.
func (it *idListIter) skipTo(id int64) (int, *rsResult) {
	n := len(it.ids)
	if it.offset >= n || it.ids[n-1] < id {
		it.offset = n + 1
		if n > 0 {
			it.cur.docID = it.ids[n-1]
		}
		return readEOF, nil
	}
	bottom := it.offset
	top := min(it.offset+int(id-it.cur.docID), n)
	i, undershot := 0, false
	var cur int64
	for bottom < top {
		i = (bottom + top) >> 1
		cur = it.ids[i]
		switch {
		case cur == id:
			undershot = false
			bottom = top
			continue
		case cur < id:
			bottom, undershot = i+1, true
		default:
			top, undershot = i, false
		}
	}
	if undershot {
		i++
		cur = it.ids[i]
	}
	it.cur.docID = cur
	it.offset = i + 1
	if cur == id {
		return readOK, it.cur
	}
	return readNotFound, it.cur
}
