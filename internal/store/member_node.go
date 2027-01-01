package store

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
	"unsafe"
)

// memberNode is a member of a big sorted set with its score: a head, the score
// and the member. Of the score's 8 bytes those at its low end are left out that
// are zero, as most are in whole numbers and the like: the head has in its low
// bits which of scoreWidths is left. Then it has whether the node was removed
// and the length of a short member; that of a longer one comes before it in 4
// bytes.
type memberNode struct{ head uint8 }

const (
	scoreKindBits = 2
	scoreKinds    = 1<<scoreKindBits - 1
	scoreWhole    = scoreKinds
	memberLost    = 1 << scoreKindBits
	memberLenAt   = scoreKindBits + 1
	memberLong    = 1<<(8-memberLenAt) - 1
)

// scoreWidths are the bytes that are kept of a score: 4 for whole numbers up to
// 2^21, 6 for those up to 2^37, such as a time in seconds, 7 for one in
// milliseconds.
var scoreWidths = [1 << scoreKindBits]uint8{4, 6, 7, 8}

// scoreShifts are the bits that are left out.
var scoreShifts = [1 << scoreKindBits]uint8{32, 16, 8, 0}

// scoreKind is the narrowest kind for a score.
func scoreKind(score float64) uint8 {
	switch zeros := bits.TrailingZeros64(math.Float64bits(score)); {
	case zeros >= 32:
		return 0
	case zeros >= 16:
		return 1
	case zeros >= 8:
		return 2
	}
	return scoreWhole
}

func (m *memberNode) kind() uint8 { return m.head & scoreKinds }

// scoreBytes are the 8 bytes from the score on. A node has as many.
func (m *memberNode) scoreBytes() *[8]byte {
	return (*[8]byte)(unsafe.Add(unsafe.Pointer(m), 1))
}

func (m *memberNode) score() float64 {
	return math.Float64frombits(binary.LittleEndian.Uint64(m.scoreBytes()[:]) << (scoreShifts[m.kind()] & 63))
}

// fits tells whether the node has room for score.
func (m *memberNode) fits(score float64) bool { return scoreKind(score) <= m.kind() }

// setScore gives the node a score that fits it. It writes no byte of the member,
// which may be read at the same time.
func (m *memberNode) setScore(score float64) {
	b, kept := m.scoreBytes(), math.Float64bits(score)
	switch m.kind() {
	case 0:
		binary.LittleEndian.PutUint32(b[:], uint32(kept>>32))
	case 1:
		binary.LittleEndian.PutUint32(b[:], uint32(kept>>16))
		binary.LittleEndian.PutUint16(b[4:], uint16(kept>>48))
	case 2:
		binary.LittleEndian.PutUint32(b[:], uint32(kept>>8))
		binary.LittleEndian.PutUint16(b[4:], uint16(kept>>40))
		b[6] = byte(kept >> 56)
	default:
		binary.LittleEndian.PutUint64(b[:], kept)
	}
}

func (m *memberNode) member() string {
	n, text := int(m.head>>memberLenAt), unsafe.Add(unsafe.Pointer(m), 1+uintptr(scoreWidths[m.head&scoreKinds]))
	if n == memberLong {
		n = int(binary.LittleEndian.Uint32((*[4]byte)(text)[:]))
		text = unsafe.Add(text, 4)
	}
	return unsafe.String((*byte)(text), n)
}

func (m *memberNode) entry() SortedEntry { return SortedEntry{Member: m.member(), Score: m.score()} }

func (m *memberNode) words() int { return memberWords(len(m.member()), m.kind()) }

// wordSize is the unit in which a memberStore counts.
const wordSize = 4

// memberWords is how much a member of n bytes takes with a score of kind.
func memberWords(n int, kind uint8) int {
	size := 1 + int(scoreWidths[kind]) + n
	if n >= memberLong {
		size += 4
	}
	return (max(size, 9) + wordSize - 1) / wordSize
}

// memberRef tells where in a memberStore a node is: its block and the word of
// the block at which it begins. It is never zero, as there is no block 0.
type memberRef uint32

const (
	refWordBits = 13
	// blockMax is the most words a block has, unless it is for one member.
	blockMax = 1 << refWordBits
	blockMin = 64
	// A member of more words than soloMin has a block for itself. The others
	// then fill at least half of theirs.
	soloMin   = blockMax / 2
	maxBlocks = 1 << (32 - refWordBits)
)

// memberStore holds the nodes of a sorted set one behind the other in blocks
// without pointers. A node's text does not change, so a text read from it stays
// valid, also when the node moves for a score it has no room for. What a removed node took is
// not used again: a block is given up when half of it is lost, after what is
// left has moved, which is up to the set, as it knows who has a reference.
type memberStore struct {
	// blocks[0] is there when any is and has no words.
	blocks []memberBlock
	// tail is the block new nodes go to, 0 for none.
	tail  uint32
	words int
	// ahead is how many words are about to be added, for blocks to fit them.
	ahead int
	free  []uint32
}

type memberBlock struct {
	base             *uint32
	size, used, live uint32
}

func (m *memberNode) lost() bool { return m.head&memberLost != 0 }

func (m *memberNode) setLost(lost bool) {
	m.head &^= memberLost
	if lost {
		m.head |= memberLost
	}
}

func (b *memberBlock) at(word uint32) *memberNode {
	return (*memberNode)(unsafe.Add(unsafe.Pointer(b.base), uintptr(word)*wordSize))
}

func (s *memberStore) at(ref memberRef) *memberNode {
	return s.blocks[ref>>refWordBits].at(uint32(ref) & (blockMax - 1))
}

// add stores a member, which begins or goes on with a block.
func (s *memberStore) add(member string, score float64) memberRef {
	return s.addAs(scoreKind(score), member, score)
}

// addAs is add with the kind of node, which score must fit.
func (s *memberStore) addAs(kind uint8, member string, score float64) memberRef {
	words := memberWords(len(member), kind)
	at := s.tail
	if words > soloMin {
		at = s.newBlock(words)
	} else if at == 0 || s.blocks[at].size-s.blocks[at].used < uint32(words) {
		room := min(blockMax, max(blockMin, words, s.words/16, s.ahead))
		s.ahead = max(0, s.ahead-room)
		at = s.newBlock(room)
		s.tail = at
	}
	b := &s.blocks[at]
	word := b.used
	b.used += uint32(words)
	b.live += uint32(words)
	s.words += words
	node := b.at(word)
	node.head = kind | uint8(min(len(member), memberLong))<<memberLenAt
	node.setScore(score)
	text := unsafe.Slice((*byte)(unsafe.Pointer(node)), words*wordSize)[1+scoreWidths[kind]:]
	if len(member) >= memberLong {
		binary.LittleEndian.PutUint32(text, uint32(len(member)))
		text = text[4:]
	}
	copy(text, member)
	return memberRef(at<<refWordBits | word)
}

func (s *memberStore) newBlock(words int) uint32 {
	mem := slices.Grow([]uint32(nil), words)
	b := memberBlock{base: unsafe.SliceData(mem), size: uint32(cap(mem))}
	if words <= blockMax {
		b.size = min(b.size, blockMax)
	}
	if n := len(s.free); n > 0 {
		at := s.free[n-1]
		s.free = s.free[:n-1]
		s.blocks[at] = b
		return at
	}
	if len(s.blocks) == 0 {
		s.blocks = make([]memberBlock, 1, 4)
	}
	if len(s.blocks) == maxBlocks {
		panic("store: a sorted set has more than 8 GB of members")
	}
	s.blocks = append(s.blocks, b)
	return uint32(len(s.blocks) - 1)
}

// drop marks the node of ref as removed and tells whether its block is worth
// giving up.
func (s *memberStore) drop(ref memberRef) (block uint32, sparse bool) {
	node := s.at(ref)
	words := node.words()
	node.setLost(true)
	block = uint32(ref) >> refWordBits
	s.blocks[block].live -= uint32(words)
	s.words -= words
	return block, s.sparse(block)
}

func (s *memberStore) sparse(block uint32) bool {
	b := &s.blocks[block]
	return block != s.tail && b.base != nil && b.live <= b.used/2
}

// giveUp frees a block after calling move with each node left in it.
func (s *memberStore) giveUp(block uint32, move func(ref memberRef, node *memberNode)) {
	b := s.blocks[block]
	for word := uint32(0); word < b.used && b.live > 0; {
		node := b.at(word)
		words := uint32(node.words())
		if !node.lost() {
			move(memberRef(block<<refWordBits|word), node)
			b.live -= words
		}
		word += words
	}
	s.words -= int(s.blocks[block].live)
	s.blocks[block] = memberBlock{}
	s.free = append(s.free, block)
}

func (s *memberStore) clone() memberStore {
	c := *s
	c.free = slices.Clone(s.free)
	c.blocks = slices.Clone(s.blocks)
	for i := range c.blocks {
		if b := &c.blocks[i]; b.base != nil {
			// The room behind the last node stays there for the next ones.
			mem := make([]uint32, b.size)
			copy(mem, unsafe.Slice(b.base, b.used))
			b.base = unsafe.SliceData(mem)
		}
	}
	return c
}

// memberTable finds the nodes of a memberStore by member.
type memberTable struct{ slotTable[memberRef] }

func (t *memberTable) clone() memberTable { return memberTable{t.slotTable.clone()} }

func (s *memberStore) hashOf(ref memberRef) uint64 { return hashKey(s.at(ref).member()) }

func (t *memberTable) insert(s *memberStore, h uint64, ref memberRef) { t.add(h, ref, s.hashOf) }

// slot returns the slot of member, whose hash is h, or nil. It is valid until
// the table next changes.
func (t *memberTable) slot(s *memberStore, h uint64, member string) *memberRef {
	if t.n == 0 {
		return nil
	}
	if g, i := s.find(t.segmentOf(h), h, member); g != nil {
		return &g.slots[i]
	}
	return nil
}

// remove takes member, whose hash is h, out of the table.
func (t *memberTable) remove(s *memberStore, h uint64, member string) {
	if t.n == 0 {
		return
	}
	seg := t.segmentOf(h)
	if g, i := s.find(seg, h, member); g != nil {
		t.take(seg, g, i, s.hashOf)
	}
}

func (s *memberStore) find(seg *slotSegment[memberRef], h uint64, member string) (*slotGroup[memberRef], int) {
	n := len(seg.groups)
	if n == 0 {
		return nil, 0
	}
	want := ctrlOf(h) * everyByte
	for at := home(h, seg.depth, n); ; {
		g := &seg.groups[at]
		diff := g.ctrl ^ want
		for m := (diff - everyByte) &^ diff & highBits; m != 0; m &= m - 1 {
			i := bits.TrailingZeros64(m) >> 3
			if ref := g.slots[i]; ref != 0 && s.at(ref).member() == member {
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
