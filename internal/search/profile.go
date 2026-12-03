package search

import (
	"fmt"
	"math"
	"strconv"

	"github.com/cachestorm/cachestorm/internal/store"
)

// IterProfile is one iterator of FT.PROFILE's "Iterators profile": its
// type, what it reads, how often it was read and, for readers, how many
// documents it expects.
type IterProfile struct {
	Child     *IterProfile
	Type      string
	Term      string
	QueryType string
	// Mode is a vector iterator's search mode, and Batches, for a batches
	// search, its number of batches, largest batch and that batch's
	// iteration.
	Mode     string
	Children []*IterProfile
	Batches  []int64
	Reads    int
	Estimate int
	// Results is, for the root, how many documents its reads gave.
	Results int
	// raw is the reads with the one that found the end, eof whether one
	// did: an iterator read again from its start adds to its counts.
	raw       int
	HasTerm   bool
	Container bool
	Null      bool
	eof       bool
}

// add sums the counts of the same iterator built again into p.
func (p *IterProfile) add(o *IterProfile) {
	if p == nil || o == nil {
		return
	}
	p.raw += o.raw
	p.eof = p.eof || o.eof
	p.Reads = p.raw
	if p.eof {
		p.Reads--
	}
	p.Child.add(o.Child)
	for i := range min(len(p.Children), len(o.Children)) {
		p.Children[i].add(o.Children[i])
	}
}

// profIter counts the reads of an iterator as RediSearch's profile
// iterator does: every Read and SkipTo, less the one that found the end.
type profIter struct {
	rsIter
	count int
	eof   bool
}

func (p *profIter) read() (int, *rsResult) {
	p.count++
	rc, r := p.rsIter.read()
	if rc == readEOF {
		p.eof = true
	}
	return rc, r
}

func (p *profIter) skipTo(id int64) (int, *rsResult) {
	p.count++
	rc, r := p.rsIter.skipTo(id)
	if rc == readEOF {
		p.eof = true
	}
	return rc, r
}

func unwrap(it rsIter) rsIter {
	if p, ok := it.(*profIter); ok {
		return p.rsIter
	}
	return it
}

// Profile runs a query's iterators, to their end when limit is negative or
// until limit results, as FT.PROFILE does, and describes them.
func (idx *Index) Profile(st *store.Store, n Node, opts QueryOptions, limit int) *IterProfile {
	qs := make(map[*qnode][]float64)
	if n == nil || idx.checkVectors(st, n, opts, qs) != nil {
		return &IterProfile{Type: "EMPTY", Estimate: -1}
	}
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	if err := c.fillTerms(idx, n); err != nil {
		// The search that ran the query first has failed with it.
		return &IterProfile{Type: "EMPTY", Estimate: -1}
	}
	c.stats.vectors = qs
	defer func() { c.stats.vectors = nil }()
	e := newScoreEngine(idx, c, c.stats)
	e.profile = true
	if n.typ == qVector && n.knn {
		return e.profileKNN(n, qs[n], limit)
	}
	root := e.build(n, allFields)
	if root == nil {
		return &IterProfile{Type: "EMPTY", Estimate: -1}
	}
	// The index processor skips what a deleted document's id gives.
	found := 0
	for limit < 0 || found < limit {
		rc, r := root.read()
		if rc == readEOF {
			break
		}
		if rc == readOK && e.doc(r.docID) != nil {
			found++
		}
	}
	p := describeIter(root)
	p.Results = found
	return p
}

func describeIter(it rsIter) *IterProfile {
	if it == nil {
		return &IterProfile{Null: true}
	}
	p := &IterProfile{Estimate: -1}
	if w, ok := it.(*profIter); ok {
		p.raw, p.eof, p.Reads = w.count, w.eof, w.count
		if w.eof {
			p.Reads--
		}
	}
	switch x := unwrap(it).(type) {
	case *termReader:
		p.Type, p.Term, p.HasTerm, p.Estimate = x.profType, x.profTerm, true, x.estimate()
	case *unionIter:
		p.Type, p.QueryType, p.Container = "UNION", x.queryType, true
		for _, c := range x.orig {
			p.Children = append(p.Children, describeIter(c))
		}
	case *intersectIter:
		p.Type, p.Container = "INTERSECT", true
		for _, c := range x.its {
			p.Children = append(p.Children, describeIter(c))
		}
	case *notIter:
		p.Type, p.Child = "NOT", describeIter(x.child)
	case *optionalIter:
		p.Type, p.Child = "OPTIONAL", describeIter(x.child)
	case *wildcardIter:
		p.Type = "WILDCARD"
	case *listIter:
		switch x.profType {
		case "ID-LIST-SORTED":
			p.Type = x.profType
		case vectorMetricType, "METRIC SORTED BY SCORE - VECTOR DISTANCE":
			p.Type, p.Mode = x.profType, "RANGE_QUERY"
		default:
			p.Type, p.Term, p.HasTerm, p.Estimate = x.profType, x.profTerm, true, x.estimate()
		}
	default:
		p.Type = "EMPTY"
	}
	return p
}

// vectorMetricType is how FT.PROFILE names a vector range that yields
// its distances; one that does not is a plain sorted id list.
const vectorMetricType = "METRIC SORTED BY ID - VECTOR DISTANCE"

// YieldsMetrics reports whether a query's vector nodes yield distances, a
// KNN's always, which RediSearch applies to the results with its Metrics
// Applier.
func YieldsMetrics(n Node) bool {
	if n == nil {
		return false
	}
	if n.typ == qVector && n.yield != "" {
		return true
	}
	for _, c := range n.children {
		if YieldsMetrics(c) {
			return true
		}
	}
	return false
}

// numericRangeTerm is how FT.PROFILE names a numeric range: its lowest and
// highest value.
// geoRangeTerm is a GEO reader's term: the points its range's least and
// greatest geohashes stand for.
func geoRangeTerm(lo, hi float64) string {
	g := func(f float64) string { return strconv.FormatFloat(f, 'g', 6, 64) }
	loLon, loLat := rsDecodeGeo(lo)
	hiLon, hiLat := rsDecodeGeo(hi)
	return fmt.Sprintf("%s,%s - %s,%s", g(loLon), g(loLat), g(hiLon), g(hiLat))
}

func numericRangeTerm(lo, hi float64) string {
	g := func(f float64) string {
		if math.IsInf(f, 0) {
			if f > 0 {
				return "inf"
			}
			return "-inf"
		}
		return strconv.FormatFloat(f, 'g', 6, 64)
	}
	return fmt.Sprintf("%s - %s", g(lo), g(hi))
}
