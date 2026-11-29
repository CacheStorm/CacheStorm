package store

import (
	"container/heap"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
)

// Set member expiration, Redis 8.12's SEXPIRE family, STTL family, SPERSIST
// and SADDEX (t_set.c). A set holds member expiries once it is in an
// encoding that can: Redis' listpackex, a listpack of (member, expiry) pairs
// ordered by expiry with the members without one at the end, or a hash
// table given the expiry metadata. SetValue keeps a listpackex in its map
// form with order in Redis' listpackex order, and both kinds hold the
// expiries in ttl.
//
// A member whose expiry is before the command time is logically expired:
// the reads skip it without removing it (SMEMBERS, SSCAN, SINTER...), a
// lookup of it removes it (SISMEMBER, SMISMEMBER, SMOVE), the commands that
// sample or store the set remove all the expired members first (SADD, SPOP,
// SRANDMEMBER, the STORE commands) and active expiry removes them in the
// background. Every removal is propagated as an SREM. SCARD and the keysizes
// still count a member until it is removed, as in Redis.

// setMemberTTLOverhead is what a member's expiry adds to the set's size.
const setMemberTTLOverhead = 40

// MaxSubkeyExpireTime is the latest member or field expiry an RDB file may
// hold (Redis' EB_EXPIRE_TIME_MAX, in unix milliseconds).
const MaxSubkeyExpireTime = int64(1)<<48 - 1

// setMemberTTLs holds the expiry times, in unix milliseconds, of the members
// of a set that have one, and the earliest of them in min (0 for none),
// which is read without the set's lock. The heap orders the members by
// expiry and, among equal ones, by when they got it, as Redis' ebuckets list
// does for a hash table's members: active expiry removes them in that order.
// An entry whose time or sequence no longer matches the map is stale and
// skipped when it reaches the top.
type setMemberTTLs struct {
	at   map[string]memberTTL
	heap memberTTLHeap
	seq  int64
	min  atomic.Int64
}

type memberTTL struct{ at, seq int64 }

type memberTTLItem struct {
	at, seq int64
	member  string
}

type memberTTLHeap []memberTTLItem

func (h memberTTLHeap) Len() int { return len(h) }
func (h memberTTLHeap) Less(i, j int) bool {
	return h[i].at < h[j].at || (h[i].at == h[j].at && h[i].seq < h[j].seq)
}
func (h memberTTLHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *memberTTLHeap) Push(x any)   { *h = append(*h, x.(memberTTLItem)) }
func (h *memberTTLHeap) Pop() any {
	old := *h
	n := len(old) - 1
	it := old[n]
	*h = old[:n]
	return it
}

func newSetMemberTTLs() *setMemberTTLs {
	return &setMemberTTLs{at: make(map[string]memberTTL)}
}

// get returns member's expiry, 0 for none.
func (t *setMemberTTLs) get(member string) int64 { return t.at[member].at }

// put gives member the expiry at (> 0), after the members that already
// have that expiry.
func (t *setMemberTTLs) put(member string, at int64) {
	t.seq++
	t.at[member] = memberTTL{at: at, seq: t.seq}
	heap.Push(&t.heap, memberTTLItem{at: at, seq: t.seq, member: member})
}

func (t *setMemberTTLs) valid(it memberTTLItem) bool {
	e, ok := t.at[it.member]
	return ok && e.at == it.at && e.seq == it.seq
}

// resettle drops stale entries from the top of the heap, compacts a heap
// that is mostly stale, and stores the earliest expiry in min.
func (t *setMemberTTLs) resettle() {
	if len(t.heap) > 2*len(t.at)+32 {
		t.heap = t.heap[:0]
		for m, e := range t.at {
			t.heap = append(t.heap, memberTTLItem{at: e.at, seq: e.seq, member: m})
		}
		heap.Init(&t.heap)
	}
	for len(t.heap) > 0 && !t.valid(t.heap[0]) {
		heap.Pop(&t.heap)
	}
	if len(t.heap) == 0 {
		t.min.Store(0)
		return
	}
	t.min.Store(t.heap[0].at)
}

func (t *setMemberTTLs) clone() *setMemberTTLs {
	out := &setMemberTTLs{at: make(map[string]memberTTL, len(t.at)), seq: t.seq}
	for m, e := range t.at {
		out.at[m] = e
		out.heap = append(out.heap, memberTTLItem{at: e.at, seq: e.seq, member: m})
	}
	heap.Init(&out.heap)
	out.resettle()
	return out
}

// renumber gives the members with an expiry the sequence of order, the
// order a listpackex lists them in, as Redis adds them to the hash table it
// converts the listpackex to.
func (t *setMemberTTLs) renumber(order []string) {
	t.heap = t.heap[:0]
	for _, m := range order {
		if e, ok := t.at[m]; ok {
			t.seq++
			t.at[m] = memberTTL{at: e.at, seq: t.seq}
			t.heap = append(t.heap, memberTTLItem{at: e.at, seq: t.seq, member: m})
		}
	}
	heap.Init(&t.heap)
	t.resettle()
}

// MemberExpired reports whether a member expiring at at (0 for never) is
// logically expired at now: its expiry is strictly before now. A now of 0
// is the clock of a store that is loading or applying its master's stream,
// where nothing expires.
func MemberExpired(at, now int64) bool { return at != 0 && now != 0 && at < now }

// HasExpireSupport reports whether the set can hold member expiries as it
// is, Redis' setTypeHasExpireSupport: it is a listpackex, or a hash table
// that was given the expiry metadata. The caller holds the value's lock.
func (v *SetValue) HasExpireSupport() bool { return v.ttl.Load() != nil }

// NextMemberExpiry returns the earliest member expiry, 0 when no member has
// one. It does not need the value's lock.
func (v *SetValue) NextMemberExpiry() int64 {
	if t := v.ttl.Load(); t != nil {
		return t.min.Load()
	}
	return 0
}

// MemberExpireAt returns member's expiry in unix milliseconds, 0 when it
// has none (or is not in the set). The caller holds the value's lock.
func (v *SetValue) MemberExpireAt(member string) int64 {
	if t := v.ttl.Load(); t != nil {
		return t.get(member)
	}
	return 0
}

// MemberExpiries returns a copy of the member expiries, nil when no member
// has one. The caller holds the value's lock.
func (v *SetValue) MemberExpiries() map[string]int64 {
	t := v.ttl.Load()
	if t == nil || len(t.at) == 0 {
		return nil
	}
	out := make(map[string]int64, len(t.at))
	for m, e := range t.at {
		out[m] = e.at
	}
	return out
}

// HasLive reports whether member is in the set and not logically expired at
// now. The caller holds the value's lock.
func (v *SetValue) HasLive(member string, now int64) bool {
	if !v.Has(member) {
		return false
	}
	return !MemberExpired(v.MemberExpireAt(member), now)
}

// RangeLive is Range without the members logically expired at now. The
// caller holds the value's lock.
func (v *SetValue) RangeLive(now int64, fn func(member string) bool) {
	t := v.ttl.Load()
	if t == nil || len(t.at) == 0 || now == 0 || t.min.Load() >= now {
		v.Range(fn)
		return
	}
	v.Range(func(m string) bool {
		if MemberExpired(t.get(m), now) {
			return true
		}
		return fn(m)
	})
}

// LiveCard is the number of members not logically expired at now. The
// caller holds the value's lock.
func (v *SetValue) LiveCard(now int64) int {
	t := v.ttl.Load()
	if t == nil || len(t.at) == 0 || now == 0 || t.min.Load() >= now {
		return v.Card()
	}
	n := v.Card()
	for _, e := range t.at {
		if MemberExpired(e.at, now) {
			n--
		}
	}
	return n
}

// ConvertToExpireEncoding prepares the set to hold member expiries, Redis'
// setTypeConvertToExpireEncoding: an intset or listpack whose members fit a
// listpack becomes a listpackex in the same order, any other set a hash
// table with the expiry metadata. The caller holds the value's write lock.
func (v *SetValue) ConvertToExpireEncoding() {
	if v.ttl.Load() != nil {
		return
	}
	if v.enc == setEncIntset || v.enc == setEncListpack {
		fits := int64(v.Card()) <= setMaxListpackEntries.Load()
		// An intset member is at most 20 characters long.
		if v.enc == setEncIntset && setMaxListpackValue.Load() < 20 {
			fits = false
		}
		if fits {
			if v.dict == nil || len(v.order) != len(v.dict) {
				v.toDict()
			}
			v.enc = setEncListpackEx
			v.ttl.Store(newSetMemberTTLs())
			v.invalidateScan()
			return
		}
	}
	v.convertLocked()
	v.ttl.Store(newSetMemberTTLs())
	v.invalidateScan()
}

// lpexInsertAt is the position of a member expiring at at (0 for never) in
// a listpackex's order: before the first member that has no expiry or one
// at or after at, or at the end for a member without one. The member is
// not in the order.
func (v *SetValue) lpexInsertAt(t *setMemberTTLs, at int64) int {
	if at == 0 {
		return len(v.order)
	}
	for i, m := range v.order {
		if cur := t.get(m); cur == 0 || cur >= at {
			return i
		}
	}
	return len(v.order)
}

func (v *SetValue) lpexRemoveOrder(member string) {
	if i := slices.Index(v.order, member); i >= 0 {
		v.order = slices.Delete(v.order, i, i+1)
	}
}

// putTTL records member's expiry at (0 clears it) in t, keeping the size.
func (v *SetValue) putTTL(t *setMemberTTLs, member string, at int64) {
	old, had := t.at[member]
	switch {
	case at == 0 && !had:
		return
	case at == 0:
		delete(t.at, member)
		v.size.add(-setMemberTTLOverhead)
	default:
		if !had {
			v.size.add(setMemberTTLOverhead)
		} else if old.at == at {
			return
		}
		t.put(member, at)
	}
	t.resettle()
}

// SetMemberExpire sets the expiry of member, which is in the set, to at in
// unix milliseconds, or clears it when at is 0: Redis' setExpire of the
// set's encoding, which in a listpackex moves the member to the place of
// its new expiry. The set must have expiry support when at is not 0. It
// returns false when member is not in the set. The caller holds the value's
// write lock.
func (v *SetValue) SetMemberExpire(member string, at int64) bool {
	if !v.Has(member) {
		return false
	}
	t := v.ttl.Load()
	if t == nil {
		if at == 0 {
			return true
		}
		v.ConvertToExpireEncoding()
		t = v.ttl.Load()
	}
	if t.get(member) == at {
		return true
	}
	if v.enc == setEncListpackEx {
		v.lpexRemoveOrder(member)
		v.putTTL(t, member, at)
		i := v.lpexInsertAt(t, at)
		v.order = slices.Insert(v.order, i, member)
		v.invalidateScan()
		return true
	}
	v.putTTL(t, member, at)
	return true
}

// AddMemberEx adds member with the expiry at (0 for none), Redis'
// setTypeAddExAux: a member already in the set keeps its place and gets the
// expiry. A listpackex that cannot take the member becomes a hash table,
// keeping the expiries. It reports whether the member was added. The set
// must have expiry support when at is not 0. The caller holds the value's
// write lock.
func (v *SetValue) AddMemberEx(member string, at int64) bool {
	if at == 0 {
		return v.AddMember(member)
	}
	if v.Has(member) {
		v.SetMemberExpire(member, at)
		return false
	}
	if v.ttl.Load() == nil {
		v.ConvertToExpireEncoding()
	}
	t := v.ttl.Load()
	if v.enc == setEncListpackEx {
		if int64(len(v.order)) < setMaxListpackEntries.Load() && int64(len(member)) <= setMaxListpackValue.Load() {
			v.dict[member] = struct{}{}
			v.size.add(setMemberSize(member))
			v.putTTL(t, member, at)
			v.order = slices.Insert(v.order, v.lpexInsertAt(t, at), member)
			v.invalidateScan()
			return true
		}
		v.convertLocked()
	}
	v.dict[member] = struct{}{}
	v.size.add(setMemberSize(member))
	v.putTTL(t, member, at)
	v.invalidateScan()
	return true
}

// AddMergeExpire adds member to the result of a STORE command, Redis'
// setTypeAddMergeExpire: a source member without an expiry is a plain add,
// and one with an expiry gives the stored member that expiry unless it has
// one already that is nearer (farthest false, SINTERSTORE and SDIFFSTORE)
// or farther (farthest true, SUNIONSTORE). It reports whether the member
// was added. The caller holds the value's write lock.
func (v *SetValue) AddMergeExpire(member string, at int64, farthest bool) bool {
	if at == 0 {
		return v.AddMember(member)
	}
	if v.ttl.Load() == nil {
		v.ConvertToExpireEncoding()
	}
	if v.Has(member) {
		if cur := v.MemberExpireAt(member); cur != 0 && ((farthest && cur >= at) || (!farthest && cur <= at)) {
			return false
		}
	}
	return v.AddMemberEx(member, at)
}

// dropTTL forgets the expiry of a member being removed.
func (v *SetValue) dropTTL(member string) {
	t := v.ttl.Load()
	if t == nil {
		return
	}
	if _, ok := t.at[member]; ok {
		delete(t.at, member)
		v.size.add(-setMemberTTLOverhead)
		t.resettle()
	}
}

// ExpireDue removes the members logically expired at now, the earliest
// first and at most limit of them when limit > 0, and returns them. The
// caller holds the value's write lock.
func (v *SetValue) ExpireDue(now int64, limit int) []string {
	t := v.ttl.Load()
	if t == nil || now == 0 {
		return nil
	}
	if m := t.min.Load(); m == 0 || m >= now {
		return nil
	}
	var due []string
	if v.enc == setEncListpackEx {
		// The members are ordered by expiry, so the expired ones lead.
		for _, m := range v.order {
			at := t.get(m)
			if at == 0 || at >= now || (limit > 0 && len(due) >= limit) {
				break
			}
			due = append(due, m)
		}
	} else {
		for len(t.heap) > 0 && t.heap[0].at < now && (limit <= 0 || len(due) < limit) {
			// The member's expiry stays in t.at until RemoveMember drops
			// it, which also corrects the size.
			if it := heap.Pop(&t.heap).(memberTTLItem); t.valid(it) {
				due = append(due, it.member)
			}
		}
	}
	for _, m := range due {
		v.RemoveMember(m)
	}
	t.resettle()
	return due
}

// cloneTTLsLocked gives dst the member expiries of v.
func (v *SetValue) cloneTTLsLocked(dst *SetValue) {
	if t := v.ttl.Load(); t != nil {
		dst.ttl.Store(t.clone())
	}
}

func (v *SetValue) ttlSizeLocked() int64 {
	if t := v.ttl.Load(); t != nil {
		return int64(len(t.at)) * setMemberTTLOverhead
	}
	return 0
}

// keepOnlyEx is KeepOnly for a set with expiry support: Redis builds the
// rest as a new listpackex, adding the kept members in keep's order with
// their expiries.
func (v *SetValue) keepOnlyEx(keep []string) {
	t := v.ttl.Load()
	ats := make([]int64, len(keep))
	for i, m := range keep {
		ats[i] = t.get(m)
	}
	v.ClearMembers()
	v.enc = setEncListpackEx
	v.dict = make(map[string]struct{}, len(keep))
	v.adj.Store(setBaseSize - setCompactBase)
	v.ttl.Store(newSetMemberTTLs())
	for i, m := range keep {
		v.AddMemberEx(m, ats[i])
	}
}

// NewLoadedSetWithTTLs builds a set saved with member expiries (0 for none)
// as Redis loads it: listpackEx says it was a listpackex, whose saved order
// is kept verbatim and which becomes a hash table when it has more members
// than a listpack holds; otherwise a hash table with the expiry metadata.
// Members past their expiry are kept: they are logically expired, and active
// expiry removes them.
func NewLoadedSetWithTTLs(members []string, ats []int64, listpackEx bool) *SetValue {
	v := &SetValue{}
	if listpackEx && int64(len(members)) <= setMaxListpackEntries.Load() {
		v.enc = setEncListpackEx
		v.dict = make(map[string]struct{}, len(members))
		v.adj.Store(setBaseSize - setCompactBase)
		t := newSetMemberTTLs()
		v.ttl.Store(t)
		for i, m := range members {
			m = strings.Clone(m)
			v.dict[m] = struct{}{}
			v.order = append(v.order, m)
			if ats[i] != 0 {
				t.put(m, ats[i])
			}
		}
		t.resettle()
		return v
	}
	v.enc = setEncHashtable
	v.dict = make(map[string]struct{}, len(members))
	v.adj.Store(setBaseSize - setCompactBase)
	t := newSetMemberTTLs()
	v.ttl.Store(t)
	for i, m := range members {
		m = strings.Clone(m)
		v.dict[m] = struct{}{}
		if ats[i] != 0 {
			t.put(m, ats[i])
		}
	}
	t.resettle()
	return v
}

// IsListpackEx reports whether the set is a listpackex. The caller holds
// the value's lock.
func (v *SetValue) IsListpackEx() bool { return v.enc == setEncListpackEx }

// ExpiryGroups returns the members with an expiry grouped by it, the groups
// by increasing expiry, each in the reverse of the set's order: replayed as
// one SPEXPIREAT per group after the members are added in the set's order,
// they rebuild a listpackex in the same order. The caller holds the value's
// lock.
func (v *SetValue) ExpiryGroups() (ats []int64, groups [][]string) {
	t := v.ttl.Load()
	if t == nil || len(t.at) == 0 {
		return nil, nil
	}
	byAt := make(map[int64][]string)
	v.Range(func(m string) bool {
		if at := t.get(m); at != 0 {
			if _, ok := byAt[at]; !ok {
				ats = append(ats, at)
			}
			byAt[at] = append(byAt[at], m)
		}
		return true
	})
	sort.Slice(ats, func(i, j int) bool { return ats[i] < ats[j] })
	for _, at := range ats {
		g := byAt[at]
		slices.Reverse(g)
		groups = append(groups, g)
	}
	return ats, groups
}
