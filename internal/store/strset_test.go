package store

import (
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// strSet behaves as a map[string]struct{} through random adds and removes
// that cross the small and hashed forms both ways, the empty key included.
func TestStrSetMatchesMapX(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	most := strSetText
	defer func() { strSetText = most }()
	for round := 0; round < 40; round++ {
		strSetText = most
		if round%4 == 3 {
			// The text is full early, and the rest goes to further sets.
			strSetText = 100 + r.Intn(20000)
		}
		long := strings.Repeat("x", 100*(round%3))
		var views, copies []string
		s := newStrSet()
		ref := map[string]struct{}{}
		universe := 1 + r.Intn(3000)
		for op := 0; op < 20000; op++ {
			key := ""
			if r.Intn(500) != 0 {
				key = "k" + strconv.Itoa(r.Intn(universe))
				if len(key)%2 == 0 {
					key += long[:min(len(long), 10*len(key))]
				}
			}
			if op%4000 == 0 {
				for _, v := range s.AppendTo(nil) {
					views, copies = append(views, v), append(copies, strings.Clone(v))
				}
			}
			_, had := ref[key]
			if r.Intn(3) == 0 {
				if got := s.Remove(key); got != had {
					t.Fatalf("round %d: Remove(%q) = %v, had %v", round, key, got, had)
				}
				delete(ref, key)
			} else {
				if got := s.Add(key); got == had {
					t.Fatalf("round %d: Add(%q) = %v, had %v", round, key, got, had)
				}
				ref[key] = struct{}{}
			}
			if s.Len() != len(ref) {
				t.Fatalf("round %d: Len = %d, want %d", round, s.Len(), len(ref))
			}
		}
		for k := range ref {
			if !s.Has(k) {
				t.Fatalf("round %d: lost %q", round, k)
			}
		}
		if !slices.Equal(views, copies) {
			t.Fatalf("round %d: keys given out earlier changed", round)
		}
		got := s.AppendTo(nil)
		want := make([]string, 0, len(ref))
		for k := range ref {
			want = append(want, k)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: members differ", round)
		}
		n := 0
		s.Range(func(string) bool { n++; return true })
		if n != len(ref) {
			t.Fatalf("round %d: Range visited %d of %d", round, n, len(ref))
		}
	}
}

// Removing everything from a large set brings it back to the small form,
// and a member costs far less than in a Go map.
func TestStrSetShrinksX(t *testing.T) {
	s := newStrSet()
	for i := 0; i < 5000; i++ {
		s.Add("k" + strconv.Itoa(i))
	}
	if s.table == nil || len(s.table.ctrl) > 5000*2 {
		t.Fatalf("%d members have no table, or a large one", s.Len())
	}
	for i := 0; i < 4998; i++ {
		s.Remove("k" + strconv.Itoa(i))
	}
	if s.table != nil || len(s.text) > 40 || s.Len() != 2 || !s.Has("k4998") || !s.Has("k4999") {
		t.Fatalf("after removing: %d bytes of text, len=%d", len(s.text), s.Len())
	}
}

func BenchmarkStrSet(b *testing.B) {
	for _, size := range []int{4, 1000, 200000} {
		keys := make([]string, size)
		for i := range keys {
			keys[i] = "key:10000" + strconv.Itoa(1000000+i)
		}
		b.Run("add/"+strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i += size {
				s := newStrSet()
				for _, k := range keys {
					s.Add(k)
				}
			}
		})
		s := newStrSet()
		for _, k := range keys {
			s.Add(k)
		}
		b.Run("readd/"+strconv.Itoa(size), func(b *testing.B) {
			for i := range b.N {
				k := keys[i*7919%size]
				s.Remove(k)
				s.Add(k)
			}
		})
		b.Run("list/"+strconv.Itoa(size), func(b *testing.B) {
			out := make([]string, 0, size)
			for i := 0; i < b.N; i += size {
				out = s.AppendTo(out[:0])
			}
		})
	}
}
