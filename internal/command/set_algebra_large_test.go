package command

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func TestSetAlgebraListsWhatItCollects(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	members := func(set *store.SetValue) []string { return slices.Sorted(maps.Keys(set.Map())) }
	listed := 0
	for round := range 200 {
		src := &setSources{now: 1000}
		for range 1 + rng.Intn(4) {
			set := &store.SetValue{}
			size := []int{3, 100, 700, 1500}[rng.Intn(4)]
			for range size {
				m := fmt.Sprint(rng.Intn(2000))
				if rng.Intn(20) == 0 && round%2 == 0 {
					set.AddMemberEx(m, int64(500+rng.Intn(2)*1000))
				} else {
					set.AddMember(m)
				}
			}
			src.sets = append(src.sets, set)
			src.locked = append(src.locked, set)
		}
		for name, op := range map[string]setAlgebra{"union": union, "difference": difference, "intersection": intersection} {
			collected := op.collect(src, false)
			if list, ok := op.list(src); ok {
				listed++
				seen := slices.Sorted(slices.Values(list))
				if want := members(collected); !slices.Equal(seen, want) {
					t.Fatalf("round %d: the %s lists %d members, collects %d", round, name, len(seen), len(want))
				}
			}
			stored, timed := op.toStore(src), op.collect(src, true)
			if !slices.Equal(members(stored), members(timed)) || !maps.Equal(stored.MemberExpiries(), timed.MemberExpiries()) {
				t.Fatalf("round %d: the %s stores %d members, want %d", round, name, stored.Card(), timed.Card())
			}
			if stored.Encoding() != timed.Encoding() || stored.SizeOf() != timed.SizeOf() || stored.SizeOf() != stored.RecountSize() {
				t.Fatalf("round %d: the %s is a %s of %d bytes, want a %s of %d", round, name, stored.Encoding(), stored.SizeOf(), timed.Encoding(), timed.SizeOf())
			}
		}
	}
	if listed < 200 {
		t.Fatalf("only %d results were listed", listed)
	}
}
