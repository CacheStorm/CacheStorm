package search

import (
	"cmp"
	"math"
	"slices"

	"github.com/cachestorm/cachestorm/internal/store"
)

// distances returns the hits that have a vector in the field, with their
// distances from q.
func (f *Field) distances(q []float64, hits []Hit) []Hit {
	out := make([]Hit, 0, len(hits))
	for _, h := range hits {
		if vec := h.Doc.field(f.pos).vec; vec != nil {
			h.Distance = f.Vector.distance(vec, q)
			out = append(out, h)
		}
	}
	return out
}

// numbered drops the hits whose distance is a NaN: a search that looks up the
// distances of a filter's documents does not find those.
func numbered(hits []Hit) []Hit {
	return slices.DeleteFunc(hits, func(h Hit) bool { return math.IsNaN(h.Distance) })
}

// nearest returns the k hits of least distance, the nearest first. Equals go
// by their documents' ids, and a NaN comes after all numbers.
func nearest(hits []Hit, k int) []Hit {
	order := HeapTopOrder(len(hits), min(k, len(hits)), func(i, j int) int {
		a, b := &hits[i], &hits[j]
		if c := truth(math.IsNaN(b.Distance)) - truth(math.IsNaN(a.Distance)); c != 0 {
			return c
		}
		if c := orderNumbers(b.Distance, a.Distance); c != 0 {
			return c
		}
		return cmp.Compare(b.Doc.id, a.Doc.id)
	})
	out := make([]Hit, len(order))
	for at, i := range order {
		out[at] = hits[i]
	}
	return out
}

// HybridVectorQuery is FT.HYBRID's VSIM clause.
type HybridVectorQuery struct {
	Field  string
	Vector []float64
	// Range is a RANGE query (Radius) rather than KNN (K).
	Range  bool
	K      int
	Radius float64
	// Filter is the FILTER clause's query; Filtered is false without one
	// (or for a lone wildcard), when the vector index is searched alone.
	Filter   Node
	Filtered bool
}

// HybridVector runs the vector subquery and returns its hits with their
// distances, the nearest first, or in the order of the documents' ids for a
// range with a filter. A filtered KNN leaves NaN distances out.
func (idx *Index) HybridVector(st *store.Store, q HybridVectorQuery, opts QueryOptions) ([]Hit, error) {
	if q.Vector == nil || q.Filter == nil {
		return nil, nil
	}
	hits, err := idx.Search(st, q.Filter, opts)
	if err != nil {
		return nil, err
	}
	near := idx.Field(q.Field).distances(q.Vector, hits)
	for i, h := range near {
		near[i] = Hit{Doc: h.Doc, Distance: h.Distance}
	}
	k := q.K
	switch {
	case q.Range:
		k = len(near)
		near = slices.DeleteFunc(near, func(h Hit) bool { return !(h.Distance <= q.Radius) })
		if q.Filtered {
			slices.SortFunc(near, func(a, b Hit) int { return cmp.Compare(a.Doc.id, b.Doc.id) })
			return near, nil
		}
	case q.Filtered:
		near = numbered(near)
	}
	return nearest(near, max(k, 0)), nil
}

// HybridVectorNode is FT.HYBRID's vector subquery as a query, for FT.PROFILE:
// a KNN of k with the filter as its child, or a range, which is intersected
// with a filter and otherwise sorted by distance. It yields its distance as
// yield.
func HybridVectorNode(field, blob string, k int, isRange bool, radius float64, params [][2]string, filter Node, yield string) Node {
	n := newNode(qVector)
	n.field, n.blob, n.vecAttrs, n.yield = field, blob, params, yield
	switch {
	case !isRange:
		n.knn, n.k = true, k
		if filter != nil {
			n.add(filter)
		}
		return n
	case filter == nil:
		n.radius, n.byScore = radius, true
		return n
	}
	n.radius = radius
	return newNode(qPhrase).add(filter).add(n)
}

// profileKNN describes a KNN query's walk. Without a filter every vector is
// compared (STANDARD_KNN); with one, those of the documents it finds
// (HYBRID_ADHOC_BF). A query that asks for batches takes the nearest vectors
// some at a time and looks each up in the filter, until k of them passed.
func (e *scoreEngine) profileKNN(n *qnode, q []float64, limit int) *IterProfile {
	f := e.idx.Field(n.field)
	var filter walker
	if len(n.children) > 0 {
		filter = e.build(n.children[0], allFields)
		if filter == nil {
			return &IterProfile{Type: "EMPTY", Estimate: -1}
		}
	}
	if q == nil {
		return &IterProfile{Type: "EMPTY", Estimate: -1}
	}
	all := make([]Hit, len(e.c.all))
	for i, d := range e.c.all {
		all[i].Doc = d
	}
	vectors := f.distances(q, all)
	p := &IterProfile{Type: "VECTOR", Estimate: -1, Mode: "STANDARD_KNN"}
	found := min(n.k, len(vectors))
	if filter != nil {
		if l, ok := bare(filter).(*listed); !ok || l.label != "WILDCARD" {
			params, err := ResolveVectorParams(f.Vector, n.vecAttrs, VecHybrid)
			if err != nil {
				return &IterProfile{Type: "EMPTY", Estimate: -1}
			}
			if params.Batches {
				found = e.profileBatches(n, vectors, filter, params.BatchSize, p)
			} else {
				p.Mode, found = "HYBRID_ADHOC_BF", 0
				for d := filter.seek(firstID); d != nil; d = filter.seek(d.id + 1) {
					if d.field(f.pos).vec != nil {
						found++
					}
				}
				found = min(found, n.k)
				p.Child = describe(filter)
			}
		}
	}
	p.eof = limit < 0 || found < limit
	if !p.eof {
		found = limit
	}
	p.Reads, p.raw, p.Results = found, found+truth(p.eof), found
	return p
}

// profileBatches runs a KNN by batches and returns how many documents it
// found, at most k. A batch without a size of its own is as large as should
// hold what is left to find, by how many of the vectors so far passed.
func (e *scoreEngine) profileBatches(n *qnode, vectors []Hit, filter walker, size int, p *IterProfile) int {
	p.Mode = "HYBRID_BATCHES"
	vectors = nearest(vectors, len(vectors))
	total, passing := len(vectors), filter.size()
	found, seen, count, largest, largestAt := 0, 0, 0, 0, 0
	for ; found < n.k && seen < total; count++ {
		rem := total - seen
		take := size
		if take == 0 {
			need := n.k - found
			pEst := max(passing, 1)
			if need > (math.MaxInt-1)/total {
				take = rem
			} else {
				take = need*total/pEst + 1
			}
			if take < 1 {
				take = 1
			}
		}
		batch := slices.Clone(vectors[seen : seen+min(take, rem)])
		if take > largest {
			largest, largestAt = take, count
		}
		slices.SortFunc(batch, func(a, b Hit) int { return cmp.Compare(a.Doc.id, b.Doc.id) })
		if count > 0 {
			filter = e.build(n.children[0], allFields)
		}
		for i := 0; i < len(batch); {
			d := filter.seek(batch[i].Doc.id)
			if d == nil {
				break
			}
			for i < len(batch) && batch[i].Doc.id < d.id {
				i++
			}
			if i < len(batch) && batch[i].Doc == d {
				found++
				i++
			}
		}
		if walked := describe(filter); p.Child == nil {
			p.Child = walked
		} else {
			p.Child.add(walked)
		}
		seen += len(batch)
		passing = max(found*total/seen, 1)
	}
	p.Batches = []int64{int64(count), int64(largest), int64(largestAt)}
	return min(found, n.k)
}
