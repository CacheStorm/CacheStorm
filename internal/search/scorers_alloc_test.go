package search

import "testing"

// Scoring runs for every document a query finds: garbage there costs a
// common word more than all the rest of its search.
func TestScoringMakesNoGarbage(t *testing.T) {
	idx, err := ParseIndex("idx", []string{"SCHEMA", "b", "TEXT"})
	if err != nil {
		t.Fatal(err)
	}
	doc := documentOf(idx, "foo bar foo")
	doc.maxFreq = max(doc.maxFreq, 1)
	word := func(term string) *match {
		return &match{kind: matchTerm, term: term, weight: 1, idf: 1.5, freq: 2, holders: 1}
	}
	found := &match{kind: matchOne, weight: 1, children: []*match{word("foo"), word("bar")}}
	e := &scoreEngine{idx: idx, stats: &Stats{Docs: 3, total: 9, score: 1}}
	for _, scorer := range []string{scorerBM25Std, scorerDisMax, scorerDocScore, scorerHamming} {
		if n := testing.AllocsPerRun(100, func() { e.score(scorer, found, doc, false) }); n != 0 {
			t.Errorf("%s: %v allocations a document", scorer, n)
		}
	}
}
