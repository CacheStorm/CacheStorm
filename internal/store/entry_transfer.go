package store

import (
	"math"
	"sync/atomic"
)

var storeOrder atomic.Uint64

type TransferOptions struct {
	Copy    bool
	Replace bool
	// Replaced, when set, receives the type of the live value the transfer
	// replaced at the destination; it is left alone when there was none.
	Replaced *DataType
}

func lockTransferShards(src *Store, srcKey string, dst *Store, dstKey string) func() {
	a, b := src.shards[src.shardIndex(srcKey)], dst.shards[dst.shardIndex(dstKey)]
	if a == b {
		a.mu.Lock()
		return a.mu.Unlock
	}
	if src.order > dst.order || (src == dst && src.shardIndex(srcKey) > dst.shardIndex(dstKey)) {
		a, b = b, a
	}
	a.mu.Lock()
	b.mu.Lock()
	return func() { b.mu.Unlock(); a.mu.Unlock() }
}

func (s *Store) Transfer(srcKey string, dst *Store, dstKey string, options TransferOptions) (bool, error) {
	lookup := s.Peek
	if options.Copy {
		lookup = s.Get
	}
	if _, ok := lookup(srcKey); !ok {
		return false, ErrKeyNotFound
	}
	if len(dstKey) > MaxKeySize {
		return false, ErrKeyTooLarge
	}
	if s == dst && srcKey == dstKey {
		return false, nil
	}
	srcShard, dstShard := s.shards[s.shardIndex(srcKey)], dst.shards[dst.shardIndex(dstKey)]
	remaining := -1
	// overshoot: eviction met only blessed keys, so the write may take
	// memory up to 1.25 times the limit.
	overshoot := false
	for {
		unlock := lockTransferShards(s, srcKey, dst, dstKey)
		source := s.getWarm(srcShard, srcKey)
		if source == nil {
			unlock()
			return false, ErrKeyNotFound
		}
		if source.IsExpired() {
			unlock()
			s.DeleteIfExpired(srcKey)
			return false, ErrKeyNotFound
		}
		previous := dstShard.data.get(dstKey)
		live := previous != nil && !previous.IsExpired()
		if previous != nil && !live && !dst.passiveExpiry.Load() {
			unlock()
			dst.DeleteIfExpired(dstKey)
			continue
		}
		if live && !options.Replace {
			unlock()
			return false, nil
		}
		if _, noCopy := source.Value().(interface{ NoCopy() }); noCopy && options.Copy {
			unlock()
			return false, ErrModuleNoCopy
		}
		base := entryMetadataSize(source.TagList()) + int64(len(dstKey)) + 16
		size := source.Value().SizeOf()
		if size < 0 || size > math.MaxInt64-base {
			unlock()
			return false, ErrValueTooLarge
		}
		newMem := base + size
		oldMem := int64(0)
		if previous != nil {
			oldMem = previous.charged()
		}
		shared := s.memTracker == dst.memTracker
		delta := newMem - oldMem
		if shared && !options.Copy {
			delta -= source.charged()
		}
		reserved := dst.memTracker != nil && !dst.clock.loading.Load()
		if reserved && !dst.memTracker.TryReserve(delta) && (!overshoot || !dst.memTracker.TryReserveBlessed(delta)) {
			minimum := newMem
			tooLarge := false
			if options.Copy && shared {
				sourceMem := source.charged()
				if sourceMem > math.MaxInt64-minimum {
					tooLarge = true
				} else {
					minimum += sourceMem
				}
			}
			tooLarge = tooLarge || !dst.memTracker.withinLimit(minimum)
			unlock()
			if tooLarge || !dst.evictor.evicts() {
				return false, ErrMemoryLimit
			}
			if remaining < 0 {
				remaining = int(dst.KeyCount()) + 1
			}
			if remaining == 0 {
				return false, ErrMemoryLimit
			}
			remaining--
			if !dst.evictor.evictOne(dstKey, false) {
				if !overshoot && dst.evictor.BlessedBlocked() {
					overshoot = true
					continue
				}
				return false, ErrMemoryLimit
			}
			continue
		}
		if live && options.Replaced != nil {
			*options.Replaced = previous.Value().Type()
		}
		entry := source.rehome(dstKey)
		// A key that arrives under a new name starts its
		// access history afresh.
		entry.setAccess(newAccess(nowUnix()))
		entry.SetTags(append([]string(nil), source.TagList()...))
		if options.Copy {
			entry = newEntryFor(dstKey, source.Value().Clone())
			entry.ExpiresAt.Store(source.ExpiresAt.Load())
			entry.SetTags(append([]string(nil), source.TagList()...))
		}
		// The blessing goes with the key, as Redis moves the object with
		// its flags; the destination's own is replaced.
		blessed := srcShard.blessedLocked(srcKey)
		dstDelta, _ := dstShard.setLocked(dstKey, entry)
		dstShard.setBlessedLocked(dstKey, blessed)
		srcDelta := int64(0)
		if !options.Copy {
			srcDelta = -srcShard.deleteLocked(srcKey, source)
			s.tagIndex.RemoveKey(srcKey, source.TagList())
		}
		if reserved {
			actual := dstDelta
			if shared {
				actual += srcDelta
			} else {
				s.trackMemory(srcDelta)
			}
			dst.trackMemory(actual - delta)
		} else {
			dst.trackMemory(dstDelta)
			s.trackMemory(srcDelta)
		}
		if previous != nil {
			dst.tagIndex.RemoveKey(dstKey, previous.TagList())
		}
		if len(entry.TagList()) > 0 {
			dst.tagIndex.AddTags(dstKey, entry.TagList())
		}
		unlock()
		dst.notifyNew(dstKey)
		if !options.Copy {
			s.TouchKey(srcKey)
			s.keyNotifier.NotifyKey(srcKey)
		}
		dst.published(dstKey, entry.Value())
		if emptyCollection(entry.Value()) {
			dst.keyNotifier.NotifyKey(dstKey)
		}
		return true, nil
	}
}
