package store

import (
	"hash/maphash"
	"iter"
	"math/bits"
	"math/rand/v2"
	"unsafe"
)

// keyTable is a shard's table of keys. An entry holds its own key
// (entry_key.go), so a slot is a pointer and one control byte, against the
// 25 bytes a Go map spends on a string and a pointer.
//
// The top bits of a key's hash name its segment, and the bits below them its
// home group within the segment, both in hash order; a full group overflows
// into the next one. A segment grows on its own and is split in two past
// segmentKeys, so no insert moves more than that many keys. As the order of
// the homes is the order of the hashes, whatever the sizes, a SCAN walks the
// table itself with the hash it got to as its cursor (scanPage).
//
// The table must not change while it is walked. Its zero value is empty.
type keyTable struct {
	// dir has a segment for each value of the top depth bits of a hash; a
	// segment of a smaller depth is in it several times in a row.
	dir   []*tableSegment
	depth uint8
	n     int
}

type tableSegment struct {
	groups []tableGroup
	depth  uint8
	live   int
	// used counts the slots that are not empty: live ones and the ones
	// deleted out of a full group, which a lookup must go on past.
	used int
}

const (
	groupSlots = 8
	// groupKeys is how many slots of a group are used on average at most,
	// which leaves an empty one to end every lookup.
	groupKeys   = groupSlots - 1
	segmentKeys = 1024
	// keptGroups is the size up to which an emptied table is kept.
	keptGroups = 2

	ctrlEmpty   = 0x00
	ctrlDeleted = 0x01
	ctrlLive    = 0x80

	everyByte = 0x0101010101010101
	highBits  = 0x8080808080808080
)

// tableGroup is eight slots and a control byte for each: ctrlLive and seven
// bits of the hash, or ctrlEmpty or ctrlDeleted.
type tableGroup struct {
	ctrl  uint64
	slots [groupSlots]*Entry
}

func (g *tableGroup) set(i int, ctrl uint64, e *Entry) {
	g.ctrl = g.ctrl&^(0xFF<<(8*i)) | ctrl<<(8*i)
	g.slots[i] = e
}

// first returns the first entry whose control byte is that of want, or nil.
func (g *tableGroup) first(want uint64) *Entry {
	diff := g.ctrl ^ want
	if m := (diff - everyByte) &^ diff & highBits; m != 0 {
		return g.slots[bits.TrailingZeros64(m)>>3]
	}
	return nil
}

func (g *tableGroup) empties() uint64 { return emptySlots(g.ctrl) }
func (g *tableGroup) frees() uint64   { return freeSlots(g.ctrl) }

// emptySlots has the high bit of each control byte that is ctrlEmpty, and
// freeSlots also of those that are ctrlDeleted.
func emptySlots(ctrl uint64) uint64 { return ^ctrl & highBits &^ (ctrl << 7) }
func freeSlots(ctrl uint64) uint64  { return ^ctrl & highBits }

var keySeed = maphash.MakeSeed()

func hashKey(key string) uint64 { return maphash.String(keySeed, key) }

// shardOf is the shard of a key with hash h. Its bits are none that tell where
// the key is in the shard's table: ctrlOf has the 7 below them, and home the 32
// from the top once a segment's depth is taken off.
func shardOf(h uint64) uint32 { return uint32(h>>8) & ShardMask }

// KeyStripe spreads keys over n stripes, a power of two up to 256, the same way
// in all stores of the process.
func KeyStripe[K string | []byte](key K, n int) int {
	return int(uint32(hashKey(viewOf(key))>>8)) & (n - 1)
}

// viewOf is key as a string without copying it, for the time of a call.
func viewOf[K string | []byte](key K) string {
	return *(*string)(unsafe.Pointer(&key))
}

func ctrlOf(h uint64) uint64 { return h&0x7F | ctrlLive }

// home is the group of a segment of n groups and the given depth that keys
// of hash h belong in.
func home(h uint64, depth uint8, n int) int {
	return int((h << depth >> 32) * uint64(n) >> 32)
}

// homeStart is the smallest hash, among those of the segment with the given
// prefix, whose home is group g or a later one.
func homeStart(prefix uint64, depth uint8, g, n int) uint64 {
	low := (uint64(g)<<32 + uint64(n) - 1) / uint64(n)
	return prefix | low<<32>>depth
}

func (t *keyTable) len() int { return t.n }

func (t *keyTable) segmentOf(h uint64) *tableSegment {
	return t.dir[h>>(64-t.depth)]
}

// slot returns the slot of key, whose hash is h, or nil. It is valid until
// the table next changes.
func (t *keyTable) slot(h uint64, key string) **Entry {
	if t.n == 0 {
		return nil
	}
	if g, i := t.segmentOf(h).find(h, key); g != nil {
		return &g.slots[i]
	}
	return nil
}

func (s *tableSegment) find(h uint64, key string) (*tableGroup, int) {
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
			if e := g.slots[i]; e != nil && e.Key() == key {
				return g, i
			}
		}
		if g.empties() != 0 {
			return nil, 0
		}
		if at++; at == n {
			at = 0
		}
	}
}

func (t *keyTable) get(key string) *Entry {
	if t.n == 0 {
		return nil
	}
	if slot := t.slot(hashKey(key), key); slot != nil {
		return *slot
	}
	return nil
}

func (t *keyTable) lookup(key string) (*Entry, bool) {
	e := t.get(key)
	return e, e != nil
}

// lookupAt is lookup of a key whose hash is h.
func (t *keyTable) lookupAt(h uint64, key string) (*Entry, bool) {
	if slot := t.slot(h, key); slot != nil {
		return *slot, true
	}
	return nil, false
}

// insert adds e, whose key has hash h and is not in the table.
func (t *keyTable) insert(h uint64, e *Entry) {
	if t.dir == nil {
		t.dir, t.depth = []*tableSegment{{}}, 0
	}
	s := t.segmentOf(h)
	for s.used >= len(s.groups)*groupKeys {
		t.makeRoom(h, s)
		s = t.segmentOf(h)
	}
	s.place(h, e)
	t.n++
}

func (s *tableSegment) place(h uint64, e *Entry) {
	n := len(s.groups)
	at := home(h, s.depth, n)
	for s.groups[at].frees() == 0 {
		if at++; at == n {
			at = 0
		}
	}
	g := &s.groups[at]
	i := bits.TrailingZeros64(g.frees()) >> 3
	if g.ctrl>>(8*i)&0xFF == ctrlEmpty {
		s.used++
	}
	g.set(i, ctrlOf(h), e)
	s.live++
}

// remove takes key, whose hash is h, out of the table.
func (t *keyTable) remove(h uint64, key string) {
	if t.n == 0 {
		return
	}
	s := t.segmentOf(h)
	g, i := s.find(h, key)
	if g == nil {
		return
	}
	if g.empties() != 0 {
		g.set(i, ctrlEmpty, nil)
		s.used--
	} else {
		g.set(i, ctrlDeleted, nil)
	}
	s.live--
	t.n--
	switch {
	case t.n == 0 && len(t.dir) == 1 && len(s.groups) <= keptGroups:
		// A key that comes and goes, a queue filled and emptied, finds the
		// table there.
		for i := range s.groups {
			s.groups[i].ctrl = 0
		}
		s.used = 0
	case t.n == 0:
		*t = keyTable{}
	case s.live == 0:
		s.groups, s.used = nil, 0
	case len(s.groups) > 2 && s.live < len(s.groups)*groupSlots/4:
		s.rebuild()
	}
}

// makeRoom rebuilds s, the segment of h, with room for more keys, or splits
// it.
func (t *keyTable) makeRoom(h uint64, s *tableSegment) {
	if s.live < segmentKeys {
		s.rebuild()
		return
	}
	if s.depth == t.depth {
		dir := make([]*tableSegment, 2*len(t.dir))
		for i, seg := range t.dir {
			dir[2*i], dir[2*i+1] = seg, seg
		}
		t.dir, t.depth = dir, t.depth+1
	}
	half := [2]*tableSegment{{depth: s.depth + 1}, {depth: s.depth + 1}}
	for _, seg := range half {
		seg.reserve(s.live / 2)
	}
	for i := range s.groups {
		g := &s.groups[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			e := g.slots[bits.TrailingZeros64(m)>>3]
			eh := hashKey(e.Key())
			seg := half[eh<<s.depth>>63]
			if seg.used >= len(seg.groups)*groupKeys {
				seg.rebuild()
			}
			seg.place(eh, e)
		}
	}
	span := 1 << (t.depth - s.depth)
	from := int(h>>(64-t.depth)) &^ (span - 1)
	for i := range span {
		t.dir[from+i] = half[2*i/span]
	}
}

// reserve gives an empty segment room for n keys and half as many more.
func (s *tableSegment) reserve(n int) {
	groups := (n+n/2)/groupKeys + 1
	// Growing by append takes all of the allocation's size class.
	table := append([]tableGroup(nil), make([]tableGroup, groups)...)
	s.groups, s.live, s.used = table[:cap(table)], 0, 0
}

// rebuild moves the segment's keys to a table of the right size for them.
func (s *tableSegment) rebuild() {
	old := s.groups
	s.reserve(s.live)
	for i := range old {
		g := &old[i]
		for m := g.ctrl & highBits; m != 0; m &= m - 1 {
			e := g.slots[bits.TrailingZeros64(m)>>3]
			s.place(hashKey(e.Key()), e)
		}
	}
}

// presize gives an empty table room for n keys.
func (t *keyTable) presize(n int) {
	if t.n != 0 || n <= 0 {
		return
	}
	depth := uint8(0)
	for n>>depth > segmentKeys*3/4 {
		depth++
	}
	t.depth, t.dir = depth, make([]*tableSegment, 1<<depth)
	for i := range t.dir {
		t.dir[i] = &tableSegment{depth: depth}
		t.dir[i].reserve(n >> depth)
	}
}

// all walks the table's keys once each, from a random place on. The keys
// are views into their entries (see Entry.Key).
func (t *keyTable) all() iter.Seq2[string, *Entry] {
	return func(yield func(string, *Entry) bool) {
		for e := range t.entries() {
			if !yield(e.Key(), e) {
				return
			}
		}
	}
}

func (t *keyTable) entries() iter.Seq[*Entry] {
	return func(yield func(*Entry) bool) {
		if t.n == 0 {
			return
		}
		r := rand.Uint64()
		first := int(r >> (64 - t.depth))
		first &^= 1<<(t.depth-t.dir[first].depth) - 1
		cut := 0
		if n := len(t.dir[first].groups); n > 0 {
			cut = int(uint64(uint32(r)) * uint64(n) >> 32)
		}
		turn := int(r >> 32 & (groupSlots - 1))
		walk := func(groups []tableGroup) bool {
			for i := range groups {
				g := &groups[i]
				if g.ctrl&highBits == 0 {
					continue
				}
				for j := range groupSlots {
					if e := g.slots[(j+turn)&(groupSlots-1)]; e != nil && !yield(e) {
						return false
					}
				}
			}
			return true
		}
		if !walk(t.dir[first].groups[cut:]) {
			return
		}
		for i := t.after(first); i != first; i = t.after(i) {
			if !walk(t.dir[i].groups) {
				return
			}
		}
		walk(t.dir[first].groups[:cut])
	}
}

// after is the place in dir of the segment after the one at i, the first
// one after the last.
func (t *keyTable) after(i int) int {
	i += 1 << (t.depth - t.dir[i].depth)
	if i >= len(t.dir) {
		return 0
	}
	return i
}

// scanPosShift is how many low bits of a hash a scan position leaves out.
const scanPosShift = 64 - ScanPosBits

// scanPage calls visit with the entries whose hash is at least pos (a hash
// without its scanPosShift low bits), in the order of their homes, until
// visit has counted count of them and their home is done. It returns the
// position to go on from, 0 at the end. An entry in the table all the while
// is visited exactly once by the pages of a scan, however the table grows
// or shrinks between them.
func (t *keyTable) scanPage(pos uint64, count int, visit func(e *Entry) bool) uint64 {
	if t.n == 0 {
		return 0
	}
	start := pos << scanPosShift
	seen := 0
	i := int(start >> (64 - t.depth))
	for i < len(t.dir) {
		s := t.dir[i]
		span := 1 << (t.depth - s.depth)
		i &^= span - 1
		prefix := uint64(i) << 1 << (63 - t.depth)
		n := len(s.groups)
		g := 0
		if start > prefix && n > 0 {
			g = home(start, s.depth, n)
		}
		for ; g < n; g++ {
			if seen >= count {
				return homeStart(prefix, s.depth, g, n) >> scanPosShift
			}
			for at := g; ; {
				group := &s.groups[at]
				for m := group.ctrl & highBits; m != 0; m &= m - 1 {
					e := group.slots[bits.TrailingZeros64(m)>>3]
					h := hashKey(e.Key())
					if h >= start && home(h, s.depth, n) == g && visit(e) {
						seen++
					}
				}
				if group.empties() != 0 {
					break
				}
				if at++; at == n {
					at = 0
				}
				if at == g {
					break
				}
			}
		}
		i += span
	}
	return 0
}
