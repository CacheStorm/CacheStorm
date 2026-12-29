package store

import (
	"math"
	"slices"
)

// scheduleSetMembers lists key in the subkey expiry index when the set v has
// member expiries. A member is expired once the clock is past its expiry, so
// the set is due a millisecond after the earliest one.
func scheduleSetMembers(ix *hashExpiryIndex, key string, v *SetValue) {
	if at := v.NextMemberExpiry(); at != 0 {
		ix.schedule(key, at+1)
	}
}

type SetAddExOptions struct {
	MNX      bool
	MXX      bool
	KeepTTL  bool
	ExpireAt int64
	Now      int64
}

func (s *Store) ApplySetAddEx(key string, members []string, o SetAddExOptions) ([]string, error) {
	var changed []string
	err := s.ApplyValuePlan(key, func(value Value) (ValuePlan, error) {
		changed = nil
		var set *SetValue
		if value == nil {
			if o.MXX {
				return ValuePlan{}, nil
			}
			set = &SetValue{}
		} else {
			var ok bool
			set, ok = value.(*SetValue)
			if !ok {
				return ValuePlan{}, ErrWrongType
			}
		}
		set.SizeOf()
		set.Lock()
		if o.MNX || o.MXX {
			for _, m := range members {
				live := set.HasLive(m, o.Now)
				if (o.MNX && live) || (o.MXX && !live) {
					set.Unlock()
					return ValuePlan{}, nil
				}
			}
		}
		size := set.SizeOf()
		seen := make(map[string]struct{}, len(members))
		for _, m := range members {
			if _, dup := seen[m]; dup {
				continue
			}
			seen[m] = struct{}{}
			there := set.Has(m)
			live := set.HasLive(m, o.Now)
			if live && (o.KeepTTL || set.MemberExpireAt(m) == o.ExpireAt) {
				continue
			}
			var n int64
			if !there {
				n += set.memberCost(m)
			}
			if o.ExpireAt > 0 && set.MemberExpireAt(m) == 0 {
				n += setMemberTTLOverhead
			}
			if n > 0 && n > math.MaxInt64-size {
				set.Unlock()
				return ValuePlan{}, ErrValueTooLarge
			}
			size += n
			changed = append(changed, m)
		}
		if len(changed) == 0 {
			set.Unlock()
			return ValuePlan{}, nil
		}
		return ValuePlan{Size: size, Apply: func() Value {
			if set.Card() == 0 {
				set.PrepareAdd(changed[0], len(changed))
			}
			if o.ExpireAt > 0 && !set.HasExpireSupport() {
				set.ConvertToExpireEncoding()
			}
			for _, m := range changed {
				if set.Has(m) {
					set.SetMemberExpire(m, o.ExpireAt)
				} else {
					set.AddMemberEx(m, o.ExpireAt)
				}
			}
			if o.ExpireAt > 0 {
				scheduleSetMembers(s.hfe, key, set)
			}
			return set
		}, unlock: set.Unlock}, nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// ScheduleSetMemberExpiry queues key for active member expiry after a
// command gave members of the set v an expiry.
func (s *Store) ScheduleSetMemberExpiry(key string, v *SetValue) {
	scheduleSetMembers(s.hfe, key, v)
}

// SetMemberClock is the time, in unix milliseconds, against which a command
// judges whether a set member is logically expired: the command time, or 0,
// meaning never, while the store is loading or applying its master's stream,
// which removes members itself.
func (s *Store) SetMemberClock() int64 { return s.HashFieldClock() }

// SetMemberExpiryDeletes reports whether this node removes logically expired
// members itself: not while loading, nor on a replica, which waits for its
// master's SREM. An expiry given in the past then deletes the member right
// away too.
func (s *Store) SetMemberExpiryDeletes() bool { return s.HashFieldExpiryDeletes() }

// ReapSetMembers is lazy member expiry: it removes from the set at key the
// members logically expired at now, the given ones (SISMEMBER, SMISMEMBER,
// SMOVE) or all of them when members is nil (the commands that sample or
// store a set). Each removal is recorded as an SREM, and the key is deleted
// when the set is left empty. It does nothing where the node must not remove
// expired members. It returns the members removed and whether the key was
// deleted. The caller holds no lock of the set.
func (s *Store) ReapSetMembers(key string, members []string, now int64) ([]string, bool) {
	if now == 0 || !s.SetMemberExpiryDeletes() {
		return nil, false
	}
	shard := s.shards[s.shardIndex(key)]
	shard.mu.Lock()
	entry, ok := shard.data.lookup(key)
	if !ok || entry.IsExpired() {
		shard.mu.Unlock()
		return nil, false
	}
	set, ok := entry.Value().(*SetValue)
	if !ok {
		shard.mu.Unlock()
		return nil, false
	}
	if next := set.NextMemberExpiry(); next == 0 || next >= now {
		shard.mu.Unlock()
		return nil, false
	}
	removed, deleted, delta := s.reapSetMembersLocked(shard, key, entry, set, now, members, 0)
	shard.mu.Unlock()
	s.finishSetReap(key, removed, deleted, delta, members != nil)
	return removed, deleted
}

// reapSetMembersLocked removes from set, the value of entry under key, the
// members logically expired at now: those in only, or when only is nil the
// earliest ones, at most limit of them when limit > 0. The caller holds the
// shard's write lock. It records the removals, removes the key when the set
// is left empty, and returns the members, whether the key was removed and the
// memory delta, for finishSetReap once the shard is unlocked.
func (s *Store) reapSetMembersLocked(shard *Shard, key string, entry *Entry, set *SetValue, now int64, only []string, limit int) ([]string, bool, int64) {
	set.Lock()
	var removed []string
	if only == nil {
		removed = set.ExpireDue(now, limit)
	} else {
		for _, m := range only {
			if MemberExpired(set.MemberExpireAt(m), now) && !slices.Contains(removed, m) && set.RemoveMember(m) {
				removed = append(removed, m)
			}
		}
	}
	if len(removed) == 0 {
		set.Unlock()
		return nil, false, 0
	}
	empty := set.Card() == 0
	if empty {
		set.markDeadLocked()
	}
	set.Unlock()
	s.fireSetMembersExpiredLocked(key, removed)
	if empty {
		s.tagIndex.RemoveKey(key, entry.TagList())
		return removed, true, -shard.deleteLocked(key, entry)
	}
	delta := rechargeLocked(shard, key, entry)
	scheduleSetMembers(s.hfe, key, set)
	return removed, false, delta
}

// finishSetReap applies what reapSetMembersLocked returned: the memory, the
// counters and the keyspace events. A lookup that removed the last member
// (one) announces only "del", as in Redis; the other removals announce
// "sexpired" with the members, then "del".
func (s *Store) finishSetReap(key string, removed []string, deleted bool, delta int64, one bool) {
	if len(removed) == 0 {
		return
	}
	s.trackMemory(delta)
	s.TouchKey(key)
	GlobalMetrics.RecordHashFieldsExpired(int64(len(removed)))
	if !deleted || !one {
		s.NotifySubkeys(NotifySet, "sexpired", key, removed)
	}
	if deleted {
		s.Notify(NotifyGeneric, "del", key)
	}
}

// expireSetMembersOf is the active expiry of the set stored in entry under
// key: it removes at most limit of its members expired at now. The caller
// holds the shard's write lock, which this releases.
func (s *Store) expireSetMembersOf(shard *Shard, key string, entry *Entry, set *SetValue, now int64, limit int) int {
	if entry.IsExpired() {
		shard.mu.Unlock()
		return 0
	}
	if next := set.NextMemberExpiry(); next == 0 || next >= now {
		scheduleSetMembers(s.hfe, key, set)
		shard.mu.Unlock()
		return 0
	}
	removed, deleted, delta := s.reapSetMembersLocked(shard, key, entry, set, now, nil, limit)
	shard.mu.Unlock()
	s.finishSetReap(key, removed, deleted, delta, false)
	GlobalMetrics.ExpiredSubkeysActive.Add(int64(len(removed)))
	return len(removed)
}
