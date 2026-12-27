package store

import (
	"math"
	"strconv"
	"testing"
	"unsafe"
)

func TestEntryFitsFortyEightBytes(t *testing.T) {
	if n := unsafe.Sizeof(Entry{}); n > 48 {
		t.Fatalf("Entry is %d bytes, want at most 48", n)
	}
}

// Go allocates in classes of 96, 112 and 128 bytes: one more word in one of
// these costs every key of its type 16.
func TestCollectionsFitNinetySixBytes(t *testing.T) {
	for name, n := range map[string]uintptr{
		"ListValue":      unsafe.Sizeof(ListValue{}),
		"HashValue":      unsafe.Sizeof(HashValue{}),
		"SetValue":       unsafe.Sizeof(SetValue{}),
		"SortedSetValue": unsafe.Sizeof(SortedSetValue{}),
	} {
		if n > 96 {
			t.Errorf("%s is %d bytes, want at most 96", name, n)
		}
	}
}

// The packed form of a sorted set holds integers apart from other scores.
func TestPackedScores(t *testing.T) {
	scores := []float64{
		0, 1, -1, 62, 63, -64, 0.5, -0.5, 1e15, 1790000000000, 1 << 53, -(1 << 53), 1<<53 + 2, -(1<<53 + 2),
		1e19, -1e19, 1e300, 5e-324, math.MaxFloat64, math.Inf(1), math.Inf(-1),
	}
	v := NewSortedSet(0)
	want := map[string]float64{}
	for round := range 3 {
		for i, score := range scores {
			m := strconv.Itoa((i + round) % len(scores))
			v.Put(m, score)
			want[m] = score
			if got, count := v.SizeOf(), v.RecountSize(); got != count {
				t.Fatalf("SizeOf %d, counted %d", got, count)
			}
		}
		last := math.Inf(-1)
		for m, score := range v.All() {
			if score != want[m] || score < last {
				t.Fatalf("round %d: member %s has %v after %v, want %v", round, m, score, last, want[m])
			}
			last = score
		}
	}
	v.Put("zero", math.Copysign(0, -1))
	if math.Signbit(v.Score("zero")) {
		t.Fatal("-0 kept its sign")
	}
	for m := range want {
		v.Remove(m)
		if got, count := v.SizeOf(), v.RecountSize(); got != count {
			t.Fatalf("after Remove: SizeOf %d, counted %d", got, count)
		}
	}
	if v.Card() != 1 {
		t.Fatalf("%d members left", v.Card())
	}
}
