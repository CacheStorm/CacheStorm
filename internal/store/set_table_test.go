package store

import (
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"
)

func (t *setTable) check(tb testing.TB, want map[string]bool) {
	tb.Helper()
	n := 0
	t.each(func(m string) bool {
		if !want[m] {
			tb.Fatalf("a member of %d bytes that is not in the set: %.40q", len(m), m)
		}
		n++
		return true
	})
	if n != len(want) || t.n != n {
		tb.Fatalf("%d members walked, %d counted, want %d", n, t.n, len(want))
	}
	for m := range want {
		if !t.has(m) {
			tb.Fatalf("%.40q is missing", m)
		}
	}
	for i := 0; i < len(t.dir); i += 1 << (t.depth - t.dir[i].depth) {
		s := t.dir[i]
		short, long, live := 0, 0, 0
		s.each(func(m string) bool {
			live++
			if len(m) > maxPackedMember {
				long++
			} else {
				short += 1 + len(m)
			}
			return true
		})
		if live != s.live || short+s.dead != len(s.texts) || long+s.deadLong != len(s.long) {
			tb.Fatalf("segment %d: %d members, %d and %d dead of %d and %d, counted %d, %d and %d", i,
				s.live, s.dead, s.deadLong, len(s.texts), len(s.long), live, short, long)
		}
		if 2*s.dead > len(s.texts) || 2*s.deadLong > len(s.long) {
			tb.Fatalf("segment %d is mostly dead", i)
		}
	}
}

func setTableMember(rng *rand.Rand) string {
	m := fmt.Sprint(rng.Intn(9000))
	switch rng.Intn(3000) {
	case 0:
		return ""
	case 1:
		return strings.Repeat(m, 200)
	case 2, 3, 4, 5:
		return strings.Repeat("l", maxPackedMember-2+len(m)%4)
	}
	return m
}

func TestSetTableAgainstAMap(t *testing.T) {
	type table struct {
		set  *setTable
		want map[string]bool
	}
	rng := rand.New(rand.NewSource(9))
	tables := []*table{{&setTable{}, map[string]bool{}}}
	kept := map[string]string{}
	for step := range 120000 {
		at := tables[rng.Intn(len(tables))]
		m := setTableMember(rng)
		grow := step/15000%2 == 0
		if at.set.has(m) != at.want[m] {
			t.Fatalf("step %d: has %.40q is %v", step, m, !at.want[m])
		}
		if !at.want[m] && (grow || rng.Intn(4) == 0) {
			at.set.add(m)
			at.want[m] = true
		} else if !grow {
			if at.set.remove(m) != at.want[m] {
				t.Fatalf("step %d: remove %.40q is %v", step, m, !at.want[m])
			}
			delete(at.want, m)
		}
		if step%500 == 0 {
			if view := at.set.draw(); at.want[view] {
				kept[view] = strings.Clone(view)
			}
		}
		if step%5000 == 0 {
			at.set.check(t, at.want)
			copied := &table{at.set.clone(), map[string]bool{}}
			for m := range at.want {
				copied.want[m] = true
			}
			copied.set.check(t, copied.want)
			if tables = append(tables, copied); len(tables) > 3 {
				tables = tables[1:]
			}
		}
	}
	for _, at := range tables {
		at.set.check(t, at.want)
	}
	for view, clone := range kept {
		if view != clone {
			t.Fatalf("a member read as %q became %q", clone, view)
		}
	}
}

func TestSetTableDrawsEveryMemberAlike(t *testing.T) {
	var table setTable
	for i := range 5000 {
		table.add(fmt.Sprint(i))
	}
	for i := 10; i < 5000; i++ {
		table.remove(fmt.Sprint(i))
	}
	picked := map[string]int{}
	for range 3000 {
		picked[table.draw()]++
	}
	for i := range 10 {
		if n := picked[fmt.Sprint(i)]; n < 150 || n > 450 {
			t.Errorf("%d drawn %d times of 3000, want about 300", i, n)
		}
	}
}

func TestBigSetsAreFewAllocations(t *testing.T) {
	for _, n := range []int{200, 1000, 5000, 100000} {
		sets := make([]*SetValue, max(1, 100000/n))
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for i := range sets {
			sets[i] = &SetValue{}
			for m := range n {
				sets[i].AddMember(fmt.Sprintf("m%09d", m))
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		members := float64(n * len(sets))
		bytes := float64(after.HeapAlloc-before.HeapAlloc) / members
		objects := float64(after.HeapObjects-before.HeapObjects) / members
		t.Logf("%d members of 10 bytes: %.1f bytes and %.3f allocations each", n, bytes, objects)
		if bytes > 24 || objects > 0.05 {
			t.Errorf("sets of %d: %.1f bytes and %.3f allocations a member", n, bytes, objects)
		}
		runtime.KeepAlive(sets)
	}
}
