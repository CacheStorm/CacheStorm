package store

import (
	"math/bits"
	"math/rand/v2"
	"slices"
	"unsafe"
)

// setTable holds the members of a big set. It is laid out as a slotTable is,
// but a segment keeps the texts of its members together, one after the other
// in a buffer, and a slot is the place of a text in it. A member then costs
// no allocation and no pointer, which the garbage collector would follow.
//
// A buffer is only added to: a text read from it stays valid and unchanged
// when members come and go, though it keeps the whole buffer from being
// freed, so what is kept for long is cloned. The texts of removed members
// are left behind when the segment is next rebuilt or compacted.
//
// Its zero value is empty; it must not change while it is walked.
type setTable struct {
	dir   []*setSegment
	depth uint8
	n     int
}

type setSegment struct {
	groups []slotGroup[uint32]
	// texts has the short members, each after a byte for its length. Growing
	// it copies them, so long ones are on their own.
	texts []byte
	long  []string
	// dead counts the bytes in texts, and deadLong the entries of long, of
	// members that were removed.
	dead, deadLong int
	depth          uint8
	live, used     int
}

const (
	// maxPackedMember is the longest member kept in texts.
	maxPackedMember = 128
	// longMember marks a slot that is a place in long.
	longMember = 1 << 31
)

func (t *setTable) segmentOf(h uint64) *setSegment { return t.dir[h>>(64-t.depth)] }

// text is the member of a slot.
func (s *setSegment) text(slot uint32) string {
	if slot&longMember != 0 {
		return s.long[slot&^longMember]
	}
	n := int(s.texts[slot])
	if n == 0 {
		return ""
	}
	return unsafe.String(&s.texts[slot+1], n)
}

// put appends member's text and returns its slot.
func (s *setSegment) put(member string) uint32 {
	if len(member) > maxPackedMember {
		s.long = append(s.long, string(append([]byte(nil), member...)))
		return uint32(len(s.long)-1) | longMember
	}
	at := len(s.texts)
	if need := at + 1 + len(member); need > cap(s.texts) {
		s.texts = append(newTexts(need+need/4), s.texts...)
	}
	s.texts = append(append(s.texts, uint8(len(member))), member...)
	return uint32(at)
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

func (s *setSegment) place(h uint64, member string) {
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
	g.set(i, ctrlOf(h), s.put(member))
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
	case 2*s.dead > len(s.texts) || 2*s.deadLong > len(s.long):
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
		seg.reserve(s.live/2, (len(s.texts)-s.dead)/2)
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
// more, and for texts of size bytes and an eighth more.
func (s *setSegment) reserve(n, size int) {
	groups := (n+n/4)/groupKeys + 1
	table := append([]slotGroup[uint32](nil), make([]slotGroup[uint32], groups)...)
	*s = setSegment{groups: table[:cap(table)], depth: s.depth}
	if size > 0 {
		s.texts = newTexts(size + size/8)
	}
}

// rebuild moves the members to a table of the right size for them.
func (s *setSegment) rebuild() {
	old := *s
	s.reserve(s.live, len(s.texts)-s.dead)
	old.each(func(member string) bool {
		s.place(hashKey(member), member)
		return true
	})
}

// compact leaves the texts of removed members behind.
func (s *setSegment) compact() {
	old := *s
	size := len(s.texts) - s.dead
	s.texts, s.long, s.dead, s.deadLong = newTexts(size+size/8), nil, 0, 0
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
// now: the clone's buffer has no room, so it moves to one of its own when it
// grows, and what t adds lies behind the clone's end.
func (t *setTable) clone() *setTable {
	c := &setTable{dir: make([]*setSegment, len(t.dir)), depth: t.depth, n: t.n}
	for i := 0; i < len(t.dir); {
		s := *t.dir[i]
		s.groups, s.long = slices.Clone(s.groups), slices.Clone(s.long)
		s.texts = slices.Clip(s.texts)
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
