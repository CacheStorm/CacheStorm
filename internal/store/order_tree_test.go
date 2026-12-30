package store

import (
	"math/rand"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// The order of a big set agrees with a sorted copy of Members through random
// adds, score changes and removals.
func TestSortedSetIndexMatchesSortedMembers(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	v := &SortedSetValue{}
	for step := 0; step < 20000; step++ {
		m := "m" + strconv.Itoa(rng.Intn(400))
		switch rng.Intn(3) {
		case 0, 1:
			v.Add(m, float64(rng.Intn(50)))
		default:
			v.Remove(m)
		}
		if step%500 != 0 {
			continue
		}
		want := make([]SortedEntry, 0, v.Card())
		for m, s := range v.All() {
			want = append(want, SortedEntry{Member: m, Score: s})
		}
		slices.SortFunc(want, compareEntries)
		got := v.GetAllEntries()
		if len(got) != len(want) {
			t.Fatalf("step %d: %d entries, want %d", step, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("step %d: entry %d is %v, want %v", step, i, got[i], want[i])
			}
			if r := v.Rank(want[i].Member, false); r != i {
				t.Fatalf("step %d: rank of %s is %d, want %d", step, want[i].Member, r, i)
			}
			if r := v.Rank(want[i].Member, true); r != len(want)-1-i {
				t.Fatalf("step %d: reverse rank of %s is %d", step, want[i].Member, r)
			}
		}
		rev := v.RangeByRank(1, 5, true)
		for i, e := range rev {
			if e != want[len(want)-2-i] {
				t.Fatalf("step %d: reverse rank %d is %v", step, i+1, e)
			}
		}
		lo, hi := float64(rng.Intn(50)), float64(rng.Intn(50))
		first, last := v.ScoreRanks(lo, true, hi, false)
		n := 0
		for _, e := range want {
			if e.Score > lo && e.Score <= hi {
				n++
			}
		}
		if last-first+1 != n && (n != 0 || last >= first) {
			t.Fatalf("step %d: (%v,%v] holds %d..%d, want %d members", step, lo, hi, first, last, n)
		}
	}
}

// Members filled directly, as the snapshot loader does, get their order on
// first use.
func TestSortedSetIndexBuiltFromMembers(t *testing.T) {
	v := NewSortedSetFrom(map[string]float64{"c": 1, "a": 2, "b": 1})
	got := v.GetAllEntries()
	if len(got) != 3 || got[0].Member != "b" || got[1].Member != "c" || got[2].Member != "a" {
		t.Fatalf("order %v", got)
	}
	v.Add("d", 0)
	if r := v.Rank("d", false); r != 0 {
		t.Fatalf("rank of d %d", r)
	}
	c := v.Clone().(*SortedSetValue)
	c.Remove("d")
	if v.Rank("d", false) != 0 || c.Rank("d", false) != -1 || c.Card() != 3 {
		t.Fatal("clone shares the index")
	}
}

// Readers holding the read lock may read the order of a big set side by side.
func TestSortedSetIndexReadByConcurrentReaders(t *testing.T) {
	v := NewSortedSetFrom(map[string]float64{})
	for i := 0; i < 1000; i++ {
		v.Put("m"+strconv.Itoa(i), float64(i%37))
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v.RLock()
			defer v.RUnlock()
			if got := v.GetAllEntries(); len(got) != 1000 {
				t.Errorf("%d entries", len(got))
			}
		}()
	}
	wg.Wait()
}

// check fails the test when a rule of the tree is broken below n, whose entries
// must sort at or after from, and returns how many there are.
func (n *orderNode) check(t *testing.T, s *memberStore, root bool, from, to *SortedEntry) int {
	t.Helper()
	if n.below == nil {
		if len(n.entries) > orderLeafMax || len(n.entries) == 0 && !root {
			t.Fatalf("a leaf of %d entries", len(n.entries))
		}
		for i, ref := range n.entries {
			e := s.at(ref).entry()
			if i > 0 && s.at(n.entries[i-1]).compare(&e) >= 0 ||
				from != nil && compareEntries(e, *from) < 0 || to != nil && compareEntries(e, *to) >= 0 {
				t.Fatalf("entry %v out of place", e)
			}
		}
		return len(n.entries)
	}
	if len(n.entries) != 0 || len(n.below) > orderBranchMax || root && len(n.below) < 2 {
		t.Fatalf("a branch of %d nodes and %d entries", len(n.below), len(n.entries))
	}
	total := 0
	for i, c := range n.below {
		lo, hi := from, to
		if i > 0 {
			lo = &n.below[i].from
		}
		if i+1 < len(n.below) {
			hi = &n.below[i+1].from
		}
		if got := c.node.check(t, s, false, lo, hi); got != c.count {
			t.Fatalf("a child of %d entries counted as %d", got, c.count)
		}
		total += c.count
	}
	return total
}

func TestOrderTreeAgainstASortedSlice(t *testing.T) {
	for seed := range int64(6) {
		rng := rand.New(rand.NewSource(seed))
		entry := func(i int) SortedEntry {
			return SortedEntry{Member: strconv.Itoa(i % 5000), Score: float64(i / 5000 % 7)}
		}
		var model []SortedEntry
		for i := range int(seed) * 900 {
			model = append(model, entry(i*7))
		}
		nodes := &memberStore{}
		tree := newOrderTree(nodes, itemsOf(nodes, model))
		slices.SortFunc(model, compareEntries)
		grow := true
		for step := range 30000 {
			if step%10000 == 9999 {
				grow = !grow
			}
			e := entry(rng.Intn(35000))
			if seed == 0 && grow {
				e = SortedEntry{Member: "m", Score: float64(step)}
			}
			at, found := slices.BinarySearchFunc(model, e, compareEntries)
			switch {
			case !found && (grow || rng.Intn(8) == 0):
				tree.insert(nodes, nodes.add(e.Member, e.Score))
				model = slices.Insert(model, at, e)
			case !found && len(model) > 0 && !grow:
				at = rng.Intn(len(model))
				tree.remove(nodes, model[at])
				model = slices.Delete(model, at, at+1)
			default:
				tree.remove(nodes, e)
				if found {
					model = slices.Delete(model, at, at+1)
				}
			}
			if tree.count != len(model) {
				t.Fatalf("seed %d step %d: %d entries, want %d", seed, step, tree.count, len(model))
			}
			if got := tree.rank(nodes, e); got != min(at, len(model)) && !found {
				if want, _ := slices.BinarySearchFunc(model, e, compareEntries); got != want {
					t.Fatalf("seed %d step %d: rank %d, want %d", seed, step, got, want)
				}
			}
			if step%499 == 0 || len(model) < 3 {
				if got := tree.root.check(t, nodes, true, nil, nil); got != len(model) {
					t.Fatalf("seed %d step %d: %d entries found, want %d", seed, step, got, len(model))
				}
				checkOrder(t, nodes, tree, model, rng)
				checkOrder(t, nodes, tree.clone(), model, rng)
			}
		}
	}
}

func checkOrder(t *testing.T, nodes *memberStore, tree *orderTree, model []SortedEntry, rng *rand.Rand) {
	t.Helper()
	if len(model) == 0 {
		tree.walk(nodes, 0, true, func(SortedEntry) bool { t.Fatal("an entry in an empty tree"); return false })
		return
	}
	from, reverse := rng.Intn(len(model)), rng.Intn(2) == 0
	if got := tree.at(nodes, from); got != model[from] {
		t.Fatalf("at(%d) = %v, want %v", from, got, model[from])
	}
	if got := tree.countBefore(nodes, func(score float64, member string) bool {
		return compareEntries(SortedEntry{Member: member, Score: score}, model[from]) < 0
	}); got != from {
		t.Fatalf("countBefore = %d, want %d", got, from)
	}
	next, limit := from, rng.Intn(2*len(model))+1
	tree.walk(nodes, from, reverse, func(e SortedEntry) bool {
		if e != model[next] {
			t.Fatalf("walk from %d (reverse %v) at %d: %v, want %v", from, reverse, next, e, model[next])
		}
		if reverse {
			next--
		} else {
			next++
		}
		limit--
		return limit > 0
	})
	if limit > 0 && next != -1 && next != len(model) {
		t.Fatalf("walk from %d (reverse %v) ended at %d", from, reverse, next)
	}
}

func itemsOf(nodes *memberStore, entries []SortedEntry) []orderItem {
	items := make([]orderItem, len(entries))
	for i, e := range entries {
		items[i] = orderItem{e.Score, nodes.add(e.Member, e.Score)}
	}
	return items
}
