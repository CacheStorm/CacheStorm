package search

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// treeOf makes a random walker over docs and the function that tells what it
// should match in a document, "" for nothing.
func treeOf(r *rand.Rand, docs postings, depth int) (walker, func(*Document) string) {
	everything := listed{docs: docs, everything: true, found: match{kind: matchAny, freq: 1}}
	kind := r.Intn(6)
	if depth == 0 {
		kind = 0
	}
	if kind <= 1 {
		name := fmt.Sprintf("t%d", r.Intn(1000))
		has := map[*Document]bool{}
		l := &listed{found: match{kind: matchValue, term: name}}
		share := []float64{0.02, 0.3, 0.95}[r.Intn(3)]
		for _, d := range docs {
			if r.Float64() < share {
				has[d] = true
				l.docs = l.docs.add(d)
			}
		}
		return l, func(d *Document) string {
			if has[d] {
				return name
			}
			return ""
		}
	}
	n := 2 + r.Intn(3)
	if kind == 2 && r.Intn(3) == 0 {
		n = unionHeapMin() + 1 + r.Intn(5)
		depth = 1
	}
	members := make([]walker, n)
	tells := make([]func(*Document) string, n)
	for i := range members {
		members[i], tells[i] = treeOf(r, docs, depth-1)
	}
	switch kind {
	case 2:
		first := r.Intn(2) == 0
		return newAnyOf(members, first, 1), func(d *Document) string {
			var parts []string
			for _, tell := range tells {
				if s := tell(d); s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) == 0 {
				return ""
			}
			if first {
				return "any1"
			}
			slices.Sort(parts)
			return "any(" + strings.Join(parts, " ") + ")"
		}
	case 3:
		return newAllOf(members, r.Intn(2) == 0, 1), func(d *Document) string {
			var parts []string
			for _, tell := range tells {
				s := tell(d)
				if s == "" {
					return ""
				}
				parts = append(parts, s)
			}
			slices.Sort(parts)
			return "all(" + strings.Join(parts, " ") + ")"
		}
	case 4:
		return &noneOf{listed: everything, member: members[0]}, func(d *Document) string {
			if tells[0](d) == "" {
				return "*"
			}
			return ""
		}
	}
	return &maybe{listed: everything, member: members[0]}, func(d *Document) string {
		if s := tells[0](d); s != "" {
			return s
		}
		return "*"
	}
}

func tellMatch(m *match, first map[*match]bool) string {
	switch {
	case m.kind == matchAny:
		return "*"
	case !m.group():
		return m.term
	case first[m]:
		return "any1"
	}
	parts := make([]string, len(m.children))
	for i, c := range m.children {
		parts[i] = tellMatch(c, first)
	}
	slices.Sort(parts)
	name := "all("
	if m.kind == matchOne {
		name = "any("
	}
	return name + strings.Join(parts, " ") + ")"
}

func firstOnes(w walker, out map[*match]bool) {
	switch w := w.(type) {
	case *anyOf:
		out[&w.found] = w.first
		for _, m := range w.members {
			firstOnes(m, out)
		}
	case *allOf:
		for _, m := range w.members {
			firstOnes(m, out)
		}
	case *noneOf:
		firstOnes(w.member, out)
	case *maybe:
		firstOnes(w.member, out)
	}
}

func TestWalkersFindWhatEachDocumentTells(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	for round := range 4000 {
		var docs postings
		id := int64(-r.Intn(50))
		for range r.Intn(120) {
			id += int64(1 + r.Intn(3)*r.Intn(3))
			docs = docs.add(&Document{id: id})
		}
		w, tell := treeOf(r, docs, 3)
		first := map[*match]bool{}
		firstOnes(w, first)
		jumps := round%2 == 1
		next := int64(firstID)
		for i := 0; ; i++ {
			var want *Document
			for _, d := range docs {
				if d.id >= next && tell(d) != "" {
					want = d
					break
				}
			}
			got := w.seek(next)
			if got != want {
				t.Fatalf("round %d: seek %d: %v, want %v", round, next, got, want)
			}
			if got == nil {
				break
			}
			if s := tellMatch(w.match(), first); s != tell(got) {
				t.Fatalf("round %d: document %d matched %s, want %s", round, got.id, s, tell(got))
			}
			next = got.id + 1
			if jumps {
				next += int64(r.Intn(20))
			}
		}
	}
}

func TestPostingsStayInOrder(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	for range 300 {
		var p postings
		var held []*Document
		for range r.Intn(200) {
			if len(held) > 0 && r.Intn(3) == 0 {
				i := r.Intn(len(held))
				p = p.remove(held[i])
				held = slices.Delete(held, i, i+1)
				continue
			}
			d := &Document{id: int64(r.Intn(60))}
			p = p.add(d)
			held = append(held, d)
		}
		if len(p) != len(held) || !slices.IsSortedFunc(p, func(a, b *Document) int { return int(a.id - b.id) }) {
			t.Fatalf("%d documents of %d, or out of order", len(p), len(held))
		}
		for _, d := range held {
			if !slices.Contains(p, d) {
				t.Fatal("lost a document")
			}
		}
		for at := range p {
			id := int64(r.Intn(70))
			if want := max(at, p.from(id)); p.after(at, id) != want {
				t.Fatalf("after %d, %d: %d, want %d", at, id, p.after(at, id), want)
			}
		}
	}
}
