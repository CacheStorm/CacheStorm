package store

import (
	"math/bits"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/hashslot"
)

// Redis 8.12's memory tracking, on while key-memory-histograms or
// cluster-slot-stats-enabled's mem is: INFO keysizes then also counts each
// collection type's keys per power-of-two bin of their memory, and CLUSTER
// SLOT-STATS sums each slot's memory-bytes. A key's memory is the footprint
// its shard charges for it.
//
// Redis can only start tracking at startup. A shard here starts when tracking
// is on and something first reads its numbers, by counting the keys it holds;
// from then on its writes keep the numbers current. When tracking goes off, a
// shard forgets its numbers at its next write or read.

var memTracking atomic.Bool

// SetMemoryTracking turns memory tracking on or off.
func SetMemoryTracking(on bool) { memTracking.Store(on) }

// MemoryTracking reports whether memory tracking is on.
func MemoryTracking() bool { return memTracking.Load() }

func memBin(charge int64) int {
	return min(bits.Len64(uint64(charge)), KeysizeBins-1)
}

// memTypeOf is the keysizes type of an accounted word, or -1 for a key
// keysizes does not count (module types).
func memTypeOf(word int64) int {
	return int(sizeTagOf(word)>>6&7) - 1
}

// trackMemLocked moves key from accounted word prev to cur (0 for a key
// absent before or after). The caller holds s.mu for writing and has already
// changed s.data.
func (s *Shard) trackMemLocked(key string, prev, cur int64) {
	if !s.memOn {
		return
	}
	if !memTracking.Load() {
		s.memMoveLocked(key, prev, cur)
		s.forgetMemLocked()
		return
	}
	s.memMoveLocked(key, prev, cur)
}

func (s *Shard) memMoveLocked(key string, prev, cur int64) {
	if prev == cur {
		return
	}
	pc, cc := prev&chargeMask, cur&chargeMask
	if pt, ct := memTypeOf(prev), memTypeOf(cur); pt != ct || pc != cc {
		if pt >= 0 && prev != 0 {
			s.memhist[pt][memBin(pc)]--
		}
		if ct >= 0 && cur != 0 {
			s.memhist[ct][memBin(cc)]++
		}
	}
	if s.slots != nil && pc != cc {
		s.slots.slots[hashslot.Key(key)].mem.Add(cc - pc)
	}
}

// forgetMemLocked stops tracking the shard. The caller holds s.mu for
// writing.
func (s *Shard) forgetMemLocked() {
	if !s.memOn {
		return
	}
	if s.slots != nil {
		for key, e := range s.data.all() {
			s.slots.slots[hashslot.Key(key)].mem.Add(-e.charged())
		}
	}
	s.memOn, s.memhist = false, nil
}

// startMemLocked starts tracking the shard by counting its keys. The caller
// holds s.mu for writing.
func (s *Shard) startMemLocked() {
	if s.memOn {
		return
	}
	s.memOn, s.memhist = true, new(KeysizeHist)
	for key, e := range s.data.all() {
		s.memMoveLocked(key, 0, e.accounted.Load())
	}
}

// syncMem brings the shard's tracking in line with memTracking and reports
// whether it is tracked.
func (s *Shard) syncMem() bool {
	on := memTracking.Load()
	s.mu.RLock()
	ok := s.memOn == on
	s.mu.RUnlock()
	if ok {
		return on
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.startMemLocked()
	} else {
		s.forgetMemLocked()
	}
	return on
}

// MemoryHistogram returns the store's histogram of key memory per keysizes
// type and power-of-two bin, and false when memory tracking is off.
func (s *Store) MemoryHistogram() (KeysizeHist, bool) {
	var h KeysizeHist
	if !memTracking.Load() {
		return h, false
	}
	for _, sh := range &s.shards {
		if !sh.syncMem() {
			continue
		}
		sh.mu.RLock()
		if sh.memhist != nil {
			for t := range sh.memhist {
				for b, n := range sh.memhist[t] {
					h[t][b] += n
				}
			}
		}
		sh.mu.RUnlock()
	}
	return h, true
}

// SyncSlotMemory readies the slot sums SlotMemory reads, counting the keys
// of every shard not yet tracked, and reports whether memory tracking is on
// and the store keeps a slot index.
func (s *Store) SyncSlotMemory() bool {
	if s.slotIndex() == nil {
		return false
	}
	on := memTracking.Load()
	for _, sh := range &s.shards {
		sh.syncMem()
	}
	return on
}

// SlotMemory returns the memory of the keys in hash slot slot, as of the
// last SyncSlotMemory.
func (s *Store) SlotMemory(slot int) int64 {
	if idx := s.slotIndex(); idx != nil {
		return idx.slots[slot].mem.Load()
	}
	return 0
}
