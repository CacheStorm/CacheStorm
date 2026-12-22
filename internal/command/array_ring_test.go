package command

import (
	"math/rand/v2"
	"testing"

	"github.com/cachestorm/cachestorm/internal/sparsearray"
)

func TestResizeRingKeepsNewestInOrder(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 500 {
		ar := sparsearray.New(0)
		var items []string
		put := func(size uint64) {
			cur := uint64(0)
			if ar.InsertIdx != sparsearray.InsertIdxNone {
				cur = (ar.InsertIdx + 1) % size
			}
			v := string(rune('a' + r.IntN(26)))
			ar.Set(cur, v)
			ar.InsertIdx = cur
			items = append(items, v)
			items = items[max(0, len(items)-int(size)):]
		}
		for range 6 {
			size := 1 + r.Uint64N(12)
			ar = resizeRing(ar, size)
			items = items[max(0, len(items)-int(size)):]
			for range r.IntN(20) {
				put(size)
			}
			if ar.Count() != uint64(len(items)) {
				t.Fatalf("%d items, want %d", ar.Count(), len(items))
			}
			for age := range items {
				idx := ar.InsertIdx - uint64(age)
				if uint64(age) > ar.InsertIdx {
					idx += ar.Len()
				}
				if v, _ := ar.Get(idx); v != items[len(items)-1-age] {
					t.Fatalf("size %d age %d: %q, want %q", size, age, v, items[len(items)-1-age])
				}
			}
		}
	}
}

func TestResizeRingStopsAtGap(t *testing.T) {
	ar := sparsearray.New(0)
	for i, v := range []string{"a", "b", "c", "d"} {
		ar.Set(uint64(i), v)
	}
	ar.InsertIdx = 3
	ar.Del(1)
	got := resizeRing(ar, 3)
	if a, _ := got.Get(0); a != "c" || got.Count() != 2 || got.InsertIdx != 1 {
		t.Fatalf("%q, %d items, cursor %d", a, got.Count(), got.InsertIdx)
	}
	ar.Set(1, "b")
	ar.InsertIdx = 2
	ar.Del(2)
	if got := resizeRing(ar, 2); got.Count() != 0 || got.InsertIdx != sparsearray.InsertIdxNone {
		t.Fatalf("cursor on a gap: %d items, cursor %d", got.Count(), got.InsertIdx)
	}
}
