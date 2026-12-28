package store

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

func checkTable(t *testing.T, table *keyTable, want map[string]*Entry) {
	t.Helper()
	if table.len() != len(want) {
		t.Fatalf("len %d, want %d", table.len(), len(want))
	}
	seen := 0
	for key, e := range table.all() {
		seen++
		if want[key] != e {
			t.Fatalf("the walk met %q with the wrong entry", key)
		}
	}
	if seen != len(want) {
		t.Fatalf("the walk met %d keys, want %d", seen, len(want))
	}
	for key, e := range want {
		if table.get(key) != e {
			t.Fatalf("get %q is not its entry", key)
		}
	}
	for i := 0; i < len(table.dir); {
		s := table.dir[i]
		live, used := 0, 0
		for g := range s.groups {
			for at := range groupSlots {
				ctrl := s.groups[g].ctrl >> (8 * at) & 0xFF
				if (ctrl >= ctrlLive) != (s.groups[g].slots[at] != nil) {
					t.Fatal("a control byte and its slot differ")
				}
				if ctrl != ctrlEmpty {
					used++
				}
				if ctrl >= ctrlLive {
					live++
				}
			}
		}
		if live != s.live || used != s.used {
			t.Fatalf("segment counts %d live %d used, has %d and %d", s.live, s.used, live, used)
		}
		span := 1 << (table.depth - s.depth)
		for j := range span {
			if table.dir[i+j] != s {
				t.Fatal("a segment's places in the directory differ")
			}
		}
		i += span
	}
}

// Random changes against a Go map, growing past several splits and shrinking
// to nothing again.
func TestKeyTableAgainstMap(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	var table keyTable
	want := map[string]*Entry{}
	keys := make([]string, 12000)
	for i := range keys {
		keys[i] = "k" + strconv.Itoa(i) + strings.Repeat("x", r.Intn(4)*r.Intn(50))
	}
	for step, grow := range []int{90, 50, 10, 70, 30, 0} {
		for range 20000 {
			key := keys[r.Intn(len(keys))]
			h := hashKey(key)
			if r.Intn(100) < grow {
				e := newEntryHolding(key, nil)
				if slot := table.slot(h, key); slot != nil {
					*slot = e
				} else {
					table.insert(h, e)
				}
				want[key] = e
			} else {
				table.remove(h, key)
				delete(want, key)
			}
		}
		t.Logf("step %d: %d keys, %d places", step, len(want), len(table.dir))
		checkTable(t, &table, want)
	}
	for key := range want {
		table.remove(hashKey(key), key)
		delete(want, key)
	}
	checkTable(t, &table, want)
	if table.dir != nil {
		t.Fatal("an empty table keeps its directory")
	}
}

func TestKeyTablePresize(t *testing.T) {
	for _, n := range []int{1, 7, 100, 1000, 5000} {
		var table keyTable
		table.presize(n)
		segments := len(table.dir)
		want := map[string]*Entry{}
		for i := range n {
			key := strconv.Itoa(i)
			e := newEntryHolding(key, nil)
			table.insert(hashKey(key), e)
			want[key] = e
		}
		checkTable(t, &table, want)
		if len(table.dir) != segments {
			t.Errorf("%d keys split a table made for them", n)
		}
	}
}

// A scan meets every key that stays exactly once while the table around it
// grows, splits and shrinks between the pages.
func TestKeyTableScanWhileResizing(t *testing.T) {
	for seed := range int64(30) {
		r := rand.New(rand.NewSource(seed))
		var table keyTable
		stay := 1 + r.Intn(3000)
		for i := range stay {
			key := "stay" + strconv.Itoa(i)
			table.insert(hashKey(key), newEntryHolding(key, nil))
		}
		var passing []string
		seen := map[string]int{}
		pos, pages, growing := uint64(0), 0, true
		for {
			next := table.scanPage(pos, 1+r.Intn(20), func(e *Entry) bool {
				seen[e.Key()]++
				return true
			})
			if next == 0 {
				break
			}
			if next <= pos {
				t.Fatalf("the cursor went from %d to %d", pos, next)
			}
			pos = next
			if pages++; pages%20 == 0 {
				growing = !growing
			}
			for range r.Intn(300) {
				if growing {
					key := "pass" + strconv.Itoa(r.Int())
					table.insert(hashKey(key), newEntryHolding(key, nil))
					passing = append(passing, key)
				} else if len(passing) > 0 {
					key := passing[len(passing)-1]
					passing = passing[:len(passing)-1]
					table.remove(hashKey(key), key)
				}
			}
		}
		for i := range stay {
			if n := seen["stay"+strconv.Itoa(i)]; n != 1 {
				t.Fatalf("seed %d: key %d of %d met %d times", seed, i, stay, n)
			}
		}
		for key, n := range seen {
			if n != 1 {
				t.Fatalf("seed %d: %s met %d times", seed, key, n)
			}
		}
	}
}

func TestEntryHoldsItsKey(t *testing.T) {
	for n := range 300 {
		key := strings.Repeat("k", n)
		e := newEntryFor(key, &StringValue{})
		e.Touch()
		e.SetIdleSeconds(100)
		e.SetLFUCount(200)
		if e.Key() != key {
			t.Fatalf("a key of %d bytes came back as %q", n, e.Key())
		}
		if idle := e.IdleSeconds(); idle < 99 || idle > 102 || e.LFUCount() != 200 {
			t.Fatalf("a key of %d bytes: idle %d, counter %d", n, idle, e.LFUCount())
		}
		moved := e.rehome("other")
		if moved.Key() != "other" || moved.LFUCount() != 200 || e.Key() != key {
			t.Fatal("rehome mixed up the keys")
		}
	}
	e := NewEntry(&StringValue{})
	e.SetIdleSeconds(1 << 40)
	if e.Key() != "" || e.LastAccess() != 0 {
		t.Fatalf("key %q, last access %d", e.Key(), e.LastAccess())
	}
}

func BenchmarkKeyTable(b *testing.B) {
	for _, size := range []int{100, 4000, 100000} {
		keys := make([]string, size)
		entries := make([]*Entry, size)
		m := make(map[string]*Entry)
		var table keyTable
		for i := range keys {
			keys[i] = "key:10000" + strconv.Itoa(1000000+i*7919%size)
			entries[i] = newEntryHolding(keys[i], nil)
			m[keys[i]] = entries[i]
			if table.get(keys[i]) == nil {
				table.insert(hashKey(keys[i]), entries[i])
			}
		}
		name := strconv.Itoa(size)
		b.Run("get/map/"+name, func(b *testing.B) {
			for i := range b.N {
				_ = m[keys[i%size]]
			}
		})
		b.Run("get/table/"+name, func(b *testing.B) {
			for i := range b.N {
				_ = table.get(keys[i%size])
			}
		})
		b.Run("fill/map/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i += size {
				m := make(map[string]*Entry)
				for j, key := range keys {
					m[key] = entries[j]
				}
			}
		})
		b.Run("fill/table/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i += size {
				var table keyTable
				for j, key := range keys {
					table.insert(hashKey(key), entries[j])
				}
			}
		})
	}
}
