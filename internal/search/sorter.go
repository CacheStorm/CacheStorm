package search

import (
	"bytes"
)

// sortItem is a result in RediSearch's sorter: its row and document id.
// Grouped rows have no document: the first keeps the id the grouper's
// result held (that of the last row it read), the others set none, so a
// fresh result's 0 stays, or the id a result the sorter dropped lends.
type sortItem struct {
	row   *Row
	docID int64
}

// SortRowsTop orders rows by keys as RediSearch's sorter does, keeping
// the best keep in a min-max heap ordered by cmpByFields, ties going by
// document id, and returns them best first.
func SortRowsTop(rows []*Row, keys []SortKey, keep int) []*Row {
	return sortRowsTop(rows, keep, func(a, b *sortItem) int { return cmpByFields(a, b, keys) })
}

// SortRowsTopErr is SortRowsTop that compares JSON values as RediSearch's
// RSValue_Cmp does, failing through its error status once it compares a
// number with a string that reads as none.
func SortRowsTopErr(rows []*Row, keys []SortKey, keep int) ([]*Row, error) {
	var failed error
	out := sortRowsTop(rows, keep, func(a, b *sortItem) int {
		rc, err := cmpByFieldsErr(a, b, keys)
		if err != nil && failed == nil {
			failed = err
		}
		return rc
	})
	return out, failed
}

// cmpByFieldsErr is cmpByFields, comparing the values of JSON rows as
// RSValue_Cmp with an error status.
func cmpByFieldsErr(a, b *sortItem, keys []SortKey) (int, error) {
	asc := false
	var failed error
	for i, k := range keys {
		if i >= 8 {
			break
		}
		asc = !k.Desc
		_, okA := a.row.Get(k.Field)
		_, okB := b.row.Get(k.Field)
		if !okA || !okB {
			if okA {
				return 1, failed
			}
			if okB {
				return -1, failed
			}
			continue
		}
		ca, cb := a.row.cell(k.Field), b.row.cell(k.Field)
		var rc int
		if va, vb, ok := jsonCells(a.row, b.row, ca, cb); ok {
			var err error
			if rc, err = CompareJSONSort(va, vb); err != nil && failed == nil {
				failed = err
			}
		} else {
			rc = compareCellsQ(ca, cb)
		}
		if rc != 0 {
			if asc {
				return -rc, failed
			}
			return rc, failed
		}
	}
	rc := 1
	if a.docID < b.docID {
		rc = -1
	}
	if asc {
		return -rc, failed
	}
	return rc, failed
}

// jsonCells returns two cells as the RSValues RediSearch compares, when
// either is a JSON value or comes from a JSON document; lists compare as
// compareCellsQ does.
func jsonCells(ra, rb *Row, a, b cell) (JSONSortValue, JSONSortValue, bool) {
	if a.isArr || b.isArr {
		return JSONSortValue{}, JSONSortValue{}, false
	}
	isJSON := func(r *Row, c cell) bool {
		return c.duo || c.sduo || c.dnull || c.jtext || (r.doc != nil && r.doc.JSON != nil)
	}
	if !isJSON(ra, a) && !isJSON(rb, b) {
		return JSONSortValue{}, JSONSortValue{}, false
	}
	return cellSortValue(a), cellSortValue(b), true
}

func cellSortValue(c cell) JSONSortValue {
	switch {
	case c.null:
		return JSONSortValue{Kind: JSONSortNull}
	case c.num && c.duo:
		inner := JSONSortValue{Kind: JSONSortNum, Num: c.f}
		return JSONSortValue{Kind: JSONSortDuo, Inner: &inner}
	case c.num:
		return JSONSortValue{Kind: JSONSortNum, Num: c.f}
	case c.sduo:
		inner := JSONSortValue{Kind: JSONSortStr, Str: c.ds}
		return JSONSortValue{Kind: JSONSortDuo, Inner: &inner}
	case c.dnull:
		inner := JSONSortValue{Kind: JSONSortNull}
		return JSONSortValue{Kind: JSONSortDuo, Inner: &inner}
	}
	return JSONSortValue{Kind: JSONSortStr, Str: c.v}
}

// HeapTopOrder runs RediSearch's sorter over n results in the order they
// come, keeping keep of them, and returns their indices in the order it
// pops them. cmp compares two results by their indices.
func HeapTopOrder(n, keep int, cmp func(i, j int) int) []int {
	rows := make([]*Row, n)
	for i := range rows {
		rows[i] = &Row{docID: int64(i)}
	}
	out := sortRowsTop(rows, keep, func(a, b *sortItem) int { return cmp(int(a.docID), int(b.docID)) })
	order := make([]int, len(out))
	for i, r := range out {
		order[i] = int(r.docID)
	}
	return order
}

func sortRowsTop(rows []*Row, keep int, cmp func(a, b *sortItem) int) []*Row {
	if keep <= 0 || len(rows) == 0 {
		return rows[:0]
	}
	h := &minMaxHeap{cmp: cmp, data: make([]*sortItem, 1, min(keep, len(rows))+1)}
	pooled := &sortItem{}
	for _, r := range rows {
		pooled.row = r
		if !r.noDocID {
			pooled.docID = r.docID
		}
		if h.count() < keep {
			h.insert(pooled)
			pooled = &sortItem{}
			continue
		}
		if cmp(pooled, h.data[1]) > 0 {
			pooled = h.exchangeMin(pooled)
		}
	}
	out := make([]*Row, 0, h.count())
	for h.count() > 0 {
		item := h.popMax()
		r := item.row
		// RediSearch 8.12 keeps the index result of a sorted row when an
		// APPLY or FILTER calls matched_terms(); 8.2 dropped it.
		// The sorter copies its result out, document id and all.
		r.docID, r.noDocID = item.docID, false
		out = append(out, r)
	}
	return out
}

// PageDocID is what the rows a pager read and dropped leave in the result
// buffer RediSearch passes along: the first row it keeps, when a grouper
// made it and so it sets no document id, holds the last id they had.
func PageDocID(dropped []*Row, first *Row) {
	if !first.noDocID {
		return
	}
	for i := len(dropped) - 1; i >= 0; i-- {
		if !dropped[i].noDocID {
			first.docID, first.noDocID = dropped[i].docID, false
			return
		}
	}
}

// bufferDocID is the document id a result RediSearch passes along holds
// after these rows went through it: each row's own, but a grouped row's,
// which sets none.
func bufferDocID(rows []*Row) int64 {
	var id int64
	for _, r := range rows {
		if !r.noDocID {
			id = r.docID
		}
	}
	return id
}

// cmpByFields is RediSearch's: a row lacking a key loses either way, then
// values compare as RSValue_Cmp does, reversed for ascending keys, and
// ties go to the lower document id ascending, the higher descending.
func cmpByFields(a, b *sortItem, keys []SortKey) int {
	asc := false
	for i, k := range keys {
		if i >= 8 {
			break
		}
		asc = !k.Desc
		_, okA := a.row.Get(k.Field)
		_, okB := b.row.Get(k.Field)
		if !okA || !okB {
			if okA {
				return 1
			}
			if okB {
				return -1
			}
			continue
		}
		if rc := compareCellsQ(a.row.cell(k.Field), b.row.cell(k.Field)); rc != 0 {
			if asc {
				return -rc
			}
			return rc
		}
	}
	rc := 1
	if a.docID < b.docID {
		rc = -1
	}
	if asc {
		return -rc
	}
	return rc
}

// compareCellsQ is RSValue_Cmp with an error status: numbers numerically,
// strings by their bytes, lists by their first items (or their lengths),
// a null below anything else, and a string against a number as a number,
// equal when it is not one.
func compareCellsQ(a, b cell) int {
	switch {
	case a.null && b.null:
		return 0
	case a.null:
		return -1
	case b.null:
		return 1
	case a.isArr && b.isArr:
		if len(a.arr) > 0 && len(b.arr) > 0 {
			return compareCellsQ(a.arr[0], b.arr[0])
		}
		return len(a.arr) - len(b.arr)
	case a.isArr || b.isArr:
		return 0
	case a.num && b.num:
		return cmpFloat(a.f, b.f)
	case a.num || b.num:
		x, okA := a.number()
		y, okB := b.number()
		if !okA || !okB {
			return 0
		}
		return cmpFloat(x, y)
	}
	return bytes.Compare([]byte(a.v), []byte(b.v))
}

func cmpFloat(x, y float64) int {
	switch {
	case x > y:
		return 1
	case x < y:
		return -1
	}
	return 0
}

// minMaxHeap is RediSearch's min-max heap, 1-based.
type minMaxHeap struct {
	data []*sortItem
	cmp  func(a, b *sortItem) int
}

func (h *minMaxHeap) count() int         { return len(h.data) - 1 }
func (h *minMaxHeap) gt(x, y int) bool   { return h.cmp(h.data[x], h.data[y]) > 0 }
func (h *minMaxHeap) lt(x, y int) bool   { return h.cmp(h.data[x], h.data[y]) < 0 }
func (h *minMaxHeap) swap(i, j int)      { h.data[i], h.data[j] = h.data[j], h.data[i] }
func mmhIsMin(n int) bool                { return mmhLevel(n)%2 == 0 }
func (h *minMaxHeap) insert(v *sortItem) { h.data = append(h.data, v); h.bubbleUp(h.count()) }

func mmhLevel(n int) int {
	l := 0
	for n > 1 {
		n >>= 1
		l++
	}
	return l
}

func (h *minMaxHeap) bubbleUpMin(i int) {
	for pp := i / 4; pp > 0 && h.lt(i, pp); pp = i / 4 {
		h.swap(i, pp)
		i = pp
	}
}

func (h *minMaxHeap) bubbleUpMax(i int) {
	for pp := i / 4; pp > 0 && h.gt(i, pp); pp = i / 4 {
		h.swap(i, pp)
		i = pp
	}
}

func (h *minMaxHeap) bubbleUp(i int) {
	p := i / 2
	if p <= 0 {
		return
	}
	if mmhIsMin(i) {
		if h.gt(i, p) {
			h.swap(i, p)
			h.bubbleUpMax(p)
		} else {
			h.bubbleUpMin(i)
		}
		return
	}
	if h.lt(i, p) {
		h.swap(i, p)
		h.bubbleUpMin(p)
	} else {
		h.bubbleUpMax(i)
	}
}

func (h *minMaxHeap) best(order func(x, y int) bool, i int) int {
	a, b := 2*i, 2*i+1
	c, d, e, f := 2*a, 2*a+1, 2*b, 2*b+1
	n := h.count()
	from3 := func(x, y, z int) int {
		if order(x, y) {
			if order(x, z) {
				return x
			}
			return z
		}
		if order(y, z) {
			return y
		}
		return z
	}
	switch {
	case f <= n:
		if order(c, d) {
			return from3(c, e, f)
		}
		return from3(d, e, f)
	case e <= n:
		return from3(c, d, e)
	case d <= n:
		return from3(b, c, d)
	case c <= n:
		if order(b, c) {
			return b
		}
		return c
	case b <= n:
		if order(a, b) {
			return a
		}
		return b
	case a <= n:
		return a
	}
	return -1
}

func (h *minMaxHeap) trickleDownMax(i int) {
	for {
		m := h.best(h.gt, i)
		if m < 0 {
			return
		}
		if m <= 2*i+1 {
			if h.gt(m, i) {
				h.swap(i, m)
			}
			return
		}
		if !h.gt(m, i) {
			return
		}
		h.swap(i, m)
		if h.lt(m, m/2) {
			h.swap(m, m/2)
		}
		i = m
	}
}

func (h *minMaxHeap) trickleDownMin(i int) {
	for {
		m := h.best(h.lt, i)
		if m < 0 {
			return
		}
		if m <= 2*i+1 {
			if h.lt(m, i) {
				h.swap(i, m)
			}
			return
		}
		if !h.lt(m, i) {
			return
		}
		h.swap(i, m)
		if h.gt(m, m/2) {
			h.swap(m, m/2)
		}
		i = m
	}
}

func (h *minMaxHeap) exchangeMin(v *sortItem) *sortItem {
	old := h.data[1]
	h.data[1] = v
	h.trickleDownMin(1)
	return old
}

func (h *minMaxHeap) popMax() *sortItem {
	n := h.count()
	switch {
	case n > 2:
		idx := 2
		if h.lt(2, 3) {
			idx = 3
		}
		d := h.data[idx]
		h.data[idx] = h.data[n]
		h.data = h.data[:n]
		h.trickleDownMax(idx)
		return d
	case n == 2:
		d := h.data[2]
		h.data = h.data[:2]
		return d
	}
	d := h.data[1]
	h.data = h.data[:1]
	return d
}

// DocIDCarry follows the document id a FILTER's dropped rows leave in
// the result RediSearch passes along: a grouped row after them, which sets
// none, takes it.
type DocIDCarry struct {
	id  int64
	set bool
}

// Take gives r the id a dropped row left, if r sets none.
func (c *DocIDCarry) Take(r *Row) {
	if r.noDocID && c.set {
		r.docID, r.noDocID = c.id, false
	}
	c.set = false
}

// Drop notes the id a dropped row leaves.
func (c *DocIDCarry) Drop(r *Row) {
	if !r.noDocID {
		c.id, c.set = r.docID, true
	}
}
