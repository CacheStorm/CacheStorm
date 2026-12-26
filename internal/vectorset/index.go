// Package vectorset holds the data structures of vector sets: a similarity
// index over vectors and the language VSIM filters elements with.
package vectorset

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
)

const (
	DefaultM = 16
	MinM     = 4
	MaxM     = 4096

	// MaxLevel bounds the levels of a node: 0 to MaxLevel-1.
	MaxLevel = 16
	// DefaultEF is how many candidates an insertion keeps when not told.
	DefaultEF = 200
)

// Index is a hierarchical navigable small world graph (Malkov and Yashunin,
// "Efficient and robust approximate nearest neighbor search using
// Hierarchical Navigable Small World graphs", 2016) under cosine distance.
//
// Every link has its reverse, so a node's neighbors are all who know it, and
// each node's links are kept nearest first together with their distances.
// Nodes are named by slot, their position in the node table and in the arena
// that holds their vectors; the last node moves into the slot a deleted one
// leaves.
//
// A level never falls apart: a link is only given up when its ends have a
// common neighbor, a node that finds no room goes in the middle of a link, and
// the neighbors of a deleted node are linked until they are connected again.
//
// Reads may run concurrently with each other, changes need exclusive access.
type Index struct {
	dim   uint32
	quant Quant
	m     int

	nodes  []*Node
	entry  *Node
	lastID uint64
	links  int64

	f32  arena[float32]
	i8   arena[int8]
	sign arena[uint64]

	levels  *rand.Rand
	scratch sync.Pool
	loading [][][]uint64
}

// Node is an element of the index. Value belongs to the caller.
type Node struct {
	Value any

	id     uint64
	slot   uint32
	length float32
	scale  float32
	links  [][]link
}

type link struct {
	slot uint32
	dist float32
}

func (n *Node) ID() uint64      { return n.id }
func (n *Node) Level() uint32   { return uint32(len(n.links) - 1) }
func (n *Node) L2() float32     { return n.length }
func (n *Node) QRange() float32 { return n.scale }

// New returns an empty index of vectors of dim components whose nodes have up
// to m links on a level and 2m on the lowest; 0 selects DefaultM.
func New(dim uint32, quant Quant, m uint32) *Index {
	if m == 0 {
		m = DefaultM
	}
	ix := &Index{
		dim: dim, quant: quant, m: int(min(m, MaxM)),
		levels: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())),
	}
	ix.f32.width, ix.i8.width, ix.sign.width = int(dim), int(dim), signWords(dim)
	return ix
}

func (ix *Index) Dim() uint32    { return ix.dim }
func (ix *Index) Quant() Quant   { return ix.quant }
func (ix *Index) M() uint32      { return uint32(ix.m) }
func (ix *Index) Len() uint64    { return uint64(len(ix.nodes)) }
func (ix *Index) LastID() uint64 { return ix.lastID }

// Nodes returns the nodes in no particular order. The slice is the index's own.
func (ix *Index) Nodes() []*Node { return ix.nodes }

// MaxLevel is the highest level of any node.
func (ix *Index) MaxLevel() uint32 {
	if ix.entry == nil {
		return 0
	}
	return ix.entry.Level()
}

// VectorBytes is the length of Raw.
func (ix *Index) VectorBytes() int { return vectorBytes(ix.dim, ix.quant) }

// MemUsage estimates the memory the index takes in bytes.
func (ix *Index) MemUsage() int64 {
	return 256 + int64(len(ix.nodes))*128 + ix.links*8 +
		ix.f32.capacity()*4 + ix.i8.capacity() + ix.sign.capacity()*8
}

// Links returns the neighbors of n on a level, nearest first.
func (ix *Index) Links(n *Node, level uint32) []*Node {
	out := make([]*Node, len(n.links[level]))
	for i, l := range n.links[level] {
		out[i] = ix.nodes[l.slot]
	}
	return out
}

// Raw returns the stored vector: little-endian float32 components, int8
// components, or 64-bit little-endian words of signs.
func (ix *Index) Raw(n *Node) []byte {
	v := ix.at(n.slot)
	return v.bytes()
}

// Vector returns the vector n was inserted with, as far as the quantization
// kept it.
func (ix *Index) Vector(n *Node) []float32 {
	v := ix.at(n.slot)
	return v.restore(ix.dim, n.length)
}

// Distance is 1 minus the cosine similarity of two nodes, from 0 to 2.
func (ix *Index) Distance(a, b *Node) float32 { return ix.between(a.slot, b.slot) }

func (ix *Index) at(slot uint32) vector {
	switch ix.quant {
	case QuantQ8:
		return vector{i8: ix.i8.at(slot), scale: ix.nodes[slot].scale}
	case QuantBin:
		return vector{sign: ix.sign.at(slot)}
	}
	return vector{f32: ix.f32.at(slot)}
}

func (ix *Index) from(v *vector, slot uint32) float32 {
	w := ix.at(slot)
	return distance(v, &w, ix.dim)
}

func (ix *Index) between(a, b uint32) float32 {
	v := ix.at(a)
	return ix.from(&v, b)
}

// add puts a node with its vector in the next slot.
func (ix *Index) add(n *Node, v *vector) {
	n.slot, n.scale = uint32(len(ix.nodes)), v.scale
	ix.nodes = append(ix.nodes, n)
	switch ix.quant {
	case QuantQ8:
		ix.i8.push(v.i8)
	case QuantBin:
		ix.sign.push(v.sign)
	default:
		ix.f32.push(v.f32)
	}
}

// room is the number of links a node may have on a level.
func (ix *Index) room(level int) int {
	if level == 0 {
		return 2 * ix.m
	}
	return ix.m
}

func (ix *Index) hasRoom(slot uint32, level int) bool {
	return len(ix.nodes[slot].links[level]) < ix.room(level)
}

func byDistance(a, b link) int {
	if c := cmp.Compare(a.dist, b.dist); c != 0 {
		return c
	}
	return cmp.Compare(a.slot, b.slot)
}

func (ix *Index) linked(a, b uint32, level int) bool {
	return slices.ContainsFunc(ix.nodes[a].links[level], func(l link) bool { return l.slot == b })
}

func (ix *Index) connect(a, b uint32, dist float32, level int) {
	for _, end := range [2][2]uint32{{a, b}, {b, a}} {
		n, l := ix.nodes[end[0]], link{end[1], dist}
		pos, _ := slices.BinarySearchFunc(n.links[level], l, byDistance)
		n.links[level] = slices.Insert(n.links[level], pos, l)
	}
	ix.links += 2
}

func (ix *Index) disconnect(a, b uint32, level int) {
	for _, end := range [2][2]uint32{{a, b}, {b, a}} {
		n := ix.nodes[end[0]]
		n.links[level] = slices.DeleteFunc(n.links[level], func(l link) bool { return l.slot == end[1] })
	}
	ix.links -= 2
}

// randomLevel draws a level that each higher one is m times less likely than.
func (ix *Index) randomLevel() int {
	u := 1 - ix.levels.Float64()
	return min(int(-math.Log(u)/math.Log(float64(max(ix.m, 2)))), MaxLevel-1)
}

// Insert adds a vector, considering ef candidates for its links; 0 selects
// DefaultEF. It returns nil if vec is not of the index's dimension.
func (ix *Index) Insert(vec []float32, value any, ef int) *Node {
	if uint32(len(vec)) != ix.dim {
		return nil
	}
	if ef <= 0 {
		ef = DefaultEF
	}
	ef = max(ef, ix.m)
	unit := slices.Clone(vec)
	n := &Node{Value: value, length: normalize(unit), links: make([][]link, ix.randomLevel()+1)}
	ix.lastID++
	n.id = ix.lastID
	v := quantize(unit, ix.quant)
	ix.add(n, &v)
	if ix.entry == nil {
		ix.entry = n
		return n
	}

	s := ix.getScratch()
	defer ix.scratch.Put(s)
	top := len(ix.entry.links) - 1
	near := []link{{ix.entry.slot, ix.from(&v, ix.entry.slot)}}
	for level := top; level >= len(n.links); level-- {
		near[0] = ix.descend(&v, near[0], level)
	}
	for level := min(top, len(n.links)-1); level >= 0; level-- {
		near = append(near[:0], ix.search(s, &v, near, ef, level, nil, 0)...)
		for _, l := range ix.diverse(near, ix.m) {
			ix.offer(n.slot, l, level)
		}
		if len(n.links[level]) == 0 {
			ix.attach(n.slot, near, level)
		}
	}
	if len(n.links) > len(ix.entry.links) {
		ix.entry = n
	}
	return n
}

// diverse picks up to want of the candidates, which are sorted by distance to
// some vector: first those nearer to it than to any candidate picked before,
// so that links spread in all directions, then the nearest of the rest.
func (ix *Index) diverse(candidates []link, want int) []link {
	picked := make([]link, 0, want)
	var rest []link
	for _, c := range candidates {
		if len(picked) == want {
			return picked
		}
		v := ix.at(c.slot)
		if slices.ContainsFunc(picked, func(p link) bool { return ix.from(&v, p.slot) < c.dist }) {
			rest = append(rest, c)
		} else {
			picked = append(picked, c)
		}
	}
	return append(picked, rest[:min(len(rest), want-len(picked))]...)
}

// offer links slot with peer. A peer without room drops one of its links for
// it: the farthest that is the longest side of a triangle, so that its other
// end can still be reached over nearer nodes. The offer is refused if there is
// none, or the new link would be the one.
func (ix *Index) offer(slot uint32, peer link, level int) {
	if !ix.hasRoom(peer.slot, level) {
		links := ix.nodes[peer.slot].links[level]
		drop := len(links) - 1
		for drop >= 0 && !ix.bypassed(links, links[drop], level) {
			drop--
		}
		if drop < 0 || links[drop].dist < peer.dist {
			return
		}
		ix.disconnect(peer.slot, links[drop].slot, level)
	}
	ix.connect(slot, peer.slot, peer.dist, level)
}

// bypassed reports whether one of a node's links leads to a node that is also
// linked to a neighbor of it, with neither of those links longer.
func (ix *Index) bypassed(links []link, far link, level int) bool {
	for _, l := range ix.nodes[far.slot].links[level] {
		if l.dist > far.dist {
			break
		}
		for _, o := range links {
			if o.slot == l.slot {
				return o.dist <= far.dist
			}
		}
	}
	return false
}

// attach gives a node whose offers were all refused its first links: one to
// the first of near with room, or two in place of a link of the nearest.
func (ix *Index) attach(slot uint32, near []link, level int) {
	for _, l := range near {
		if ix.hasRoom(l.slot, level) {
			ix.connect(slot, l.slot, l.dist, level)
			return
		}
	}
	links := ix.nodes[near[0].slot].links[level]
	far := links[len(links)-1].slot
	ix.disconnect(near[0].slot, far, level)
	ix.connect(slot, near[0].slot, near[0].dist, level)
	ix.connect(slot, far, ix.between(slot, far), level)
}

// Delete removes a node and links its former neighbors with each other.
func (ix *Index) Delete(n *Node) {
	former := make([][]link, len(n.links))
	for level := range n.links {
		former[level] = slices.Clone(n.links[level])
		for _, l := range former[level] {
			ix.disconnect(n.slot, l.slot, level)
		}
	}
	if ix.entry == n {
		ix.entry = ix.successor(n, former[len(former)-1])
	}
	for level, peers := range former {
		ix.rejoin(peers, level)
	}
	ix.vacate(n)
}

// successor returns the entry point after n: a node of the highest level left.
// Neighbors on n's own top level share it.
func (ix *Index) successor(n *Node, peers []link) *Node {
	if len(peers) > 0 {
		return ix.nodes[peers[0].slot]
	}
	var best *Node
	for _, o := range ix.nodes {
		if o != n && (best == nil || len(o.links) > len(best.links)) {
			best = o
		}
	}
	return best
}

// rejoin links nodes that lost a common neighbor. In turn each gets a link in
// its place, to the nearest one before it with room, unless it is linked to
// one of them anyway. Those that are not connected through a neighbor even
// then get linked whether they have room or not.
func (ix *Index) rejoin(peers []link, level int) {
	for i, p := range peers {
		if ix.hasRoom(p.slot, level) && !slices.ContainsFunc(peers[:i], func(q link) bool { return ix.linked(p.slot, q.slot, level) }) {
			if q, ok := ix.closest(p.slot, peers[:i], func(q int) bool { return ix.hasRoom(peers[q].slot, level) }); ok {
				ix.connect(p.slot, q.slot, q.dist, level)
			}
		}
	}

	group := make([]int, len(peers))
	first := make(map[uint32]int, len(peers)*8)
	groups := len(peers)
	merge := func(i, j int) {
		from, to := group[i], group[j]
		if from == to {
			return
		}
		for k := range group {
			if group[k] == from {
				group[k] = to
			}
		}
		groups--
	}
	for i, p := range peers {
		group[i] = i
		first[p.slot] = i
	}
	for i, p := range peers {
		for _, l := range ix.nodes[p.slot].links[level] {
			if j, ok := first[l.slot]; ok {
				merge(i, j)
			} else {
				first[l.slot] = i
			}
		}
	}
	for i := 0; groups > 1; i++ {
		if q, ok := ix.closest(peers[i].slot, peers, func(q int) bool { return group[q] != group[i] }); ok {
			ix.connect(peers[i].slot, q.slot, q.dist, level)
			merge(i, first[q.slot])
		}
	}
}

// closest returns the node of a list nearest to slot, among those at the
// positions allowed.
func (ix *Index) closest(slot uint32, list []link, allowed func(i int) bool) (best link, found bool) {
	v := ix.at(slot)
	for i, q := range list {
		if allowed(i) {
			if d := ix.from(&v, q.slot); !found || d < best.dist {
				best, found = link{q.slot, d}, true
			}
		}
	}
	return best, found
}

// mend links what cannot be reached from the entry point on the lowest level,
// as graphs built elsewhere may have, to the nearest node that can.
func (ix *Index) mend() {
	reached := make([]bool, len(ix.nodes))
	var open []uint32
	spread := func(slot uint32) {
		reached[slot] = true
		open = append(open[:0], slot)
		for len(open) > 0 {
			n := ix.nodes[open[len(open)-1]]
			open = open[:len(open)-1]
			for _, l := range n.links[0] {
				if !reached[l.slot] {
					reached[l.slot] = true
					open = append(open, l.slot)
				}
			}
		}
	}
	if ix.entry == nil {
		return
	}
	spread(ix.entry.slot)
	s := ix.getScratch()
	defer ix.scratch.Put(s)
	for slot := range uint32(len(ix.nodes)) {
		if !reached[slot] {
			v := ix.at(slot)
			start := link{slot: ix.entry.slot, dist: ix.from(&v, ix.entry.slot)}
			near := ix.search(s, &v, []link{start}, ix.m, 0, nil, 0)[0]
			ix.connect(slot, near.slot, near.dist, 0)
			spread(slot)
		}
	}
}

// vacate takes a node without links out of the table, moving the last one to
// its slot.
func (ix *Index) vacate(n *Node) {
	last := uint32(len(ix.nodes) - 1)
	if n.slot != last {
		moved := ix.nodes[last]
		for level, links := range moved.links {
			for _, l := range links {
				back := ix.nodes[l.slot].links[level]
				back[slices.IndexFunc(back, func(b link) bool { return b.slot == last })].slot = n.slot
			}
		}
		switch ix.quant {
		case QuantQ8:
			copy(ix.i8.at(n.slot), ix.i8.at(last))
		case QuantBin:
			copy(ix.sign.at(n.slot), ix.sign.at(last))
		default:
			copy(ix.f32.at(n.slot), ix.f32.at(last))
		}
		moved.slot = n.slot
		ix.nodes[n.slot] = moved
	}
	ix.nodes[last] = nil
	ix.nodes = ix.nodes[:last]
	switch ix.quant {
	case QuantQ8:
		ix.i8.pop()
	case QuantBin:
		ix.sign.pop()
	default:
		ix.f32.pop()
	}
}

// Clone returns a copy of the index, with the values newValue returns for the
// nodes' own.
func (ix *Index) Clone(newValue func(n *Node) any) *Index {
	c := New(ix.dim, ix.quant, uint32(ix.m))
	c.lastID, c.links = ix.lastID, ix.links
	c.f32, c.i8, c.sign = ix.f32.clone(), ix.i8.clone(), ix.sign.clone()
	c.nodes = make([]*Node, len(ix.nodes))
	for i, n := range ix.nodes {
		d := *n
		d.Value = newValue(n)
		d.links = make([][]link, len(n.links))
		for level, links := range n.links {
			d.links[level] = slices.Clone(links)
		}
		c.nodes[i] = &d
	}
	if ix.entry != nil {
		c.entry = c.nodes[ix.entry.slot]
	}
	return c
}
