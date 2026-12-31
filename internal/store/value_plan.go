package store

import (
	"math"
	"strconv"
)

type ValuePlan struct {
	Size   int64
	Apply  func() Value
	unlock func()
	// op replaces Apply and unlock for hot paths that must not allocate a
	// closure per call.
	op planOp
	// num is the integer to install when isNum is set (see PlanInteger).
	num   int64
	isNum bool
	// text is the string to install when isText is set.
	text   []byte
	isText bool
	// admitted is set for a write that maxmemory was checked for before it
	// ran: it may take memory past the limit, and the next one is refused.
	admitted bool
}

type planOp interface {
	apply() Value
	release()
}

// PlanInteger is the plan that installs the integer n as a string. Its text
// is written into the entry itself, with no value built beforehand.
func PlanInteger(n int64) ValuePlan {
	var text [20]byte
	return ValuePlan{Size: CompactStringSize(len(strconv.AppendInt(text[:0], n, 10))), num: n, isNum: true}
}

// replaceText is SetText for the commonest case, a short text put in the place
// of another whose key has no tags, when memory allows it. It reports whether
// it did; if not, nothing has changed.
func (s *Store) replaceText(key string, text []byte, opts *SetOptions) bool {
	if len(key) > inlineKeyMax || len(text) > inlineTextMax || opts.NX || opts.KeepTTL || opts.KeepTags ||
		len(opts.Tags) > 0 || opts.TTL > 0 || opts.Replaced != nil {
		return false
	}
	return s.swapText(key, opts.ExpireAtMS, func([]byte, []byte) ([]byte, bool) { return text, true })
}

// RewriteText puts what next makes of the short text at key in its place,
// keeping the key's expiry. It reports whether it did. It leaves the key as it
// is when next returns false or a longer text, and also when the key is absent,
// has tags or holds anything else, or memory is short: ApplyValuePlan is for
// those. next may append to buf.
func (s *Store) RewriteText(key string, next func(old, buf []byte) ([]byte, bool)) bool {
	return len(key) <= inlineKeyMax && s.swapText(key, keepsExpiry, next)
}

// keepsExpiry tells swapText to leave the key's expiry.
const keepsExpiry = -1

func (s *Store) swapText(key string, expireAt int64, next func(old, buf []byte) ([]byte, bool)) bool {
	hash := hashKey(key)
	shard := s.shards[shardOf(hash)]
	shard.mu.Lock()
	entry := s.swapTextLocked(shard, hash, key, expireAt, next)
	shard.mu.Unlock()
	if entry == nil {
		return false
	}
	s.published(key, InlineString{entry})
	return true
}

func (s *Store) swapTextLocked(shard *Shard, hash uint64, key string, expireAt int64, next func(old, buf []byte) ([]byte, bool)) *Entry {
	slot := shard.data.slot(hash, key)
	if slot == nil {
		return nil
	}
	previous := *slot
	if !previous.holdsText() || len(previous.TagList()) > 0 || previous.IsExpired() {
		return nil
	}
	text, ok := next(InlineString{previous}.Bytes(), shard.scratch[:0])
	if !ok || len(text) > inlineTextMax {
		return nil
	}
	delta := entryMetadataSize(nil) + int64(len(key)) + 16 + CompactStringSize(len(text)) - previous.charged()
	reserved := s.memTracker != nil && !s.clock.loading.Load()
	if reserved && !s.memTracker.TryReserve(delta) {
		return nil
	}
	entry := newEntryText(key, text, StringEncAuto)
	entry.inheritAccess(previous)
	if expireAt == keepsExpiry {
		entry.ExpiresAt.Store(previous.ExpiresAt.Load())
	} else if expireAt > 0 {
		entry.SetExpiresAt(expireAt)
	}
	actual, _ := shard.installAt(hash, slot, key, entry, true)
	if reserved {
		actual -= delta
	}
	s.trackMemory(actual)
	return entry
}

// ApplyValuePlan runs a write against key's current value. Like Redis'
// lookupKeyWrite it reaps an expired key and refreshes the key's access time
// without counting a keyspace hit or miss.
func (s *Store) ApplyValuePlan(key string, prepare func(Value) (ValuePlan, error)) error {
	return s.applyValuePlan(key, nil, nil, prepare)
}

// applyCollectionOp is ApplyValuePlan for a prepare whose plans change a
// collection where it is, by an op. The commonest write of that kind, to a key
// that is there and has no expiry of any sort, needs none of the cases that
// applyValuePlan tells apart; it does all the others.
func (s *Store) applyCollectionOp(key string, prepare func(Value) (ValuePlan, error)) error {
	hash := hashKey(key)
	shard := s.shards[shardOf(hash)]
	shard.mu.Lock()
	slot := shard.data.slot(hash, key)
	if slot != nil {
		if entry := *slot; entry.ExpiresAt.Load() == 0 && !entry.Cold() {
			if value := entry.Value(); !partsExpire(value) {
				done, err := s.applyInPlace(shard, key, entry, value, prepare)
				if done {
					return err
				}
				return s.applyValuePlan(key, nil, nil, prepare)
			}
		}
	}
	shard.mu.Unlock()
	return s.applyValuePlan(key, nil, nil, prepare)
}

// partsExpire reports whether v has fields or members with an expiry.
func partsExpire(v Value) bool {
	switch v := v.(type) {
	case *HashValue:
		return v.HasFieldTTLs()
	case *SetValue:
		return v.NextMemberExpiry() != 0
	}
	return false
}

// applyInPlace runs prepare's plan on value, which entry holds under key, and
// unlocks shard. When memory is short it reports false and has done nothing.
func (s *Store) applyInPlace(shard *Shard, key string, entry *Entry, value Value, prepare func(Value) (ValuePlan, error)) (done bool, err error) {
	plan, err := prepare(value)
	if err != nil || plan.op == nil {
		if plan.op != nil {
			plan.op.release()
		}
		if err == nil {
			// A write that changes nothing still looked the key up.
			entry.Touch()
		}
		shard.mu.Unlock()
		return true, err
	}
	reserved := int64(0)
	if s.memTracker != nil && !plan.admitted && !s.clock.loading.Load() {
		reserved = entryMetadataSize(entry.TagList()) + int64(len(key)) + 16 + plan.Size - entry.charged()
		if !s.memTracker.TryReserve(reserved) {
			plan.op.release()
			shard.mu.Unlock()
			return false, nil
		}
	}
	plan.op.apply()
	entry.Touch()
	word := accountWord(key, entry, true)
	old := entry.setCharge(word)
	shard.moveKeysize(sizeTagOf(old), sizeTagOf(word))
	delta := word&chargeMask - old&chargeMask
	shard.memUsage += delta
	if shard.memOn {
		shard.trackMemLocked(key, old, word)
	}
	switch v := value.(type) {
	case *HashValue:
		if v.HasFieldTTLs() {
			shard.hfe.schedule(key, v.NextFieldExpiry())
		}
	case *SetValue:
		if v.NextMemberExpiry() != 0 {
			scheduleSetMembers(shard.hfe, key, v)
		}
	}
	s.trackMemory(delta - reserved)
	plan.op.release()
	shard.mu.Unlock()
	s.published(key, value)
	return true, nil
}

func (s *Store) applyValuePlan(key string, options *SetOptions, snapshot *Entry, prepare func(Value) (ValuePlan, error)) error {
	hash := hashKey(key)
	shard := s.shards[shardOf(hash)]
	remaining := -1
	// overshoot: eviction met only blessed keys, so the write may take
	// memory up to 1.25 times the limit.
	overshoot := false
	for {
		shard.mu.Lock()
		slot := shard.data.slot(hash, key)
		var previous *Entry
		if slot != nil {
			previous = *slot
		}
		live := previous != nil && !previous.IsExpired()
		if live && previous.Cold() {
			var delta int64
			previous, delta = shard.warmLocked(slot)
			s.trackMemory(delta)
		}
		if previous != nil && !live && !s.passiveExpiry.Load() && (options == nil || !options.Overwrite) {
			shard.mu.Unlock()
			// Hooks may keep the key; the entry's own does not change.
			if gone := previous.Key(); s.DeleteIfExpired(gone) {
				s.DeleteVersion(gone)
			}
			continue
		}
		if live && !s.clock.loading.Load() && !s.passiveExpiry.Load() {
			if h, ok := previous.Value().(*HashValue); ok && h.HasFieldTTLs() {
				if now := s.clock.now(); h.fieldsDue(now) {
					key := previous.Key()
					fields, deleted, delta := s.reapHashFieldsLocked(shard, key, previous, h, now, 0)
					if deleted {
						shard.mu.Unlock()
						s.finishHashReap(key, fields, deleted, delta)
						continue
					}
					s.trackMemory(delta)
					if len(fields) > 0 {
						GlobalMetrics.RecordHashFieldsExpired(int64(len(fields)))
						shard.mu.Unlock()
						s.NotifySubkeys(NotifyHash, "hexpired", key, fields)
						continue
					}
				}
			}
		}
		var current Value
		var tags []string
		if live {
			current = previous.Value()
			tags = previous.TagList()
		}
		if options != nil {
			if options.NX && live {
				previous.Touch()
				shard.mu.Unlock()
				return ErrKeyExists
			}
			if options.XX && !live {
				shard.mu.Unlock()
				return ErrKeyNotFound
			}
			if !options.KeepTags {
				tags = options.Tags
			}
		}
		if snapshot != nil {
			tags = snapshot.TagList()
		}
		plan, err := prepare(current)
		unlock := func() {
			if plan.op != nil {
				plan.op.release()
			} else if plan.unlock != nil {
				plan.unlock()
			}
			shard.mu.Unlock()
		}
		if err != nil {
			unlock()
			return err
		}
		if plan.Apply == nil && plan.op == nil && !plan.isNum && !plan.isText {
			// A write that changes nothing still looked the key up.
			if live {
				previous.Touch()
			}
			unlock()
			return nil
		}
		if len(key) > MaxKeySize {
			unlock()
			return ErrKeyTooLarge
		}
		base := entryMetadataSize(tags) + int64(len(key)) + 16
		if plan.Size < 0 || plan.Size > math.MaxInt64-base {
			unlock()
			return ErrValueTooLarge
		}
		newMem := base + plan.Size
		oldMem := int64(0)
		if previous != nil {
			oldMem = previous.charged()
		}
		delta := newMem - oldMem
		reserved := s.memTracker != nil && !s.clock.loading.Load() && !plan.admitted
		if reserved && !s.memTracker.TryReserve(delta) && (!overshoot || !s.memTracker.TryReserveBlessed(delta)) {
			tooLarge := !s.memTracker.withinLimit(newMem)
			unlock()
			if tooLarge || !s.evictor.evicts() {
				return ErrMemoryLimit
			}
			if !s.mayEvictAgain(&remaining) {
				return ErrMemoryLimit
			}
			if !s.evictor.evictOne(key, false) {
				if !overshoot && s.evictor.BlessedBlocked() {
					overshoot = true
					continue
				}
				return ErrMemoryLimit
			}
			continue
		}
		var value Value
		var entry *Entry
		if plan.isNum {
			var text [20]byte
			num := strconv.AppendInt(text[:0], plan.num, 10)
			if options == nil && snapshot == nil && len(key) <= inlineKeyMax {
				entry = newEntryText(key, num, StringEncAuto)
				value = entry.Value()
			} else {
				value = NewCompactString(num, StringEncAuto)
			}
		} else if plan.isText {
			if snapshot == nil && len(key) <= inlineKeyMax && len(plan.text) <= inlineTextMax {
				entry = newEntryText(key, plan.text, StringEncAuto)
				value = entry.Value()
			} else {
				value = NewCompactString(plan.text, StringEncAuto)
			}
		} else if plan.op != nil {
			value = plan.op.apply()
		} else {
			value = plan.Apply()
		}
		if entry != nil && options == nil {
			if live {
				previous.carryTo(entry)
				entry.Touch()
			} else {
				entry.setAccess(newAccess(nowUnix()))
			}
		} else if snapshot != nil {
			entry = snapshot.rehomeWith(key, value)
		} else if options != nil {
			if entry == nil {
				entry = newEntryFor(key, value)
			} else {
				entry.setAccess(newAccess(nowUnix()))
			}
			if live {
				entry.inheritAccess(previous)
			}
			entry.SetTags(tags)
			if options.KeepTTL {
				if live {
					entry.ExpiresAt.Store(previous.ExpiresAt.Load())
				}
			} else if options.ExpireAtMS > 0 {
				entry.SetExpiresAt(options.ExpireAtMS)
			} else if options.TTL > 0 {
				entry.SetTTL(options.TTL)
			}
		} else if live {
			if value == current {
				entry = previous
			} else {
				entry = previous.rehomeWith(key, value)
			}
			entry.Touch()
		} else {
			entry = newEntryFor(key, value)
		}
		actual, _ := shard.installAt(hash, slot, key, entry, plan.op != nil || plan.isNum || plan.isText || plan.unlock != nil)
		if reserved {
			s.trackMemory(actual - delta)
		} else {
			s.trackMemory(actual)
		}
		if snapshot != nil || options != nil || !live {
			// Only the tags that changed touch the index: a key rewritten
			// with the tags it had leaves it as it was.
			var old []string
			if previous != nil {
				old = previous.TagList()
			}
			if next := entry.TagList(); len(old) > 0 || len(next) > 0 {
				if removed := tagsMissingFrom(old, next); len(removed) > 0 {
					s.tagIndex.RemoveTags(key, removed)
				}
				if added := tagsMissingFrom(next, old); len(added) > 0 {
					s.tagIndex.AddTags(key, added)
				}
			}
		}
		unlock()
		if !live {
			s.notifyNew(key)
		} else if options != nil && options.Replaced != nil {
			*options.Replaced = current.Type()
		}
		s.published(key, value)
		return nil
	}
}
