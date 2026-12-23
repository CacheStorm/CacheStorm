package search

import (
	"cmp"
	"math"
	"slices"
	"sort"
)

// valueIndex holds a NUMERIC or GEO field's numbers in order, each with the
// document it came from, cut into runs short enough to insert into. A range
// of numbers is found by binary search, whatever the index holds beside it.
type valueIndex struct {
	runs [][]filedValue
	size int
	docs int
}

type filedValue struct {
	num float64
	doc *Document
}

// valueRunLimit is how many numbers a run takes before it is cut in two.
const valueRunLimit = 512

func compareFiled(a, b filedValue) int {
	if c := cmp.Compare(a.num, b.num); c != 0 {
		return c
	}
	return cmp.Compare(a.doc.id, b.doc.id)
}

// runFor returns the run v is in or belongs to.
func (x *valueIndex) runFor(v filedValue) int {
	at := sort.Search(len(x.runs), func(i int) bool {
		run := x.runs[i]
		return compareFiled(run[len(run)-1], v) >= 0
	})
	return min(at, len(x.runs)-1)
}

// add files a document's numbers.
func (x *valueIndex) add(d *Document, nums []float64) {
	if len(nums) == 0 {
		return
	}
	x.docs++
	x.size += len(nums)
	for _, num := range nums {
		x.insert(filedValue{num + 0, d})
	}
}

func (x *valueIndex) insert(v filedValue) {
	if len(x.runs) == 0 {
		x.runs = append(x.runs, []filedValue{v})
		return
	}
	i := x.runFor(v)
	run := x.runs[i]
	at, _ := slices.BinarySearchFunc(run, v, compareFiled)
	if len(run) < valueRunLimit {
		x.runs[i] = slices.Insert(run, at, v)
		return
	}
	if i == len(x.runs)-1 && at == len(run) {
		// Growing numbers, as times are, leave full runs behind.
		x.runs = append(x.runs, []filedValue{v})
		return
	}
	half := len(run) / 2
	upper := slices.Clone(run[half:])
	clear(run[half:])
	x.runs[i] = run[:half]
	x.runs = slices.Insert(x.runs, i+1, upper)
	if at > half {
		i, at = i+1, at-half
	}
	x.runs[i] = slices.Insert(x.runs[i], at, v)
}

// remove takes out the numbers add filed for d.
func (x *valueIndex) remove(d *Document, nums []float64) {
	found := 0
	for _, num := range nums {
		if x.delete(filedValue{num + 0, d}) {
			found++
		}
	}
	x.size -= found
	if found > 0 {
		x.docs--
	}
}

func (x *valueIndex) delete(v filedValue) bool {
	if len(x.runs) == 0 {
		return false
	}
	// A renamed document's old and new selves share an id for a while, so
	// the numbers equal to v are searched for its own document.
	i := x.runFor(v)
	at, ok := slices.BinarySearchFunc(x.runs[i], v, compareFiled)
	for ok && x.runs[i][at].doc != v.doc {
		if at++; at == len(x.runs[i]) {
			i, at = i+1, 0
		}
		ok = i < len(x.runs) && compareFiled(x.runs[i][at], v) == 0
	}
	if !ok {
		return false
	}
	x.runs[i] = slices.Delete(x.runs[i], at, at+1)
	if len(x.runs[i]) == 0 {
		x.runs = slices.Delete(x.runs, i, i+1)
		return true
	}
	// Two neighbours that together fill a quarter of a run become one.
	for _, left := range []int{i - 1, i} {
		if left >= 0 && left+1 < len(x.runs) && len(x.runs[left])+len(x.runs[left+1]) <= valueRunLimit/4 {
			x.runs[left] = append(x.runs[left], x.runs[left+1]...)
			x.runs = slices.Delete(x.runs, left+1, left+2)
			break
		}
	}
	return true
}

// numRange is the numbers from lo to hi, without a bound that is open.
type numRange struct {
	lo, hi         float64
	loOpen, hiOpen bool
}

func (r numRange) holds(v float64) bool {
	return (v > r.lo || v == r.lo && !r.loOpen) && (v < r.hi || v == r.hi && !r.hiOpen)
}

// valueSpan is what a range reaches in an index: the pieces of runs whose
// numbers it holds, and, for the runs it touches, their least and greatest
// numbers and how many they hold.
type valueSpan struct {
	pieces      [][]filedValue
	count       int
	first, last float64
	near        int
}

func (s *valueSpan) touches() bool { return s.near > 0 }

// find adds what r reaches to s.
func (x *valueIndex) find(r numRange, s *valueSpan) {
	if x == nil || math.IsNaN(r.lo) || math.IsNaN(r.hi) || r.lo > r.hi {
		return
	}
	at := sort.Search(len(x.runs), func(i int) bool {
		run := x.runs[i]
		return run[len(run)-1].num >= r.lo
	})
	for ; at < len(x.runs) && x.runs[at][0].num <= r.hi; at++ {
		run := x.runs[at]
		first, last := run[0].num, run[len(run)-1].num
		if s.near == 0 {
			s.first, s.last = first, last
		} else {
			s.first, s.last = min(s.first, first), max(s.last, last)
		}
		s.near += len(run)
		from, to := 0, len(run)
		if !r.holds(first) {
			from = sort.Search(len(run), func(i int) bool { return run[i].num > r.lo || run[i].num == r.lo && !r.loOpen })
		}
		if !r.holds(last) {
			to = sort.Search(len(run), func(i int) bool { return run[i].num > r.hi || run[i].num == r.hi && r.hiOpen })
		}
		if from < to {
			s.pieces = append(s.pieces, run[from:to])
			s.count += to - from
		}
	}
}

// bounds returns the least and greatest numbers, false when there are none.
func (x *valueIndex) bounds() (lo, hi float64, ok bool) {
	if x == nil || len(x.runs) == 0 {
		return 0, 0, false
	}
	last := x.runs[len(x.runs)-1]
	return x.runs[0][0].num, last[len(last)-1].num, true
}

// inOrder sorts documents by id and drops the repeated ones. When their ids
// lie close together each goes straight to its place in a table.
func inOrder(docs []*Document) postings {
	if len(docs) < 2 {
		return docs
	}
	lo, hi := docs[0].id, docs[0].id
	sorted := true
	last := lo - 1
	for _, d := range docs {
		sorted = sorted && d.id > last
		last = d.id
		lo, hi = min(lo, d.id), max(hi, d.id)
	}
	if sorted {
		return docs
	}
	if (hi-lo)/16 > int64(len(docs)) {
		slices.SortFunc(docs, func(a, b *Document) int { return cmp.Compare(a.id, b.id) })
		return slices.Compact(docs)
	}
	table := make([]*Document, hi-lo+1)
	for _, d := range docs {
		table[d.id-lo] = d
	}
	out := docs[:0]
	for _, d := range table {
		if d != nil {
			out = append(out, d)
		}
	}
	return out
}
