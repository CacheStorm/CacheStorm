package store

import (
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
	"weak"
)

type DataType uint8

const (
	DataTypeString DataType = iota + 1
	DataTypeHash
	DataTypeList
	DataTypeSet
	DataTypeSortedSet
	DataTypeStream
	DataTypeGeo
	DataTypeJSON
	DataTypeTimeSeries
	DataTypeBloom
	DataTypeCuckoo
	DataTypeCMS
	DataTypeTopK
	DataTypeTDigest
	DataTypeSuggest
	DataTypeVectorSet
	DataTypeArray
)

func (dt DataType) String() string {
	switch dt {
	case DataTypeString:
		return "string"
	case DataTypeHash:
		return "hash"
	case DataTypeList:
		return "list"
	case DataTypeSet:
		return "set"
	case DataTypeSortedSet:
		return "zset"
	case DataTypeStream:
		return "stream"
	case DataTypeGeo:
		return "geo"
	case DataTypeJSON:
		return "ReJSON-RL"
	case DataTypeTimeSeries:
		return "TSDB-TYPE"
	case DataTypeBloom:
		return "MBbloom--"
	case DataTypeCuckoo:
		return "MBbloomCF"
	case DataTypeCMS:
		return "CMSk-TYPE"
	case DataTypeTopK:
		return "TopK-TYPE"
	case DataTypeTDigest:
		return "TDIS-TYPE"
	case DataTypeSuggest:
		return "trietype0"
	case DataTypeVectorSet:
		return "vectorset"
	case DataTypeArray:
		return "array"
	default:
		return "unknown"
	}
}

type Value interface {
	Type() DataType
	SizeOf() int64
	Clone() Value
	String() string
}

type StringValue struct {
	Data []byte
	Enc  StringEncoding
}

// StringEncoding records how a command built a string, for OBJECT ENCODING:
// Redis stores a value it was given as an int or embstr when it can, but a
// string changed in place is raw and INCRBYFLOAT's result is never an int.
type StringEncoding uint8

const (
	StringEncAuto StringEncoding = iota
	StringEncRaw
	StringEncNoInt
)

func (v *StringValue) Type() DataType { return DataTypeString }
func (v *StringValue) SizeOf() int64 {
	if v.Enc == StringEncRaw {
		return RawStringSize(len(v.Data))
	}
	return CompactStringSize(len(v.Data))
}
func (v *StringValue) String() string { return string(v.Data) }
func (v *StringValue) Clone() Value {
	cloned := make([]byte, len(v.Data))
	copy(cloned, v.Data)
	return &StringValue{Data: cloned, Enc: v.Enc}
}

type HashValue struct {
	mu   sync.RWMutex
	size formSize
	// wide holds the fields of a hash too large to be packed in lp.
	wide *wideHash
	collectionExtras
	// lpData and lpSize are the packed buffer (see lp) and lpN its fields,
	// or those in the chunks of wide;
	// they share a word with whether the hash is past the listpack limits
	// and whether it was deleted.
	lpData *byte
	lpSize uint32
	lpN    uint16
	big    bool
	dead   bool
}

// lp is the buffer of a packed hash (see hash_order.go).
func (v *HashValue) lp() packedFields { return unsafe.Slice(v.lpData, v.lpSize) }

func (v *HashValue) setLp(buf []byte) { v.lpData, v.lpSize = unsafe.SliceData(buf), uint32(len(buf)) }

func (v *HashValue) Lock()    { v.mu.Lock() }
func (v *HashValue) Unlock()  { v.mu.Unlock() }
func (v *HashValue) RLock()   { v.mu.RLock() }
func (v *HashValue) RUnlock() { v.mu.RUnlock() }

// IsDead reports whether DeleteIfEmpty removed this value from the keyspace.
// A dead value is empty and detached: writers must not add to it. The caller
// holds the value's lock.
func (v *HashValue) IsDead() bool { return v.dead }

func (v *HashValue) emptyLocked() bool { return v.Len() == 0 }
func (v *HashValue) markDeadLocked()   { v.dead = true }

func (v *HashValue) Type() DataType { return DataTypeHash }
func (v *HashValue) SizeOf() int64 {
	if n, ok := v.size.load(); ok {
		return hashPackedBase + n
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	var n int64
	v.Range(func(k string, val []byte) bool {
		n += hashFieldSize(k, val)
		return true
	})
	n += v.ttlSizeLocked()
	return hashPackedBase + v.size.count(n)
}

// SetField stores val under field, dropping any expiry the field had, as
// HSET does, and reports whether the field is new. The caller holds the
// value's write lock.
func (v *HashValue) SetField(field string, val []byte) bool {
	old := v.FieldExpireAt(field)
	v.clearFieldTTL(field)
	added := v.SetFieldKeepTTL(field, val)
	if old != 0 && !added {
		v.orderPlaceLocked(field, old, 0, v.FieldExpireAt)
	}
	return added
}

// SetFieldKeepTTL stores val under field keeping the field's expiry, as
// HINCRBY does, and reports whether the field is new. The caller holds the
// value's write lock.
func (v *HashValue) SetFieldKeepTTL(field string, val []byte) bool {
	return v.setFieldAt(v.locate(field), field, val)
}

// setFieldAt is SetFieldKeepTTL for a field that locate returned at for.
func (v *HashValue) setFieldAt(at fieldSpot, field string, val []byte) bool {
	old, exists := v.putAt(at, field, val)
	v.FitEncoding(field, val)
	if exists {
		v.size.add(int64(len(val)) - int64(len(old)))
	} else {
		v.size.add(hashFieldSize(field, val))
		v.invalidateScan()
	}
	return !exists
}

// DeleteField removes field and reports whether it existed. The caller holds
// the value's write lock.
func (v *HashValue) DeleteField(field string) bool {
	old, exists := v.del(field)
	if !exists {
		return false
	}
	v.size.add(-hashFieldSize(field, old))
	v.clearFieldTTL(field)
	v.invalidateScan()
	return true
}
func (v *HashValue) String() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	result := ""
	for k, val := range v.All() {
		if result != "" {
			result += ", "
		}
		result += k + ": " + string(val)
	}
	return result
}
func (v *HashValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	cloned := &HashValue{big: v.big}
	cloned.size.copy(&v.size)
	cloned.lpN = v.lpN
	if v.wide == nil {
		cloned.setLp(slices.Clone(v.lp()))
	} else {
		cloned.wide = v.wide.clone()
	}
	v.cloneTTLsLocked(cloned)
	return cloned
}

type ListValue struct {
	l    listChunks
	mu   sync.RWMutex
	size sizeCounter
	// packedLow and packedHigh are the bits of packedElems, and quick is
	// whether the list counts as a quicklist (see list_encoding.go).
	packedLow  uint32
	packedHigh uint16
	quick      bool
	dead       bool
}

// NewListFrom returns a list of elems.
func NewListFrom(elems [][]byte) *ListValue {
	v := &ListValue{}
	for _, el := range elems {
		v.AppendLoaded(el)
	}
	return v
}

// AppendLoaded appends el to a list being built.
func (v *ListValue) AppendLoaded(el []byte) {
	v.l.pushBack(el, 0)
	v.noteAdded(el)
	if size, count := listpackLimit(); v.packedSize() > size || int64(v.l.len()) > count {
		v.quick = true
	}
}

// Len is the number of elements. The caller holds the value's lock.
func (v *ListValue) Len() int { return v.l.len() }

// At returns element i, which is in range. The caller holds the value's
// lock.
func (v *ListValue) At(i int) []byte { return v.l.at(i) }

// Range calls fn on the elements from index from on, or from there
// backwards with reverse, until fn returns false. The caller holds the
// value's lock.
func (v *ListValue) Range(from int, reverse bool, fn func(i int, el []byte) bool) {
	v.l.each(from, reverse, fn)
}

// Elements returns the elements. The caller holds the value's lock; the
// slices stay valid after the list changes.
func (v *ListValue) Elements() [][]byte { return v.l.all() }

// Slice returns elements [start, end). The caller holds the value's lock.
func (v *ListValue) Slice(start, end int) [][]byte {
	if start >= end {
		return nil
	}
	return v.l.slice(start, end)
}

// PushFront prepends items so that items[0] becomes the new head, as LPUSH
// of the items in reverse order does. The caller holds the value's lock.
func (v *ListValue) PushFront(items ...[]byte) {
	if len(items) == 0 {
		return
	}
	v.makeRoom(totalLen(items), len(items))
	batch := listBatch(items)
	for i := len(items) - 1; i >= 0; i-- {
		v.l.pushFront(items[i], batch)
		batch -= listEntrySize(len(items[i]))
	}
	v.noteAdded(items...)
}

// pushEachFront prepends els one after the other, so that the last becomes
// the head. The caller holds the value's lock.
func (v *ListValue) pushEachFront(els [][]byte) {
	v.makeRoom(totalLen(els), len(els))
	batch := listBatch(els)
	for _, el := range els {
		v.l.pushFront(el, batch)
		batch -= listEntrySize(len(el))
	}
	v.noteAdded(els...)
}

func totalLen(items [][]byte) int {
	n := 0
	for _, el := range items {
		n += len(el)
	}
	return n
}

// listBatch is the bytes the entries of items take.
func listBatch(items [][]byte) int {
	if len(items) == 1 {
		return 0 // the entry itself, which the list looks at anyway
	}
	n := 0
	for _, el := range items {
		n += listEntrySize(len(el))
	}
	return n
}

// PopFront removes and returns up to n elements from the head. The caller
// holds the value's lock.
func (v *ListValue) PopFront(n int) [][]byte {
	return v.pop(n, true)
}

func (v *ListValue) pop(n int, front bool) [][]byte {
	n = min(n, v.l.len())
	if n <= 0 {
		return nil
	}
	out := make([][]byte, n)
	for i := range out {
		if front {
			out[i] = v.l.popFront()
		} else {
			out[i] = v.l.popBack()
		}
		v.noteRemoved(out[i])
	}
	v.settle()
	return out
}

// PopOne removes and returns the first element, or the last. The list is not
// empty. The caller holds the value's lock.
func (v *ListValue) PopOne(front bool) []byte {
	var el []byte
	if front {
		el = v.l.popFront()
	} else {
		el = v.l.popBack()
	}
	v.noteRemoved(el)
	v.settle()
	return el
}

// PopBack removes and returns up to n elements from the tail, last element
// first. The caller holds the value's lock.
func (v *ListValue) PopBack(n int) [][]byte {
	return v.pop(n, false)
}

func (v *ListValue) Lock()    { v.mu.Lock() }
func (v *ListValue) Unlock()  { v.mu.Unlock() }
func (v *ListValue) RLock()   { v.mu.RLock() }
func (v *ListValue) RUnlock() { v.mu.RUnlock() }

// IsDead reports whether DeleteIfEmpty removed this value from the keyspace.
// A dead value is empty and detached: writers must not add to it. The caller
// holds the value's lock.
func (v *ListValue) IsDead() bool { return v.dead }

func (v *ListValue) emptyLocked() bool { return v.l.len() == 0 }
func (v *ListValue) markDeadLocked()   { v.dead = true }

func (v *ListValue) Type() DataType { return DataTypeList }
func (v *ListValue) SizeOf() int64 {
	if n, ok := v.size.load(); ok {
		return listBaseSize + n
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	var n int64
	v.l.each(0, false, func(_ int, el []byte) bool {
		n += listElemSize(el)
		return true
	})
	v.size.set(n)
	return listBaseSize + n
}

// PushBack appends items, as RPUSH does. The caller holds the value's write
// lock.
func (v *ListValue) PushBack(items ...[]byte) {
	if len(items) == 0 {
		return
	}
	v.makeRoom(totalLen(items), len(items))
	batch := listBatch(items)
	for _, el := range items {
		v.l.pushBack(el, batch)
		batch -= listEntrySize(len(el))
	}
	v.noteAdded(items...)
}

// SetAt replaces the element at index i, which must be in range, as LSET
// does after TryGrow. The caller holds the value's write lock.
func (v *ListValue) SetAt(i int, el []byte) {
	ci, off := v.l.locate(i)
	c := v.l.chunk(ci)
	_, ds, de, _ := c.entry(off)
	v.noteRemoved(c.elem(ds, de))
	v.l.setAt(ci, off, el)
	v.noteAdded(el)
	v.settle()
}

// Trim keeps only the elements in [start, stop], which must be valid indexes
// with start <= stop, as LTRIM does. It costs O(removed elements). The caller
// holds the value's write lock.
func (v *ListValue) Trim(start, stop int) {
	v.l.each(0, false, func(i int, el []byte) bool {
		if i < start {
			v.noteRemoved(el)
		}
		return i < start
	})
	v.l.each(v.l.len()-1, true, func(i int, el []byte) bool {
		if i > stop {
			v.noteRemoved(el)
		}
		return i > stop
	})
	v.l.trim(start, stop)
	v.settle()
}

// ReplaceElements installs elems as the whole list, for the commands that
// rebuild it. The caller holds the value's write lock.
func (v *ListValue) ReplaceElements(elems [][]byte) {
	v.l, v.quick = listChunks{}, false
	v.setPackedElems(0)
	v.size.set(0)
	for _, el := range elems {
		v.AppendLoaded(el)
	}
}
func (v *ListValue) String() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	var result strings.Builder
	v.l.each(0, false, func(i int, el []byte) bool {
		if i > 0 {
			result.WriteString(", ")
		}
		result.Write(el)
		return true
	})
	return result.String()
}
func (v *ListValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return &ListValue{l: v.l.clone(), packedLow: v.packedLow, packedHigh: v.packedHigh, quick: v.quick}
}

type SetValue struct {
	mu   sync.RWMutex
	size formSize
	// table holds a set in the hashtable form; a set Redis would hold as an
	// intset or listpack, and small enough, is in lp instead: the packed
	// intset bytes (see set_intset.go) or the listpack (see set_forms.go).
	table *setTable
	// The order in collectionExtras is, for an intset, listpack or
	// listpackex kept in table, its member order.
	collectionExtras
	// lpData and lpSize are lp, and lpN is the member count of a listpack;
	// they share a word with the encoding Redis would hold the set in and
	// whether the set was deleted.
	lpData *byte
	lpSize uint32
	lpN    uint16
	enc    setEncoding
	dead   bool
}

func (v *SetValue) lp() []byte { return unsafe.Slice(v.lpData, v.lpSize) }

func (v *SetValue) setLp(buf []byte) { v.lpData, v.lpSize = unsafe.SliceData(buf), uint32(len(buf)) }

func (v *SetValue) Lock()    { v.mu.Lock() }
func (v *SetValue) Unlock()  { v.mu.Unlock() }
func (v *SetValue) RLock()   { v.mu.RLock() }
func (v *SetValue) RUnlock() { v.mu.RUnlock() }

// IsDead reports whether DeleteIfEmpty removed this value from the keyspace.
// A dead value is empty and detached: writers must not add to it. The caller
// holds the value's lock.
func (v *SetValue) IsDead() bool { return v.dead }

func (v *SetValue) emptyLocked() bool { return v.Card() == 0 }
func (v *SetValue) markDeadLocked()   { v.dead = true }

func (v *SetValue) Type() DataType { return DataTypeSet }
func (v *SetValue) SizeOf() int64 {
	if n, ok := v.size.load(); ok {
		return setCompactBase + n
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	n := v.ttlSizeLocked()
	v.Range(func(k string) bool {
		n += setMemberSize(k)
		return true
	})
	return setCompactBase + v.size.count(n)
}
func (v *SetValue) AddMember(member string) bool {
	if v.Has(member) {
		return false
	}
	v.addFresh(member)
	return true
}

// addFresh adds a member that is not in the set.
func (v *SetValue) addFresh(member string) {
	v.addNewLocked(member)
	v.grew(member)
}

// grew notes that member was added.
func (v *SetValue) grew(member string) {
	v.size.add(setMemberSize(member))
	v.invalidateScan()
}
func (v *SetValue) RemoveMember(member string) bool {
	if !v.removeLocked(member) {
		return false
	}
	v.dropTTL(member)
	v.size.add(-setMemberSize(member))
	v.invalidateScan()
	return true
}
func (v *SetValue) ClearMembers() {
	v.table, v.lpN = nil, 0
	v.setLp(nil)
	v.enc = setEncNone
	v.setOrder(nil)
	v.setTTLs(nil)
	v.size.set(0)
	v.invalidateScan()
}
func (v *SetValue) String() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	result := ""
	v.Range(func(k string) bool {
		if result != "" {
			result += ", "
		}
		result += k
		return true
	})
	return result
}
func (v *SetValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	cloned := &SetValue{enc: v.enc, lpN: v.lpN}
	cloned.size.copy(&v.size)
	cloned.setLp(slices.Clone(v.lp()))
	if v.table != nil {
		cloned.table = v.table.clone()
	}
	if v.order() != nil {
		cloned.setOrder(append([]string(nil), v.order()...))
	}
	v.cloneTTLsLocked(cloned)
	return cloned
}

type Entry struct {
	// meta holds what few entries need: the owning store's loading flag and
	// the key's tags. Untagged entries of a store share one, so the field
	// costs a pointer. The key and the value follow the Entry in its
	// allocation (see entry_key.go).
	meta atomic.Pointer[entryMeta]
	// access is the key's last access and LFU counter (see access.go).
	access atomic.Uint64
	// ExpiresAt is atomic because Entry has no lock of its own and Shard.Get
	// hands out a live pointer, releasing the shard lock on return -- so a
	// reader holding that pointer is outside the shard lock while
	// updateExpiry writes this field inside it.
	ExpiresAt atomic.Int64
	// accounted is the footprint (MemoryUsage plus key overhead) the shard
	// last charged for this entry. Removal credits exactly this much, and
	// Store.Reaccount charges the difference after an in-place change. The
	// top byte describes the value (entry_value.go); charge and setCharge
	// leave it out.
	accounted atomic.Uint64
}

func NewEntry(value Value) *Entry {
	e := &allocHolder(0).Entry
	e.setValue(value)
	e.access.Store(newAccess(nowUnix()))
	return e
}

type entryMeta struct {
	clock *expiryClock
	tags  []string
}

// expiryClock decides for a store's entries whether they have expired.
// While the store loads (an AOF, a snapshot, a master's stream) nothing has,
// as in Redis. While a transaction or a script runs, time stands at its
// start (Redis' command time snapshot), so a key it found alive does not
// expire under it halfway: what it did then replays the same from the AOF.
type expiryClock struct {
	loading atomic.Bool
	// frozen is the time in unix milliseconds the store's keys expire by,
	// or 0 to use the clock.
	frozen atomic.Int64
}

// now is the time keys expire by: the frozen time, or the clock.
func (c *expiryClock) now() int64 {
	if t := c.frozen.Load(); t != 0 {
		return t
	}
	return time.Now().UnixMilli()
}

// TagList returns the entry's tags; the caller must not modify the slice.
func (e *Entry) TagList() []string {
	if m := e.meta.Load(); m != nil {
		return m.tags
	}
	return nil
}

// SetTags replaces the entry's tags; a tag named twice is kept once. Callers
// hold the shard lock or own an entry not yet installed.
func (e *Entry) SetTags(tags []string) {
	tags = distinctTags(tags)
	var clock *expiryClock
	if m := e.meta.Load(); m != nil {
		clock = m.clock
	}
	if len(tags) == 0 {
		tags = nil
		if clock == nil {
			e.meta.Store(nil)
			return
		}
	}
	e.meta.Store(sharedMeta(clock, tags))
}

// metaKey names an entryMeta by its store's clock and its tags.
type metaKey struct {
	clock *expiryClock
	tags  string
}

// metas holds, weakly, the entryMeta of each loading flag and tag list in
// use, so the entries with the same tags share one: a cache tags thousands
// of keys with the same few tags, and a meta of its own (with the slice and
// the tag names) cost each of them 50 to 100 bytes.
var metas [64]struct {
	mu sync.RWMutex
	m  map[metaKey]weak.Pointer[entryMeta]
}

// sharedMeta returns the entryMeta for loading and tags, which must not be
// empty. The caller must not modify its tags.
func sharedMeta(clock *expiryClock, tags []string) *entryMeta {
	var buf [256]byte
	enc := buf[:0]
	for _, tag := range tags {
		enc = strconv.AppendInt(enc, int64(len(tag)), 10)
		enc = append(enc, ':')
		enc = append(enc, tag...)
	}
	shard := &metas[uint32(hashKey(viewOf(enc)))%uint32(len(metas))]
	shard.mu.RLock()
	wp, ok := shard.m[metaKey{clock: clock, tags: unsafe.String(unsafe.SliceData(enc), len(enc))}]
	shard.mu.RUnlock()
	if ok {
		if m := wp.Value(); m != nil {
			return m
		}
	}

	// One allocation holds the names of all the tags, and keys the cache.
	names := string(enc)
	own := make([]string, len(tags))
	at := 0
	for i, tag := range tags {
		for at < len(names) && names[at] != ':' {
			at++
		}
		at++
		own[i] = names[at : at+len(tag)]
		at += len(tag)
	}
	key := metaKey{clock: clock, tags: names}
	shard.mu.Lock()
	if live := shard.m[key].Value(); live != nil {
		shard.mu.Unlock()
		return live
	}
	m := &entryMeta{clock: clock, tags: own}
	wp = weak.Make(m)
	if shard.m == nil {
		shard.m = make(map[metaKey]weak.Pointer[entryMeta])
	}
	shard.m[key] = wp
	shard.mu.Unlock()
	runtime.AddCleanup(m, func(k metaKey) {
		shard.mu.Lock()
		if shard.m[k] == wp {
			delete(shard.m, k)
		}
		shard.mu.Unlock()
	}, key)
	return m
}

// bind ties the entry to the store whose untagged entries share plain.
func (e *Entry) bind(plain *entryMeta) {
	m := e.meta.Load()
	if m == plain {
		return
	}
	if m == nil || len(m.tags) == 0 {
		e.meta.Store(plain)
		return
	}
	var clock *expiryClock
	if plain != nil {
		clock = plain.clock
	}
	if m.clock != clock {
		e.meta.Store(sharedMeta(clock, m.tags))
	}
}

// rehome returns a new entry for the same value with the same metadata, to
// be installed under key.
func (e *Entry) rehome(key string) *Entry { return e.rehomeWith(key, e.Value()) }

// rehomeWith is rehome with value in place of the entry's own.
func (e *Entry) rehomeWith(key string, value Value) *Entry {
	n := newEntryHolding(key, value)
	e.carryTo(n)
	return n
}

// carryTo gives n, which nobody else sees yet, the tags, access and expiry
// of e.
func (e *Entry) carryTo(n *Entry) {
	if tags := e.TagList(); len(tags) > 0 {
		n.meta.Store(sharedMeta(nil, tags))
	}
	n.setAccess(e.access.Load())
	n.ExpiresAt.Store(e.ExpiresAt.Load())
}

func (e *Entry) IsExpired() bool {
	expiresAt := e.ExpiresAt.Load()
	if expiresAt == 0 {
		return false
	}
	var now int64
	if m := e.meta.Load(); m != nil && m.clock != nil {
		if m.clock.loading.Load() {
			return false
		}
		now = m.clock.frozen.Load()
	}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	return now >= expiresAt
}

// EntryOverhead is what a key costs besides its name, its slot in the
// shard's table (footprint adds both), its value and its tags: the Entry
// and the pointer to the value.
const EntryOverhead = 40

func entryMetadataSize(tags []string) int64 {
	size := int64(EntryOverhead)
	for _, tag := range tags {
		size += int64(len(tag)) + 16
	}
	return size
}

func (e *Entry) MemoryUsage() int64 {
	if place, cold := e.coldPlace(); cold {
		return entryMetadataSize(e.TagList()) + e.coldSize(place)
	}
	return entryMetadataSize(e.TagList()) + e.Value().SizeOf()
}

func (e *Entry) SetTTL(ttl time.Duration) {
	e.ExpiresAt.Store(time.Now().Add(ttl).UnixMilli())
}

func (e *Entry) SetExpiresAt(expiresAt int64) {
	e.ExpiresAt.Store(expiresAt)
}

func (e *Entry) TTLMillis() int64 {
	expiresAt := e.ExpiresAt.Load()
	if expiresAt == 0 {
		return -1
	}
	var now int64
	if m := e.meta.Load(); m != nil && m.clock != nil {
		now = m.clock.now()
	} else {
		now = time.Now().UnixMilli()
	}
	if expiresAt <= now {
		return -2
	}
	return expiresAt - now
}

func expiryDuration(ms int64) time.Duration {
	if ms > int64((1<<63-1)/time.Millisecond) {
		return time.Duration(1<<63 - 1)
	}
	if ms < int64((-1<<63)/time.Millisecond) {
		return time.Duration(-1 << 63)
	}
	return time.Duration(ms) * time.Millisecond
}

func (e *Entry) TTL() time.Duration {
	ms := e.TTLMillis()
	if ms < 0 {
		return time.Duration(ms)
	}
	return expiryDuration(ms)
}

// distinctTags returns tags without repeats, in first-seen order: tags itself
// when it has none, which is the usual case.
func distinctTags(tags []string) []string {
	for i := 1; i < len(tags); i++ {
		if !slices.Contains(tags[:i], tags[i]) {
			continue
		}
		out := make([]string, 0, len(tags))
		seen := make(map[string]struct{}, len(tags))
		for _, t := range tags {
			if _, dup := seen[t]; !dup {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
		return out
	}
	return tags
}
