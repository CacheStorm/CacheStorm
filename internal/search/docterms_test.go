package search

import (
	"fmt"
	"math/rand"
	"reflect"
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
	idx, r, st := wordyIndex(t), rand.New(rand.NewSource(1)), store.NewStore()
	for i := range 300 {
		h := hashOf("title", wordyText(r, 6), "body", wordyText(r, 400), "plain", wordyText(r, 20))
		st.Set("k", h, store.SetOptions{})
		idx.Touch(st, "k")
		c, done := idx.reading(st)
		d := c.docs["k"]
		if d == nil {
			t.Fatal("not indexed")
		}
		words := c.wordStream(idx, d)
		for at := range d.terms.list {
			term := c.list.at(d.terms.list[at].in).text
			var want []int
			for _, w := range words {
				if idx.termAt(term, w) {
					want = append(want, w.pos)
				}
			}
			if got := d.terms.positions(at, nil); !slices.Equal(got, want) {
				t.Fatalf("document %d: %q is at %v, want %v", i, term, got, want)
			}
			if got := c.find(&d.terms, term); got != at {
				t.Fatalf("document %d: %q found at %d, want %d", i, term, got, at)
			}
		}
		done()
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

// The postings hold what those of an index made anew do, whatever documents
// came and went, and few that are gone.
func TestPostingsAfterChanges(t *testing.T) {
	idx, r, st := wordyIndex(t), rand.New(rand.NewSource(3)), store.NewStore()
	idx.Open(st)
	listed := func(c *docCache) map[string][]string {
		out := make(map[string][]string)
		if used := len(c.list.all) - len(c.list.free); used != len(c.terms) {
			t.Fatalf("%d terms have %d numbers", len(c.terms), used)
		}
		for text, p := range c.terms {
			if c.list.at(p.number) != p {
				t.Fatalf("%q does not have its number", text)
			}
			for i, d := range p.docs {
				if d.gone {
					continue
				}
				if text != p.text || d.terms.list[p.spots[i].at].in != p.number || i > 0 && p.docs[i-1].id > d.id {
					t.Fatalf("%q lists %q in a wrong place", text, d.Key)
				}
				out[text] = append(out[text], fmt.Sprint(d.Key, " ", p.spots[i].freq))
			}
			if gone := len(p.docs) - p.live; len(out[text]) != p.live || gone*goneShare > len(p.docs) {
				t.Fatalf("%q: %d live documents listed, %d counted, %d gone", text, len(out[text]), p.live, gone)
			}
			slices.Sort(out[text])
		}
		return out
	}
	const keys = 60
	for round := range 200 {
		for range r.Intn(90) {
			k, touch := fmt.Sprint("d", r.Intn(keys)), idx.Touch
			switch r.Intn(7) {
			case 0:
				st.Delete(k)
			case 1:
				to := fmt.Sprint("d", r.Intn(keys))
				if entry, ok := st.Get(k); ok && to != k {
					st.Set(to, entry.Value().Clone(), store.SetOptions{})
					st.Delete(k)
					idx.TouchRenamed(st, k, to)
				}
				continue
			case 2:
				touch = idx.TouchKept
			case 3:
				touch = idx.TouchCond
			}
			if st.Exists(k) || r.Intn(3) > 0 {
				st.Set(k, hashOf("title", wordyText(r, 3), "body", fmt.Sprint(wordyText(r, 20), " rare", r.Intn(300)), "tag", wordyText(r, 2)), store.SetOptions{})
			}
			touch(st, k)
		}
		idx.Open(st)
		fresh := wordyIndex(t)
		fresh.Open(st)
		got, want := listed(idx.cache(st)), listed(fresh.cache(st))
		if len(got) != len(want) {
			t.Fatalf("round %d: %d terms, want %d", round, len(got), len(want))
		}
		for text, docs := range want {
			if !slices.Equal(got[text], docs) {
				t.Fatalf("round %d: %q is in %v, want %v", round, text, got[text], docs)
			}
		}
		for _, q := range []string{"*", "@tag:{run}", "@tag:{sky}", "-run"} {
			found := func(idx *Index) []string {
				n, err := ParseQuery(idx, q, QueryOptions{})
				if err != nil {
					t.Fatal(err)
				}
				docs, err := idx.Matches(st, n, QueryOptions{})
				if err != nil {
					t.Fatal(err)
				}
				out := make([]string, len(docs))
				for i, d := range docs {
					out[i] = d.Key
				}
				slices.Sort(out)
				return out
			}
			if got, want := found(idx), found(fresh); !slices.Equal(got, want) {
				t.Fatalf("round %d: %s finds %v, want %v", round, q, got, want)
			}
		}
	}
}

// A union spread over the documents finds what its heap does, by the same
// members.
func TestSpreadUnionWalksAsTheHeap(t *testing.T) {
	idx, r, st := wordyIndex(t), rand.New(rand.NewSource(8)), store.NewStore()
	idx.Open(st)
	spread := 0
	for round := range 150 {
		for range 1 + r.Intn(60) {
			k := fmt.Sprint("d", r.Intn(200))
			if idx.Touch(st, k); r.Intn(4) == 0 {
				st.Delete(k)
				continue
			}
			words := make([]string, 1+r.Intn(6))
			for i := range words {
				words[i] = fmt.Sprint("ab", r.Intn(90))
			}
			st.Set(k, hashOf([]string{"title", "body", "plain"}[r.Intn(3)], strings.Join(words, " ")), store.SetOptions{})
		}
		n, err := ParseQuery(idx, []string{"ab*", "@title:ab*", "@body|plain:ab*", "ab1*"}[r.Intn(4)], QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		c, done := idx.reading(st)
		if err := c.fillTerms(idx, n); err != nil {
			t.Fatal(err)
		}
		heap := newScoreEngine(idx, c, nil).build(n, allFields)
		e := newScoreEngine(idx, c, nil)
		w := e.whole(n)
		if heap == nil || w == nil {
			if heap != nil || w != nil {
				t.Fatal("one of the walkers is missing")
			}
			done()
			continue
		}
		if _, ok := w.(*spreadUnion); ok {
			spread++
		}
		for id := int64(firstID); ; {
			a, b := heap.seek(id), w.seek(id)
			if a != b {
				t.Fatalf("round %d: at %d the heap finds %v, the other %v", round, id, a, b)
			}
			if a == nil {
				break
			}
			x, y := e.score(scorerTFIDF, heap.match(), a, true), e.score(scorerTFIDF, w.match(), a, true)
			if !reflect.DeepEqual(x, y) {
				t.Fatalf("round %d: %s matches %v in the heap, %v in the other", round, a.Key, x, y)
			}
			id = a.id + 1 + int64(r.Intn(2)*r.Intn(5))
		}
		done()
	}
	if spread < 50 {
		t.Errorf("only %d unions were spread", spread)
	}
}
