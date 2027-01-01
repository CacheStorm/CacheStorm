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
		v.ranked.check(t)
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
	var table textTable
	model := map[string]*nodeText{}
	for step := range 60000 {
		m := strconv.Itoa(rng.Intn(9000))
		h := hashKey(m)
		grow := step/15000%2 == 0
		if slot := table.slot(h, m); (slot != nil) != (model[m] != nil) || slot != nil && *slot != model[m] {
			t.Fatalf("step %d: %s is not what was put there", step, m)
		} else if slot == nil && (grow || rng.Intn(4) == 0) {
			model[m] = &newFieldNode(m, nil).nodeText
			table.insert(h, model[m])
		} else if slot != nil && !grow {
			table.remove(h, m)
			delete(model, m)
		}
		if step%5000 != 0 {
			continue
		}
		copied := table.clone()
		for _, each := range []*textTable{&table, &copied} {
			seen := map[string]*nodeText{}
			each.each(func(slot **nodeText) bool { seen[(*slot).string()] = *slot; return true })
			if !maps.Equal(seen, model) || each.n != len(model) {
				t.Fatalf("step %d: %d members walked, %d counted, want %d", step, len(seen), each.n, len(model))
			}
		}
	}
}

func TestMemberNodeKeepsMembersOfAnyLength(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 15, 16, 30, 31, 32, 253, 254, 255, 256, 257, 70000} {
		member := strings.Repeat("\xffm", n/2+1)[:n]
		var nodes memberStore
		node := nodes.at(nodes.add(member, 1.5))
		if node.member() != member || node.score() != 1.5 {
			t.Errorf("a member of %d bytes came back with %d, score %v", n, len(node.member()), node.score())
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

// check fails the test when the parts of r do not agree.
func (r *rankedSet) check(t *testing.T) {
	t.Helper()
	r.order.root.check(t, &r.nodes, true, nil, nil)
	words, live := 0, 0
	for i, b := range r.nodes.blocks {
		if b.used > b.size || b.live > b.used || r.nodes.sparse(uint32(i)) {
			t.Fatalf("block %d has %d live words of %d used of %d", i, b.live, b.used, b.size)
		}
		left := uint32(0)
		for word := uint32(0); word < b.used; {
			node := b.at(word)
			if !node.lost() {
				left += uint32(node.words())
				live++
				if slot := r.slot(hashKey(node.member()), node.member()); slot == nil || *slot != memberRef(uint32(i)<<refWordBits|word) {
					t.Fatalf("the table does not have the node of %q", node.member())
				}
			}
			word += uint32(node.words())
		}
		if left != b.live {
			t.Fatalf("block %d has %d live words, counted %d", i, left, b.live)
		}
		words += int(left)
	}
	if words != r.nodes.words || live != r.table.n || live != r.order.count {
		t.Fatalf("%d nodes of %d words, counted %d; %d in the table, %d in the order", live, words, r.nodes.words, r.table.n, r.order.count)
	}
}

// anyScore returns scores of every width a node has for them.
func anyScore(rng *rand.Rand) float64 {
	switch rng.Intn(9) {
	case 0:
		return float64(1_700_000_000 + rng.Intn(1e8))
	case 1:
		return float64(1_700_000_000_000 + rng.Int63n(1e11))
	case 2:
		return rng.NormFloat64()
	case 3:
		return math.Inf(rng.Intn(2)*2 - 1)
	case 4:
		return []float64{math.MaxFloat64, math.SmallestNonzeroFloat64, 1 << 53, -1e300, 0.1, math.Copysign(0, -1)}[rng.Intn(6)]
	}
	return float64(rng.Intn(9)-4) / 2
}

func TestMemberNodeKeepsScores(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for range 20000 {
		for _, member := range []string{"", "abc", strings.Repeat("m", 40)} {
			a, b := anyScore(rng), anyScore(rng)
			var nodes memberStore
			node := nodes.at(nodes.add(member, a))
			if math.Float64bits(node.score()) != math.Float64bits(a) {
				t.Fatalf("score %v came back as %v", a, node.score())
			}
			if node.fits(b) {
				node.setScore(b)
				a = b
			}
			if math.Float64bits(node.score()) != math.Float64bits(a) || node.member() != member || node.lost() {
				t.Fatalf("score %v, member %q: %v, %q", a, member, node.score(), node.member())
			}
		}
	}
}

// A set made of another with other scores has each member's own, whether or not
// its node had room for it.
func TestSortedSetResultsWithScoresOfAnyWidth(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for round := range 60 {
		n := 200 + rng.Intn(3000)
		v, want := NewSortedSet(0), map[string]float64{}
		for i := range n {
			m := fmt.Sprint("m", i)
			want[m] = anyScore(rng)
			v.Put(m, want[m])
		}
		factor := []float64{1, 0.5, 0.1, 1 << 40}[round%4]
		scaled := map[string]float64{}
		for m, s := range want {
			scaled[m] = s * factor
		}
		r := v.Rescored(func(s float64) float64 { return s * factor })
		r.checkAgainst(t, "rescored", scaled)
		others, merged := map[string]float64{}, maps.Clone(scaled)
		for range []int{20, 2000}[round%2] {
			m := fmt.Sprint("m", rng.Intn(2*n))
			others[m] = anyScore(rng)
		}
		for m, s := range others {
			if _, ok := scaled[m]; ok {
				s = max(s, scaled[m])
			}
			merged[m] = s
		}
		r.MergedWith(maps.All(others), func(theirs, ours float64) float64 { return max(theirs, ours) }).checkAgainst(t, "merged", merged)
		r.checkAgainst(t, "rescored, after a merge", scaled)
		v.checkAgainst(t, "the first", want)
	}
}

// A member's score may change often and widely: its node moves once at most.
func TestSortedSetNodesMoveOnce(t *testing.T) {
	v, want := NewSortedSet(0), map[string]float64{}
	rng := rand.New(rand.NewSource(3))
	for i := range 60000 {
		m := fmt.Sprint("m", i%3000)
		want[m] = anyScore(rng)
		v.Put(m, want[m])
	}
	v.checkAgainst(t, "after many scores", want)
	used := 0
	for _, b := range v.ranked.nodes.blocks {
		used += int(b.size) * wordSize
	}
	if most := 3000 * 2 * 24; used > most {
		t.Errorf("3000 members take %d bytes of nodes, more than %d", used, most)
	}
}

// Members read before a set changed stay as they were, through adds, removals
// and new scores that make its store give blocks up.
func TestSortedSetStoreGivesBlocksUp(t *testing.T) {
	for seed := range int64(4) {
		rng := rand.New(rand.NewSource(seed))
		v, want := NewSortedSet(0), map[string]float64{}
		long := []int{8, 60, 700, 40000}[seed]
		var read, copies []string
		for step := range []int{60000, 60000, 20000, 1500}[seed] {
			m := strconv.Itoa(rng.Intn(6000))
			m += strings.Repeat("-", int(hashKey(m)%uint64(long)))
			grow := step/7000%2 == 0
			if _, ok := want[m]; ok && !grow {
				v.Remove(m)
				delete(want, m)
			} else if grow || rng.Intn(5) == 0 {
				want[m] = anyScore(rng)
				v.Put(m, want[m])
			}
			if step%997 == 0 {
				v.checkAgainst(t, fmt.Sprintf("seed %d step %d", seed, step), want)
				for _, e := range v.RangeByRank(0, 20, false) {
					read, copies = append(read, e.Member), append(copies, strings.Clone(e.Member))
				}
				if step%3 == 0 {
					v = v.Clone().(*SortedSetValue)
				}
			}
		}
		if !slices.Equal(read, copies) {
			t.Fatal("a member that had been read changed")
		}
		for m := range want {
			v.Remove(m)
		}
		if v.Card() != 0 || v.ranked.nodes.words != 0 {
			t.Fatalf("%d members and %d words left", v.Card(), v.ranked.nodes.words)
		}
	}
}
