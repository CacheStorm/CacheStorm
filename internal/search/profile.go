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

// counted counts the seeks of a walker, for FT.PROFILE, which leaves out the
// one that found the end.
type counted struct {
	walker
	count int
	eof   bool
}

func (c *counted) seek(id int64) *Document {
	c.count++
	d := c.walker.seek(id)
	c.eof = c.eof || d == nil
	return d
}

// bare returns the walker w counts, or w itself.
func bare(w walker) walker {
	if c, ok := w.(*counted); ok {
		return c.walker
	}
	return w
}

// Profile walks a query's documents, to their end when limit is negative or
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
	found := 0
	for id := int64(firstID); limit < 0 || found < limit; found++ {
		d := root.seek(id)
		if d == nil {
			break
		}
		id = d.id + 1
	}
	p := describe(root)
	p.Results = found
	return p
}

func describe(w walker) *IterProfile {
	if w == nil {
		return &IterProfile{Null: true}
	}
	p := &IterProfile{Estimate: -1}
	if c, ok := w.(*counted); ok {
		p.raw, p.eof, p.Reads = c.count, c.eof, c.count
		if c.eof {
			p.Reads--
		}
	}
	group := func(kind string, members []walker) {
		p.Type, p.Container = kind, true
		for _, m := range members {
			p.Children = append(p.Children, describe(m))
		}
	}
	switch x := bare(w).(type) {
	case *anyOf:
		group("UNION", x.members)
		p.QueryType = x.name
	case *allOf:
		group("INTERSECT", x.members)
	case *noneOf:
		p.Type, p.Child = "NOT", describe(x.member)
	case *maybe:
		p.Type, p.Child = "OPTIONAL", describe(x.member)
	case *listed:
		p.Type = x.label
		switch x.label {
		case "WILDCARD", "ID-LIST-SORTED":
		case vectorMetricType, "METRIC SORTED BY SCORE - VECTOR DISTANCE":
			p.Mode = "RANGE_QUERY"
		default:
			p.Term, p.HasTerm, p.Estimate = x.name, true, x.size()
		}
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

// geoRangeTerm is a GEO reader's term: the points its range's least and
// greatest geohashes stand for.
func geoRangeTerm(lo, hi float64) string {
	g := func(f float64) string { return strconv.FormatFloat(f, 'g', 6, 64) }
	first, last := geoFiled(lo), geoFiled(hi)
	return fmt.Sprintf("%s,%s - %s,%s", g(first.Lon), g(first.Lat), g(last.Lon), g(last.Lat))
}

// numericRangeTerm is how FT.PROFILE names a numeric range: its lowest and
// highest value.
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
