package search

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

func TestValueIndexFindsWhatAScanFinds(t *testing.T) {
	kinds := map[string]func(r *rand.Rand, i int) float64{
		"growing": func(_ *rand.Rand, i int) float64 { return float64(i) },
		"falling": func(_ *rand.Rand, i int) float64 { return float64(-i) },
		"few":     func(r *rand.Rand, _ int) float64 { return float64(r.Intn(4)) },
		"spread":  func(r *rand.Rand, _ int) float64 { return r.NormFloat64() * 100 },
		"odd": func(r *rand.Rand, _ int) float64 {
			return []float64{math.Inf(1), math.Inf(-1), 0, math.Copysign(0, -1), 1e300, 5}[r.Intn(6)]
		},
	}
	for name, number := range kinds {
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(7))
			x := &valueIndex{}
			held := map[*Document][]float64{}
			var docs []*Document
			check := func() {
				size := 0
				for _, nums := range held {
					size += len(nums)
				}
				kept := 0
				var before *filedValue
				for _, run := range x.runs {
					if len(run) == 0 || len(run) > valueRunLimit {
						t.Fatalf("a run of %d", len(run))
					}
					for i := range run {
						if before != nil && compareFiled(*before, run[i]) > 0 {
							t.Fatal("numbers out of order")
						}
						before = &run[i]
					}
					kept += len(run)
				}
				if x.size != size || kept != size || x.docs != len(held) {
					t.Fatalf("holds %d (%d) of %d documents, want %d of %d", x.size, kept, x.docs, size, len(held))
				}
				for range 20 {
					q := numRange{lo: number(r, r.Intn(6000)), hi: number(r, r.Intn(6000)), loOpen: r.Intn(3) == 0, hiOpen: r.Intn(3) == 0}
					if r.Intn(2) == 0 && q.lo > q.hi {
						q.lo, q.hi = q.hi, q.lo
					}
					want := []int64{}
					for d, nums := range held {
						if slices.ContainsFunc(nums, q.holds) {
							want = append(want, d.id)
						}
					}
					slices.Sort(want)
					var span valueSpan
					x.find(q, &span)
					var docs []*Document
					for _, piece := range span.pieces {
						for _, v := range piece {
							docs = append(docs, v.doc)
						}
					}
					if len(docs) != span.count || span.near < span.count {
						t.Fatalf("%d found, counted %d of %d", len(docs), span.count, span.near)
					}
					got := []int64{}
					for _, d := range inOrder(docs) {
						got = append(got, d.id)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("%+v: %d documents, want %d", q, len(got), len(want))
					}
				}
			}
			for i := range 6000 {
				d := &Document{id: int64(i - 1000)}
				nums := []float64{number(r, i)}
				for r.Intn(5) == 0 {
					nums = append(nums, number(r, i))
				}
				x.add(d, nums)
				held[d] = nums
				docs = append(docs, d)
				if r.Intn(3) == 0 {
					gone := docs[r.Intn(len(docs))]
					x.remove(gone, held[gone])
					delete(held, gone)
				}
				if i%600 == 0 {
					check()
				}
			}
			check()
			for _, i := range r.Perm(len(docs)) {
				x.remove(docs[i], held[docs[i]])
				delete(held, docs[i])
				if i%600 == 0 {
					check()
				}
			}
			if len(x.runs) != 0 || x.size != 0 || x.docs != 0 {
				t.Fatalf("%d runs, %d numbers, %d documents left", len(x.runs), x.size, x.docs)
			}
		})
	}
}

func TestInOrder(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for range 2000 {
		width := []int64{10, 1000, 1 << 40}[r.Intn(3)]
		byID := map[int64]*Document{}
		docs := make([]*Document, r.Intn(300))
		for i := range docs {
			id := r.Int63n(width) - width/2
			if byID[id] == nil {
				byID[id] = &Document{id: id}
			}
			docs[i] = byID[id]
		}
		got := inOrder(docs)
		if len(got) != len(byID) {
			t.Fatalf("%d documents, want %d", len(got), len(byID))
		}
		for i, d := range got {
			if byID[d.id] != d || i > 0 && got[i-1].id >= d.id {
				t.Fatalf("document %d at %d", d.id, i)
			}
		}
	}
}

func TestValueIndexTellsDocumentsOfOneIDApart(t *testing.T) {
	x := &valueIndex{}
	var before, after []*Document
	for range 2000 {
		b, a := &Document{id: 5}, &Document{id: 5}
		x.add(b, []float64{1})
		x.add(a, []float64{1})
		before, after = append(before, b), append(after, a)
	}
	for _, d := range before {
		x.remove(d, []float64{1})
	}
	left := map[*Document]bool{}
	for _, run := range x.runs {
		for _, v := range run {
			left[v.doc] = true
		}
	}
	for _, d := range after {
		if !left[d] {
			t.Fatal("removed another document's number")
		}
	}
	if len(left) != len(after) {
		t.Fatalf("%d left, want %d", len(left), len(after))
	}
}
