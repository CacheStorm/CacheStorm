package store

import (
	"encoding/binary"
	"math/bits"
	"slices"
	"unsafe"
)

// memberNode is a member of a big sorted set with its score, in one
// allocation without pointers: the member's bytes lie behind the length, which
// takes a byte, or memberLong and four bytes for a long member. A node never
// changes, a new score takes a new one, so sets made of other sets share their
// nodes and a member read from one stays valid.
type memberNode struct {
	score float64
	n     uint8
}

const (
	memberOffset     = unsafe.Offsetof(memberNode{}.n) + 1
	memberLongOffset = memberOffset + 4
	memberLong       = 0xFF
)

func newMemberNode(member string, score float64) *memberNode {
	at := memberOffset
	if len(member) >= memberLong {
		at = memberLongOffset
	}
	words := make([]uint64, max(2, (int(at)+len(member)+7)/8))
	node := (*memberNode)(unsafe.Pointer(unsafe.SliceData(words)))
	node.score, node.n = score, memberLong
	if at == memberOffset {
		node.n = uint8(len(member))
	} else {
		binary.LittleEndian.PutUint32(node.bytes(memberOffset, 4), uint32(len(member)))
	}
	copy(node.bytes(at, len(member)), member)
	return node
}

// bytes are the n bytes at offset at of the node's allocation.
func (m *memberNode) bytes(at uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(m), at)), n)
}

func (m *memberNode) member() string {
	if m.n != memberLong {
		return unsafe.String((*byte)(unsafe.Add(unsafe.Pointer(m), memberOffset)), int(m.n))
	}
	return m.longMember()
}

func (m *memberNode) longMember() string {
	n := binary.LittleEndian.Uint32(m.bytes(memberOffset, 4))
	return unsafe.String((*byte)(unsafe.Add(unsafe.Pointer(m), memberLongOffset)), int(n))
}

func (m *memberNode) entry() SortedEntry { return SortedEntry{Member: m.member(), Score: m.score} }

// memberTable finds the nodes of a big sorted set by member. It is laid out as
// a keyTable is, in the order of the hashes, so going through one table while
// looking its members up in another reads both from front to back. Its zero
// value is empty; it must not change while it is walked.
type memberTable struct {
	dir   []*memberSegment
	depth uint8
	n     int
}

type memberSegment struct {
	groups []memberGroup
	depth  uint8
	live   int
	used   int
}

type memberGroup struct {
	ctrl  uint64
	slots [groupSlots]*memberNode
}

func (g *memberGroup) set(i int, ctrl uint64, node *memberNode) {
	g.ctrl = g.ctrl&^(0xFF<<(8*i)) | ctrl<<(8*i)
	g.slots[i] = node
}

func (t *memberTable) segmentOf(h uint64) *memberSegment { return t.dir[h>>(64-t.depth)] }

// slot returns the slot of member, whose hash is h, or nil. It is valid until
// the table next changes.
func (t *memberTable) slot(h uint64, member string) **memberNode {
	if t.n == 0 {
		return nil
	}
	if g, i := t.segmentOf(h).find(h, member); g != nil {
		return &g.slots[i]
	}
	return nil
}

func (t *memberTable) get(member string) *memberNode {
	if slot := t.slot(hashKey(member), member); slot != nil {
		return *slot
	}
	return nil
}

func (s *memberSegment) find(h uint64, member string) (*memberGroup, int) {
	n := len(s.groups)
	if n == 0 {
		return nil, 0
	}
	want := ctrlOf(h) * everyByte
	for at := home(h, s.depth, n); ; {
		g := &s.groups[at]
		diff := g.ctrl ^ want
		for m := (diff - everyByte) &^ diff & highBits; m != 0; m &= m - 1 {
			i := bits.TrailingZeros64(m) >> 3
			if node := g.slots[i]; node != nil && node.member() == member {
				return g, i
			}
		}
		if emptySlots(g.ctrl) != 0 {
			return nil, 0
		}
		if at++; at == n {
			at = 0
		}
	}
}

// insert adds node, whose member has hash h and is not in the table.
func (t *memberTable) insert(h uint64, node *memberNode) {
	if t.dir == nil {
		t.dir, t.depth = []*memberSegment{{}}, 0
	}
	s := t.segmentOf(h)
	for s.used >= len(s.groups)*groupKeys {
		t.makeRoom(h, s)
		s = t.segmentOf(h)
	}
	s.place(h, node)
	t.n++
}

func (s *memberSegment) place(h uint64, node *memberNode) {
	n := len(s.groups)
	at := home(h, s.depth, n)
	for freeSlots(s.groups[at].ctrl) == 0 {
		if at++; at == n {
			at = 0
		}
	}
	g := &s.groups[at]
	i := bits.TrailingZeros64(freeSlots(g.ctrl)) >> 3
	if g.ctrl>>(8*i)&0xFF == ctrlEmpty {
		s.used++
	}
	g.set(i, ctrlOf(h), node)
	s.live++
}

// remove takes member, whose hash is h, out of the table.
func (t *memberTable) remove(h uint64, member string) {
	if t.n == 0 {
		return
	}
	s := t.segmentOf(h)
	g, i := s.find(h, member)
	if g == nil {
		return
	}
	if emptySlots(g.ctrl) != 0 {
		g.set(i, ctrlEmpty, nil)
		s.used--
	} else {
		g.set(i, ctrlDeleted, nil)
	}
	s.live--
	t.n--
	switch {
	case t.n == 0:
		*t = memberTable{}
	case s.live == 0:
		s.groups, s.used = nil, 0
	case len(s.groups) > 2 && s.live < len(s.groups)*groupSlots/4:
		s.rebuild()
	}
}

// makeRoom rebuilds s, the segment of h, with room for more members, or splits
// it.
func (t *memberTable) makeRoom(h uint64, s *memberSegment) {
	if s.live < segmentKeys {
		s.rebuild()
		return
	}
	if s.depth == t.depth {
		dir := make([]*memberSegment, 2*len(t.dir))
		for i, seg := range t.dir {
			dir[2*i], dir[2*i+1] = seg, seg
		}
		t.dir, t.depth = dir, t.depth+1
	}
	half := [2]*memberSegment{{depth: s.depth + 1}, {depth: s.depth + 1}}
	for _, seg := range half {
		seg.reserve(s.live / 2)
	}
	s.each(func(node **memberNode) bool {
		nh := hashKey((*node).member())
		seg := half[nh<<s.depth>>63]
		if seg.used >= len(seg.groups)*groupKeys {
			seg.rebuild()
		}
		seg.place(nh, *node)
		return true
	})
	span := 1 << (t.depth - s.depth)
	from := int(h>>(64-t.depth)) &^ (span - 1)
	for i := range span {
		t.dir[from+i] = half[2*i/span]
	}
}

// reserve gives an empty segment room for n members and a quarter as many more.
func (s *memberSegment) reserve(n int) {
	groups := (n+n/4)/groupKeys + 1
	// Growing by append takes all of the allocation's size class.
	table := append([]memberGroup(nil), make([]memberGroup, groups)...)
	s.groups, s.live, s.used = table[:cap(table)], 0, 0
}

// rebuild moves the segment's members to a table of the right size for them.
func (s *memberSegment) rebuild() {
	old := *s
	s.reserve(s.live)
	old.each(func(node **memberNode) bool {
		s.place(hashKey((*node).member()), *node)
		return true
	})
}

func (s *memberSegment) each(fn func(slot **memberNode) bool) bool {
	for i := range s.groups {
		g := &s.groups[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			if !fn(&g.slots[bits.TrailingZeros64(m)>>3]) {
				return false
			}
		}
	}
	return true
}

// each calls fn with the slot of every member, in about the order of their
// hashes, until it returns false. It may put another node of the same member
// there.
func (t *memberTable) each(fn func(slot **memberNode) bool) {
	for i := 0; i < len(t.dir); i += 1 << (t.depth - t.dir[i].depth) {
		if !t.dir[i].each(fn) {
			return
		}
	}
}

// presize gives an empty table room for n members.
func (t *memberTable) presize(n int) {
	if t.n != 0 || n <= 0 {
		return
	}
	depth := uint8(0)
	for n>>depth > segmentKeys*3/4 {
		depth++
	}
	t.depth, t.dir = depth, make([]*memberSegment, 1<<depth)
	for i := range t.dir {
		t.dir[i] = &memberSegment{depth: depth}
		t.dir[i].reserve(n >> depth)
	}
}

// clone is a table of the same nodes.
func (t *memberTable) clone() memberTable {
	c := memberTable{dir: make([]*memberSegment, len(t.dir)), depth: t.depth, n: t.n}
	for i := 0; i < len(t.dir); {
		s := *t.dir[i]
		s.groups = slices.Clone(s.groups)
		for range 1 << (t.depth - s.depth) {
			c.dir[i] = &s
			i++
		}
	}
	return c
}
