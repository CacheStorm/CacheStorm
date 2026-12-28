package store

import (
	"cmp"
	"slices"
	"sort"
)

// orderTree keeps the entries of a sorted set in (score, member) order and
// finds them by rank. It is a B+ tree: the entries are in the leaves, up to
// orderLeafMax side by side, and a branch knows how many entries are below
// each of its nodes, so a rank is found on the way down and the other way
// round.
type orderTree struct {
	root  orderNode
	count int
}

// orderNode is a leaf, which has entries, or a branch, which has nodes.
type orderNode struct {
	entries []orderItem
	below   []orderChild
}

// orderItem is a node with its score at hand: a search reads members only
// among equal scores.
type orderItem struct {
	score float64
	node  *memberNode
}

func itemOf(node *memberNode) orderItem { return orderItem{node.score, node} }

type orderChild struct {
	node  *orderNode
	count int
	// from divides this child from the one before it: no entry here sorts
	// before from, and every entry there does. It need not be in the set any
	// more. The first child's is not used.
	from orderItem
}

const (
	orderLeafMax   = 64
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

func compareItems(a, b orderItem) int {
	switch {
	case a.score < b.score:
		return -1
	case a.score > b.score:
		return 1
	}
	return cmp.Compare(a.node.member(), b.node.member())
}

// newOrderTree makes a tree of items, which it sorts.
func newOrderTree(items []orderItem) *orderTree {
	slices.SortFunc(items, compareItems)
	return orderTreeOf(items)
}

// orderTreeOf makes a tree of sorted items.
func orderTreeOf(items []orderItem) *orderTree {
	t := &orderTree{count: len(items)}
	if len(items) <= orderLeafMax {
		t.root.entries = slices.Clone(items)
		return t
	}
	// Leaves with some room, so that the first changes do not divide them all.
	var level []orderChild
	for part := range slices.Chunk(items, orderLeafMax*7/8) {
		level = append(level, orderChild{&orderNode{entries: slices.Clone(part)}, len(part), part[0]})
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

// items appends what is below n to out.
func (n *orderNode) items(out []orderItem) []orderItem {
	out = append(out, n.entries...)
	for i := range n.below {
		out = n.below[i].node.items(out)
	}
	return out
}

// change takes the items of gone out, which are in the tree, and adds those of
// added, which are not. It sorts both.
func (t *orderTree) change(gone, added []orderItem) {
	if (len(gone)+len(added))*8 < t.count {
		for _, it := range gone {
			t.remove(it.node.entry())
		}
		for _, it := range added {
			t.insert(it)
		}
		return
	}
	slices.SortFunc(gone, compareItems)
	slices.SortFunc(added, compareItems)
	out := make([]orderItem, 0, t.count-len(gone)+len(added))
	for _, it := range t.root.items(make([]orderItem, 0, t.count)) {
		if len(gone) > 0 && gone[0].node == it.node {
			gone = gone[1:]
			continue
		}
		for len(added) > 0 && compareItems(added[0], it) < 0 {
			out, added = append(out, added[0]), added[1:]
		}
		out = append(out, it)
	}
	*t = *orderTreeOf(append(out, added...))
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

// compare tells where it sorts, seen from e.
func (it *orderItem) compare(e *SortedEntry) int {
	switch {
	case it.score < e.Score:
		return -1
	case it.score > e.Score:
		return 1
	}
	return cmp.Compare(it.node.member(), e.Member)
}

// childFor is the index of the child e belongs to.
func (n *orderNode) childFor(e *SortedEntry) int {
	lo, hi := 0, len(n.below)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if n.below[mid].from.compare(e) > 0 {
			hi = mid - 1
		} else {
			lo = mid
		}
	}
	return lo
}

// place is the index of the first entry of a leaf that does not sort before e.
func (n *orderNode) place(e *SortedEntry) int {
	lo, hi := 0, len(n.entries)
	for lo < hi {
		mid := (lo + hi) / 2
		if n.entries[mid].compare(e) < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// insert adds it, which is not in the tree.
func (t *orderTree) insert(it orderItem) {
	t.count++
	e := it.node.entry()
	right := t.root.insert(&e, it)
	if right.node == nil {
		return
	}
	left := t.root
	t.root = orderNode{below: append(make([]orderChild, 0, 4), orderChild{node: &left, count: t.count - right.count}, right)}
}

// insert adds it, whose entry is e, below n. When that makes n too big, n keeps its first part and
// the rest is returned as a new node.
func (n *orderNode) insert(e *SortedEntry, it orderItem) (right orderChild) {
	if n.below == nil {
		at := n.place(e)
		if len(n.entries) < orderLeafMax {
			if len(n.entries) == cap(n.entries) {
				n.entries = withRoom(n.entries)
			}
			n.entries = slices.Insert(n.entries, at, it)
			return right
		}
		if at == len(n.entries) {
			// Entries that come in order leave full leaves behind.
			return orderChild{&orderNode{entries: []orderItem{it}}, 1, it}
		}
		half := len(n.entries) / 2
		rest := withRoom(n.entries[half:])
		n.entries = withRoom(n.entries[:half])
		if at <= half {
			n.entries = slices.Insert(n.entries, at, it)
		} else {
			rest = slices.Insert(rest, at-half, it)
		}
		return orderChild{&orderNode{entries: rest}, len(rest), rest[0]}
	}
	i := n.childFor(e)
	child := &n.below[i]
	child.count++
	added := child.node.insert(e, it)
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
func withRoom(entries []orderItem) []orderItem {
	return append(make([]orderItem, 0, min(len(entries)+8, orderLeafMax)), entries...)
}

// remove takes e out, if it is there.
func (t *orderTree) remove(e SortedEntry) {
	if !t.root.remove(&e) {
		return
	}
	t.count--
	for len(t.root.below) == 1 {
		t.root = *t.root.below[0].node
	}
}

func (n *orderNode) remove(e *SortedEntry) bool {
	if n.below == nil {
		at := n.place(e)
		if at == len(n.entries) || n.entries[at].compare(e) != 0 {
			return false
		}
		n.entries = slices.Delete(n.entries, at, at+1)
		return true
	}
	i := n.childFor(e)
	if !n.below[i].node.remove(e) {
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

// rank is how many entries sort before e.
func (t *orderTree) rank(e SortedEntry) int {
	n, rank := &t.root, 0
	for n.below != nil {
		i := n.childFor(&e)
		for k := range n.below[:i] {
			rank += n.below[k].count
		}
		n = n.below[i].node
	}
	return rank + n.place(&e)
}

// countBefore is how many entries satisfy before, which holds for the entries
// up to some place in the order and for none after it.
func (t *orderTree) countBefore(before func(score float64, member string) bool) int {
	n, count := &t.root, 0
	for n.below != nil {
		i := sort.Search(len(n.below)-1, func(i int) bool {
			from := &n.below[i+1].from
			return !before(from.score, from.node.member())
		})
		for k := range n.below[:i] {
			count += n.below[k].count
		}
		n = n.below[i].node
	}
	return count + sort.Search(len(n.entries), func(i int) bool {
		return !before(n.entries[i].score, n.entries[i].node.member())
	})
}

// at is the entry of a rank from 0 to count-1.
func (t *orderTree) at(rank int) SortedEntry {
	n := &t.root
	for n.below != nil {
		i := 0
		for ; rank >= n.below[i].count; i++ {
			rank -= n.below[i].count
		}
		n = n.below[i].node
	}
	return n.entries[rank].node.entry()
}

// walk calls fn with the entries from a rank on, or from there back to the
// first with reverse, until fn returns false.
func (t *orderTree) walk(rank int, reverse bool, fn func(SortedEntry) bool) {
	if rank < 0 || rank >= t.count {
		return
	}
	if reverse {
		t.root.walkBack(rank, fn)
	} else {
		t.root.walkOn(rank, fn)
	}
}

func (n *orderNode) walkOn(rank int, fn func(SortedEntry) bool) bool {
	if n.below == nil {
		for _, e := range n.entries[rank:] {
			if !fn(e.node.entry()) {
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
		if !c.node.walkOn(rank, fn) {
			return false
		}
		rank = 0
	}
	return true
}

// walkBack starts at rank, or at n's last entry when that is before it.
func (n *orderNode) walkBack(rank int, fn func(SortedEntry) bool) bool {
	if n.below == nil {
		for i := min(rank, len(n.entries)-1); i >= 0; i-- {
			if !fn(n.entries[i].node.entry()) {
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
		if !n.below[i].node.walkBack(rank, fn) {
			return false
		}
		rank = int(^uint(0) >> 1)
	}
	return true
}
