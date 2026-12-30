package search

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// A phrase is in the documents whose text has its words one after another, a
// repeated word also where it stands once.
func TestPhraseFindsWordsInARow(t *testing.T) {
	idx, err := ParseIndex("idx", []string{"SCHEMA", "a", "TEXT", "b", "TEXT", "NOSTEM"})
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewStore()
	r := rand.New(rand.NewPCG(3, 4))
	words := []string{"run", "running", "cat", "dog", "bird"}
	text := func(n int) string {
		out := make([]string, n)
		for i := range out {
			out[i] = words[r.IntN(len(words))]
		}
		return strings.Join(out, " ")
	}
	for i := range 300 {
		k := fmt.Sprint("d", i)
		st.Set(k, hashOf("a", text(1+r.IntN(20)), "b", text(1+r.IntN(6))), store.SetOptions{})
		idx.Touch(st, k)
	}
	found := 0
	for range 200 {
		phrase := text(2 + r.IntN(3))
		n, err := ParseQuery(idx, `"`+phrase+`"`, QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		docs, err := idx.Matches(st, n, QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for _, d := range docs {
			got = append(got, d.Key)
		}
		for _, d := range idx.cache(st).all {
			if idx.cache(st).exactPhrase(idx, n, d) {
				want = append(want, d.Key)
			}
		}
		if found += len(got); !slices.Equal(got, want) {
			t.Fatalf("%q is in %v, want %v", phrase, got, want)
		}
	}
	if found == 0 {
		t.Error("no phrase was found")
	}
}
