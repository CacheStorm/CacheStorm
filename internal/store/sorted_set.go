package store

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"iter"
	"math"
	"slices"
	"sync"
	"unsafe"
)

// SortedSetValue holds a set of at most zsetSmallMax members packed in one
// buffer in (score, member) order, like Redis' listpack, and a bigger one as
// a rankedSet. The buffer is copy-on-write and the members' bytes in a
// rankedSet do not change, so members read from either stay valid.
type SortedSetValue struct {
	mu   sync.RWMutex
	size formSize
	// ranked is there for a big set and nil for a packed one.
	ranked *rankedSet
	collectionExtras
	// zlData and zlSize are the packed buffer (see zl) and zn its members;
	// they share a word with whether the set is a skiplist and whether it
	// was deleted.
	zlData *byte
	zlSize uint32
	zn     uint16
	big    bool
	dead   bool
}

// zl is the buffer of a packed set.
func (v *SortedSetValue) zl() []byte { return unsafe.Slice(v.zlData, v.zlSize) }

func (v *SortedSetValue) setZl(buf []byte) {
	v.zlData, v.zlSize = unsafe.SliceData(buf), uint32(len(buf))
}

// rankedSet is a big set's members, found by name and by rank.
type rankedSet struct {
	nodes memberStore
	table memberTable
	order orderTree
}

func (r *rankedSet) clone() *rankedSet {
	return &rankedSet{nodes: r.nodes.clone(), table: r.table.clone(), order: *r.order.clone()}
}

// slot returns where the table has member, whose hash is h, or nil.
func (r *rankedSet) slot(h uint64, member string) *memberRef {
	return r.table.slot(&r.nodes, h, member)
}

// enter adds a member, whose hash is h, to all but the order.
func (r *rankedSet) enter(h uint64, member string, score float64) memberRef {
	ref := r.nodes.add(member, score)
	r.table.insert(&r.nodes, h, ref)
	return ref
}

// fit returns ref, or where the member goes when its node has no room for score:
// to one of that kind, if score fits it. The order is not told, and the old node
// is left to the caller.
func (r *rankedSet) fit(ref memberRef, kind uint8, score float64) memberRef {
	node := r.nodes.at(ref)
	if node.fits(score) {
		return ref
	}
	member := node.member()
	to := r.nodes.addAs(max(kind, scoreKind(score)), member, score)
	*r.slot(hashKey(member), member) = to
	return to
}

// rescore gives the member of ref another score. A node that moves for it gets
// room for any, so a member moves once however often its score changes.
func (r *rankedSet) rescore(ref memberRef, score float64) {
	tail := r.nodes.tail
	to := r.fit(ref, scoreWhole, score)
	if to == ref {
		r.order.rescore(&r.nodes, ref, score)
		return
	}
	r.order.remove(&r.nodes, r.nodes.at(ref).entry())
	r.order.insert(&r.nodes, to)
	if block, sparse := r.nodes.drop(ref); sparse {
		r.vacate(block)
	}
	if tail != r.nodes.tail {
		r.vacate(tail)
	}
}

// forget removes a member that is no longer in the order.
func (r *rankedSet) forget(h uint64, member string, ref memberRef) {
	r.table.remove(&r.nodes, h, member)
	if block, sparse := r.nodes.drop(ref); sparse {
		r.vacate(block)
	}
}

// vacate moves what is left in a sparse block to the end of the store.
func (r *rankedSet) vacate(block uint32) {
	for r.nodes.sparse(block) {
		tail := r.nodes.tail
		r.nodes.giveUp(block, func(from memberRef, node *memberNode) {
			e := node.entry()
			to := r.nodes.add(e.Member, e.Score)
			*r.slot(hashKey(e.Member), e.Member) = to
			r.order.replace(&r.nodes, e, from, to)
		})
		if block = tail; block == 0 {
			return
		}
	}
}

// change brings the order up to date with the table: the nodes of gone leave
// it and then the store, those of added come in, and those of scored get the
// scores there, which fit them.
func (r *rankedSet) change(gone []memberRef, added, scored []orderItem) {
	r.order.change(&r.nodes, gone, added, scored)
	for _, ref := range gone {
		r.nodes.drop(ref)
	}
	r.vacateAll()
}

func (r *rankedSet) vacateAll() {
	for block := range r.nodes.blocks {
		r.vacate(uint32(block))
	}
}

// zsetSmallMax is the most members the packed form holds: its lookups are
// linear, as a listpack's are, and zsetSmallBytes bounds what a change
// copies.
const (
	zsetSmallMax   = 128
	zsetSmallBytes = 16 << 10
)

// zlEntry locates a member in the packed buffer: an uvarint length, the
// member, and its score. A score that is an integer of at most 2^53 is an
// uvarint, its zigzag form plus one; another one is a zero byte and the score's
// 8 bytes, little-endian.
type zlEntry struct {
	start, ms, me, end int
}

// zlMaxInteger bounds the scores held as integers: a float64 holds all the
// integers up to it.
const zlMaxInteger = 1 << 53

func (v *SortedSetValue) zlAt(off int) zlEntry {
	e := zlEntry{start: off}
	if n := v.zl()[off]; n < 0x80 {
		e.ms = off + 1
		e.me = e.ms + int(n)
	} else {
		n, k := binary.Uvarint(v.zl()[off:])
		e.ms = off + k
		e.me = e.ms + int(n)
	}
	e.end = e.me + 1
	if v.zl()[e.me] == 0 {
		e.end += 8
	} else {
		for v.zl()[e.end-1] >= 0x80 {
			e.end++
		}
	}
	return e
}

func (v *SortedSetValue) zlScore(e zlEntry) float64 {
	z := uint64(v.zl()[e.me])
	switch {
	case z == 0:
		return math.Float64frombits(binary.LittleEndian.Uint64(v.zl()[e.me+1 : e.end]))
	case z >= 0x80:
		z, _ = binary.Uvarint(v.zl()[e.me:e.end])
	}
	z--
	return float64(int64(z>>1) ^ -int64(z&1))
}

func (v *SortedSetValue) zlEntryOf(e zlEntry) SortedEntry {
	m := ""
	if e.me > e.ms {
		m = unsafe.String(&v.zl()[e.ms], e.me-e.ms)
	}
	return SortedEntry{Member: m, Score: v.zlScore(e)}
}

func (v *SortedSetValue) zlEach(fn func(i int, e zlEntry) bool) {
	for i, off := 0, 0; off < len(v.zl()); i++ {
		e := v.zlAt(off)
		if !fn(i, e) {
			return
		}
		off = e.end
	}
}

// zlSplice replaces zl[from:to] with ins in a new buffer of the exact size.
func (v *SortedSetValue) zlSplice(from, to int, ins []byte) {
	buf := make([]byte, 0, len(v.zl())-(to-from)+len(ins))
	buf = append(buf, v.zl()[:from]...)
	buf = append(buf, ins...)
	v.setZl(append(buf, v.zl()[to:]...))
}

// zlAppend appends the entry of a member to buf.
func zlAppend(buf []byte, member string, score float64) []byte {
	if score == 0 {
		// A listpack keeps a zero score as the integer 0, so -0 loses its
		// sign there, and keeps losing it once the set converts.
		score = 0
	}
	buf = binary.AppendUvarint(buf, uint64(len(member)))
	buf = append(buf, member...)
	if score >= -zlMaxInteger && score <= zlMaxInteger {
		if n := int64(score); float64(n) == score {
			return binary.AppendUvarint(buf, uint64(n<<1^n>>63)+1)
		}
	}
	return binary.LittleEndian.AppendUint64(append(buf, 0), math.Float64bits(score))
}

// NewSortedSet returns an empty sorted set sized for n members.
func NewSortedSet(n int) *SortedSetValue {
	if n > zsetSmallMax {
		v := &SortedSetValue{ranked: &rankedSet{}}
		v.ranked.table.presize(n)
		v.size.shift(zsetBaseSize - zsetPackedBase)
		return v
	}
	return &SortedSetValue{}
}

// NewSortedSetFrom returns a sorted set of the members and scores.
func NewSortedSetFrom(members map[string]float64) *SortedSetValue {
	entries := make([]SortedEntry, 0, len(members))
	for m, score := range members {
		entries = append(entries, SortedEntry{Member: m, Score: score})
	}
	return NewSortedSetOf(entries)
}

// NewSortedSetOf returns a sorted set of entries, each of another member. It
// leaves the encoding to the caller, as Put does.
func NewSortedSetOf(entries []SortedEntry) *SortedSetValue {
	v := &SortedSetValue{}
	size, room := int64(0), 0
	for i := range entries {
		size += zsetMemberSize(entries[i].Member)
		room += len(entries[i].Member) + 2
	}
	if len(entries) <= zsetSmallMax && room <= zsetSmallBytes {
		if !slices.IsSortedFunc(entries, compareEntries) {
			entries = slices.Clone(entries)
			slices.SortFunc(entries, compareEntries)
		}
		buf := make([]byte, 0, room)
		for i := range entries {
			buf = zlAppend(buf, entries[i].Member, entries[i].Score)
		}
		if len(buf) <= zsetSmallBytes {
			v.setZl(buf)
			v.zn = uint16(len(entries))
			v.size.set(int64(len(buf)))
			return v
		}
	}
	v.ranked = &rankedSet{}
	v.ranked.table.presize(len(entries))
	for i := range entries {
		v.ranked.nodes.ahead += memberWords(len(entries[i].Member), scoreKind(entries[i].Score))
	}
	items := make([]orderItem, len(entries))
	for i, e := range entries {
		items[i] = orderItem{e.Score, v.ranked.enter(hashKey(e.Member), e.Member, e.Score)}
	}
	v.ranked.order = *newOrderTree(&v.ranked.nodes, items)
	v.size.set(size + zsetBaseSize - zsetPackedBase)
	return v
}

// Ranked reports whether the set is a big one, which Rescored, MergedWith and
// Without work on. The caller holds the value's lock.
func (v *SortedSetValue) Ranked() bool { return v.ranked != nil && v.Card() > zsetSmallMax }

// Subset returns a new set of entries, which are some of the set's, each once.
// The caller holds the value's lock.
func (v *SortedSetValue) Subset(entries []SortedEntry) *SortedSetValue {
	if v.Ranked() && len(entries) == v.Card() {
		return v.cloneLocked()
	}
	return NewSortedSetOf(entries)
}

// Rescored returns a new set of a big set's members with other scores. The
// caller holds the value's lock.
func (v *SortedSetValue) Rescored(score func(float64) float64) *SortedSetValue {
	c := &SortedSetValue{ranked: &rankedSet{nodes: v.ranked.nodes.clone(), table: v.ranked.table.clone()}}
	c.size.copy(&v.size)
	r := c.ranked
	items := make([]orderItem, 0, v.Card())
	for _, ref := range v.ranked.order.root.refs(make([]memberRef, 0, v.Card())) {
		next := score(r.nodes.at(ref).score())
		to := r.fit(ref, 0, next)
		if to == ref {
			r.nodes.at(ref).setScore(next)
		} else {
			r.nodes.drop(ref)
		}
		items = append(items, orderItem{next, to})
	}
	r.order = *newOrderTree(&r.nodes, items)
	r.vacateAll()
	return c
}

// MergedWith returns a new set of a big set's members and of others, which
// has each member once. The score of a member in both is what add makes of
// its score in others and the one here. The caller holds the value's lock.
func (v *SortedSetValue) MergedWith(others iter.Seq2[string, float64], add func(theirs, ours float64) float64) *SortedSetValue {
	c := v.cloneLocked()
	r := c.ranked
	var gone []memberRef
	var added, scored []orderItem
	for member, score := range others {
		h := hashKey(member)
		slot := r.slot(h, member)
		if slot == nil {
			added = append(added, orderItem{score, r.enter(h, member, score)})
			c.size.add(zsetMemberSize(member))
			continue
		}
		ref := *slot
		old := r.nodes.at(ref).score()
		score = add(score, old)
		if math.Float64bits(score) == math.Float64bits(old) {
			continue
		}
		if to := r.fit(ref, 0, score); to != ref {
			gone, added = append(gone, ref), append(added, orderItem{score, to})
		} else {
			scored = append(scored, orderItem{score, ref})
		}
	}
	r.change(gone, added, scored)
	return c
}

// Without returns a new set of a big set's members that are not among others.
// The caller holds the value's lock.
func (v *SortedSetValue) Without(others iter.Seq[string]) *SortedSetValue {
	c := v.cloneLocked()
	r := c.ranked
	var gone []memberRef
	for member := range others {
		h := hashKey(member)
		if slot := r.slot(h, member); slot != nil {
			gone = append(gone, *slot)
			r.table.remove(&r.nodes, h, member)
			c.size.add(-zsetMemberSize(member))
		}
	}
	r.change(gone, nil, nil)
	if !c.Ranked() {
		return NewSortedSetOf(c.GetAllEntries())
	}
	return c
}

// ChooseEncoding makes a set that is a command's result a skiplist when it
// does not fit a listpack. The caller owns the value.
func (v *SortedSetValue) ChooseEncoding() {
	v.big = false
	longest := 0
	if entries, _ := ZsetListpackLimits(); int64(v.Card()) <= entries {
		for member := range v.All() {
			longest = max(longest, len(member))
		}
	}
	v.NoteAdd(v.Card(), longest)
}

func (v *SortedSetValue) Lock()    { v.mu.Lock() }
func (v *SortedSetValue) Unlock()  { v.mu.Unlock() }
func (v *SortedSetValue) RLock()   { v.mu.RLock() }
func (v *SortedSetValue) RUnlock() { v.mu.RUnlock() }

// IsDead reports whether DeleteIfEmpty removed this value from the keyspace
// (see ListValue.IsDead). The caller holds the value's lock.
func (v *SortedSetValue) IsDead() bool { return v.dead }

func (v *SortedSetValue) emptyLocked() bool { return v.Card() == 0 }
func (v *SortedSetValue) markDeadLocked()   { v.dead = true }

func (v *SortedSetValue) Type() DataType { return DataTypeSortedSet }
func (v *SortedSetValue) SizeOf() int64 {
	if n, ok := v.size.load(); ok {
		return zsetPackedBase + n
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	var n int64
	for k := range v.All() {
		n += zsetMemberSize(k)
	}
	return zsetPackedBase + v.size.count(n)
}
func (v *SortedSetValue) String() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	result := ""
	for member, score := range v.All() {
		if result != "" {
			result += ", "
		}
		result += fmt.Sprintf("%s: %.2f", member, score)
	}
	return result
}
func (v *SortedSetValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.cloneLocked()
}

func (v *SortedSetValue) cloneLocked() *SortedSetValue {
	c := &SortedSetValue{big: v.big}
	c.size.copy(&v.size)
	if v.ranked == nil {
		c.setZl(slices.Clone(v.zl()))
		c.zn = v.zn
	} else {
		c.ranked = v.ranked.clone()
	}
	return c
}

type SortedEntry struct {
	Member string
	Score  float64
}

// All yields every member and its score: in (score, member) order for a
// small set, in no particular order for a big one. The caller holds the
// value's lock and does not change the set while iterating.
func (v *SortedSetValue) All() iter.Seq2[string, float64] {
	return func(yield func(string, float64) bool) {
		if v.ranked == nil {
			v.zlEach(func(_ int, e zlEntry) bool {
				se := v.zlEntryOf(e)
				return yield(se.Member, se.Score)
			})
			return
		}
		v.ranked.table.each(func(slot *memberRef) bool {
			node := v.ranked.nodes.at(*slot)
			return yield(node.member(), node.score())
		})
	}
}

func (v *SortedSetValue) smallFind(member string) (zlEntry, bool) {
	for off := 0; off < len(v.zl()); {
		e := v.zlAt(off)
		if e.me-e.ms == len(member) && string(v.zl()[e.ms:e.me]) == member {
			return e, true
		}
		off = e.end
	}
	return zlEntry{}, false
}

// smallPos is the rank and offset where (score, member) goes in the buffer.
func (v *SortedSetValue) smallPos(score float64, member string) (int, int) {
	rank, off := 0, 0
	for off < len(v.zl()) {
		e := v.zlAt(off)
		s := v.zlScore(e)
		if s > score || (s == score && string(v.zl()[e.ms:e.me]) >= member) {
			break
		}
		rank, off = rank+1, e.end
	}
	return rank, off
}

func (v *SortedSetValue) Remove(member string) bool {
	if v.ranked == nil {
		e, ok := v.smallFind(member)
		if !ok {
			return false
		}
		v.zlSplice(e.start, e.end, nil)
		v.zn--
		v.size.shift(zsetMemberSize(member) - int64(e.end-e.start))
	} else {
		h, r := hashKey(member), v.ranked
		slot := r.slot(h, member)
		if slot == nil {
			return false
		}
		ref := *slot
		r.order.remove(&r.nodes, r.nodes.at(ref).entry())
		r.forget(h, member, ref)
	}
	v.size.add(-zsetMemberSize(member))
	v.invalidateScan()
	return true
}

func (v *SortedSetValue) GetScore(member string) (float64, bool) {
	if v.ranked == nil {
		if e, ok := v.smallFind(member); ok {
			return v.zlScore(e), true
		}
		return 0, false
	}
	if slot := v.ranked.slot(hashKey(member), member); slot != nil {
		return v.ranked.nodes.at(*slot).score(), true
	}
	return 0, false
}

// Map returns a copy of the members and their scores.
func (v *SortedSetValue) Map() map[string]float64 {
	m := make(map[string]float64, v.Card())
	for k, score := range v.All() {
		m[k] = score
	}
	return m
}

// Score returns member's score, 0 when it is not a member.
func (v *SortedSetValue) Score(member string) float64 {
	score, _ := v.GetScore(member)
	return score
}

// Add sets member's score and reports whether the member is new. The caller
// holds the value's write lock.
func (v *SortedSetValue) Add(member string, score float64) bool {
	return v.addAt(v.locate(member), member, score)
}

// addAt is Add of a member located at at. The encoding changes first: a
// listpack does not keep the sign of -0.
func (v *SortedSetValue) addAt(at memberSpot, member string, score float64) bool {
	if !at.found {
		v.NoteAdd(v.Card()+1, len(member))
	}
	return v.putAt(at, member, score)
}

// Put is Add for a set being built, which leaves the encoding to the caller.
func (v *SortedSetValue) Put(member string, score float64) bool {
	return v.putAt(v.locate(member), member, score)
}

// memberSpot is where locate found a member, or did not. It is good until the
// set next changes.
type memberSpot struct {
	ranked, found bool
	score         float64
	// entry is the place in a packed set.
	entry zlEntry
	// ref is the member of a ranked set and hash the member's hash.
	ref  memberRef
	hash uint64
}

func (v *SortedSetValue) locate(member string) memberSpot {
	if v.ranked == nil {
		e, ok := v.smallFind(member)
		if !ok {
			return memberSpot{}
		}
		return memberSpot{found: true, entry: e, score: v.zlScore(e)}
	}
	at := memberSpot{ranked: true, hash: hashKey(member)}
	if slot := v.ranked.slot(at.hash, member); slot != nil {
		at.found, at.ref = true, *slot
		at.score = v.ranked.nodes.at(at.ref).score()
	}
	return at
}

// putAt is Put of a member located at at.
func (v *SortedSetValue) putAt(at memberSpot, member string, score float64) bool {
	if at.found && at.score == score {
		return false
	}
	if at.ranked != (v.ranked != nil) {
		return v.Put(member, score)
	}
	if v.ranked == nil {
		before := len(v.zl())
		e, exists := at.entry, at.found
		if !exists && (v.zn >= zsetSmallMax || before+len(member) > zsetSmallBytes) {
			v.toRanked()
			return v.Put(member, score)
		}
		_, off := v.smallPos(score, member)
		var room [96]byte
		entry := zlAppend(room[:0], member, score)
		switch {
		case !exists:
			v.zlSplice(off, off, entry)
			v.zn++
		case off <= e.start:
			v.setZl(bytes.Join([][]byte{v.zl()[:off], entry, v.zl()[off:e.start], v.zl()[e.end:]}, nil))
		default:
			v.setZl(bytes.Join([][]byte{v.zl()[:e.start], v.zl()[e.end:off], entry, v.zl()[off:]}, nil))
		}
		grown := int64(len(v.zl()) - before)
		if !exists {
			grown -= zsetMemberSize(member)
		}
		v.size.shift(grown)
		if len(v.zl()) > zsetSmallBytes {
			v.toRanked()
		}
		if exists {
			return false
		}
	} else {
		r := v.ranked
		if at.found {
			r.rescore(at.ref, score)
			return false
		}
		tail := r.nodes.tail
		r.order.insert(&r.nodes, r.enter(at.hash, member, score))
		if tail != 0 && tail != r.nodes.tail {
			r.vacate(tail)
		}
	}
	v.size.add(zsetMemberSize(member))
	v.invalidateScan()
	return true
}

// toRanked makes a packed set a rankedSet.
func (v *SortedSetValue) toRanked() {
	r := &rankedSet{}
	r.table.presize(int(v.zn) + 1)
	v.zlEach(func(_ int, e zlEntry) bool {
		r.nodes.ahead += memberWords(e.me-e.ms, scoreKind(v.zlScore(e)))
		return true
	})
	r.nodes.ahead += r.nodes.ahead / 8
	refs := make([]memberRef, 0, v.zn)
	v.zlEach(func(_ int, e zlEntry) bool {
		member := viewOf(v.zl()[e.ms:e.me])
		refs = append(refs, r.enter(hashKey(member), member, v.zlScore(e)))
		return true
	})
	r.order = *orderTreeOf(&r.nodes, refs)
	v.size.shift(zsetBaseSize - zsetPackedBase - v.formShift())
	v.setZl(nil)
	v.zn, v.ranked = 0, r
}

func (v *SortedSetValue) Card() int {
	if v.ranked == nil {
		return int(v.zn)
	}
	return v.ranked.table.n
}

// Rank returns member's 0-based rank, counted from the highest score when
// reverse is set, or -1 when it is not a member.
func (v *SortedSetValue) Rank(member string, reverse bool) int {
	score, ok := v.GetScore(member)
	if !ok {
		return -1
	}
	var r int
	if v.ranked == nil {
		r, _ = v.smallPos(score, member)
	} else {
		r = v.ranked.order.rank(&v.ranked.nodes, SortedEntry{Member: member, Score: score})
	}
	if reverse {
		return v.Card() - 1 - r
	}
	return r
}

// walk calls fn on the members from 0-based rank from onwards, or
// backwards with reverse, until fn returns false.
func (v *SortedSetValue) walk(from int, reverse bool, fn func(SortedEntry) bool) {
	n := v.Card()
	if from < 0 || from >= n {
		return
	}
	if v.ranked == nil {
		if reverse {
			var offs [zsetSmallMax]int
			v.zlEach(func(i int, e zlEntry) bool {
				offs[i] = e.start
				return i < from
			})
			for i := from; i >= 0; i-- {
				if !fn(v.zlEntryOf(v.zlAt(offs[i]))) {
					return
				}
			}
			return
		}
		v.zlEach(func(i int, e zlEntry) bool {
			return i < from || fn(v.zlEntryOf(e))
		})
		return
	}
	v.ranked.order.walk(&v.ranked.nodes, from, reverse, fn)
}

// At returns the member at 0-based rank i, which is in range.
func (v *SortedSetValue) At(i int) SortedEntry {
	if v.ranked == nil {
		var out SortedEntry
		v.zlEach(func(j int, e zlEntry) bool {
			if j == i {
				out = v.zlEntryOf(e)
				return false
			}
			return true
		})
		return out
	}
	return v.ranked.order.at(&v.ranked.nodes, i)
}

// countBefore returns how many members satisfy before, which holds for a
// prefix of the order.
func (v *SortedSetValue) countBefore(before func(score float64, member string) bool) int {
	if v.ranked == nil {
		c := 0
		v.zlEach(func(_ int, e zlEntry) bool {
			se := v.zlEntryOf(e)
			if !before(se.Score, se.Member) {
				return false
			}
			c++
			return true
		})
		return c
	}
	return v.ranked.order.countBefore(&v.ranked.nodes, before)
}

// RangeByRank returns the members at 0-based ranks lo..hi inclusive,
// counted from the highest score when reverse is set. The caller has
// clamped lo and hi to the set.
func (v *SortedSetValue) RangeByRank(lo, hi int, reverse bool) []SortedEntry {
	n := v.Card()
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo > hi {
		return nil
	}
	out := make([]SortedEntry, 0, hi-lo+1)
	v.EachByRank(lo, hi, reverse, func(e SortedEntry) bool {
		out = append(out, e)
		return true
	})
	return out
}

// EachByRank calls fn with the members RangeByRank returns, until fn returns
// false. None are there when lo is above hi.
func (v *SortedSetValue) EachByRank(lo, hi int, reverse bool, fn func(SortedEntry) bool) {
	left := hi - lo + 1
	if left <= 0 {
		return
	}
	from := lo
	if reverse {
		from = v.Card() - 1 - lo
	}
	v.walk(from, reverse, func(e SortedEntry) bool {
		left--
		return fn(e) && left > 0
	})
}

// EachFromScore calls fn for the members with a score of at least from, in
// order, until it returns false.
func (v *SortedSetValue) EachFromScore(from float64, fn func(SortedEntry) bool) {
	v.walk(v.countBefore(func(score float64, _ string) bool { return score < from }), false, fn)
}

// ScoreRanks returns the 0-based ranks first..last of the members whose
// scores are in the range; first > last when none is.
func (v *SortedSetValue) ScoreRanks(min float64, minEx bool, max float64, maxEx bool) (first, last int) {
	first = v.countBefore(func(score float64, _ string) bool {
		if minEx {
			return score <= min
		}
		return score < min
	})
	last = v.countBefore(func(score float64, _ string) bool {
		if maxEx {
			return score < max
		}
		return score <= max
	}) - 1
	return first, last
}

// LexBound is one end of a ZRANGEBYLEX interval: Inf is -1 for "-" and +1
// for "+", otherwise Val is the bound and Ex makes it exclusive.
type LexBound struct {
	Val string
	Ex  bool
	Inf int
}

func (b LexBound) gteMin(member string) bool {
	switch b.Inf {
	case -1:
		return true
	case 1:
		return false
	}
	if b.Ex {
		return member > b.Val
	}
	return member >= b.Val
}

func (b LexBound) lteMax(member string) bool {
	switch b.Inf {
	case -1:
		return false
	case 1:
		return true
	}
	if b.Ex {
		return member < b.Val
	}
	return member <= b.Val
}

// LexRange returns the members of a lexicographic range in Redis' order: it
// assumes all members share a score, and with mixed scores returns what
// Redis does — the run of members, in (score, member) order, that starts at
// the first one not below min and ends before the first one above max. With
// reverse it runs backwards from max. offset and limit (< 0 for all) apply
// in that order.
func (v *SortedSetValue) LexRange(min, max LexBound, reverse bool, offset, limit int) []SortedEntry {
	n := v.Card()
	if n == 0 || !min.gteMin(v.At(n-1).Member) || !max.lteMax(v.At(0).Member) {
		return nil
	}
	return v.lexRun(min, max, reverse, offset, limit)
}

func (v *SortedSetValue) lexRun(min, max LexBound, reverse bool, offset, limit int) []SortedEntry {
	var out []SortedEntry
	emit := func(e SortedEntry) bool {
		if offset > 0 {
			offset--
			return true
		}
		if limit == 0 {
			return false
		}
		out = append(out, e)
		if limit > 0 {
			limit--
		}
		return true
	}
	if reverse {
		v.walk(v.lastNotAbove(max), true, func(e SortedEntry) bool {
			return min.gteMin(e.Member) && emit(e)
		})
		return out
	}
	v.walk(v.firstNotBelow(min), false, func(e SortedEntry) bool {
		return max.lteMax(e.Member) && emit(e)
	})
	return out
}

// CountLex is the number of members LexRange returns without a limit.
func (v *SortedSetValue) CountLex(min, max LexBound) int {
	n := v.Card()
	if n == 0 || !min.gteMin(v.At(n-1).Member) || !max.lteMax(v.At(0).Member) {
		return 0
	}
	if v.Skiplist() {
		first := v.countBefore(func(_ float64, m string) bool { return !min.gteMin(m) })
		last := v.countBefore(func(_ float64, m string) bool { return max.lteMax(m) })
		if last < first {
			return 0
		}
		return last - first
	}
	c := 0
	v.walk(v.firstNotBelow(min), false, func(e SortedEntry) bool {
		if !max.lteMax(e.Member) {
			return false
		}
		c++
		return true
	})
	return c
}

// firstNotBelow is the rank of the first member not below min, -1 when
// there is none. A search and a scan differ only with mixed scores.
func (v *SortedSetValue) firstNotBelow(min LexBound) int {
	if v.Skiplist() {
		return v.countBefore(func(_ float64, m string) bool { return !min.gteMin(m) })
	}
	r := -1
	i := 0
	v.walk(0, false, func(e SortedEntry) bool {
		if min.gteMin(e.Member) {
			r = i
			return false
		}
		i++
		return true
	})
	return r
}

func (v *SortedSetValue) lastNotAbove(max LexBound) int {
	if v.Skiplist() {
		return v.countBefore(func(_ float64, m string) bool { return max.lteMax(m) }) - 1
	}
	n := v.Card()
	r := -1
	i := n - 1
	v.walk(n-1, true, func(e SortedEntry) bool {
		if max.lteMax(e.Member) {
			r = i
			return false
		}
		i--
		return true
	})
	return r
}

// GetAllEntries returns every member in (score, member) order.
func (v *SortedSetValue) GetAllEntries() []SortedEntry {
	return v.RangeByRank(0, v.Card()-1, false)
}

// GetSortedRange returns the members at ranks start..stop, which may be
// negative to count from the end, as ZRANGE does.
func (v *SortedSetValue) GetSortedRange(start, stop int, _ bool, reverse bool) []SortedEntry {
	n := v.Card()
	if start < 0 {
		start += n
	}
	if stop < 0 {
		stop += n
	}
	if start < 0 {
		start = 0
	}
	if start > stop || start >= n {
		return nil
	}
	return v.RangeByRank(start, stop, reverse)
}

// Count returns the number of members with min <= score <= max.
func (v *SortedSetValue) Count(minScore, maxScore float64) int {
	first, last := v.ScoreRanks(minScore, false, maxScore, false)
	if last < first {
		return 0
	}
	return last - first + 1
}

// GetByScoreRange returns the members whose scores are in the range, in
// descending order when reverse is set.
func (v *SortedSetValue) GetByScoreRange(minScore float64, minExclusive bool, maxScore float64, maxExclusive bool, reverse bool) []SortedEntry {
	first, last := v.ScoreRanks(minScore, minExclusive, maxScore, maxExclusive)
	if last < first {
		return []SortedEntry{}
	}
	if reverse {
		n := v.Card()
		return v.RangeByRank(n-1-last, n-1-first, true)
	}
	return v.RangeByRank(first, last, false)
}

// RangeByScore is GetByScoreRange with an inclusive range.
func (v *SortedSetValue) RangeByScore(minScore, maxScore float64, _ bool, reverse bool) []SortedEntry {
	return v.GetByScoreRange(minScore, false, maxScore, false, reverse)
}

// RemoveRangeByRank removes the members at ranks start..stop, which may be
// negative to count from the end, and returns how many it removed.
func (v *SortedSetValue) RemoveRangeByRank(start, stop int) int {
	victims := v.GetSortedRange(start, stop, false, false)
	for _, e := range victims {
		v.Remove(e.Member)
	}
	return len(victims)
}

// RemoveRangeByScore removes the members with min <= score <= max.
func (v *SortedSetValue) RemoveRangeByScore(minScore, maxScore float64) int {
	victims := v.RangeByScore(minScore, maxScore, false, false)
	for _, e := range victims {
		v.Remove(e.Member)
	}
	return len(victims)
}

// GetByLexRange returns the members between minLex and maxLex (an empty
// bound is open), in (score, member) order or reversed.
func (v *SortedSetValue) GetByLexRange(minLex string, minExclusive bool, maxLex string, maxExclusive bool, reverse bool) []SortedEntry {
	out := []SortedEntry{}
	for _, e := range v.RangeByRank(0, v.Card()-1, reverse) {
		if minLex != "" && (e.Member < minLex || (minExclusive && e.Member == minLex)) {
			continue
		}
		if maxLex != "" && (e.Member > maxLex || (maxExclusive && e.Member == maxLex)) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// RangeByLex returns the members within the ZRANGEBYLEX-style bounds min and
// max ("-", "+", "[x", "(x"), after offset, at most count when count > 0.
func (v *SortedSetValue) RangeByLex(min, max string, offset, count int, reverse bool) []string {
	var result []string
	for _, e := range v.RangeByRank(0, v.Card()-1, reverse) {
		if lexCompare(e.Member, min, max) {
			result = append(result, e.Member)
		}
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(result) {
		return nil
	}
	if count <= 0 {
		return result[offset:]
	}
	end := len(result)
	if count < end-offset {
		end = offset + count
	}
	return result[offset:end]
}

// LexCount counts the members within the bounds min and max.
func (v *SortedSetValue) LexCount(min, max string) int {
	count := 0
	for member := range v.All() {
		if lexCompare(member, min, max) {
			count++
		}
	}
	return count
}

// RemoveRangeByLex removes the members within the bounds min and max.
func (v *SortedSetValue) RemoveRangeByLex(min, max string) int {
	removed := 0
	for _, e := range v.GetAllEntries() {
		if lexCompare(e.Member, min, max) {
			v.Remove(e.Member)
			removed++
		}
	}
	return removed
}

func lexCompare(member, min, max string) bool {
	minInclusive := true
	maxInclusive := true
	minVal := min
	maxVal := max
	minBounded := min != "" && min != "-"
	maxBounded := max != "" && max != "+"

	if len(min) > 0 {
		if min[0] == '[' {
			minInclusive = true
			minVal = min[1:]
		} else if min[0] == '(' {
			minInclusive = false
			minVal = min[1:]
		} else if min == "-" {
			minVal = ""
			minInclusive = true
		} else if min == "+" {
			return false
		}
	}

	if len(max) > 0 {
		if max[0] == '[' {
			maxInclusive = true
			maxVal = max[1:]
		} else if max[0] == '(' {
			maxInclusive = false
			maxVal = max[1:]
		} else if max == "+" {
			maxVal = string([]byte{0xFF})
			maxInclusive = true
		} else if max == "-" {
			return false
		}
	}

	if minBounded {
		if minInclusive {
			if member < minVal {
				return false
			}
		} else {
			if member <= minVal {
				return false
			}
		}
	}

	if maxBounded {
		if maxInclusive {
			if member > maxVal {
				return false
			}
		} else {
			if member >= maxVal {
				return false
			}
		}
	}

	return true
}
