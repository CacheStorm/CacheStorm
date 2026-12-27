package search

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Rows given back once they are read, and their documents, must leave what was
// read of them alone.
func TestReusedRows(t *testing.T) {
	idx, err := ParseIndex("idx", []string{"SCHEMA", "n", "NUMERIC", "SORTABLE", "g", "TAG", "SORTABLE", "p", "TAG"})
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewStore()
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 500 {
		k := fmt.Sprint("d", i)
		pairs := []string{"n", fmt.Sprint(r.IntN(50)), "p", fmt.Sprint("p", r.IntN(9))}
		if r.IntN(5) > 0 {
			pairs = append(pairs, "g", fmt.Sprint("G", r.IntN(7)))
		}
		st.Set(k, hashOf(pairs...), store.SetOptions{})
		idx.Touch(st, k)
	}
	query, err := ParseQuery(idx, "*", QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	docs, err := idx.Matches(st, query, QueryOptions{})
	if err != nil || len(docs) != 500 {
		t.Fatalf("%d documents, %v", len(docs), err)
	}
	reducers := []Reducer{
		{Fn: "SUM", Args: []string{"@n"}, As: "sum"},
		{Fn: "TOLIST", Args: []string{"@p"}, As: "list"},
		{Fn: "FIRST_VALUE", Args: []string{"@p", "BY", "@n", "DESC"}, As: "first"},
		{Fn: "COUNT_DISTINCT", Args: []string{"@p"}, As: "kinds"},
	}
	keys := []SortKey{{Field: "@n", Desc: true}, {Field: "@g"}}
	run := func(reuse bool) (groups, sorted []string) {
		projection := idx.NewProjection([]string{"n", "g", "p"}, len(docs))
		rows := idx.RowMaker(len(docs))
		rows.Projected(projection)
		grouping, sorter := NewGrouping([]string{"@g"}, reducers), NewRowSorter(keys, 20)
		row := func(d *Document) *Row {
			r := rows.Row(projection.Document(st, d))
			r.SetDocID(d.ID())
			for _, name := range []string{"n", "g"} {
				r.TakeKept(idx.NamedField(name), true)
			}
			r.LoadAs("p", "p")
			return r
		}
		for _, d := range docs {
			r := row(d)
			if err := grouping.Add(r); err != nil {
				t.Fatal(err)
			}
			if reuse {
				rows.Free(r)
			}
			if left := sorter.Add(row(d)); left != nil && reuse {
				rows.Free(left)
			}
		}
		text := func(rows []*Row, err error) (out []string) {
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				line := ""
				for name := range r.Names() {
					v, _ := r.Value(name)
					line += fmt.Sprintf("%s=%q ", name, v)
				}
				out = append(out, line)
			}
			return out
		}
		return text(grouping.Rows()), text(sorter.Rows())
	}
	groups, sorted := run(true)
	wantGroups, wantSorted := run(false)
	if fmt.Sprint(groups) != fmt.Sprint(wantGroups) || len(groups) != 8 {
		t.Errorf("groups %v, want %v", groups, wantGroups)
	}
	if fmt.Sprint(sorted) != fmt.Sprint(wantSorted) || len(sorted) != 20 {
		t.Errorf("sorted %v, want %v", sorted, wantSorted)
	}
}
