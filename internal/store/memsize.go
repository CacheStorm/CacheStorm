package store

import "sync/atomic"

// Byte estimates for the collection types. SizeOf of a collection is its base
// plus the sum of its elements' sizes. The figures were measured from the live
// heap these structures take (Go map groups, order slices, rankedSet nodes, the
// packed buffers of small hashes, sets and sorted sets), so used_memory and
// maxmemory track what the process really holds: within about a fifth for
// collections of one to two hundred elements. The size of a hash, set or
// sorted set is counted at the table form's rates and shifted to the form the
// collection is in (formSize).
const (
	listBaseSize      = 80
	listElemOverhead  = 4
	hashBaseSize      = 240
	hashFieldOverhead = 20
	setBaseSize       = 200
	setMemberOverhead = 18
	zsetBaseSize      = 1168
	zsetMemberOverhd  = 44
	streamBaseSize    = 48
	// The compact forms: a packed hash or listpack set costs its struct
	// and a few bytes per element besides the bytes themselves, an intset
	// and a packed sorted set their buffer.
	hashPackedBase      = 88
	hashPackedOverhead  = 4
	hashChunkedBase     = 200
	hashChunkedOverhead = 6
	setCompactBase      = 88
	setListpackOverhd   = 3
	zsetPackedBase      = 80
)

func listElemSize(el []byte) int64 { return int64(len(el)) + listElemOverhead }

func hashFieldSize(field string, val []byte) int64 {
	return int64(len(field)) + int64(len(val)) + hashFieldOverhead
}

func setMemberSize(member string) int64 { return int64(len(member)) + setMemberOverhead }

func zsetMemberSize(member string) int64 { return int64(len(member)) + zsetMemberOverhd }

// sizeCounter is the incrementally maintained payload size of a collection:
// the sum of its elements' sizes, without the base. A value built from a
// struct literal starts unknown and is counted once, on the first SizeOf;
// from then on every mutation adjusts it, so SizeOf is O(1). Mutations made
// while it is unknown need no adjustment because the first count sees them.
// Writers update it under the value's write lock; SizeOf reads it without
// the lock.
type sizeCounter struct {
	// v is the payload size plus one once it is known, zero before: one
	// word in every collection instead of a size and a separate flag.
	v atomic.Int64
}

// add applies a delta made by a mutation. The caller holds the value's write
// lock (or owns a value that is not yet shared).
func (c *sizeCounter) add(delta int64) {
	if delta != 0 && c.v.Load() != 0 {
		c.v.Add(delta)
	}
}

// set records a full count. The caller holds the value's lock, read or
// write: concurrent readers counting under the read lock store equal values.
func (c *sizeCounter) set(n int64) {
	c.v.Store(n + 1)
}

// load returns the payload size and whether it is known.
func (c *sizeCounter) load() (int64, bool) {
	v := c.v.Load()
	if v == 0 {
		return 0, false
	}
	return v - 1, true
}

// formSize is a sizeCounter for a collection with more than one form. Its
// elements are counted at the table form's rates, and the difference to what
// they take in the form the collection is in is part of the figure, known
// from the start.
type formSize struct {
	// v is the figure times two, plus one once the elements are counted:
	// before that it is the difference alone.
	v atomic.Int64
}

// add applies a delta at the table form's rates, as sizeCounter's does.
func (c *formSize) add(delta int64) {
	if delta != 0 && c.v.Load()&1 != 0 {
		c.v.Add(delta * 2)
	}
}

// shift applies a change of the difference. The caller holds the value's
// write lock.
func (c *formSize) shift(delta int64) {
	if delta != 0 {
		c.v.Add(delta * 2)
	}
}

// load returns the figure and whether the elements are counted.
func (c *formSize) load() (int64, bool) {
	v := c.v.Load()
	return v >> 1, v&1 != 0
}

// count adds n, the size of all elements at the table form's rates, and returns
// the figure. The caller holds the value's lock, read or write: of readers
// counting at once the first one's is taken.
func (c *formSize) count(n int64) int64 {
	for {
		v := c.v.Load()
		if v&1 != 0 {
			return v >> 1
		}
		if c.v.CompareAndSwap(v, v+n*2+1) {
			return v>>1 + n
		}
	}
}

func (c *formSize) set(n int64)      { c.v.Store(n*2 + 1) }
func (c *formSize) copy(o *formSize) { c.v.Store(o.v.Load()) }

// formShift is the difference in the hash's size for the form it is in.
func (v *HashValue) formShift() int64 {
	switch {
	case v.wide == nil:
		return int64(v.lpN) * (hashPackedOverhead - hashFieldOverhead)
	case v.wide.chunks != nil:
		return hashChunkedBase - hashPackedBase + int64(v.lpN)*(hashChunkedOverhead-hashFieldOverhead)
	}
	return hashBaseSize - hashPackedBase
}

func (v *SetValue) formShift() int64 {
	switch {
	case v.table != nil:
		return setBaseSize - setCompactBase
	case v.enc != setEncIntset:
		return int64(v.lpN) * (setListpackOverhd - setMemberOverhead)
	}
	n := int64(v.lpSize)
	v.RangeTransient(func(m string) bool {
		n -= setMemberSize(m)
		return true
	})
	return n
}

func (v *SortedSetValue) formShift() int64 {
	if v.ranked != nil {
		return zsetBaseSize - zsetPackedBase
	}
	n := int64(v.zlSize)
	v.zlEach(func(_ int, e zlEntry) bool {
		n -= int64(e.me-e.ms) + zsetMemberOverhd
		return true
	})
	return n
}

// RecountSize is what SizeOf maintains, counted from scratch for the form
// the hash is in. The caller holds the value's lock.
func (v *HashValue) RecountSize() int64 {
	n := v.ttlSizeLocked()
	per, base := int64(hashFieldOverhead), int64(hashBaseSize)
	switch {
	case v.wide == nil:
		per, base = hashPackedOverhead, hashPackedBase
	case v.wide.chunks != nil:
		per, base = hashChunkedOverhead, hashChunkedBase
	}
	v.Range(func(f string, val []byte) bool {
		n += int64(len(f)) + int64(len(val)) + per
		return true
	})
	return base + n
}

// RecountSize is what SizeOf maintains, counted from scratch for the form
// the set is in. The caller holds the value's lock.
func (v *SetValue) RecountSize() int64 {
	switch {
	case v.table != nil:
		n := int64(setBaseSize) + v.ttlSizeLocked()
		for m := range v.All() {
			n += setMemberSize(m)
		}
		return n
	case v.enc == setEncIntset:
		return setCompactBase + int64(len(v.lp()))
	}
	n := int64(setCompactBase)
	v.Range(func(m string) bool {
		n += int64(len(m)) + setListpackOverhd
		return true
	})
	return n
}

// RecountSize is what SizeOf maintains, counted from scratch for the form
// the set is in. The caller holds the value's lock.
func (v *SortedSetValue) RecountSize() int64 {
	if v.ranked == nil {
		return zsetPackedBase + int64(len(v.zl()))
	}
	n := int64(zsetBaseSize)
	for m := range v.All() {
		n += zsetMemberSize(m)
	}
	return n
}

// fieldCost is what a field adds to SizeOf in the hash's current form, for
// a write's admission estimate. The caller holds the value's lock.
func (v *HashValue) fieldCost(field string, val []byte) int64 {
	switch {
	case v.wide == nil:
		return int64(len(field)) + int64(len(val)) + hashPackedOverhead
	case v.wide.chunks != nil:
		return int64(len(field)) + int64(len(val)) + hashChunkedOverhead
	}
	return hashFieldSize(field, val)
}

// memberCost is what a member adds to SizeOf in the set's current form.
// The caller holds the value's lock.
func (v *SetValue) memberCost(member string) int64 {
	if v.table != nil {
		return setMemberSize(member)
	}
	if n, ok := setInteger(member); ok && v.enc == setEncIntset {
		return int64(intset(v.lp()).growth(n))
	}
	if int64(len(member)) > setMaxListpackValue.Load() || int64(v.Card()) >= min(setMaxListpackEntries.Load(), setLpMax) {
		// The member moves the set to its table form.
		return setMemberSize(member) + setBaseSize - setCompactBase + int64(v.Card())*(setMemberOverhead-setListpackOverhd)
	}
	return int64(len(member)) + setListpackOverhd
}
