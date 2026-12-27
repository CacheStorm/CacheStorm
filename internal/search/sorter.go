package search

import (
	"cmp"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// maxSortKeys is how many properties a SORTBY compares.
const maxSortKeys = 8

// extremes is a double-ended heap (Atkinson, Sack, Santoro and Strothotte,
// "Min-max heaps and generalized priority queues", 1986): its even levels
// hold the least of the items below them and its odd levels the greatest. A
// sort that keeps some of its rows drops the worst for a better one that
// comes, and takes the best first at the end.
type extremes[T any] struct {
	items []T
	cmp   func(a, b T) int
}

// side is -1 on a level of least items and 1 on one of greatest.
func (h *extremes[T]) side(i int) int {
	if bits.Len(uint(i+1))%2 == 1 {
		return -1
	}
	return 1
}

// beats reports whether item i belongs above item j on a level of the side.
func (h *extremes[T]) beats(i, j, side int) bool {
	c := h.cmp(h.items[i], h.items[j])
	return side < 0 && c < 0 || side > 0 && c > 0
}

func (h *extremes[T]) swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }

func (h *extremes[T]) push(item T) {
	h.items = append(h.items, item)
	i := len(h.items) - 1
	if i == 0 {
		return
	}
	side := h.side(i)
	if parent := (i - 1) / 2; h.beats(i, parent, -side) {
		h.swap(i, parent)
		i, side = parent, -side
	}
	for i > 2 {
		grandparent := (i - 3) / 4
		if !h.beats(i, grandparent, side) {
			return
		}
		h.swap(i, grandparent)
		i = grandparent
	}
}

// sink moves item i down to where it belongs.
func (h *extremes[T]) sink(i int) {
	side := h.side(i)
	for 2*i+1 < len(h.items) {
		top := 2*i + 1
		for _, j := range [...]int{2*i + 2, 4*i + 3, 4*i + 4, 4*i + 5, 4*i + 6} {
			if j < len(h.items) && !h.beats(top, j, side) {
				top = j
			}
		}
		if !h.beats(top, i, side) {
			return
		}
		h.swap(top, i)
		if top <= 2*i+2 {
			return
		}
		if parent := (top - 1) / 2; h.beats(top, parent, -side) {
			h.swap(top, parent)
		}
		i = top
	}
}

// replaceLeast puts item in the place of the least one.
func (h *extremes[T]) replaceLeast(item T) {
	h.items[0] = item
	h.sink(0)
}

// popGreatest removes the greatest item and returns it.
func (h *extremes[T]) popGreatest() T {
	i := 0
	if len(h.items) > 1 {
		i = 1
		if len(h.items) > 2 && h.beats(2, 1, 1) {
			i = 2
		}
	}
	item, last := h.items[i], len(h.items)-1
	h.items[i] = h.items[last]
	h.items = h.items[:last]
	if i < last {
		h.sink(i)
	}
	return item
}

// greatest returns the keep greatest of the items, the greatest first.
func greatest[T any](items []T, keep int, compare func(a, b T) int) []T {
	if keep <= 0 {
		return nil
	}
	h := extremes[T]{items: make([]T, 0, min(keep, len(items))), cmp: compare}
	for _, item := range items {
		h.offer(item, keep)
	}
	return h.descending()
}

// offer adds an item to a heap of the keep greatest. When that leaves one out,
// which may be the item itself, it returns that one.
func (h *extremes[T]) offer(item T, keep int) (left T, full bool) {
	if len(h.items) < keep {
		h.push(item)
		return left, false
	}
	if keep <= 0 || h.cmp(item, h.items[0]) <= 0 {
		return item, true
	}
	left = h.items[0]
	h.replaceLeast(item)
	return left, true
}

// descending empties the heap, the greatest item first.
func (h *extremes[T]) descending() []T {
	out := make([]T, 0, len(h.items))
	for len(h.items) > 0 {
		out = append(out, h.popGreatest())
	}
	return out
}

// HeapTopOrder sorts n results and returns the numbers of the keep best, the
// best first. compare is positive when result i is better than j.
func HeapTopOrder(n, keep int, compare func(i, j int) int) []int {
	all := make([]int, n)
	for i := range all {
		all[i] = i
	}
	return greatest(all, keep, compare)
}

// sortItem is a row in a sort, with the number that decides between equals:
// its document's id, or for a row of a GROUPBY its place.
type sortItem struct {
	row   *Row
	docID int64
}

// sortRowsTop returns the keep best rows, the best first.
func sortRowsTop(rows []*Row, keep int, compare func(a, b *sortItem) int) []*Row {
	items := make([]*sortItem, len(rows))
	for i, r := range rows {
		items[i] = &sortItem{row: r, docID: r.docID}
		if r.grouped {
			items[i].docID = int64(i) + 1
		}
	}
	out := make([]*Row, 0, min(max(keep, 0), len(rows)))
	for _, item := range greatest(items, keep, compare) {
		out = append(out, item.row)
	}
	return out
}

// SortRowsTopErr returns the keep best rows by the keys, the best first. It
// fails when it compares a number of a JSON document with a string that is
// not a number.
func SortRowsTopErr(rows []*Row, keys []SortKey, keep int) ([]*Row, error) {
	s := NewRowSorter(keys, keep)
	for _, r := range rows {
		s.Add(r)
	}
	return s.Rows()
}

// RowSorter is a SORTBY at work, which keeps no more rows than it is to give.
type RowSorter struct {
	keys   []SortKey
	keep   int
	met    int64
	best   extremes[sortItem]
	failed error
}

// NewRowSorter starts a sort for the keep best rows by the keys.
func NewRowSorter(keys []SortKey, keep int) *RowSorter {
	s := &RowSorter{keys: slices.Clone(keys), keep: keep}
	for i := range s.keys {
		s.keys[i].Field = strings.TrimPrefix(s.keys[i].Field, "@")
	}
	s.best.cmp = s.compare
	return s
}

func (s *RowSorter) compare(a, b sortItem) int {
	return compareByKeys(&a, &b, s.keys, func(x, y cell) int {
		jx, jy, ok := jsonCells(a.row, b.row, x, y)
		if !ok {
			return compareSortCells(x, y)
		}
		c, err := CompareJSONSort(jx, jy)
		if err != nil && s.failed == nil {
			s.failed = err
		}
		return c
	})
}

// Add gives the sort a row. It returns the row that is out of the best for
// it, this one or one before, or nil.
func (s *RowSorter) Add(r *Row) *Row {
	s.met++
	item := sortItem{row: r, docID: r.docID}
	if r.grouped {
		item.docID = s.met
	}
	left, _ := s.best.offer(item, s.keep)
	return left.row
}

// Rows are the best rows, the best first.
func (s *RowSorter) Rows() ([]*Row, error) {
	items := s.best.descending()
	if s.failed != nil {
		return nil, s.failed
	}
	out := make([]*Row, len(items))
	for i := range items {
		out[i] = items[i].row
	}
	return out, nil
}

// cmpByFields is positive when a sorts before b by the keys.
func cmpByFields(a, b *sortItem, keys []SortKey) int {
	return compareByKeys(a, b, keys, compareSortCells)
}

// compareByKeys compares two rows key by key. A row without a value for one
// sorts after a row with it in either direction. Equal rows go by their
// numbers, in the direction of the last key.
func compareByKeys(a, b *sortItem, keys []SortKey, compare func(x, y cell) int) int {
	desc := false
	for _, key := range keys[:min(len(keys), maxSortKeys)] {
		desc = key.Desc
		x, y := a.row.cell(key.Field), b.row.cell(key.Field)
		c := 0
		switch {
		case x.present && y.present:
			if c = compare(x, y); !desc {
				c = -c
			}
		case x.present:
			return 1
		case y.present:
			return -1
		}
		if c != 0 {
			return c
		}
	}
	if desc {
		return cmp.Compare(a.docID, b.docID)
	}
	return cmp.Compare(b.docID, a.docID)
}

// jsonSorted reports whether a row's value compares as JSON values do.
func jsonSorted(r *Row, c cell) bool {
	return c.duo || c.sduo || c.dnull || r.doc != nil && r.doc.JSON != nil
}

// jsonCells returns the values of two rows as JSON values, false when neither
// compares as one or either is a list.
func jsonCells(ra, rb *Row, a, b cell) (JSONSortValue, JSONSortValue, bool) {
	if a.isArr || b.isArr || !jsonSorted(ra, a) && !jsonSorted(rb, b) {
		return JSONSortValue{}, JSONSortValue{}, false
	}
	return cellSortValue(a), cellSortValue(b), true
}

func cellSortValue(c cell) JSONSortValue {
	pair := func(first JSONSortValue) JSONSortValue {
		return JSONSortValue{Kind: JSONSortDuo, Inner: &first, Out: c.v}
	}
	switch {
	case c.sduo:
		return pair(JSONSortValue{Kind: JSONSortStr, Str: c.ds})
	case c.dnull:
		return pair(JSONSortValue{Kind: JSONSortNull})
	case c.duo:
		return pair(JSONSortValue{Kind: JSONSortNum, Num: c.f})
	case c.null:
		return JSONSortValue{Kind: JSONSortNull}
	case c.num:
		return JSONSortValue{Kind: JSONSortNum, Num: c.f, Out: c.text()}
	}
	return JSONSortValue{Kind: JSONSortStr, Str: c.v, Out: c.v}
}

// compareSortCells compares numbers as numbers and strings as bytes. A string
// compares with a number as the number it is, equal when it is none. A null
// is less than anything else. Two lists compare as their first items do, and
// a list equals whatever is none.
func compareSortCells(a, b cell) int {
	switch {
	case a.null && b.null:
		return 0
	case a.null:
		return -1
	case b.null:
		return 1
	case a.isArr && b.isArr:
		if len(a.arr) == 0 || len(b.arr) == 0 {
			return cmp.Compare(len(a.arr), len(b.arr))
		}
		return compareSortCells(a.arr[0], b.arr[0])
	case a.isArr || b.isArr:
		return 0
	}
	if !a.num && !b.num {
		return strings.Compare(a.v, b.v)
	}
	x, okX := a.number()
	y, okY := b.number()
	switch {
	case !okX || !okY:
		return 0
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// SortHits returns the keep first of the hits on hash documents sorted by a
// property. Those without it come last, and among equals the one indexed first
// comes first, or last with desc.
func (idx *Index) SortHits(st *store.Store, hits []Hit, by string, desc bool, keep int) []Hit {
	type item struct {
		key Sent
		hit *Hit
	}
	items := make([]item, len(hits))
	for i := range hits {
		items[i] = item{idx.sortKey(st, &hits[i], by), &hits[i]}
	}
	sorted := greatest(items, keep, func(a, b item) int {
		if x, y := a.key.kind == sentNothing, b.key.kind == sentNothing; x != y {
			if x {
				return -1
			}
			return 1
		}
		c := 0
		if a.key.kind == sentNumber && b.key.kind == sentNumber {
			switch {
			case a.key.num < b.key.num:
				c = -1
			case a.key.num > b.key.num:
				c = 1
			}
		} else {
			c = strings.Compare(a.key.text, b.key.text)
		}
		if c == 0 {
			c = cmp.Compare(a.hit.Doc.id, b.hit.Doc.id)
		}
		if desc {
			return c
		}
		return -c
	})
	out := make([]Hit, len(sorted))
	for i, item := range sorted {
		out[i] = *item.hit
	}
	return out
}

// sortKey is what a hit is sorted by: a distance the query yields, what the
// index keeps of a SORTABLE field, or the value read from the key.
func (idx *Index) sortKey(st *store.Store, h *Hit, by string) Sent {
	for _, y := range h.Yields {
		if y[0] == by {
			f, err := strconv.ParseFloat(y[1], 64)
			if err != nil {
				return SentText(y[1])
			}
			return SentNumber(f)
		}
	}
	doc, f := h.Doc, idx.Field(by)
	if f != nil {
		if nums := doc.field(f.pos).nums; f.Type == FieldNumeric && len(nums) > 0 {
			return SentNumber(nums[0])
		}
		if f.Sortable {
			return idx.Kept(doc, f)
		}
	}
	if doc = idx.Content(st, doc.Key); doc != nil {
		if v, ok := FieldValue(idx, doc, by); ok {
			return SentText(v)
		}
	}
	return Sent{}
}
