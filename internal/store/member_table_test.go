package store

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func (v *SortedSetValue) checkAgainst(t *testing.T, what string, want map[string]float64) {
	t.Helper()
	if got := maps.Collect(v.All()); !maps.Equal(got, want) || v.Card() != len(want) {
		t.Fatalf("%s: %d members, card %d, want %d", what, len(got), v.Card(), len(want))
	}
	entries := v.GetAllEntries()
	if len(entries) != len(want) || !slices.IsSortedFunc(entries, compareEntries) {
		t.Fatalf("%s: %d entries in order %v", what, len(entries), slices.IsSortedFunc(entries, compareEntries))
	}
	for _, e := range entries {
		if score, ok := v.GetScore(e.Member); !ok || score != e.Score || want[e.Member] != score {
			t.Fatalf("%s: %q has score %v %v, %v in the order, want %v", what, e.Member, score, ok, e.Score, want[e.Member])
		}
	}
	if v.ranked != nil {
		v.ranked.order.root.check(t, true, nil, nil)
	}
	if got, want := v.SizeOf(), v.RecountSize(); got != want {
		t.Fatalf("%s: SizeOf %d, counted %d", what, got, want)
	}
}

func randomScores(rng *rand.Rand, n, below int) map[string]float64 {
	m := make(map[string]float64, n)
	for range n {
		m[strings.Repeat("k", rng.Intn(40))+strconv.Itoa(rng.Intn(below))] = float64(rng.Intn(200))
	}
	return m
}

// Sets made of others share their members and leave them as they were.
func TestSortedSetsMadeOfOthers(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for round := range 60 {
		a := randomScores(rng, 200+rng.Intn(4000), 3000)
		b := randomScores(rng, []int{0, 3, 100, 3000}[round%4], 3000)
		va, vb := NewSortedSetFrom(a), NewSortedSetFrom(b)
		if !va.Ranked() {
			t.Fatal("a big set is not ranked")
		}
		union := maps.Clone(a)
		for m, score := range b {
			union[m] += score
		}
		merged := va.MergedWith(vb.All(), func(x, y float64) float64 { return x + y })
		merged.checkAgainst(t, "merged", union)

		left := maps.Clone(a)
		for m := range b {
			delete(left, m)
		}
		va.Without(maps.Keys(b)).checkAgainst(t, "without", left)

		negated := maps.Clone(a)
		for m := range negated {
			negated[m] = -negated[m] / 3
		}
		va.Rescored(func(s float64) float64 { return -s / 3 }).checkAgainst(t, "rescored", negated)
		va.Subset(va.GetAllEntries()).checkAgainst(t, "subset", a)

		for m := range a {
			switch rng.Intn(3) {
			case 0:
				merged.Remove(m)
				delete(union, m)
			case 1:
				merged.Put(m, 7)
				union[m] = 7
			}
		}
		merged.checkAgainst(t, "merged and changed", union)
		va.checkAgainst(t, "the first", a)
		vb.checkAgainst(t, "the second", b)
	}
}

func TestSortedSetOfEntriesIsWhatPutMakes(t *testing.T) {
	for _, entries := range [][]SortedEntry{
		{},
		{{"b", 1}, {"a", 1}, {"", math.Inf(1)}, {"c", math.Copysign(0, -1)}, {"d", 1.5}},
		{{strings.Repeat("x", zsetSmallBytes+1), 1}, {"y", 0}},
	} {
		put := NewSortedSet(0)
		for _, e := range entries {
			put.Put(e.Member, e.Score)
		}
		of := NewSortedSetOf(entries)
		if string(of.zl()) != string(put.zl()) || of.zn != put.zn || (of.ranked == nil) != (put.ranked == nil) {
			t.Fatalf("%d entries: %q (%d), Put makes %q (%d)", len(entries), of.zl(), of.zn, put.zl(), put.zn)
		}
		if of.SizeOf() != put.SizeOf() || !slices.Equal(of.GetAllEntries(), put.GetAllEntries()) {
			t.Fatalf("%d entries: size %d and %d", len(entries), of.SizeOf(), put.SizeOf())
		}
	}
}

func TestMemberTableAgainstAMap(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	var table memberTable
	model := map[string]*memberNode{}
	for step := range 60000 {
		m := strconv.Itoa(rng.Intn(9000))
		h := hashKey(m)
		grow := step/15000%2 == 0
		if slot := table.slot(h, m); (slot != nil) != (model[m] != nil) || slot != nil && *slot != model[m] {
			t.Fatalf("step %d: %s is not what was put there", step, m)
		} else if slot == nil && (grow || rng.Intn(4) == 0) {
			model[m] = newMemberNode(m, 1)
			table.insert(h, model[m])
		} else if slot != nil && !grow {
			table.remove(h, m)
			delete(model, m)
		}
		if step%5000 != 0 {
			continue
		}
		copied := table.clone()
		for _, each := range []*memberTable{&table, &copied} {
			seen := map[string]*memberNode{}
			each.each(func(slot **memberNode) bool { seen[(*slot).member()] = *slot; return true })
			if !maps.Equal(seen, model) || each.n != len(model) {
				t.Fatalf("step %d: %d members walked, %d counted, want %d", step, len(seen), each.n, len(model))
			}
		}
	}
}

func TestMemberNodeKeepsMembersOfAnyLength(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 15, 16, 253, 254, 255, 256, 257, 70000} {
		member := strings.Repeat("\xffm", n/2+1)[:n]
		node := newMemberNode(member, 1.5)
		if node.member() != member || node.score != 1.5 {
			t.Errorf("a member of %d bytes came back with %d, score %v", n, len(node.member()), node.score)
		}
		z := NewSortedSet(0)
		for i := range 200 {
			z.Add(fmt.Sprint(i), float64(i))
		}
		z.Add(member, -1)
		if got := z.At(0).Member; got != member {
			t.Errorf("the set has a member of %d bytes in place of %d", len(got), n)
		}
	}
}
