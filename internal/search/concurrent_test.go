package search

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Queries share an index while others write its documents, and each finds what
// was written before it.
func TestQueriesShareAnIndex(t *testing.T) {
	idx, err := ParseIndex("idx", []string{"SCHEMA", "t", "TEXT", "WITHSUFFIXTRIE", "g", "TAG", "SORTABLE", "h", "TAG", "WITHSUFFIXTRIE", "l", "GEO", "n", "NUMERIC", "SORTABLE",
		"v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "1", "DISTANCE_METRIC", "L2"})
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewStore()
	blob := func(f float32) string {
		return string(binary.LittleEndian.AppendUint32(nil, math.Float32bits(f)))
	}
	write := func(k string, i int) {
		st.Set(k, hashOf("t", fmt.Sprintf("common word%d other", i%7), "g", fmt.Sprint("g", i%5), "h", fmt.Sprint("hh", i%5), "l", "1,1", "n", fmt.Sprint(i), "v", blob(float32(i))), store.SetOptions{})
		idx.Touch(st, k)
	}
	for i := range 200 {
		write(fmt.Sprint("d", i), i)
	}
	queries := []string{"common", `"common word3"`, "*ord*", "word*", "@g:{g1|g2}", "@n:[10 90]", "-word1", "common other", "@v:[VECTOR_RANGE 20 $b]", "*=>[KNN 5 @v $b]", "word1|word2",
		"%wor1%", "w'w?rd*'", "@h:{hh*}", "@h:{*h1}", "common ~word2", "@l:[1 1 500 km]", "other word3"}
	scorers := []string{"", "TFIDF", "TFIDF.DOCNORM", "BM25", "BM25STD", "DISMAX", "DOCSCORE"}
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 60 {
				own := fmt.Sprintf("own%d", w)
				if w < 3 {
					write(own, 1000*(w+1)+i)
				}
				opts := QueryOptions{Dialect: 2, Scorer: scorers[(i*5+w)%len(scorers)], Params: map[string]string{"b": blob(7)}}
				q := queries[(i+w)%len(queries)]
				n, err := ParseQuery(idx, q, opts)
				if err != nil {
					t.Errorf("%s: %v", q, err)
					return
				}
				hits, total, err := idx.Best(st, n, opts, 5)
				if err != nil || total == 0 || len(hits) == 0 {
					t.Errorf("%s: %d hits of %d, %v", q, len(hits), total, err)
				}
				steps := []ColumnStep{{Name: "g", Source: Source{Field: idx.NamedField("g"), Fold: true}}}
				groups := NewGrouping([]string{"g"}, []Reducer{{Fn: "COUNT", As: "c"}})
				if ok, err := idx.GroupAll(st, n, opts, steps, groups); err != nil || ok == FindsNearest(n) {
					t.Errorf("%s: grouped %v, %v", q, ok, err)
				}
				if first, _, ok, err := idx.First(st, n, opts, steps, []SortKey{{Field: "@g"}}, 3, true); err != nil || ok && len(first) == 0 {
					t.Errorf("%s: sorted %d, %v", q, len(first), err)
				}
				idx.Profile(st, n, opts, -1)
				idx.Info(st)
				new(IndexManager).SpellCheck(idx, st, n, 1, nil, nil, false)
				if w >= 3 {
					continue
				}
				last := fmt.Sprintf("@n:[%d %d]", 1000*(w+1)+i, 1000*(w+1)+i)
				if n, err = ParseQuery(idx, last, QueryOptions{}); err != nil {
					t.Error(err)
					return
				}
				if docs, err := idx.Matches(st, n, QueryOptions{}); err != nil || len(docs) != 1 || docs[0].Key != own {
					t.Errorf("%s does not find the document just written: %d, %v", last, len(docs), err)
				}
			}
		}()
	}
	wg.Wait()
}
