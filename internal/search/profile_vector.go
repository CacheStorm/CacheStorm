package search

import (
	"sort"
	"strconv"
	"strings"
)

// profileKNN runs a KNN query's iterator as RediSearch 8.12's vector top-k
// iterator does (redisearch_rs top_k and vector_score_source) and
// describes it: without a filter, or with one that is a wildcard, the
// library's own KNN; with a filter, either the ad hoc search, which reads
// the filter to its end and looks each match's distance up, or the batches
// search, which takes the index's nearest vectors a batch at a time,
// intersects each batch with the filter (read again from its start) and
// stops when k matched, or turns to the ad hoc search when the library's
// heuristic says so. The filter's reads add up over its rewinds.
func (e *scoreEngine) profileKNN(n *qnode, q []float64, limit int) *IterProfile {
	empty := &IterProfile{Type: "EMPTY", Estimate: -1}
	f := e.idx.Field(n.field)
	if q == nil || n.k <= 0 || f == nil || f.Vector == nil {
		// A filter that evaluates to no iterator builds no vector one.
		return empty
	}
	var filter *qnode
	if len(n.children) > 0 {
		filter = n.children[0]
	}
	var child rsIter
	if filter != nil {
		child = e.build(filter, allFields)
		switch {
		case child == nil || isEmptyIter(child):
			return empty
		case isWildcardIter(child):
			child = nil
		}
	}
	var vecs []Hit
	for _, d := range e.view.byID {
		if v := d.field(f.pos).vec; v != nil {
			vecs = append(vecs, Hit{Doc: d, Distance: f.Vector.distance(v, q)})
		}
	}
	size := len(vecs)
	p := &IterProfile{Type: "VECTOR", Estimate: -1}
	// The iterator yields its results, up to what the query reads.
	yielded := func(n int) int {
		if limit >= 0 && limit < n {
			return limit
		}
		return n
	}
	if child == nil {
		p.Mode = "STANDARD_KNN"
		p.Reads = yielded(min(n.k, size))
		p.Results = p.Reads
		return p
	}
	// The search checked the parameters already.
	params, err := ResolveVectorParams(f.Vector, n.vecAttrs, VecHybrid)
	if err != nil {
		return empty
	}
	k := n.k
	builds := []rsIter{child}
	rebuild := func() rsIter {
		it := e.build(filter, allFields)
		builds = append(builds, it)
		return it
	}
	docOf := make(map[int64]Hit, size)
	for _, h := range vecs {
		docOf[e.docID(h.Doc)] = h
	}
	adhoc := func(it rsIter) *topKHeap {
		heap := newTopKHeap(k)
		for {
			rc, r := it.read()
			if rc == readEOF {
				break
			}
			if rc != readOK {
				continue
			}
			if h, ok := docOf[r.docID]; ok && h.Distance == h.Distance {
				heap.push(h)
			}
		}
		return heap
	}
	childEst := min(child.estimate(), size)
	var heap *topKHeap
	switch {
	case params.Policy == vecPolicyAdhoc || params.Policy == 0 && preferAdhoc(f.Vector, size, childEst, k):
		p.Mode = "HYBRID_ADHOC_BF"
		heap = adhoc(child)
	default:
		p.Mode = "HYBRID_BATCHES"
		forced := params.Policy == vecPolicyBatches
		fixed := int(params.BatchSize)
		// The vector library's batch iterator: the nearest vectors not
		// yet returned, each batch in document id order.
		order := make([]Hit, size)
		copy(order, vecs)
		sort.Slice(order, func(i, j int) bool {
			a, b := totalOrderKey(order[i].Distance), totalOrderKey(order[j].Distance)
			if a != b {
				return a < b
			}
			return order[i].Doc.id < order[j].Doc.id
		})
		heap = newTopKHeap(k)
		returned, iterations, maxSize, maxIter := 0, 0, fixed, 0
		remaining, est := k, childEst
		it := child
		for childEst > 0 && returned < size {
			batchSize := fixed
			if batchSize == 0 {
				batchSize = int(float64(remaining)*(float64(size)/float64(max(est, 1)))) + 1
			}
			iterations++
			if fixed == 0 && batchSize > maxSize {
				maxSize, maxIter = batchSize, iterations-1
			}
			batch := append([]Hit(nil), order[returned:min(returned+batchSize, size)]...)
			returned += len(batch)
			sort.Slice(batch, func(i, j int) bool { return batch[i].Doc.id < batch[j].Doc.id })
			if it == nil {
				it = rebuild()
			}
			e.intersectBatch(it, batch, heap)
			it = nil
			left := remaining
			count := heap.count()
			remaining = max(k-count, 0)
			if count >= k {
				break
			}
			if forced && fixed != 0 {
				continue
			}
			est = refineChildEstimate(est, max(count-(k-left), 0), left, size)
			if forced || !preferAdhoc(f.Vector, size, est, k) {
				continue
			}
			p.Mode = "HYBRID_BATCHES_TO_ADHOC_BF"
			heap = adhoc(rebuild())
			break
		}
		p.Batches = []int64{int64(iterations), int64(maxSize), int64(maxIter)}
	}
	p.Reads = yielded(heap.count())
	p.Results = p.Reads
	p.Child = describeIter(builds[0])
	for _, b := range builds[1:] {
		p.Child.add(describeIter(b))
	}
	return p
}

// intersectBatch is intersect_batch_with_child: the batch and the filter
// walk forward together, each skipping to the other's document, and a
// document both have goes to the heap.
func (e *scoreEngine) intersectBatch(it rsIter, batch []Hit, heap *topKHeap) {
	if len(batch) == 0 {
		return
	}
	next := func(rc int, r *rsResult) (int64, bool) {
		for rc != readEOF {
			if rc != readOK && rc != readNotFound {
				rc, r = it.read()
				continue
			}
			return r.docID, true
		}
		return 0, false
	}
	at := 0
	childDoc, ok := next(it.read())
	for ok {
		batchDoc := e.docID(batch[at].Doc)
		switch {
		case batchDoc == childDoc:
			heap.push(batch[at])
			if at++; at == len(batch) {
				return
			}
			childDoc, ok = next(it.read())
		case batchDoc < childDoc:
			for at < len(batch) && e.docID(batch[at].Doc) < childDoc {
				at++
			}
			if at == len(batch) {
				return
			}
		default:
			childDoc, ok = next(it.skipTo(batchDoc))
		}
	}
}

// refineChildEstimate is refine_child_estimated: the filter's estimate
// moves halfway to what the last batch's matches suggest, never up.
func refineChildEstimate(old, found, left, size int) int {
	cur := int(float64(found) / float64(left) * float64(size))
	return min((old+cur)/2, old)
}

// preferAdhoc is the vector library's preferAdHocSearch, the decision
// trees its FLAT and HNSW indexes pick between the ad hoc and the batches
// search with (an HNSW index is a tiered one, which asks its larger part).
func preferAdhoc(spec *VectorSpec, size, subset, k int) bool {
	subset = min(subset, size)
	r := float32(0)
	if size > 0 {
		r = float32(subset) / float32(size)
	}
	d := spec.Dim
	if spec.Algorithm != "HNSW" {
		switch {
		case size <= 5500:
			return true
		case d <= 300:
			switch {
			case r <= 0.15:
				return true
			case r <= 0.35:
				return d > 75 && size <= 550000
			}
			return false
		case r <= 0.55:
			return true
		case d <= 750:
			return false
		}
		return r <= 0.75
	}
	m := 16
	for _, kv := range spec.Params {
		if strings.EqualFold(kv[0], "M") {
			if v, err := strconv.Atoi(kv[1]); err == nil {
				m = v
			}
		}
	}
	if size <= 30000 {
		switch {
		case size <= 5500, r <= 0.17:
			return true
		case k <= 12:
			return d > 55 && m > 10
		}
		return true
	}
	if r < 0.07 {
		switch {
		case size <= 750000:
			return true
		case k <= 7:
			return false
		}
		return r <= 0.03
	}
	switch {
	case d <= 75:
		return false
	case k <= 12:
		if r <= 0.21 {
			return m > 57 || size <= 75000
		}
		return false
	case m <= 10:
		return r <= 0.17
	case size <= 300000:
		return true
	}
	return r <= 0.17
}

// HybridVectorNode is FT.HYBRID's vector subquery as RediSearch 8.12
// builds it, for FT.PROFILE: a KNN of k (the window caps it) with the
// filter as its child, or a range, intersected with the filter when there
// is one and otherwise sorted by distance. It yields its distance as
// yield.
func HybridVectorNode(field, blob string, k int, isRange bool, radius float64, params [][2]string, filter Node, yield string) Node {
	n := newNode(qVector)
	n.field, n.blob, n.vecAttrs, n.yield = field, blob, params, yield
	if !isRange {
		n.knn, n.k = true, k
		if filter != nil {
			n.add(filter)
		}
		return n
	}
	n.radius = radius
	if filter == nil {
		n.byScore = true
		return n
	}
	return newNode(qPhrase).add(filter).add(n)
}
