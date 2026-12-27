package search

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// An index caught up with beside the writes, in batches, holds what one read
// at once does.
func TestCatchingUpBesideWrites(t *testing.T) {
	schema := []string{"SCHEMA", "t", "TEXT", "WITHSUFFIXTRIE", "g", "TAG", "SORTABLE", "n", "NUMERIC"}
	idx, err := ParseIndex("idx", schema)
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewStore()
	idx.Open(st)
	ask := func(idx *Index, q string) (keys []string) {
		n, err := ParseQuery(idx, q, QueryOptions{})
		if err != nil {
			t.Error(err)
			return nil
		}
		docs, err := idx.Matches(st, n, QueryOptions{})
		if err != nil {
			t.Error(err)
		}
		for _, d := range docs {
			keys = append(keys, d.Key)
		}
		slices.Sort(keys)
		return keys
	}
	var writers, readers sync.WaitGroup
	for w := range 3 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := range 6000 {
				k := fmt.Sprintf("d%d-%d", w, i*7%1500)
				if i%11 == 0 {
					st.Delete(k)
				} else {
					st.Set(k, hashOf("t", fmt.Sprintf("Common running word%d", i%50), "g", fmt.Sprintf("a,b%d,a", i%9), "n", fmt.Sprint(i%100), "x", "1"), store.SetOptions{})
				}
				idx.Touch(st, k)
			}
		}()
	}
	done := make(chan struct{})
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-done:
				return
			default:
				ask(idx, "common")
			}
		}
	}()
	writers.Wait()
	close(done)
	readers.Wait()
	altered, err := idx.Alter([]string{"x", "NUMERIC"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ask(idx, "common")
	fresh, err := ParseIndex("idx", append(slices.Clone(schema), "x", "NUMERIC"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"*", "common", "run", "*ommon", "word7 -word8", "@g:{b3}", "@g:{a}", "@n:[5 9]", "@x:[1 1]", `"running word3"`} {
		if got, want := ask(altered, q), ask(fresh, q); len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s: %d documents, want %d", q, len(got), len(want))
		}
	}
	c, whole := altered.cache(st), fresh.cache(st)
	if len(c.terms) != len(whole.terms) || len(c.all) != len(whole.all) || len(c.table.order) != len(c.all) || len(c.table.docs)-len(c.table.free) != len(c.all) {
		t.Errorf("%d terms and %d documents, want %d and %d; %d slots", len(c.terms), len(c.all), len(whole.terms), len(whole.all), len(c.table.docs))
	}
}
