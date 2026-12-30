package search

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// scoreEngine answers a query over a cache: it makes the query's walkers and
// scores what they match.
type scoreEngine struct {
	// reorders is set when a union was built whose members change places as
	// they end, so that what it lists at a document depends on every one
	// before.
	reorders bool
	idx      *Index
	c        *docCache
	stats    *Stats
	// vectors are the query vectors of the query's vector ranges.
	vectors map[*qnode][]float64
	// noTagScore leaves tags out of scores, as RediSearch 8.10's tag
	// readers do when they skip rich results (FT.HYBRID's text subquery).
	noTagScore bool
	// profile counts the seeks of each walker, for FT.PROFILE.
	profile bool
	// payload is the query's PAYLOAD, which HAMMING compares.
	payload    string
	hasPayload bool
	// inNot is set while a NOT's child is built, which need not tell all it
	// matched.
	inNot bool
	// near and last are what spread reads positions into.
	near, last []int
}

func newScoreEngine(idx *Index, c *docCache, vectors map[*qnode][]float64) *scoreEngine {
	return &scoreEngine{idx: idx, c: c, stats: c.stats, vectors: vectors}
}

// ready returns w, counted when the query is profiled.
func (e *scoreEngine) ready(w walker) walker {
	if e.profile {
		return &counted{walker: w}
	}
	return w
}

// isEverything tells whether w finds every document.
func isEverything(w walker) bool {
	l, ok := bare(w).(*listed)
	return ok && l.everything
}

// all is the list of every document.
func (e *scoreEngine) all(weight float64, freq uint32) listed {
	return listed{
		docs: e.c.all, everything: true, about: int(e.c.maxDocID), label: "WILDCARD",
		found: match{kind: matchAny, weight: weight, freq: freq},
	}
}

// build makes the walker of n, nil when n can match nothing. fields are those
// the nodes above n leave its terms.
func (e *scoreEngine) build(n *qnode, fields uint64) walker {
	if n == nil {
		return nil
	}
	fields &= n.mask
	switch n.typ {
	case qToken:
		return e.term(n.str, fields, n.weight)
	case qPrefix, qFuzzy, qWildcardQuery:
		members := make([]walker, len(n.terms))
		for i, t := range n.terms {
			members[i] = e.term(t, fields, 1)
		}
		kind := map[qtype]string{qPrefix: "PREFIX", qFuzzy: "FUZZY", qWildcardQuery: "WILDCARD"}[n.typ]
		return e.union(members, true, n.weight, kind+" - "+n.str)
	case qUnion:
		members := make([]walker, len(n.children))
		for i, c := range n.children {
			members[i] = e.build(c, fields)
		}
		return e.union(members, e.firstOnly(n), n.weight, "UNION")
	case qPhrase:
		return e.intersection(n, fields)
	case qNot:
		outer := e.inNot
		e.inNot = true
		member := e.build(n.children[0], fields)
		e.inNot = outer
		all := e.all(n.weight, 0)
		switch {
		case member == nil:
			return e.ready(&all)
		case isEverything(member):
			return nil
		}
		return e.ready(&noneOf{listed: all, member: member})
	case qOptional:
		member := e.build(n.children[0], fields)
		all := e.all(0, 1)
		switch {
		case member == nil:
			return e.ready(&all)
		case isEverything(member):
			bare(member).(*listed).found.weight = n.weight
			return member
		}
		return e.ready(&maybe{listed: all, member: member, weight: n.weight})
	case qWildcard:
		all := e.all(n.weight, 1)
		return e.ready(&all)
	case qIDs:
		var docs []*Document
		for k := range n.keys {
			if d := e.c.docs[k]; d != nil {
				docs = append(docs, d)
			}
		}
		return e.ready(&listed{docs: inOrder(docs), label: "ID-LIST-SORTED", found: match{kind: matchAny, weight: 1}})
	case qTag:
		return e.tags(n)
	case qNumeric, qGeo:
		return e.numbers(n)
	}
	return e.tested(n)
}

// whole makes the walker of a query all of whose documents are visited.
func (e *scoreEngine) whole(root *qnode) walker {
	w := e.build(root, allFields)
	if a, ok := w.(*anyOf); ok && a.heaped && a.first {
		if s := e.c.spread(a); s != nil {
			return s
		}
	}
	return w
}

// firstOnly tells whether a union is content with its first match: under a
// NOT nothing shows the others, and with a weight of 0 they score nothing.
func (e *scoreEngine) firstOnly(n *qnode) bool { return e.inNot || n.weight == 0 }

// term walks the documents with a term in one of the fields. It is nil when
// the index has not seen the term there since a document first had it.
func (e *scoreEngine) term(term string, fields uint64, weight float64) walker {
	p := e.c.terms[term]
	if p == nil || p.seen&fields == 0 {
		return nil
	}
	if p.seen&^fields == 0 {
		fields = 0
	}
	return e.ready(&listed{
		docs: p.docs, spots: p.spots, fields: fields, label: "TEXT", name: term,
		found: match{kind: matchTerm, term: term, weight: weight, idf: e.stats.idf(p.live), holders: p.live},
	})
}

func (e *scoreEngine) tagged(f *Field, value string, weight float64) walker {
	docs := e.c.tags[f.pos][value]
	if len(docs) == 0 {
		return nil
	}
	found := match{kind: matchTerm, isTag: true, term: value, weight: weight, freq: 1, idf: e.stats.idf(len(docs)), holders: len(docs)}
	if e.noTagScore {
		found.freq = 0
	}
	return e.ready(&listed{docs: docs, label: "TAG", name: value, found: found})
}

func (e *scoreEngine) tags(n *qnode) walker {
	f := e.idx.Field(n.field)
	if f == nil || f.Type != FieldTag {
		return nil
	}
	members := make([]walker, len(n.children))
	for i, c := range n.children {
		want, affix := tagChild(f, c)
		if affix == nil {
			members[i] = e.tagged(f, want, n.weight)
			continue
		}
		if !tagAffixLongEnough(affix, want) {
			continue
		}
		var values []string
		for v := range e.c.tags[f.pos] {
			if affixMatch(affix, want, v) {
				values = append(values, v)
			}
		}
		sort.Strings(values)
		expanded := make([]walker, len(values))
		for j, v := range values {
			expanded[j] = e.tagged(f, v, n.weight)
		}
		members[i] = e.union(expanded, true, n.weight, "PREFIX - "+want)
	}
	return e.union(members, e.firstOnly(n), n.weight, "TAG")
}

// union joins the members that can match. One alone needs no union, and
// beside a member that finds everything the others make no difference when
// the first match is enough.
func (e *scoreEngine) union(members []walker, first bool, weight float64, name string) walker {
	members = slices.DeleteFunc(members, func(w walker) bool { return w == nil })
	if first {
		if i := slices.IndexFunc(members, isEverything); i >= 0 {
			return members[i]
		}
	}
	switch len(members) {
	case 0:
		return nil
	case 1:
		return members[0]
	}
	u := newAnyOf(members, first, weight)
	e.reorders = e.reorders || len(members) > 2 && !u.heaped
	u.name = name
	return e.ready(u)
}

// intersection joins the walkers of a phrase's children. Those that find
// everything are left out, unless there is nothing else.
func (e *scoreEngine) intersection(n *qnode, fields uint64) walker {
	if len(n.children) == 1 {
		return e.build(n.children[0], fields)
	}
	var members []walker
	var everything walker
	for _, c := range n.children {
		w := e.build(c, fields)
		switch {
		case w == nil:
			return nil
		case isEverything(w):
			everything = w
		default:
			members = append(members, w)
		}
	}
	switch len(members) {
	case 0:
		return everything
	case 1:
		return members[0]
	}
	a := newAllOf(members, n.exact || n.inOrder, n.weight)
	switch {
	case n.exact:
		words := n.phrase()
		if terms := phraseTerms(words, members); terms != nil {
			lists := make([][]int, len(terms))
			a.accept = func(d *Document) bool {
				for i, t := range terms {
					lists[i] = d.terms.positions(int(t.spots[t.at].at), lists[i][:0])
				}
				return withinSlop(lists, 0, true)
			}
			break
		}
		a.accept = func(d *Document) bool { return e.c.exactPhrase(e.idx, words, d) }
	case n.hasSlop:
		var near nearness
		a.accept = func(d *Document) bool { return near.within(e, a.match(), d, n.slop, n.inOrder) }
	case n.inOrder:
		var near nearness
		a.accept = func(d *Document) bool { return near.within(e, a.match(), d, math.MaxInt32, true) }
	}
	return e.ready(a)
}

// phraseTerms are the walkers of an exact phrase's words, whose places in a
// document they are at give the words' positions. It is nil when a word has none
// such, or could be a stem, a sound or a synonym group by its first character.
func phraseTerms(phrase *qnode, members []walker) []*listed {
	var terms []*listed
	for _, m := range members {
		if l, ok := bare(m).(*listed); ok && l.spots != nil {
			terms = append(terms, l)
		}
	}
	words := phrase.children
	if len(words) > 0 && words[0].typ == qIDs {
		words = words[1:]
	}
	if len(words) != len(terms) {
		return nil
	}
	for i, w := range words {
		if w.typ != qToken || w.str != terms[i].name || w.str == "" || strings.IndexByte("+<~", w.str[0]) >= 0 {
			return nil
		}
	}
	return terms
}

// tested walks the documents a MISSING, GEOSHAPE or vector range clause holds
// for, each of which is tried.
func (e *scoreEngine) tested(n *qnode) walker {
	l := &listed{label: map[qtype]string{qMissing: "MISSING", qVector: "ID-LIST-SORTED"}[n.typ], found: match{kind: matchValue, weight: 1}}
	if n.typ == qVector {
		l.found.vector = n
	}
	f := e.idx.Field(n.field)
	for _, d := range e.c.all {
		if e.holds(n, f, d) {
			l.docs = append(l.docs, d)
		}
	}
	if n.typ != qVector {
		if len(l.docs) == 0 {
			return nil
		}
		return e.ready(l)
	}
	// How many documents a vector range finds is not known before it is
	// walked.
	switch {
	case n.byScore:
		l.label = "METRIC SORTED BY SCORE - VECTOR DISTANCE"
	case n.yield != "":
		l.label = vectorMetricType
	}
	if f != nil {
		for _, d := range e.c.all {
			if d.field(f.pos).vec != nil {
				l.about++
			}
		}
	}
	return e.ready(l)
}

func (e *scoreEngine) holds(n *qnode, f *Field, d *Document) bool {
	if f == nil {
		return false
	}
	v := d.field(f.pos)
	switch n.typ {
	case qMissing:
		return len(v.strs) == 0 && v.words.from == v.words.to && len(v.nums) == 0 && v.vec == nil && v.shape == nil && len(v.raw) == 0
	case qGeoShape:
		return f.Type == FieldGeoShape && n.shape != nil && v.shape != nil && geoshapeMatch(n.dist, v.shape, n.shape)
	case qVector:
		return f.Vector != nil && e.vectors != nil && v.vec != nil && f.Vector.distance(v.vec, e.vectors[n]) <= n.radius
	}
	return false
}

// numbers walks the documents with a number a NUMERIC or GEO filter holds.
// FT.PROFILE names the walker by the numbers around the filter's, and
// estimates it by how many those are.
func (e *scoreEngine) numbers(n *qnode) walker {
	f := e.idx.Field(n.field)
	if f == nil {
		return nil
	}
	span := e.c.reach(f, n)
	if !span.touches() {
		return nil
	}
	docs := make([]*Document, 0, span.count)
	for _, piece := range span.pieces {
		for _, v := range piece {
			if n.typ == qNumeric || n.geoHolds(v.num) {
				docs = append(docs, v.doc)
			}
		}
	}
	l := &listed{docs: inOrder(docs), about: min(span.near, e.c.values[f.pos].docs), found: match{kind: matchValue, weight: 1, freq: 1}}
	if n.typ == qNumeric {
		l.label, l.name = "NUMERIC", numericRangeTerm(span.first, span.last)
	} else {
		l.label, l.name = "GEO", geoRangeTerm(span.first, span.last)
	}
	return e.ready(l)
}

// terms lists the terms and tags of a match, in the order of the query.
func (m *match) terms(out []string) []string {
	for _, c := range m.children {
		out = c.terms(out)
	}
	if m.kind == matchTerm && m.term != "" {
		out = append(out, m.term)
	}
	return out
}

// scored is a document's score and, when asked for, its explanation.
type scored struct {
	score   float64
	explain *ScoreExplain
}
