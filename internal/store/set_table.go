package store

import (
	"math/bits"
	"math/rand/v2"
	"slices"
	"unsafe"
)

// setTable holds the members of a big set. It is laid out as a slotTable is,
// but a segment keeps the texts of its members together, one after the other
// in blocks, and a slot is the place of a text in them. A member then costs
// no allocation and no pointer, which the garbage collector would follow.
//
// A block is only added to: a text read from it stays valid and unchanged
// when members come and go, though it keeps the whole block from being
// freed. The texts of removed members are left behind when the segment is
// next split or compacted.
//
// Its zero value is empty; it must not change while it is walked.
type setTable struct {
	dir   []*setSegment
	depth uint8
	n     int
}

type setSegment struct {
	groups []slotGroup[uint32]
	// blocks have the short members, each after a byte for its length. The
	// first grows up to blockSize, the others are a quarter of what there
	// is already, up to that.
	blocks [][]byte
	long   []string
	// size is how many bytes the texts in blocks take. dead counts those,
	// and deadLong the entries of long, of members that were removed.
	size, dead, deadLong int
	depth                uint8
	live, used           int
}

const (
	// maxPackedMember is the longest member kept in blocks.
	maxPackedMember = 128
	// A slot is the number of a block and, in its low blockBits bits, a
	// place there.
	blockBits = 11
	blockSize = 1 << blockBits
	minBlock  = 256
	// longMember marks a slot that is a place in long.
	longMember = 1 << 31
)

func (t *setTable) segmentOf(h uint64) *setSegment { return t.dir[h>>(64-t.depth)] }

// text is the member of a slot.
func (s *setSegment) text(slot uint32) string {
	if slot&longMember != 0 {
		return s.long[slot&^longMember]
	}
	block, at := s.blocks[slot>>blockBits], slot&(blockSize-1)
	n := int(block[at])
	if n == 0 {
		return ""
	}
	return unsafe.String(&block[at+1], n)
}

// put appends member's text and returns its slot.
func (s *setSegment) put(member string) uint32 {
	if len(member) > maxPackedMember {
		s.long = append(s.long, string(append([]byte(nil), member...)))
		return uint32(len(s.long)-1) | longMember
	}
	block := s.room(1 + len(member))
	at := len(*block)
	*block = append(append(*block, uint8(len(member))), member...)
	s.size += 1 + len(member)
	return uint32((len(s.blocks)-1)<<blockBits | at)
}

// room returns the last block, which has room for size more bytes.
func (s *setSegment) room(size int) *[]byte {
	last := len(s.blocks) - 1
	if last < 0 {
		s.blocks = append(s.blocks, newTexts(size))
		return &s.blocks[0]
	}
	block := &s.blocks[last]
	need := len(*block) + size
	switch {
	case need <= cap(*block):
	case last == 0 && need <= blockSize:
		*block = append(newTexts(min(need+need/2, blockSize)), *block...)
	default:
		s.blocks = append(s.blocks, newTexts(min(max(s.size/4, minBlock), blockSize)))
		block = &s.blocks[last+1]
	}
	return block
}

// newTexts is an empty buffer for n bytes or what its size class has.
func newTexts(n int) []byte { return append([]byte(nil), make([]byte, n)...)[:0] }

func (s *setSegment) find(h uint64, member string) (*slotGroup[uint32], int) {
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
			// The test for a match may report a byte above one that is, also
			// one without a member.
			if g.ctrl>>(8*i)&ctrlLive != 0 && s.text(g.slots[i]) == member {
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

func (t *setTable) has(member string) bool { return t.hasHashed(hashKey(member), member) }

// hasHashed is has for a member of hash h.
func (t *setTable) hasHashed(h uint64, member string) bool {
	if t.n == 0 {
		return false
	}
	g, _ := t.segmentOf(h).find(h, member)
	return g != nil
}

// add adds a copy of member, which is not in the table.
func (t *setTable) add(member string) { t.addHashed(hashKey(member), member) }

// addHashed is add for a member of hash h.
func (t *setTable) addHashed(h uint64, member string) {
	if t.dir == nil {
		t.dir, t.depth = []*setSegment{{}}, 0
	}
	s := t.segmentOf(h)
	for s.used >= len(s.groups)*groupKeys {
		t.makeRoom(h, s)
		s = t.segmentOf(h)
	}
	s.place(h, member)
	t.n++
}

func (s *setSegment) place(h uint64, member string) { s.placeSlot(h, s.put(member)) }

func (s *setSegment) placeSlot(h uint64, slot uint32) {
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
	g.set(i, ctrlOf(h), slot)
	s.live++
}

// remove takes member out and reports whether it was there.
func (t *setTable) remove(member string) bool {
	if t.n == 0 {
		return false
	}
	h := hashKey(member)
	s := t.segmentOf(h)
	g, i := s.find(h, member)
	if g == nil {
		return false
	}
	if slot := g.slots[i]; slot&longMember != 0 {
		s.long[slot&^longMember] = ""
		s.deadLong++
	} else {
		s.dead += 1 + len(member)
	}
	if emptySlots(g.ctrl) != 0 {
		g.set(i, ctrlEmpty, 0)
		s.used--
	} else {
		g.set(i, ctrlDeleted, 0)
	}
	s.live--
	t.n--
	switch {
	case t.n == 0:
		*t = setTable{}
	case s.live == 0:
		*s = setSegment{depth: s.depth}
	case len(s.groups) > 2 && s.live < len(s.groups)*groupSlots/4:
		s.rebuild()
	case s.wasteful():
		s.compact()
	}
	return true
}

// makeRoom rebuilds s, the segment of h, with room for more members, or
// splits it.
func (t *setTable) makeRoom(h uint64, s *setSegment) {
	if s.live < segmentKeys {
		s.rebuild()
		return
	}
	if s.depth == t.depth {
		dir := make([]*setSegment, 2*len(t.dir))
		for i, seg := range t.dir {
			dir[2*i], dir[2*i+1] = seg, seg
		}
		t.dir, t.depth = dir, t.depth+1
	}
	half := [2]*setSegment{{depth: s.depth + 1}, {depth: s.depth + 1}}
	for _, seg := range half {
		seg.reserve(s.live/2, (s.size-s.dead)/2)
	}
	s.each(func(member string) bool {
		nh := hashKey(member)
		seg := half[nh<<s.depth>>63]
		if seg.used >= len(seg.groups)*groupKeys {
			seg.rebuild()
		}
		seg.place(nh, member)
		return true
	})
	span := 1 << (t.depth - s.depth)
	from := int(h>>(64-t.depth)) &^ (span - 1)
	for i := range span {
		t.dir[from+i] = half[2*i/span]
	}
}

// reserve gives an empty segment room for n members and a quarter as many
// more, and for texts of size bytes.
func (s *setSegment) reserve(n, size int) {
	groups := (n+n/4)/groupKeys + 1
	table := append([]slotGroup[uint32](nil), make([]slotGroup[uint32], groups)...)
	*s = setSegment{groups: table[:cap(table)], depth: s.depth}
	s.expect(size)
}

// expect makes the first block for texts of size bytes.
func (s *setSegment) expect(size int) {
	if size > 0 {
		s.blocks = [][]byte{newTexts(min(size+size/8, blockSize))}
	}
}

// rebuild moves the members to a table of the right size for them. The texts
// stay where they are.
func (s *setSegment) rebuild() {
	old := *s
	s.reserve(s.live, 0)
	s.blocks, s.long, s.size, s.dead, s.deadLong = old.blocks, old.long, old.size, old.dead, old.deadLong
	for i := range old.groups {
		g := &old.groups[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			slot := g.slots[bits.TrailingZeros64(m)>>3]
			s.placeSlot(hashKey(old.text(slot)), slot)
		}
	}
	if s.wasteful() {
		s.compact()
	}
}

// wasteful reports whether more than half of the texts are those of removed
// members.
func (s *setSegment) wasteful() bool { return 2*s.dead > s.size || 2*s.deadLong > len(s.long) }

// compact leaves the texts of removed members behind.
func (s *setSegment) compact() {
	old := *s
	s.blocks, s.long, s.size, s.dead, s.deadLong = nil, nil, 0, 0, 0
	s.expect(old.size - old.dead)
	for i := range s.groups {
		g := &s.groups[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			slot := &g.slots[bits.TrailingZeros64(m)>>3]
			if *slot&longMember != 0 {
				s.long = append(s.long, old.text(*slot))
				*slot = uint32(len(s.long)-1) | longMember
			} else {
				*slot = s.put(old.text(*slot))
			}
		}
	}
}

func (s *setSegment) each(fn func(member string) bool) bool {
	for i := range s.groups {
		g := &s.groups[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			if !fn(s.text(g.slots[bits.TrailingZeros64(m)>>3])) {
				return false
			}
		}
	}
	return true
}

// each calls fn with every member, in about the order of their hashes, until
// it returns false.
func (t *setTable) each(fn func(member string) bool) {
	for i := 0; i < len(t.dir); i += 1 << (t.depth - t.dir[i].depth) {
		if !t.dir[i].each(fn) {
			return
		}
	}
}

// presize gives an empty table room for n members.
func (t *setTable) presize(n int) {
	if t.n != 0 || n <= 0 {
		return
	}
	depth := uint8(0)
	for n>>depth > segmentKeys*3/4 {
		depth++
	}
	t.depth, t.dir = depth, make([]*setSegment, 1<<depth)
	for i := range t.dir {
		t.dir[i] = &setSegment{depth: depth}
		t.dir[i].reserve(n>>depth, 0)
	}
}

// clone is a table of the same members. The two share the texts there are
// now: the clone's blocks have no room, so what it adds goes to one of its
// own, and what t adds lies behind the clone's end.
func (t *setTable) clone() *setTable {
	c := &setTable{dir: make([]*setSegment, len(t.dir)), depth: t.depth, n: t.n}
	for i := 0; i < len(t.dir); {
		s := *t.dir[i]
		s.groups, s.long = slices.Clone(s.groups), slices.Clone(s.long)
		s.blocks = slices.Clone(s.blocks)
		for at := range s.blocks {
			s.blocks[at] = slices.Clip(s.blocks[at])
		}
		for range 1 << (t.depth - s.depth) {
			c.dir[i] = &s
			i++
		}
	}
	return c
}

// draw returns a member chosen at random, each as likely as another, "" when
// there is none.
func (t *setTable) draw() (member string) {
	if t.n == 0 {
		return ""
	}
	// A slot is tried of all there would be if every segment were of the
	// greatest depth and size.
	groups := maxGroups
	if t.depth == 0 {
		groups = len(t.dir[0].groups)
	}
	for range 32 {
		r := rand.Uint64()
		s := t.dir[r>>(64-t.depth)]
		if skew := t.depth - s.depth; skew != 0 && rand.Uint64()>>(64-skew) != 0 {
			continue
		}
		at := int(uint64(uint32(r)) * uint64(groups) >> 32)
		if at >= len(s.groups) {
			continue
		}
		g, i := &s.groups[at], r>>32&(groupSlots-1)
		if g.ctrl>>(8*i)&ctrlLive != 0 {
			return s.text(g.slots[i])
		}
	}
	// One of few in a table that once had many is counted out.
	left := rand.IntN(t.n)
	for i := 0; ; i += 1 << (t.depth - t.dir[i].depth) {
		s := t.dir[i]
		if left >= s.live {
			left -= s.live
			continue
		}
		s.each(func(m string) bool {
			member = m
			left--
			return left >= 0
		})
		return member
	}
}
