package vectorset

import "slices"

// scratch is what a search needs besides the graph, kept for the next one.
// Slots whose mark is the current round have been seen.
type scratch struct {
	marks []uint32
	round uint32
	open  nearest
	best  nearest
	out   []link
}

func (ix *Index) getScratch() *scratch {
	s, _ := ix.scratch.Get().(*scratch)
	if s == nil {
		s = &scratch{}
	}
	return s
}

func (s *scratch) reset(nodes int) {
	if len(s.marks) < nodes {
		s.marks = make([]uint32, nodes+nodes/4)
		s.round = 0
	}
	if s.round++; s.round == 0 {
		clear(s.marks)
		s.round = 1
	}
	s.open, s.best = s.open[:0], s.best[:0]
}

// visit marks a slot and reports whether it was new.
func (s *scratch) visit(slot uint32) bool {
	if s.marks[slot] == s.round {
		return false
	}
	s.marks[slot] = s.round
	return true
}

// nearest is a binary heap with the smallest distance on top. Holding negated
// distances, it has the largest there.
type nearest []link

func (h *nearest) push(l link) {
	*h = append(*h, l)
	s := *h
	i := len(s) - 1
	for i > 0 {
		up := (i - 1) / 2
		if s[up].dist <= l.dist {
			break
		}
		s[i] = s[up]
		i = up
	}
	s[i] = l
}

func (h *nearest) pop() link {
	s := *h
	top, l := s[0], s[len(s)-1]
	s = s[:len(s)-1]
	*h = s
	if len(s) == 0 {
		return top
	}
	i := 0
	for {
		down := 2*i + 1
		if down >= len(s) {
			break
		}
		if down+1 < len(s) && s[down+1].dist < s[down].dist {
			down++
		}
		if l.dist <= s[down].dist {
			break
		}
		s[i] = s[down]
		i = down
	}
	s[i] = l
	return top
}

// keep adds l to a heap of negated distances of at most k elements, in place
// of the farthest when it is full.
func (h *nearest) keep(l link, k int) {
	h.push(link{l.slot, -l.dist})
	if len(*h) > k {
		h.pop()
	}
}

// worst is the largest distance in a heap of negated distances.
func (h nearest) worst() float32 { return -h[0].dist }

func (h nearest) sorted(out []link) []link {
	for _, l := range h {
		out = append(out, link{l.slot, -l.dist})
	}
	slices.SortFunc(out, byDistance)
	return out
}

// descend walks from a node to ever nearer neighbors on a level until there
// are none.
func (ix *Index) descend(v *vector, at link, level int) link {
	for {
		next := at
		for _, l := range ix.nodes[at.slot].links[level] {
			if d := ix.from(v, l.slot); d < next.dist {
				next = link{l.slot, d}
			}
		}
		if next.slot == at.slot {
			return at
		}
		at = next
	}
}

// enter returns where to start on the lowest level.
func (ix *Index) enter(v *vector) link {
	at := link{ix.entry.slot, ix.from(v, ix.entry.slot)}
	for level := len(ix.entry.links) - 1; level > 0; level-- {
		at = ix.descend(v, at, level)
	}
	return at
}

// search returns the k nodes of a level nearest to v that accept allows,
// nearest first, exploring from the given nodes until nothing nearer than the
// farthest of k is left, or, if budget is not 0, from that many nodes. The result is good until the scratch is used again.
func (ix *Index) search(s *scratch, v *vector, from []link, k, level int, accept func(slot uint32) bool, budget int) []link {
	s.reset(len(ix.nodes))
	consider := func(l link) {
		if len(s.best) >= k && l.dist >= s.best.worst() {
			return
		}
		s.open.push(l)
		if accept == nil || accept(l.slot) {
			s.best.keep(l, k)
		}
	}
	for _, l := range from {
		if s.visit(l.slot) {
			consider(l)
		}
	}
	for explored := 0; len(s.open) > 0 && (budget == 0 || explored < budget); explored++ {
		at := s.open.pop()
		if len(s.best) >= k && at.dist > s.best.worst() {
			break
		}
		for _, l := range ix.nodes[at.slot].links[level] {
			if s.visit(l.slot) {
				consider(link{l.slot, ix.from(v, l.slot)})
			}
		}
	}
	s.out = s.best.sorted(s.out[:0])
	return s.out
}

func (ix *Index) accepter(filter func(value any) bool) func(uint32) bool {
	if filter == nil {
		return nil
	}
	return func(slot uint32) bool { return filter(ix.nodes[slot].Value) }
}

// Search returns about the k nodes most similar to query that pass filter, if
// there is one, nearest first with their distances. budget bounds how many
// nodes a filtered search explores the neighbors of; 0 sets no bound.
func (ix *Index) Search(query []float32, k int, filter func(value any) bool, budget int) ([]*Node, []float32) {
	if ix.entry == nil || k <= 0 || uint32(len(query)) != ix.dim {
		return nil, nil
	}
	if filter == nil {
		budget = 0
	}
	v := ix.prepare(query)
	s := ix.getScratch()
	defer ix.scratch.Put(s)
	return ix.results(ix.search(s, &v, []link{ix.enter(&v)}, k, 0, ix.accepter(filter), budget))
}

// Exact is Search by comparing with every node.
func (ix *Index) Exact(query []float32, k int, filter func(value any) bool) ([]*Node, []float32) {
	if k <= 0 || uint32(len(query)) != ix.dim {
		return nil, nil
	}
	v, accept := ix.prepare(query), ix.accepter(filter)
	var best nearest
	for slot := range uint32(len(ix.nodes)) {
		d := ix.from(&v, slot)
		if (len(best) < k || d < best.worst()) && (accept == nil || accept(slot)) {
			best.keep(link{slot, d}, k)
		}
	}
	return ix.results(best.sorted(nil))
}

func (ix *Index) prepare(query []float32) vector {
	unit := slices.Clone(query)
	normalize(unit)
	return quantize(unit, ix.quant)
}

func (ix *Index) results(links []link) ([]*Node, []float32) {
	if len(links) == 0 {
		return nil, nil
	}
	nodes, dists := make([]*Node, len(links)), make([]float32, len(links))
	for i, l := range links {
		nodes[i], dists[i] = ix.nodes[l.slot], l.dist
	}
	return nodes, dists
}
