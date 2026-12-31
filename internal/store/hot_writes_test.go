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
		h := entry.Value().(*HashValue)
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

// PushList against a slice, from both ends and past one block, with the
// elements overwritten afterwards; what is charged is what the list takes.
func TestPushListAgainstSliceX(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	for range 20 {
		s := NewStore()
		var want []string
		for range 300 {
			left := r.Intn(2) == 0
			var els [][]byte
			for range 1 + r.Intn(6) {
				el := strings.Repeat(string(rune('a'+r.Intn(26))), r.Intn(1+r.Intn(300)))
				els = append(els, []byte(el))
				if left {
					want = append([]string{el}, want...)
				} else {
					want = append(want, el)
				}
			}
			n, err := s.PushList("l", els, left)
			if err != nil || n != len(want) {
				t.Fatalf("length %d, want %d (%v)", n, len(want), err)
			}
			for _, el := range els {
				for i := range el {
					el[i] = '#'
				}
			}
		}
		entry, _ := s.Get("l")
		list := entry.Value().(*ListValue)
		for i, el := range list.Elements() {
			if string(el) != want[i] {
				t.Fatalf("element %d: %q, want %q", i, el, want[i])
			}
		}
		if size, again := list.SizeOf(), list.Clone().SizeOf(); size != again {
			t.Fatalf("size %d, counted anew %d", size, again)
		}
		if d := reaccountIn(s.shards[s.shardIndex("l")], hashKey("l"), "l"); d != 0 {
			t.Fatalf("the list was charged %d too little", d)
		}
	}
	s := NewStore()
	if err := s.Set("str", &StringValue{Data: []byte("x")}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PushList("str", [][]byte{[]byte("a")}, false); err != ErrWrongType {
		t.Fatal(err)
	}
}
