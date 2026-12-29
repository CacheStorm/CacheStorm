package store

import (
	"math/rand"
	"strings"
	"testing"
)

// A key that comes and goes finds the table there, and what a deleted slot
// leaves behind does not pile up.
func TestKeyTableKeepsSmallTableX(t *testing.T) {
	var table keyTable
	keys := []string{"queue", "a", "b", "c", "d", "e", "f", "g", "h", "i"}
	entries := make([]*Entry, len(keys))
	for i, k := range keys {
		entries[i] = newEntryHolding(k, nil)
	}
	turn := func() {
		for i, k := range keys {
			table.insert(hashKey(k), entries[i])
		}
		for _, k := range keys {
			table.remove(hashKey(k), k)
		}
	}
	turn()
	if n := testing.AllocsPerRun(1000, turn); n != 0 {
		t.Fatalf("%v allocations", n)
	}
	checkTable(t, &table, map[string]*Entry{})
	table.insert(hashKey("a"), entries[1])
	checkTable(t, &table, map[string]*Entry{"a": entries[1]})
}

// ApplyHashPairs against a map, with fields and values whose lengths take
// one or two bytes, repeated fields, and arguments overwritten afterwards.
func TestHashPairsAgainstMapX(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for round := range 60 {
		s := NewStore()
		want := map[string]string{}
		names := 3 + r.Intn(200)
		for range 300 {
			var args [][]byte
			fresh := map[string]string{}
			added := 0
			for range 1 + r.Intn(1+round%4) {
				f := strings.Repeat("f", 1+r.Intn(2)*140) + string(rune('0'+r.Intn(names)))
				v := strings.Repeat("v", r.Intn(200))
				args = append(args, []byte(f), []byte(v))
				fresh[f] = v
			}
			for f, v := range fresh {
				if _, ok := want[f]; !ok {
					added++
				}
				want[f] = v
			}
			got, err := s.ApplyHashPairs("h", false, args)
			if err != nil || got != added {
				t.Fatalf("added %d, want %d (%v)", got, added, err)
			}
			for _, a := range args {
				for i := range a {
					a[i] = '#'
				}
			}
		}
		entry, _ := s.Get("h")
		h := entry.Value.(*HashValue)
		if h.Len() != len(want) {
			t.Fatalf("%d fields, want %d", h.Len(), len(want))
		}
		for f, v := range want {
			if got, ok := h.Get(f); !ok || string(got) != v {
				t.Fatalf("%q: %q %v, want %q", f, got, ok, v)
			}
		}
		size := h.SizeOf()
		if again := h.Clone().SizeOf(); again != size {
			t.Fatalf("size %d, counted anew %d", size, again)
		}
	}
}
