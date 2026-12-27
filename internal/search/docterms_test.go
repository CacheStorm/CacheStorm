package search

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func wordyIndex(t *testing.T) *Index {
	t.Helper()
	idx, err := ParseIndex("idx", []string{"ON", "HASH", "SCORE_FIELD", "own", "SCHEMA",
		"title", "TEXT", "WEIGHT", "3", "body", "TEXT", "PHONETIC", "dm:en", "plain", "TEXT", "NOSTEM", "tag", "TAG"})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func wordyText(r *rand.Rand, most int) string {
	words := []string{"run", "running", "runs", "runner", "fox", "foxes", "jump", "jumped", "smith", "smyth", "the", "blue", "sky", `\+run`, "42"}
	out := make([]string, r.Intn(most+1))
	for i := range out {
		out[i] = words[r.Intn(len(words))]
	}
	return strings.Join(out, " ")
}

// The positions kept for a term are those of the words it was indexed for.
func TestTermPositions(t *testing.T) {
	idx, r := wordyIndex(t), rand.New(rand.NewSource(1))
	for i := range 300 {
		h := hashOf("title", wordyText(r, 6), "body", wordyText(r, 400), "plain", wordyText(r, 20))
		d, ok := idx.Load("k", store.NewEntry(h), false)
		if !ok {
			t.Fatal("not loaded")
		}
		words := idx.wordStream(d)
		for at, term := range d.terms.list {
			var want []int
			for _, w := range words {
				if idx.termAt(term.term, w) {
					want = append(want, w.pos)
				}
			}
			if got := d.terms.positions(at, nil); !slices.Equal(got, want) {
				t.Fatalf("document %d: %q is at %v, want %v", i, term.term, got, want)
			}
			if got := d.terms.find(term.term); got != at {
				t.Fatalf("document %d: %q found at %d, want %d", i, term.term, got, at)
			}
		}
	}
}

// Best is the head of what Search finds, sorted, also after documents were
// changed and removed.
func TestBestIsTheHeadOfSearch(t *testing.T) {
	idx, r, st := wordyIndex(t), rand.New(rand.NewSource(2)), store.NewStore()
	owns := []string{"1", "0.5", "2", "0", "-1", "nan", "inf", "x"}
	write := func() {
		k := fmt.Sprint("d", r.Intn(120))
		if r.Intn(5) == 0 {
			st.Delete(k)
		} else {
			own := "1"
			if r.Intn(4) == 0 {
				own = owns[r.Intn(len(owns))]
			}
			st.Set(k, hashOf("title", wordyText(r, 4), "body", wordyText(r, 30), "tag", wordyText(r, 1), "own", own), store.SetOptions{})
		}
		idx.Touch(st, k)
	}
	queries := []string{"run", "run|fox", "run fox blue", "running -sky", "jum*|sky", `"blue sky"`, "@tag:{fox|run} | blue", "(run ~fox)|smith", "*", "nothing", "@title:(run|fox) sky"}
	for round := range 60 {
		for range 20 {
			write()
		}
		for _, q := range queries {
			for _, scorer := range scorerNames {
				opts := QueryOptions{Scorer: scorer}
				find := func() Node {
					n, err := ParseQuery(idx, q, opts)
					if err != nil {
						t.Fatal(err)
					}
					return n
				}
				want, err := idx.Search(st, find(), opts)
				if err != nil {
					t.Fatal(err)
				}
				all := len(want)
				sortBest(want)
				keep := []int{0, 1, 3, 10, 1000}[r.Intn(5)]
				got, total, err := idx.Best(st, find(), opts, keep)
				if err != nil || total != all {
					t.Fatalf("%s: %d hits, want %d (%v)", q, total, all, err)
				}
				same := func(a, b Hit) bool {
					return a.Doc == b.Doc && (a.Score == b.Score || a.Score != a.Score && b.Score != b.Score)
				}
				if !slices.EqualFunc(got, want[:min(keep, all)], same) {
					t.Fatalf("round %d: the best %d of %s by %s differ", round, keep, q, scorer)
				}
			}
		}
	}
}

// The orders are Redis 8.12's: texts sort as texts, in lower case when the
// index keeps them so, and numbers by all their digits.
func TestSortHits(t *testing.T) {
	idx, err := ParseIndex("idx", []string{"SCHEMA", "n", "NUMERIC", "SORTABLE", "t", "TAG", "SORTABLE", "u", "TAG"})
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewStore()
	texts := []string{"10", "9", "100", "abc", "Zed", "zeb"}
	for i, n := range []string{"1.00000000000002", "1.00000000000001", "10", "9", "-inf", "9"} {
		k := fmt.Sprint(i)
		st.Set(k, hashOf("n", n, "t", texts[i], "u", texts[i]), store.SetOptions{})
		idx.Touch(st, k)
	}
	st.Set("none", hashOf("x", "1", "t", "5"), store.SetOptions{})
	idx.Touch(st, "none")
	for _, c := range []struct {
		by   string
		desc bool
		keep int
		want string
	}{
		{"n", false, 9, "4 1 0 3 5 2 none"},
		{"n", true, 9, "2 5 3 0 1 4 none"},
		{"n", true, 2, "2 5"},
		{"t", false, 9, "0 2 none 1 3 5 4"},
		{"t", true, 3, "4 5 3"},
		{"u", false, 9, "0 2 1 4 3 5 none"},
		{"u", false, 0, ""},
	} {
		n, err := ParseQuery(idx, "*", QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		hits, err := idx.Search(st, n, QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range idx.SortHits(st, hits, c.by, c.desc, c.keep) {
			got = append(got, h.Doc.Key)
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("by %s, desc %v, first %d: %s, want %s", c.by, c.desc, c.keep, g, c.want)
		}
	}
}
