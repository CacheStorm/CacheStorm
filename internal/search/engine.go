package search

import (
	"math"
	"sort"
)

// scoreEngine builds RediSearch's iterators for a query over a cache and
// scores the documents its root reads.
type scoreEngine struct {
	idx   *Index
	c     *docCache
	stats *Stats
	view  *engineView
	rest  int64
	// profile wraps each iterator in a counting one, for FT.PROFILE.
	profile bool
	// payload is the query's PAYLOAD, which HAMMING compares.
	payload    string
	hasPayload bool
	// inNot is set while a NOT's child is built: its unions are quick.
	inNot bool
}

func (e *scoreEngine) wrap(it rsIter) rsIter {
	if it == nil || !e.profile {
		return it
	}
	return &profIter{rsIter: it}
}

// engineView is a cache's documents by id and its NUMERIC fields' documents
// in id order, kept until the next write.
type engineView struct {
	byID  map[int64]*Document
	nums  map[int][]*Document
	maxID int64
}

func (c *docCache) engineView(idx *Index) *engineView {
	if c.engine != nil {
		return c.engine
	}
	v := &engineView{byID: make(map[int64]*Document, len(c.docs)), nums: make(map[int][]*Document)}
	all := make([]*Document, 0, len(c.docs))
	for _, d := range c.docs {
		v.byID[d.id] = d
		v.maxID = max(v.maxID, d.id)
		all = append(all, d)
	}
	SortByID(all)
	for i := range idx.Fields {
		if idx.Fields[i].Type != FieldNumeric {
			continue
		}
		for _, d := range all {
			if len(d.field(i).nums) > 0 {
				v.nums[i] = append(v.nums[i], d)
			}
		}
	}
	c.engine = v
	return v
}

// needsEngine reports whether a query has a union or intersection whose
// children score: only then do RediSearch's iterators score a document
// differently from the sum of what it matches.
func needsEngine(n *qnode) bool {
	if n == nil {
		return false
	}
	switch n.typ {
	case qPrefix, qFuzzy, qWildcardQuery:
		// A quick union scores the first term it finds a document in, in
		// an order its reading changes.
		return true
	case qUnion, qPhrase, qOptional:
		if len(n.children) > 1 || n.typ == qOptional {
			return true
		}
	case qTag:
		if len(n.children) > 1 {
			return true
		}
	}
	for _, c := range n.children {
		if needsEngine(c) {
			return true
		}
	}
	return false
}

func newScoreEngine(idx *Index, c *docCache, stats *Stats) *scoreEngine {
	return &scoreEngine{idx: idx, c: c, stats: stats, view: c.engineView(idx), rest: -c.minID}
}

// docID numbers documents from 1 as Redis does: those a rebuild read
// (ids -n to -1) first, then the ones written since (ids 1, 2, ...).
func (e *scoreEngine) docID(d *Document) int64 {
	return e.rawDocID(d.id)
}

// rawDocID is the id of the document the cache numbers raw.
func (e *scoreEngine) rawDocID(raw int64) int64 {
	if raw < 0 {
		return raw + e.rest + 1
	}
	return raw + e.rest
}

func (e *scoreEngine) doc(id int64) *Document {
	raw := id - e.rest
	if id <= e.rest {
		raw--
	}
	return e.view.byID[raw]
}

// maxID is the last document id RediSearch gave, which its wildcard,
// negation and optional iterators run to, a deleted document's included.
func (e *scoreEngine) maxID() int64 {
	top := e.rest
	if e.view.maxID > 0 {
		top += e.view.maxID
	}
	return max(top, e.c.maxDocID)
}

func (e *scoreEngine) entries(docs []*Document, term string, tag bool) []postingEntry {
	out := make([]postingEntry, 0, len(docs))
	for _, d := range docs {
		if tag {
			freq := uint32(1)
			if e.stats.noTagScore {
				freq = 0
			}
			out = append(out, postingEntry{id: e.docID(d), mask: math.MaxUint64, freq: freq})
			continue
		}
		tf := d.terms[term]
		out = append(out, postingEntry{id: e.docID(d), mask: tf.mask, freq: tf.freq})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// reader opens a term's reader, nil when the term's inverted index never
// took it in the fields of mask, as Redis_OpenReader returns none: the
// index keeps the fields of documents since deleted.
func (e *scoreEngine) reader(term string, mask uint64, weight float64) rsIter {
	docs := e.c.terms[term]
	if len(docs) == 0 {
		return nil
	}
	if e.c.termMasks[term]&mask == 0 {
		return nil
	}
	r := newTermReader(e.entries(docs, term, false), mask, weight, e.stats.idf(len(docs)))
	r.profTerm, r.cur.term = term, term
	return e.wrap(r)
}

func (e *scoreEngine) tagReader(f *Field, value string, weight float64) rsIter {
	docs := e.c.tags[f.pos][value]
	if len(docs) == 0 {
		return nil
	}
	r := newTermReader(e.entries(docs, value, true), math.MaxUint64, weight, e.stats.idf(len(docs)))
	r.profType, r.profTerm, r.cur.term = "TAG", value, value
	r.cur.tagDocs = len(docs)
	return e.wrap(r)
}

// newUnion is build_union: empty children are dropped, a quick union of
// a wildcard is the wildcard, and a single child stands alone.
func (e *scoreEngine) newUnion(its []rsIter, quick bool, weight float64, queryType string) rsIter {
	var kept []rsIter
	for _, it := range its {
		if !isEmptyIter(it) {
			kept = append(kept, it)
		}
	}
	if quick {
		for _, it := range kept {
			if isWildcardIter(it) {
				return it
			}
		}
	}
	switch len(kept) {
	case 0:
		return nil
	case 1:
		return kept[0]
	}
	u := newUnionIter(kept, quick, weight)
	u.queryType = queryType
	return e.wrap(u)
}

// quickUnion tells whether a union node's iterator stops at its first
// child: under a NOT, or with a weight of 0.
func (e *scoreEngine) quickUnion(n *qnode) bool { return e.inNot || n.weight == 0 }

func (e *scoreEngine) list(n *qnode) rsIter {
	var ids []int64
	for _, d := range e.view.byID {
		if ok, _ := e.idx.Match(n, d, QueryOptions{}, e.stats); ok {
			ids = append(ids, e.docID(d))
		}
	}
	if len(ids) == 0 && n.typ != qVector {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	l := newListIter(ids)
	l.profType = map[qtype]string{qGeo: "GEO", qMissing: "MISSING", qVector: "ID-LIST-SORTED"}[n.typ]
	if n.typ == qVector {
		// A vector range is a lazy iterator, empty or not until it is
		// read.
		switch {
		case n.byScore:
			l.profType = "METRIC SORTED BY SCORE - VECTOR DISTANCE"
		case n.yield != "":
			l.profType = vectorMetricType
		}
		if f := e.idx.Field(n.field); f != nil {
			for _, d := range e.view.byID {
				if d.field(f.pos).vec != nil {
					l.hint++
				}
			}
		}
	}
	return e.wrap(l)
}

func (e *scoreEngine) build(n *qnode, mask uint64) rsIter {
	if n == nil {
		return nil
	}
	mask &= n.mask
	switch n.typ {
	case qToken:
		return e.reader(n.str, mask, n.weight)
	case qUnion:
		its := make([]rsIter, len(n.children))
		for i, c := range n.children {
			its[i] = e.build(c, mask)
		}
		return e.newUnion(its, e.quickUnion(n), n.weight, "UNION")
	case qPhrase:
		if len(n.children) == 1 {
			return e.build(n.children[0], mask)
		}
		// new_intersection_iterator: wildcards go when anything else is
		// there, an empty child empties it, a single child stands alone.
		var kept []rsIter
		var wildcard rsIter
		seen := false
		for _, c := range n.children {
			it := e.build(c, mask)
			if isWildcardIter(it) {
				if !seen {
					wildcard = it
				}
				continue
			}
			seen, wildcard = true, nil
			kept = append(kept, it)
		}
		if len(kept) == 0 {
			return wildcard
		}
		for _, it := range kept {
			if isEmptyIter(it) {
				return nil
			}
		}
		if len(kept) == 1 {
			return kept[0]
		}
		var relevant func(*rsResult) bool
		switch {
		case n.exact:
			relevant = func(r *rsResult) bool { d := e.doc(r.docID); return d != nil && e.idx.exactPhrase(n, d) }
		case n.hasSlop || n.inOrder:
			// SLOP and INORDER are checked on the result read, as
			// RediSearch's intersection does.
			slop := math.MaxInt32
			if n.hasSlop {
				slop = n.slop
			}
			relevant = func(r *rsResult) bool { return e.withinRange(r, slop, n.inOrder) }
		}
		return e.wrap(newIntersectIter(kept, n.exact || n.inOrder, n.weight, relevant))
	case qPrefix, qFuzzy, qWildcardQuery:
		var its []rsIter
		for _, t := range n.terms {
			if it := e.reader(t, mask, 1); it != nil {
				its = append(its, it)
			}
		}
		return e.newUnion(its, true, n.weight, map[qtype]string{qPrefix: "PREFIX", qFuzzy: "FUZZY", qWildcardQuery: "WILDCARD"}[n.typ]+" - "+n.str)
	case qNot:
		inNot := e.inNot
		e.inNot = true
		child := e.build(n.children[0], mask)
		e.inNot = inNot
		switch {
		case isEmptyIter(child):
			w := newWildcardIter(e.maxID(), n.weight)
			w.cur.freq = 0
			return e.wrap(w)
		case isWildcardIter(child):
			return nil
		}
		return e.wrap(newNotIter(child, e.maxID(), n.weight))
	case qOptional:
		child := e.build(n.children[0], mask)
		switch {
		case isEmptyIter(child):
			return e.wrap(newWildcardIter(e.maxID(), 0))
		case isWildcardIter(child):
			child.base().cur.weight = n.weight
			return child
		}
		return e.wrap(newOptionalIter(child, e.maxID(), n.weight))
	case qWildcard:
		return e.wrap(newWildcardIter(e.maxID(), n.weight))
	case qIDs:
		var ids []int64
		seen := make(map[int64]bool, len(n.keys))
		for k := range n.keys {
			if d := e.c.docs[k]; d != nil {
				if id := e.docID(d); !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		return e.wrap(newIDListIter(ids))
	case qTag:
		return e.tag(n)
	case qNumeric:
		return e.numeric(n)
	case qGeo:
		return e.geo(n)
	}
	return e.list(n)
}

// numeric reads a NUMERIC filter as RediSearch 8.12 does: a reader for
// each range of the field's range tree the filter reaches, in a union
// that stops at its first match. A reader returns each document once,
// when one of its values passes the filter; its estimate is the range's
// document count.
func (e *scoreEngine) numeric(n *qnode) rsIter {
	f := e.idx.Field(n.field)
	if f == nil || f.Type != FieldNumeric {
		return nil
	}
	t := e.c.numTrees[f.pos]
	if t == nil {
		return nil
	}
	pass := func(v float64) bool {
		return (v > n.lo || v == n.lo && n.loIncl) && (v < n.hi || v == n.hi && n.hiIncl)
	}
	ranges := t.find(n.lo, n.hi)
	its := make([]rsIter, 0, len(ranges))
	for _, r := range ranges {
		entries := make([]postingEntry, 0, r.docs)
		for i, en := range r.entries {
			if i == 0 || r.entries[i-1].doc != en.doc {
				entries = append(entries, postingEntry{id: e.rawDocID(en.doc), freq: 1})
			}
			k := len(entries) - 1
			if pass(en.val) {
				entries[k].mask = 1
			}
		}
		rd := newTermReader(entries, 1, 1, 0)
		rd.cur.typ = resNumeric
		rd.profType, rd.profTerm = "NUMERIC", numericRangeTerm(r.min, r.max)
		its = append(its, e.wrap(rd))
	}
	return e.newUnion(its, true, 1, "NUMERIC")
}

// geo reads a GEO filter as RediSearch 8.12 does: for each geohash box the
// circle covers (calc_ranges), a GEO reader per range of the field's tree
// the box's hashes reach, all in one union that stops at its first match.
// A reader returns the range's documents a point of which is within the
// radius, whether or not the point is in the box.
func (e *scoreEngine) geo(n *qnode) rsIter {
	f := e.idx.Field(n.field)
	if f == nil || f.Type != FieldGeo || !rsValidCoords(n.lon, n.lat) || !(n.radius > 0) {
		return nil
	}
	t := e.c.numTrees[f.pos]
	if t == nil {
		return nil
	}
	var its []rsIter
	for _, box := range rsGeoRangesFor(n.lon, n.lat, n.radius*geoMeters[n.unit]) {
		if box[0] == box[1] {
			continue
		}
		for _, r := range t.find(float64(box[0]), float64(box[1])) {
			entries := make([]postingEntry, 0, r.docs)
			for i, en := range r.entries {
				if i == 0 || r.entries[i-1].doc != en.doc {
					entries = append(entries, postingEntry{id: e.rawDocID(en.doc), freq: 1})
				}
				if n.geoHolds(en.val) {
					entries[len(entries)-1].mask = 1
				}
			}
			rd := newTermReader(entries, 1, 1, 0)
			rd.cur.typ = resNumeric
			rd.profType, rd.profTerm = "GEO", geoRangeTerm(r.min, r.max)
			its = append(its, e.wrap(rd))
		}
	}
	return e.newUnion(its, true, 1, "GEO")
}

func (e *scoreEngine) tag(n *qnode) rsIter {
	f := e.idx.Field(n.field)
	if f == nil || f.Type != FieldTag {
		return nil
	}
	one := func(c *qnode) rsIter {
		want, affix := tagChild(f, c)
		if affix == nil {
			return e.tagReader(f, want, n.weight)
		}
		if !tagAffixLongEnough(affix, want) {
			return nil
		}
		var values []string
		for v := range e.c.tags[f.pos] {
			if affixMatch(affix, want, v) {
				values = append(values, v)
			}
		}
		sort.Strings(values)
		var its []rsIter
		for _, v := range values {
			if it := e.tagReader(f, v, n.weight); it != nil {
				its = append(its, it)
			}
		}
		return e.newUnion(its, true, n.weight, "PREFIX - "+want)
	}
	if len(n.children) == 1 {
		return one(n.children[0])
	}
	its := make([]rsIter, len(n.children))
	for i, c := range n.children {
		its[i] = one(c)
	}
	return e.newUnion(its, e.quickUnion(n), n.weight, "TAG")
}

// matchedTerms reads the root to its end and lists, for each document,
// the terms of its result's term readers in tree order, as RediSearch's
// IndexResult_GetMatchedTerms does.
func (e *scoreEngine) matchedTerms(root *qnode) map[*Document][]string {
	it := e.build(root, allFields)
	out := make(map[*Document][]string)
	if it == nil {
		return out
	}
	var collect func(r *rsResult, terms []string) []string
	collect = func(r *rsResult, terms []string) []string {
		switch {
		case r.typ&(resUnion|resIntersect) != 0:
			for _, c := range r.children {
				terms = collect(c, terms)
			}
		case r.typ == resTerm && r.term != "":
			terms = append(terms, r.term)
		}
		return terms
	}
	for {
		rc, r := it.read()
		if rc == readEOF {
			return out
		}
		if rc != readOK || r == nil {
			continue
		}
		if d := e.doc(r.docID); d != nil {
			if _, seen := out[d]; !seen {
				out[d] = collect(r, nil)
			}
		}
	}
}

// scored is a document's score and, when asked for, its explanation.
type scored struct {
	score   float64
	explain *ScoreExplain
}

// scores reads the root to its end and scores each document it returns,
// explaining each score when explain is set.
func (e *scoreEngine) scores(root *qnode, scorer string, explain bool) map[*Document]scored {
	it := e.build(root, allFields)
	out := make(map[*Document]scored)
	if it == nil {
		return out
	}
	for {
		rc, r := it.read()
		if rc == readEOF {
			return out
		}
		if rc != readOK || r == nil {
			continue
		}
		d := e.doc(r.docID)
		if d == nil {
			continue
		}
		if _, seen := out[d]; !seen {
			var x *ScoreExplain
			if explain {
				x = &ScoreExplain{}
			}
			var s scored
			s.score, s.explain = e.score(scorer, r, d, x)
			out[d] = s
		}
	}
}

func (e *scoreEngine) bm25(r *rsResult, d *Document, x *ScoreExplain) float64 {
	switch {
	case r.typ == resTerm:
		return e.term(r.weight, r.idf, float64(r.freq), d, x, r.term)
	case r.typ&(resUnion|resIntersect) != 0:
		ret := 0.0
		x.split(len(r.children))
		for i, c := range r.children {
			ret += e.bm25(c, d, x.child(i))
		}
		x.explain("(Weight %.2f * children BM25 %.2f)", r.weight, ret)
		return ret * r.weight
	case r.typ == resVirtual && r.freq != 0 && r.weight != 0:
		return e.term(r.weight, 1, 1, d, x, "*")
	}
	x.explain("Irrelevant token -> score is 0")
	return 0
}

func (e *scoreEngine) term(weight, idf, f float64, d *Document, x *ScoreExplain, term string) float64 {
	const k1, b = float32(1.2), float32(0.75)
	avg := e.stats.avgLen()
	norm := float64(1-b) + float64(b*float32(d.length))/avg
	ret := weight * idf * f * float64(k1+1) / (f + float64(k1)*norm)
	x.explain("%s: (%.2f = Weight %.2f * IDF %.2f * (F %.2f * (k1 1.2 + 1)) / (F %.2f + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len %d / Average Doc Len %.2f)))",
		term, ret, weight, idf, f, f, d.length, avg)
	return ret
}
