package store

import (
	"sync/atomic"
	"time"
	"unsafe"
)

// A small collection that nobody used for a while is cold: its packed bytes
// lie in the key's entry, behind the key, with neither a value of its own nor
// a buffer. A list of ten short elements then takes one allocation of 160
// bytes in place of three of 240. What it holds, and the high bit of its
// length, are in the top byte of the entry's accounted word, in places
// valueTypes leaves free; two bytes in front of the bytes are the number of
// elements and the rest of the length. A small JSON document is cold as its
// text, whose length those two bytes are.
//
// A cold entry does not change. Store.Get and its kin and the writes warm it
// (warmLocked): an entry with a value takes its place, which shares the bytes
// until it changes. Whoever walks the table sees through Entry.Value a value
// made for the occasion, good for reading only.
//
// Cooling a key needs its ColdGuard: a command halfway through a write may
// hold the value without any lock, and what it wrote there would be lost.
const (
	coldTypes = 17
	coldHead  = 2
	coldMax   = 512 - int(textKeyOffset) - coldHead
	// coldJSONSize is the largest document whose text is worth a try.
	coldJSONSize = 8 << 10
)

type coldKind uint8

const (
	coldList coldKind = iota
	coldQuicklist
	coldHash
	coldBigHash
	coldIntset
	coldListpackSet
	coldSortedSet
	coldBigSortedSet
	coldJSON
)

const (
	coldAfterDefault = 10
	coldPage         = 64
	coldBudget       = 2 * time.Millisecond
	coldInterval     = 100 * time.Millisecond
	coldRest         = 5 * time.Second
	coldRestMax      = 40 * time.Second
)

var coldAfter atomic.Int64

func init() { coldAfter.Store(coldAfterDefault) }

// SetColdAfter sets for how many seconds a small collection must have been
// left alone to be packed into its key's entry, or with a negative number
// that none is any more.
func SetColdAfter(seconds int64) { coldAfter.Store(seconds) }

// ColdAfter is what SetColdAfter set.
func ColdAfter() int64 { return coldAfter.Load() }

// coldPlace is the place in valueTypes of a cold entry, less one.
func (e *Entry) coldPlace() (int, bool) {
	at := int(e.accounted.Load()>>textShift) - heldByPointer<<6 - 1
	return at, uint(at) < coldTypes
}

// Cold reports whether the entry is a cold collection, whose Value is made
// for each call.
func (e *Entry) Cold() bool {
	_, ok := e.coldPlace()
	return ok
}

func (e *Entry) coldBytes(place int) (n int, data []byte) {
	at := textKeyOffset + uintptr(e.access.Load()>>keyLenShift)
	head := e.bytesAt(at, coldHead)
	if coldKind(place>>1) == coldJSON {
		return 1, e.bytesAt(at+coldHead, int(head[0])<<8|int(head[1]))
	}
	size := int(head[1]) | place&1<<8
	return int(head[0]), e.bytesAt(at+coldHead, size)
}

// coldSize is what the elements of a cold entry are charged for.
func (e *Entry) coldSize(place int) int64 {
	_, data := e.coldBytes(place)
	return coldHead + int64(len(data)) - int64(unsafe.Sizeof(uintptr(0)))
}

// coldValue is a value with the elements of a cold entry, whose bytes it
// shares.
func (e *Entry) coldValue(place int) Value {
	n, data := e.coldBytes(place)
	switch kind := coldKind(place >> 1); kind {
	case coldList, coldQuicklist:
		v := &ListValue{quick: kind == coldQuicklist}
		v.l.one.setBuf(data)
		v.l.one.n = uint16(n)
		var packed int64
		v.l.each(0, false, func(_ int, el []byte) bool {
			packed += int64(packedElemSize(el))
			return true
		})
		v.setPackedElems(packed)
		return v
	case coldHash, coldBigHash:
		v := &HashValue{lpN: uint16(n), big: kind == coldBigHash}
		v.setLp(data)
		v.size.shift(v.formShift())
		return v
	case coldIntset, coldListpackSet:
		v := &SetValue{enc: setEncIntset}
		if kind == coldListpackSet {
			v.enc, v.lpN = setEncListpack, uint16(n)
		}
		v.setLp(data)
		v.size.shift(v.formShift())
		return v
	case coldJSON:
		v, err := ParseJSONValue(data)
		if err != nil {
			panic("store: a cold document does not parse: " + err.Error())
		}
		return v
	default:
		v := &SortedSetValue{zn: uint16(n), big: kind == coldBigSortedSet}
		v.setZl(data)
		v.size.shift(v.formShift())
		return v
	}
}

// packedForm returns the bytes of a collection that can be cold: a packed one
// without expiries, a scan under way or anything else beside its elements.
// The caller holds the value's lock.
func packedForm(value Value) (kind coldKind, n int, data []byte, ok bool) {
	switch v := value.(type) {
	case *ListValue:
		if v.dead || v.l.more() != nil {
			return
		}
		kind, n, data = coldList, int(v.l.one.n), v.l.one.liveBytes()
		if v.quick {
			kind = coldQuicklist
		}
	case *HashValue:
		if v.dead || v.wide != nil || v.extras.Load() != nil {
			return
		}
		kind, n, data = coldHash, int(v.lpN), v.lp()
		if v.big {
			kind = coldBigHash
		}
	case *SetValue:
		if v.dead || v.table != nil || v.extras.Load() != nil {
			return
		}
		switch v.enc {
		case setEncIntset:
			kind, n = coldIntset, intset(v.lp()).Len()
		case setEncListpack:
			kind, n = coldListpackSet, int(v.lpN)
		default:
			return
		}
		data = v.lp()
	case *SortedSetValue:
		if v.dead || v.ranked != nil || v.extras.Load() != nil {
			return
		}
		kind, n, data = coldSortedSet, int(v.zn), v.zl()
		if v.big {
			kind = coldBigSortedSet
		}
	case *JSONValue:
		// A small text can have many nodes, but not this many.
		if size, known := v.size.load(); known && size > coldJSONSize {
			return
		}
		data = AppendJSON(make([]byte, 0, coldMax), v.Root)
		return coldJSON, 1, data, len(data) <= coldMax
	default:
		return
	}
	return kind, n, data, n > 0 && n <= 0xFF && len(data) <= coldMax
}

// tryLocked calls fn with the lock of a collection held, unless value is none
// or somebody else holds it.
func tryLocked(value Value, write bool, fn func()) {
	l, ok := value.(interface {
		TryLock() bool
		TryRLock() bool
		Unlock()
		RUnlock()
	})
	switch {
	case !ok:
	case write && l.TryLock():
		fn()
		l.Unlock()
	case !write && l.TryRLock():
		fn()
		l.RUnlock()
	}
}

func (v *ListValue) TryLock() bool       { return v.mu.TryLock() }
func (v *ListValue) TryRLock() bool      { return v.mu.TryRLock() }
func (v *HashValue) TryLock() bool       { return v.mu.TryLock() }
func (v *HashValue) TryRLock() bool      { return v.mu.TryRLock() }
func (v *SetValue) TryLock() bool        { return v.mu.TryLock() }
func (v *SetValue) TryRLock() bool       { return v.mu.TryRLock() }
func (v *SortedSetValue) TryLock() bool  { return v.mu.TryLock() }
func (v *JSONValue) TryLock() bool       { return v.mu.TryLock() }
func (v *JSONValue) TryRLock() bool      { return v.mu.TryRLock() }
func (v *SortedSetValue) TryRLock() bool { return v.mu.TryRLock() }

// coolable reports whether the entry is a collection that can be cold.
func (e *Entry) coolable() (can bool) {
	if e.holdsText() || e.Cold() || e.access.Load()>>keyLenShift == longKey {
		return false
	}
	tryLocked(e.Value(), false, func() {
		_, _, data, ok := packedForm(e.Value())
		can = ok && len(e.Key())+len(data) <= coldMax
	})
	return can
}

// Only a write that holds the key's ColdGuard changes a document, so one that
// went cold needs no mark for writers that still hold it.

func newColdEntry(from *Entry, kind coldKind, n int, data []byte) *Entry {
	key := from.Key()
	e := allocCold(len(key) + coldHead + len(data))
	buf := e.bytesAt(textKeyOffset, len(key)+coldHead+len(data))
	copy(buf, key)
	e.access.Store(uint64(len(key)) << keyLenShift)
	buf[len(key)], buf[len(key)+1] = byte(n), byte(len(data))
	copy(buf[len(key)+coldHead:], data)
	place := uint64(kind)<<1 | uint64(len(data)>>8)
	if kind == coldJSON {
		buf[len(key)] = byte(len(data) >> 8)
		place = uint64(kind) << 1
	}
	e.accounted.Store((heldByPointer<<6 | place + 1) << textShift)
	return e
}

func allocCold(n int) *Entry {
	if n <= inlineKeyMax+inlineTextMax {
		return allocText(n)
	}
	switch (n + 31) / 32 {
	case 6:
		return &new(keyedText[[192]byte]).Entry
	case 7:
		return &new(keyedText[[224]byte]).Entry
	case 8:
		return &new(keyedText[[256]byte]).Entry
	case 9:
		return &new(keyedText[[288]byte]).Entry
	case 10:
		return &new(keyedText[[320]byte]).Entry
	case 11:
		return &new(keyedText[[352]byte]).Entry
	case 12:
		return &new(keyedText[[384]byte]).Entry
	case 13:
		return &new(keyedText[[416]byte]).Entry
	case 14:
		return &new(keyedText[[448]byte]).Entry
	case 15:
		return &new(keyedText[[480]byte]).Entry
	}
	panic("store: no cold entry of that size")
}

// exchangeLocked puts next, with the same key and elements, in the place of
// the entry in slot, and returns the change in memory. The caller holds s.mu.
func (s *Shard) exchangeLocked(slot **Entry, next *Entry) int64 {
	old := *slot
	next.meta.Store(old.meta.Load())
	next.setAccess(old.access.Load())
	next.ExpiresAt.Store(old.ExpiresAt.Load())
	key := next.Key()
	if next.ExpiresAt.Load() > 0 {
		if timed := s.vol.slot(hashKey(key), key); timed != nil {
			*timed = next
		}
	}
	prev := old.charge()
	size := min(max(footprint(key, next), 0), chargeMask)
	cur := size | sizeTagOf(prev)<<chargeBits
	next.setCharge(cur)
	*slot = next
	delta := size - prev&chargeMask
	s.memUsage += delta
	if s.memOn {
		s.trackMemLocked(key, prev, cur)
	}
	return delta
}

// warmLocked gives the cold entry in slot a value again. The caller holds
// s.mu.
func (s *Shard) warmLocked(slot **Entry) (*Entry, int64) {
	old := *slot
	delta := s.exchangeLocked(slot, newEntryHolding(old.Key(), old.Value()))
	return *slot, delta
}

// warmed is the entry of key, which was found cold, or nil when the key has
// gone since.
func (s *Store) warmed(shard *Shard, key string) *Entry {
	shard.mu.Lock()
	slot := shard.data.slot(hashKey(key), key)
	if slot == nil {
		shard.mu.Unlock()
		return nil
	}
	entry, delta := *slot, int64(0)
	if entry.Cold() {
		entry, delta = shard.warmLocked(slot)
	}
	shard.mu.Unlock()
	s.trackMemory(delta)
	return entry
}

// getWarm is data.get for a write that uses the value it finds. The caller
// holds the shard's write lock.
func (s *Store) getWarm(shard *Shard, key string) *Entry {
	slot := shard.data.slot(hashKey(key), key)
	if slot == nil {
		return nil
	}
	if !(*slot).Cold() {
		return *slot
	}
	entry, delta := shard.warmLocked(slot)
	s.trackMemory(delta)
	return entry
}

// cool packs the collection at key into its entry if it can be cold and was
// not used in the last idle seconds.
func (s *Store) cool(shard *Shard, key string, idle int64) bool {
	shard.mu.Lock()
	defer shard.mu.Unlock()
	slot := shard.data.slot(hashKey(key), key)
	if slot == nil || (*slot).IdleSeconds() < idle || !(*slot).coolable() {
		return false
	}
	done := false
	value := (*slot).Value()
	tryLocked(value, true, func() {
		kind, n, data, ok := packedForm(value)
		if !ok {
			return
		}
		s.trackMemory(shard.exchangeLocked(slot, newColdEntry(*slot, kind, n, data)))
		if c, ok := value.(collection); ok {
			c.markDeadLocked()
		}
		done = true
	})
	return done
}

// cooler is where the walk that looks for cold collections stands.
type cooler struct {
	shard int
	pos   uint64
	found bool
	rest  time.Duration
	next  time.Time
}

// coolCycle looks at keys for up to coldBudget, going on where the last call
// stopped. Once it has seen them all it rests, the longer the longer it found
// nothing.
func (s *Store) coolCycle(c *cooler, now time.Time) {
	idle := coldAfter.Load()
	if idle < 0 || idle > 0 && now.Before(c.next) || s.clock.loading.Load() || !s.guardsCold() {
		return
	}
	for time.Since(now) < coldBudget {
		n, end, blocked := s.coolPage(c, idle)
		c.found = c.found || n > 0
		if blocked {
			return
		}
		if end {
			if c.rest = min(2*c.rest, coldRestMax); c.found || c.rest == 0 {
				c.rest = min(time.Duration(idle)*time.Second/2, coldRest)
			}
			c.found, c.next = false, now.Add(c.rest)
			return
		}
	}
}

// CoolLoop packs the cold collections of every database into their entries
// until stop is closed, on a replica too.
func (d *Databases) CoolLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(coldInterval)
	defer ticker.Stop()
	coolers := make([]cooler, d.Count())
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			d.ForEach(func(i int, s *Store) { s.coolCycle(&coolers[i], time.Now()) })
		}
	}
}

// coolPage cools the next few keys. It reports how many, whether they were
// the last ones, and whether a command that holds everything was in the way.
func (s *Store) coolPage(c *cooler, idle int64) (cooled int, end, blocked bool) {
	shard := s.shards[c.shard]
	var keys [coldPage]string
	n := 0
	shard.mu.RLock()
	next := shard.data.scanPage(c.pos, coldPage/2, func(e *Entry) bool {
		if n < len(keys) && e.IdleSeconds() >= idle && !e.IsExpired() && e.coolable() {
			keys[n] = e.Key()
			n++
		}
		return true
	})
	shard.mu.RUnlock()
	for _, key := range keys[:n] {
		release, ok, whole := s.coldGuard(key)
		if whole {
			return cooled, false, true
		}
		if !ok {
			continue
		}
		if s.cool(shard, key, idle) {
			cooled++
		}
		release()
	}
	if c.pos = next; next == 0 {
		c.shard = (c.shard + 1) % NumShards
	}
	return cooled, next == 0 && c.shard == 0, false
}

// CoolNow makes every collection cold that can be and was not used in the
// last idle seconds, and returns how many it did.
func (s *Store) CoolNow(idle int64) int {
	var c cooler
	total := 0
	for {
		n, end, blocked := s.coolPage(&c, idle)
		total += n
		if end || blocked {
			return total
		}
	}
}

func (s *Store) guardsCold() bool {
	s.hooksMu.RLock()
	defer s.hooksMu.RUnlock()
	return s.hooks.ColdGuard != nil
}

func (s *Store) coldGuard(key string) (release func(), ok, whole bool) {
	s.hooksMu.RLock()
	h := s.hooks.ColdGuard
	s.hooksMu.RUnlock()
	if h == nil {
		return func() {}, true, false
	}
	return h(s, key)
}
