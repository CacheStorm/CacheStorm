package store

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
	"unsafe"
)

// strSet is the set of keys a tag has. The keys lie one after the other in
// text, each behind its length, in the order they came; past strSetSmall of
// them a table finds them by hash with five bytes a slot. A 16-byte key
// takes about 26 bytes, where a slice of strings took 22 for the string's
// header and kept the key's own 16, and the garbage collector has nothing
// to look at in it.
//
// The strings the set gives out are views into text. The bytes of a key
// never change: a removed one is marked in its length, and closing the gaps
// makes a new text. So the views stay good after the set changes or goes,
// and hold the whole text in memory while they are held.
//
// It is not safe for concurrent use: the tag shard's lock guards it.
type strSet struct {
	text  []byte
	table *strTable
	n     uint32
	// gaps is how many bytes of text removed keys take.
	gaps uint32
}

type strTable struct {
	// at is where in text the key of a slot starts, ctrl what the slot
	// holds: ctrlLive and seven bits of the hash, ctrlEmpty or ctrlDeleted.
	at   []uint32
	ctrl []uint8
	// used counts the slots that are not empty.
	used int
	// more holds the keys that came when text was full.
	more *strSet
}

const strSetSmall = 8

// strSetText is how long a set's text gets at most, for at to reach it.
var strSetText = min(math.MaxUint32, math.MaxInt)

func newStrSet() *strSet { return &strSet{} }

// Len returns the number of members.
func (s *strSet) Len() int {
	if s.table != nil && s.table.more != nil {
		return int(s.n) + s.table.more.Len()
	}
	return int(s.n)
}

// entry is the key at place at of text, where the next one starts, and
// whether the key is still a member. A key's length is written doubled, with
// the low bit set once it is removed.
func (s *strSet) entry(at int) (key string, next int, live bool) {
	head, w := uint64(s.text[at]), 1
	if head >= 0x80 {
		head, w = binary.Uvarint(s.text[at:])
	}
	size := int(head >> 1)
	at += w
	if size == 0 {
		return "", at, head&1 == 0
	}
	return unsafe.String(&s.text[at], size), at + size, head&1 == 0
}

func entrySize(key string) int {
	return (bits.Len64(uint64(len(key))<<1|1)+6)/7 + len(key)
}

func (t *strTable) home(h uint64) int {
	hi, _ := bits.Mul64(h, uint64(len(t.ctrl)))
	return int(hi)
}

// find returns where in text key is and its slot, -1 in a set without a
// table, or false.
func (s *strSet) find(key string) (at, slot int, ok bool) {
	t := s.table
	if t == nil {
		for at := 0; at < len(s.text); {
			k, next, live := s.entry(at)
			if live && k == key {
				return at, -1, true
			}
			at = next
		}
		return 0, 0, false
	}
	h := hashKey(key)
	want := uint8(ctrlOf(h))
	for i := t.home(h); t.ctrl[i] != ctrlEmpty; {
		if t.ctrl[i] == want {
			if k, _, _ := s.entry(int(t.at[i])); k == key {
				return int(t.at[i]), i, true
			}
		}
		if i++; i == len(t.ctrl) {
			i = 0
		}
	}
	return 0, 0, false
}

// Has reports whether key is a member.
func (s *strSet) Has(key string) bool {
	if _, _, ok := s.find(key); ok {
		return true
	}
	return s.table != nil && s.table.more != nil && s.table.more.Has(key)
}

// Add adds key and reports whether it was new.
func (s *strSet) Add(key string) bool {
	if s.Has(key) {
		return false
	}
	size := entrySize(key)
	if len(s.text)+size > cap(s.text) && int(s.gaps) > len(s.text)/4 {
		s.pack()
	}
	if len(s.text)+size > strSetText {
		if s.table == nil {
			s.index(strSetSmall * 2)
		}
		if s.table.more == nil {
			s.table.more = newStrSet()
		}
		return s.table.more.Add(key)
	}
	at := len(s.text)
	s.text = binary.AppendUvarint(slices.Grow(s.text, size), uint64(len(key))<<1)
	s.text = append(s.text, key...)
	s.n++
	switch t := s.table; {
	case t == nil:
		if s.n > strSetSmall {
			s.index(strSetSmall * 2)
		}
	case (t.used+1)*8 > len(t.ctrl)*7:
		s.index(max(int(s.n)*3/2, strSetSmall*2))
	default:
		t.place(hashKey(key), at)
	}
	return true
}

func (t *strTable) place(h uint64, at int) {
	i := t.home(h)
	for t.ctrl[i] >= ctrlLive {
		if i++; i == len(t.ctrl) {
			i = 0
		}
	}
	if t.ctrl[i] == ctrlEmpty {
		t.used++
	}
	t.ctrl[i], t.at[i] = uint8(ctrlOf(h)), uint32(at)
}

// index makes the table anew with size slots.
func (s *strSet) index(size int) {
	t := &strTable{at: make([]uint32, size), ctrl: make([]uint8, size)}
	if s.table != nil {
		t.more = s.table.more
	}
	s.table = t
	for at := 0; at < len(s.text); {
		key, next, live := s.entry(at)
		if live {
			t.place(hashKey(key), at)
		}
		at = next
	}
}

// Remove removes key and reports whether it was a member.
func (s *strSet) Remove(key string) bool {
	at, slot, ok := s.find(key)
	if !ok {
		if s.table == nil || s.table.more == nil || !s.table.more.Remove(key) {
			return false
		}
		if s.table.more.Len() == 0 {
			s.table.more = nil
		}
		return true
	}
	if slot >= 0 {
		s.table.ctrl[slot] = ctrlDeleted
	}
	s.text[at] |= 1
	s.gaps += uint32(entrySize(key))
	s.n--
	if int(s.gaps) > len(s.text)/2 {
		s.pack()
	}
	return true
}

// pack closes the gaps in text, and makes the table fit.
func (s *strSet) pack() {
	text := make([]byte, 0, len(s.text)-int(s.gaps))
	for at := 0; at < len(s.text); {
		_, next, live := s.entry(at)
		if live {
			text = append(text, s.text[at:next]...)
		}
		at = next
	}
	s.text, s.gaps = text, 0
	switch {
	case s.table == nil:
	case s.n <= strSetSmall/2 && s.table.more == nil:
		s.table = nil
	default:
		s.index(max(int(s.n)*3/2, strSetSmall*2))
	}
}

// Range calls fn with every member until it returns false.
func (s *strSet) Range(fn func(key string) bool) {
	for ; s != nil; s = s.rest() {
		for at := 0; at < len(s.text); {
			key, next, live := s.entry(at)
			if live && !fn(key) {
				return
			}
			at = next
		}
	}
}

func (s *strSet) rest() *strSet {
	if s.table == nil {
		return nil
	}
	return s.table.more
}

// AppendTo appends the members to out.
func (s *strSet) AppendTo(out []string) []string {
	s.Range(func(key string) bool {
		out = append(out, key)
		return true
	})
	return out
}
