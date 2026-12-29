package store

import (
	"encoding/binary"
	"math/bits"
	"math/rand/v2"
	"slices"
	"unsafe"
)

// nodeText is the text a node of a textTable is found by. It lies in the
// node's allocation, which has no pointers and never changes, so a text read
// from it stays valid: a byte for the length, or textLong and four bytes for a
// long one, and the bytes.
type nodeText struct{ n uint8 }

const (
	textLong     = 0xFF
	textLongHead = 5
)

// textSize is how many bytes a text of n bytes takes in a node.
func textSize(n int) int {
	if n < textLong {
		return 1 + n
	}
	return textLongHead + n
}

// putText writes text at the start of b, which has room for it.
func putText(b []byte, text string) {
	if len(text) < textLong {
		b[0] = uint8(len(text))
		copy(b[1:], text)
		return
	}
	b[0] = textLong
	binary.LittleEndian.PutUint32(b[1:], uint32(len(text)))
	copy(b[textLongHead:], text)
}

func (t *nodeText) at(off int) *byte {
	return (*byte)(unsafe.Add(unsafe.Pointer(t), off))
}

func (t *nodeText) string() string {
	if t.n != textLong {
		return unsafe.String(t.at(1), int(t.n))
	}
	return t.long()
}

func (t *nodeText) long() string {
	n := binary.LittleEndian.Uint32(unsafe.Slice(t.at(1), 4))
	return unsafe.String(t.at(textLongHead), int(n))
}

// newTextNode is a node that is a text alone. An empty text has a byte behind
// its length for the pointer to it.
func newTextNode(text string) *nodeText {
	buf := make([]byte, max(2, textSize(len(text))))
	putText(buf, text)
	return (*nodeText)(unsafe.Pointer(unsafe.SliceData(buf)))
}

// textTable finds the nodes of a big hash, set or sorted set by their text. It is
// laid out as a keyTable is, in the order of the hashes, so going through one
// table while looking its texts up in another reads both from front to back.
// Its zero value is empty; it must not change while it is walked.
type textTable struct {
	dir   []*textSegment
	depth uint8
	n     int
}

type textSegment struct {
	groups []textGroup
	depth  uint8
	live   int
	used   int
}

type textGroup struct {
	ctrl  uint64
	slots [groupSlots]*nodeText
}

func (g *textGroup) set(i int, ctrl uint64, node *nodeText) {
	g.ctrl = g.ctrl&^(0xFF<<(8*i)) | ctrl<<(8*i)
	g.slots[i] = node
}

func (t *textTable) segmentOf(h uint64) *textSegment { return t.dir[h>>(64-t.depth)] }

// slot returns the slot of text, whose hash is h, or nil. It is valid until
// the table next changes.
func (t *textTable) slot(h uint64, text string) **nodeText {
	if t.n == 0 {
		return nil
	}
	if g, i := t.segmentOf(h).find(h, text); g != nil {
		return &g.slots[i]
	}
	return nil
}

func (t *textTable) get(text string) *nodeText {
	if slot := t.slot(hashKey(text), text); slot != nil {
		return *slot
	}
	return nil
}

func (s *textSegment) find(h uint64, text string) (*textGroup, int) {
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
			if node := g.slots[i]; node != nil && node.string() == text {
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

// insert adds node, whose text has hash h and is not in the table.
func (t *textTable) insert(h uint64, node *nodeText) {
	if t.dir == nil {
		t.dir, t.depth = []*textSegment{{}}, 0
	}
	s := t.segmentOf(h)
	for s.used >= len(s.groups)*groupKeys {
		t.makeRoom(h, s)
		s = t.segmentOf(h)
	}
	s.place(h, node)
	t.n++
}

func (s *textSegment) place(h uint64, node *nodeText) {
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

// addText adds text, which is not in the table, as a node of its own, and
// returns the copy there.
func (t *textTable) addText(text string) string {
	node := newTextNode(text)
	t.insert(hashKey(text), node)
	return node.string()
}

// remove takes text, whose hash is h, out of the table.
func (t *textTable) remove(h uint64, text string) {
	if t.n == 0 {
		return
	}
	s := t.segmentOf(h)
	g, i := s.find(h, text)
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
		*t = textTable{}
	case s.live == 0:
		s.groups, s.used = nil, 0
	case len(s.groups) > 2 && s.live < len(s.groups)*groupSlots/4:
		s.rebuild()
	}
}

// makeRoom rebuilds s, the segment of h, with room for more texts, or splits
// it.
func (t *textTable) makeRoom(h uint64, s *textSegment) {
	if s.live < segmentKeys {
		s.rebuild()
		return
	}
	if s.depth == t.depth {
		dir := make([]*textSegment, 2*len(t.dir))
		for i, seg := range t.dir {
			dir[2*i], dir[2*i+1] = seg, seg
		}
		t.dir, t.depth = dir, t.depth+1
	}
	half := [2]*textSegment{{depth: s.depth + 1}, {depth: s.depth + 1}}
	for _, seg := range half {
		seg.reserve(s.live / 2)
	}
	s.each(func(node **nodeText) bool {
		nh := hashKey((*node).string())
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

// reserve gives an empty segment room for n texts and a quarter as many more.
func (s *textSegment) reserve(n int) {
	groups := (n+n/4)/groupKeys + 1
	// Growing by append takes all of the allocation's size class.
	table := append([]textGroup(nil), make([]textGroup, groups)...)
	s.groups, s.live, s.used = table[:cap(table)], 0, 0
}

// rebuild moves the segment's texts to a table of the right size for them.
func (s *textSegment) rebuild() {
	old := *s
	s.reserve(s.live)
	old.each(func(node **nodeText) bool {
		s.place(hashKey((*node).string()), *node)
		return true
	})
}

func (s *textSegment) each(fn func(slot **nodeText) bool) bool {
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

// each calls fn with the slot of every text, in about the order of their
// hashes, until it returns false. It may put another node of the same text
// there.
func (t *textTable) each(fn func(slot **nodeText) bool) {
	for i := 0; i < len(t.dir); i += 1 << (t.depth - t.dir[i].depth) {
		if !t.dir[i].each(fn) {
			return
		}
	}
}

// presize gives an empty table room for n texts.
func (t *textTable) presize(n int) {
	if t.n != 0 || n <= 0 {
		return
	}
	depth := uint8(0)
	for n>>depth > segmentKeys*3/4 {
		depth++
	}
	t.depth, t.dir = depth, make([]*textSegment, 1<<depth)
	for i := range t.dir {
		t.dir[i] = &textSegment{depth: depth}
		t.dir[i].reserve(n >> depth)
	}
}

// clone is a table of the same nodes.
func (t *textTable) clone() textTable {
	c := textTable{dir: make([]*textSegment, len(t.dir)), depth: t.depth, n: t.n}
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

// maxGroups is more groups than a segment ever has.
const maxGroups = 256

// draw returns the node of a text chosen at random, each as likely as
// another, or nil when the table is empty.
func (t *textTable) draw() *nodeText {
	if t.n == 0 {
		return nil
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
		g := int(uint64(uint32(r)) * uint64(groups) >> 32)
		if g >= len(s.groups) {
			continue
		}
		if node := s.groups[g].slots[r>>32&(groupSlots-1)]; node != nil {
			return node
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
		var node *nodeText
		s.each(func(slot **nodeText) bool {
			node = *slot
			left--
			return left >= 0
		})
		return node
	}
}
