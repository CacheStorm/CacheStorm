package store

import (
	"cmp"
	"slices"
	"sort"
	"strings"
)

// orderTree keeps the nodes of a memberStore in (score, member) order and
// finds them by rank. It is a B+ tree: the references to the nodes are in the
// leaves, up to orderLeafMax side by side, and a branch knows how many are
// below each of its children, so a rank is found on the way down and the other
// way round. Its methods take the store the references are of.
type orderTree struct {
	root  orderNode
	count int
}

// orderNode is a leaf, which has entries, or a branch, which has nodes.
type orderNode struct {
	entries []memberRef
	below   []orderChild
}

// orderItem is a reference with the score at hand, to sort by.
type orderItem struct {
	score float64
	ref   memberRef
}

type orderChild struct {
	node  *orderNode
	count int
	// from divides this child from the one before it: no entry here sorts
	// before from, and every entry there does. It is no longer than that
	// takes, so mostly a score alone. The first child's is not used.
	from SortedEntry
}

const (
	orderLeafMax   = 128
	orderBranchMax = 32
)

func compareEntries(a, b SortedEntry) int {
	switch {
	case a.Score < b.Score:
		return -1
	case a.Score > b.Score:
		return 1
	}
	return cmp.Compare(a.Member, b.Member)
}

// newOrderTree makes a tree of items, which it sorts.
func newOrderTree(s *memberStore, items []orderItem) *orderTree {
	sortItems(s, items)
	refs := make([]memberRef, len(items))
	for i := range items {
		refs[i] = items[i].ref
	}
	return orderTreeOf(s, refs)
}

func sortItems(s *memberStore, items []orderItem) {
	slices.SortFunc(items, func(a, b orderItem) int {
		switch {
		case a.score < b.score:
			return -1
		case a.score > b.score:
			return 1
		}
		return cmp.Compare(s.at(a.ref).member(), s.at(b.ref).member())
	})
}

// orderTreeOf makes a tree of sorted refs.
func orderTreeOf(s *memberStore, refs []memberRef) *orderTree {
	t := &orderTree{count: len(refs)}
	if len(refs) <= orderLeafMax {
		t.root.entries = slices.Clone(refs)
		return t
	}
	// Leaves with some room, so that the first changes do not divide them all.
	const full = orderLeafMax * 7 / 8
	level := make([]orderChild, 0, len(refs)/full+1)
	for part := range slices.Chunk(refs, full) {
		c := orderChild{node: &orderNode{entries: slices.Clone(part)}, count: len(part)}
		if n := len(level); n > 0 {
			c.from = between(s, refs[n*full-1], part[0])
		}
		level = append(level, c)
	}
	for len(level) > orderBranchMax {
		var up []orderChild
		for part := range slices.Chunk(level, orderBranchMax*7/8) {
			n := &orderNode{below: slices.Clone(part)}
			up = append(up, orderChild{n, n.size(), part[0].from})
		}
		level = up
	}
	t.root.below = level
	return t
}

// between returns the shortest entry that sorts after a and not after b, which
// is the next one. It has no part in the nodes, which may go before it does.
func between(s *memberStore, a, b memberRef) SortedEntry {
	left, right := s.at(a).entry(), s.at(b).entry()
	if left.Score < right.Score {
		return SortedEntry{Score: right.Score}
	}
	n := 0
	for n < len(left.Member) && left.Member[n] == right.Member[n] {
		n++
	}
	return SortedEntry{Member: strings.Clone(right.Member[:n+1]), Score: right.Score}
}

// refs appends what is below n to out.
func (n *orderNode) refs(out []memberRef) []memberRef {
	out = append(out, n.entries...)
	for i := range n.below {
		out = n.below[i].node.refs(out)
	}
	return out
}

func (n *orderNode) size() int {
	total := len(n.entries)
	for i := range n.below {
		total += n.below[i].count
	}
	return total
}

func (t *orderTree) clone() *orderTree {
	return &orderTree{root: *t.root.clone(), count: t.count}
}

func (n *orderNode) clone() *orderNode {
	c := &orderNode{entries: slices.Clone(n.entries), below: slices.Clone(n.below)}
	for i := range c.below {
		c.below[i].node = c.below[i].node.clone()
	}
	return c
}

// compare tells where m sorts, seen from e.
func (m *memberNode) compare(e *SortedEntry) int {
	switch score := m.score(); {
	case score < e.Score:
		return -1
	case score > e.Score:
		return 1
	}
	return cmp.Compare(m.member(), e.Member)
}

// childFor is the index of the child e belongs to.
func (n *orderNode) childFor(e *SortedEntry) int {
	lo, hi := 0, len(n.below)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if from := &n.below[mid].from; from.Score > e.Score || from.Score == e.Score && from.Member > e.Member {
			hi = mid - 1
		} else {
			lo = mid
		}
	}
	return lo
}

// place is the index of the first entry of a leaf that does not sort before e.
func (n *orderNode) place(s *memberStore, e *SortedEntry) int {
	lo, hi := 0, len(n.entries)
	for lo < hi {
		mid := (lo + hi) / 2
		if s.at(n.entries[mid]).compare(e) < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// insert adds ref, which is not in the tree.
func (t *orderTree) insert(s *memberStore, ref memberRef) {
	t.count++
	e := s.at(ref).entry()
	right := t.root.insert(s, &e, ref)
	if right.node == nil {
		return
	}
	left := t.root
	t.root = orderNode{below: append(make([]orderChild, 0, 4), orderChild{node: &left, count: t.count - right.count}, right)}
}

// insert adds ref, whose entry is e, below n. When that makes n too big, n
// keeps its first part and the rest is returned as a new node.
func (n *orderNode) insert(s *memberStore, e *SortedEntry, ref memberRef) (right orderChild) {
	if n.below == nil {
		at := n.place(s, e)
		if len(n.entries) < orderLeafMax {
			if len(n.entries) == cap(n.entries) {
				n.entries = withRoom(n.entries)
			}
			n.entries = slices.Insert(n.entries, at, ref)
			return right
		}
		if at == len(n.entries) {
			// Entries that come in order leave full leaves behind.
			return orderChild{&orderNode{entries: []memberRef{ref}}, 1, between(s, n.entries[at-1], ref)}
		}
		half := len(n.entries) / 2
		rest := withRoom(n.entries[half:])
		n.entries = withRoom(n.entries[:half])
		if at <= half {
			n.entries = slices.Insert(n.entries, at, ref)
		} else {
			rest = slices.Insert(rest, at-half, ref)
		}
		return orderChild{&orderNode{entries: rest}, len(rest), between(s, n.entries[len(n.entries)-1], rest[0])}
	}
	i := n.childFor(e)
	child := &n.below[i]
	child.count++
	added := child.node.insert(s, e, ref)
	if added.node == nil {
		return right
	}
	child.count -= added.count
	n.below = slices.Insert(n.below, i+1, added)
	if len(n.below) <= orderBranchMax {
		return right
	}
	half := len(n.below) / 2
	if i+2 == len(n.below) {
		half = len(n.below) - 2
	}
	rest := &orderNode{below: slices.Clone(n.below[half:])}
	clear(n.below[half:])
	n.below = n.below[:half]
	return orderChild{rest, rest.size(), rest.below[0].from}
}

// withRoom copies a leaf's entries to where a few more fit. Room for a full
// leaf would stay empty in most: they are about two thirds full.
func withRoom(entries []memberRef) []memberRef {
	return append(make([]memberRef, 0, min(len(entries)+8, orderLeafMax)), entries...)
}

// remove takes e out, if it is there.
func (t *orderTree) remove(s *memberStore, e SortedEntry) { t.take(s, &e, nil) }

// take takes e out and reports whether it did: not when e is not there, nor
// when it is to become to, if that is not nil, and stays where it is as that.
func (t *orderTree) take(s *memberStore, e, to *SortedEntry) bool {
	if !t.root.take(s, e, to) {
		return false
	}
	t.count--
	for len(t.root.below) == 1 {
		t.root = *t.root.below[0].node
	}
	return true
}

func (n *orderNode) take(s *memberStore, e, to *SortedEntry) bool {
	if n.below == nil {
		at := n.place(s, e)
		if at == len(n.entries) || s.at(n.entries[at]).compare(e) != 0 {
			return false
		}
		if to != nil && at > 0 && at < len(n.entries)-1 &&
			s.at(n.entries[at-1]).compare(to) < 0 && s.at(n.entries[at+1]).compare(to) > 0 {
			return false
		}
		n.entries = slices.Delete(n.entries, at, at+1)
		return true
	}
	i := n.childFor(e)
	if !n.below[i].node.take(s, e, to) {
		return false
	}
	n.below[i].count--
	if n.below[i].count == 0 {
		n.below = slices.Delete(n.below, i, i+1)
		return true
	}
	if n.below[i].node.sparse() && (i == 0 || !n.join(i-1)) && i+1 < len(n.below) {
		n.join(i)
	}
	return true
}

// sparse reports whether n is worth joining with a neighbor.
func (n *orderNode) sparse() bool {
	if n.below == nil {
		return len(n.entries) < orderLeafMax/4
	}
	return len(n.below) < orderBranchMax/4
}

// join moves what child i+1 has into child i if it fits.
func (n *orderNode) join(i int) bool {
	left, right := &n.below[i], &n.below[i+1]
	if left.node.below == nil {
		if len(left.node.entries)+len(right.node.entries) > orderLeafMax {
			return false
		}
		left.node.entries = append(left.node.entries, right.node.entries...)
	} else {
		if len(left.node.below)+len(right.node.below) > orderBranchMax {
			return false
		}
		left.node.below = append(left.node.below, right.node.below...)
		// The first of them had no use for a from before.
		left.node.below[len(left.node.below)-len(right.node.below)].from = right.from
	}
	left.count += right.count
	n.below = slices.Delete(n.below, i+1, i+2)
	return true
}

// leafOf is the leaf e belongs to.
func (t *orderTree) leafOf(e *SortedEntry) *orderNode {
	n := &t.root
	for n.below != nil {
		n = n.below[n.childFor(e)].node
	}
	return n
}

// replace puts to where from is, whose entry is e and becomes that of to.
func (t *orderTree) replace(s *memberStore, e SortedEntry, from, to memberRef) {
	n := t.leafOf(&e)
	if at := n.place(s, &e); at < len(n.entries) && n.entries[at] == from {
		n.entries[at] = to
	}
}

// rescore gives the node of ref another score, which fits it, and its place. Mostly it
// stays between its neighbors.
func (t *orderTree) rescore(s *memberStore, ref memberRef, score float64) {
	node := s.at(ref)
	e := node.entry()
	gone := t.take(s, &e, &SortedEntry{Member: e.Member, Score: score})
	node.setScore(score)
	if gone {
		t.insert(s, ref)
	}
}

// change takes the refs of gone out, which are in the tree, adds those of
// added, which are not, and gives those of scored the scores there, which fit. When these
// are many it makes the tree anew, and the nodes of gone are marked as lost.
func (t *orderTree) change(s *memberStore, gone []memberRef, added, scored []orderItem) {
	if (len(gone)+len(added)+len(scored))*8 < t.count {
		for _, ref := range gone {
			t.remove(s, s.at(ref).entry())
		}
		for _, it := range scored {
			t.rescore(s, it.ref, it.score)
		}
		for _, it := range added {
			t.insert(s, it.ref)
		}
		return
	}
	for _, ref := range gone {
		s.at(ref).setLost(true)
	}
	for _, it := range scored {
		s.at(it.ref).setLost(true)
	}
	kept := t.root.refs(make([]memberRef, 0, t.count))
	kept = slices.DeleteFunc(kept, func(ref memberRef) bool { return s.at(ref).lost() })
	for _, it := range scored {
		s.at(it.ref).setLost(false)
		s.at(it.ref).setScore(it.score)
	}
	added = append(added, scored...)
	sortItems(s, added)
	out := make([]memberRef, 0, len(kept)+len(added))
	for _, it := range added {
		e := SortedEntry{Member: s.at(it.ref).member(), Score: it.score}
		for len(kept) > 0 && s.at(kept[0]).compare(&e) < 0 {
			out, kept = append(out, kept[0]), kept[1:]
		}
		out = append(out, it.ref)
	}
	*t = *orderTreeOf(s, append(out, kept...))
}

// rank is how many entries sort before e.
func (t *orderTree) rank(s *memberStore, e SortedEntry) int {
	n, rank := &t.root, 0
	for n.below != nil {
		i := n.childFor(&e)
		for k := range n.below[:i] {
			rank += n.below[k].count
		}
		n = n.below[i].node
	}
	return rank + n.place(s, &e)
}

// countBefore is how many entries satisfy before, which holds for the entries
// up to some place in the order and for none after it.
func (t *orderTree) countBefore(s *memberStore, before func(score float64, member string) bool) int {
	n, count := &t.root, 0
	for n.below != nil {
		i := sort.Search(len(n.below)-1, func(i int) bool {
			from := &n.below[i+1].from
			return !before(from.Score, from.Member)
		})
		for k := range n.below[:i] {
			count += n.below[k].count
		}
		n = n.below[i].node
	}
	return count + sort.Search(len(n.entries), func(i int) bool {
		node := s.at(n.entries[i])
		return !before(node.score(), node.member())
	})
}

// at is the entry of a rank from 0 to count-1.
func (t *orderTree) at(s *memberStore, rank int) SortedEntry {
	n := &t.root
	for n.below != nil {
		i := 0
		for ; rank >= n.below[i].count; i++ {
			rank -= n.below[i].count
		}
		n = n.below[i].node
	}
	return s.at(n.entries[rank]).entry()
}

// walk calls fn with the entries from a rank on, or from there back to the
// first with reverse, until fn returns false.
func (t *orderTree) walk(s *memberStore, rank int, reverse bool, fn func(SortedEntry) bool) {
	if rank < 0 || rank >= t.count {
		return
	}
	if reverse {
		t.root.walkBack(s, rank, fn)
	} else {
		t.root.walkOn(s, rank, fn)
	}
}

func (n *orderNode) walkOn(s *memberStore, rank int, fn func(SortedEntry) bool) bool {
	if n.below == nil {
		for _, ref := range n.entries[rank:] {
			if !fn(s.at(ref).entry()) {
				return false
			}
		}
		return true
	}
	for _, c := range n.below {
		if rank >= c.count {
			rank -= c.count
			continue
		}
		if !c.node.walkOn(s, rank, fn) {
			return false
		}
		rank = 0
	}
	return true
}

// walkBack starts at rank, or at n's last entry when that is before it.
func (n *orderNode) walkBack(s *memberStore, rank int, fn func(SortedEntry) bool) bool {
	if n.below == nil {
		for i := min(rank, len(n.entries)-1); i >= 0; i-- {
			if !fn(s.at(n.entries[i]).entry()) {
				return false
			}
		}
		return true
	}
	i := 0
	for ; i < len(n.below)-1 && rank >= n.below[i].count; i++ {
		rank -= n.below[i].count
	}
	for ; i >= 0; i-- {
		if !n.below[i].node.walkBack(s, rank, fn) {
			return false
		}
		rank = int(^uint(0) >> 1)
	}
	return true
}
