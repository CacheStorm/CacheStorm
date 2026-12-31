package store

import (
	"math"
	"slices"
	"sync"
)

func (s *Store) AddSetMembers(key string, members []string) (int, error) {
	added, _, err := s.addSetMembers(key, members, true)
	return added, err
}

// AddLastingSetMembers is AddSetMembers for a set none of whose members
// expires. It leaves any other set as it is and reports that instead. The
// members may change once it returns.
func (s *Store) AddLastingSetMembers(key string, members [][]byte) (added int, expiring bool, err error) {
	var few [4]string
	views := few[:0]
	if len(members) > len(few) {
		views = make([]string, 0, len(members))
	}
	for _, m := range members {
		views = append(views, viewOf(m))
	}
	return s.addSetMembers(key, views, false)
}

func (s *Store) addSetMembers(key string, members []string, anySet bool) (added int, expiring bool, err error) {
	err = s.applyCollectionOp(key, func(value Value) (ValuePlan, error) {
		var set *SetValue
		if value == nil {
			set = &SetValue{}
		} else {
			var ok bool
			set, ok = value.(*SetValue)
			if !ok {
				return ValuePlan{}, ErrWrongType
			}
		}
		if expiring = !anySet && set.NextMemberExpiry() != 0; expiring {
			return ValuePlan{}, nil
		}
		set.SizeOf()
		set.Lock()
		if len(members) > 0 {
			set.PrepareAdd(members[0], len(members))
		}
		op := setAddOps.Get().(*setAddOp)
		op.set = set
		op.findFresh(members)
		added = len(op.fresh)
		if added == 0 {
			op.release()
			return ValuePlan{}, nil
		}
		size := set.SizeOf()
		for _, member := range op.fresh {
			n := set.memberCost(member)
			if n > math.MaxInt64-size {
				op.release()
				return ValuePlan{}, ErrValueTooLarge
			}
			size += n
		}
		return ValuePlan{Size: size, op: op}, nil
	})
	if err != nil {
		return 0, false, err
	}
	return added, expiring, nil
}

// setAddOp is addSetMembers' plan, pooled so that SADD allocates nothing but
// what the set grows by.
type setAddOp struct {
	set *SetValue
	// fresh are the members the set does not hold yet, each once.
	fresh []string
	// With hashed set, hash is the hash of the only one, which is not in the
	// set's table.
	hash   uint64
	hashed bool
}

// maxPooledMembers is how many members an op may have room for and still go
// back to the pool.
const maxPooledMembers = 64

var setAddOps = sync.Pool{New: func() any { return new(setAddOp) }}

func (op *setAddOp) apply() Value {
	if set := op.set; op.hashed {
		set.table.addHashed(op.hash, op.fresh[0])
		set.grew(op.fresh[0])
		return set
	}
	for _, member := range op.fresh {
		op.set.addFresh(member)
	}
	return op.set
}

func (op *setAddOp) release() {
	op.set.Unlock()
	clear(op.fresh)
	if cap(op.fresh) > maxPooledMembers {
		op.fresh = nil
	}
	*op = setAddOp{fresh: op.fresh[:0]}
	setAddOps.Put(op)
}

// findFresh finds the members the set does not hold yet. Short lists are
// deduplicated without a map. The caller holds the set's lock.
func (op *setAddOp) findFresh(members []string) {
	set := op.set
	if len(members) == 1 {
		member := members[0]
		if set.enc == setEncHashtable && set.table != nil {
			op.hash, op.hashed = hashKey(member), true
			if set.table.hasHashed(op.hash, member) {
				return
			}
		} else if set.Has(member) {
			return
		}
		op.fresh = append(op.fresh, member)
		return
	}
	var seen map[string]struct{}
	if len(members) > 16 {
		seen = make(map[string]struct{}, len(members))
	}
	for _, member := range members {
		if set.Has(member) {
			continue
		}
		if seen != nil {
			if _, dup := seen[member]; dup {
				continue
			}
			seen[member] = struct{}{}
		} else if slices.Contains(op.fresh, member) {
			continue
		}
		op.fresh = append(op.fresh, member)
	}
}

func (s *Store) moveSetMember(srcKey, dstKey, member string) (bool, error) {
	remaining := -1
	// overshoot: eviction met only blessed keys, so the write may take
	// memory up to 1.25 times the limit.
	overshoot := false
	for {
		s.setOpsMu.Lock()
		unlockShards := lockTransferShards(s, srcKey, s, dstKey)
		unlockEntries := func() { unlockShards(); s.setOpsMu.Unlock() }
		srcShard, dstShard := s.shards[s.shardIndex(srcKey)], s.shards[s.shardIndex(dstKey)]
		source := s.getWarm(srcShard, srcKey)
		if source == nil {
			unlockEntries()
			return false, nil
		}
		if source.IsExpired() {
			unlockEntries()
			if !s.passiveExpiry.Load() {
				s.DeleteIfExpired(srcKey)
			}
			return false, nil
		}
		src, ok := source.Value().(*SetValue)
		if !ok {
			unlockEntries()
			return false, ErrWrongType
		}
		previous := s.getWarm(dstShard, dstKey)
		live := previous != nil && !previous.IsExpired()
		if previous != nil && !live && !s.passiveExpiry.Load() {
			unlockEntries()
			s.DeleteIfExpired(dstKey)
			continue
		}
		dst := &SetValue{}
		if live {
			dst, ok = previous.Value().(*SetValue)
			if !ok {
				unlockEntries()
				return false, ErrWrongType
			}
		}
		src.SizeOf()
		dst.SizeOf()
		if srcKey == dstKey {
			src.RLock()
			exists := src.Has(member)
			src.RUnlock()
			unlockEntries()
			return exists, nil
		}
		if src == dst {
			unlockEntries()
			return false, ErrWrongType
		}
		first, second := src, dst
		if dstKey < srcKey {
			first, second = second, first
		}
		first.Lock()
		second.Lock()
		unlock := func() { second.Unlock(); first.Unlock(); unlockEntries() }
		if src.dead || dst.dead {
			unlock()
			continue
		}
		if exists := src.Has(member); !exists {
			unlock()
			return false, nil
		}
		if !live {
			if len(dstKey) > MaxKeySize {
				unlock()
				return false, ErrKeyTooLarge
			}
		}
		duplicate := dst.Has(member)
		srcEmpty := src.Card() == 1
		srcSize := int64(0)
		if !srcEmpty {
			srcSize = entryMetadataSize(source.TagList()) + int64(len(srcKey)) + 16 + src.SizeOf() - src.memberCost(member)
		}
		dstSize := dst.SizeOf()
		if !duplicate {
			n := dst.memberCost(member)
			if n > math.MaxInt64-dstSize {
				unlock()
				return false, ErrValueTooLarge
			}
			dstSize += n
		}
		dstBase := entryMetadataSize(nil) + int64(len(dstKey)) + 16
		if live {
			dstBase = entryMetadataSize(previous.TagList()) + int64(len(dstKey)) + 16
		}
		if dstSize > math.MaxInt64-dstBase || srcSize > math.MaxInt64-dstBase-dstSize {
			unlock()
			return false, ErrValueTooLarge
		}
		newMem := srcSize + dstBase + dstSize
		oldMem := source.charged()
		if previous != nil {
			oldMem += previous.charged()
		}
		delta := newMem - oldMem
		reserved := s.memTracker != nil && !s.clock.loading.Load()
		if reserved && !s.memTracker.TryReserve(delta) && (!overshoot || !s.memTracker.TryReserveBlessed(delta)) {
			tooLarge := !s.memTracker.withinLimit(newMem)
			unlock()
			if tooLarge || !s.evictor.evicts() {
				return false, ErrMemoryLimit
			}
			if !s.mayEvictAgain(&remaining) {
				return false, ErrMemoryLimit
			}
			if !s.evictor.evictOne(dstKey, false) {
				if !overshoot && s.evictor.BlessedBlocked() {
					overshoot = true
					continue
				}
				return false, ErrMemoryLimit
			}
			continue
		}
		// The member moves with its expiry, which replaces the one of a
		// member already in the destination; a member without one makes
		// the destination's member persistent.
		srcAt := src.MemberExpireAt(member)
		dstAt := dst.MemberExpireAt(member)
		expireChanged, persisted := false, false
		if srcAt != 0 {
			if dst.Card() == 0 {
				dst.PrepareAdd(member, 1)
			}
			dst.ConvertToExpireEncoding()
			dst.AddMemberEx(member, srcAt)
			expireChanged = true
		} else if !dst.AddMember(member) && dstAt != 0 {
			dst.SetMemberExpire(member, 0)
			persisted = true
		}
		src.RemoveMember(member)
		entry := previous
		if !live {
			entry = newEntryFor(dstKey, dst)
		}
		actual, _ := dstShard.setLocked(dstKey, entry)
		if srcEmpty {
			src.markDeadLocked()
			actual -= srcShard.deleteLocked(srcKey, source)
			s.tagIndex.RemoveKey(srcKey, source.TagList())
		} else {
			d, _ := srcShard.setLocked(srcKey, source)
			actual += d
		}
		if !live && previous != nil {
			s.tagIndex.RemoveKey(dstKey, previous.TagList())
		}
		if reserved {
			s.trackMemory(actual - delta)
		} else {
			s.trackMemory(actual)
		}
		unlock()
		s.Notify(NotifySet, "srem", srcKey)
		if srcEmpty {
			s.Notify(NotifyGeneric, "del", srcKey)
		}
		if !live {
			s.notifyNew(dstKey)
		}
		if !duplicate {
			s.Notify(NotifySet, "sadd", dstKey)
		}
		if expireChanged {
			s.Notify(NotifySet, "sexpire", dstKey)
		}
		if persisted {
			s.Notify(NotifySet, "spersist", dstKey)
		}
		s.TouchKey(srcKey)
		s.keyNotifier.NotifyKey(srcKey)
		if !duplicate || expireChanged || persisted {
			s.published(dstKey, dst)
		}
		return true, nil
	}
}
