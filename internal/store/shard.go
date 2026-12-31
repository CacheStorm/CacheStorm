package store

import (
	"math/bits"
	"sync"
)

const (
	NumShards = 256
	ShardMask = NumShards - 1
)

type Shard struct {
	plain    *entryMeta
	mu       sync.RWMutex
	data     keyTable
	keyCount int64
	memUsage int64
	// expiring counts the entries with an expiry and expSum adds up their
	// expiry times (unix ms, 128 bits), for INFO's expires and avg_ttl.
	expiring           int64
	expSumHi, expSumLo uint64
	// vol holds the entries with an expiry, which active expiry samples as
	// Redis samples its expires dict. A key is in it once whatever its
	// expiry, so rescheduling a key leaves nothing behind.
	vol   keyTable
	slots *slotIndex
	hfe   *hashExpiryIndex
	// keysizes is INFO keysizes' histogram of the shard's keys, made with
	// the first key it counts.
	keysizes *KeysizeHist
	// subexpiry counts the shard's hashes with field expiries.
	subexpiry int64
	// blessed holds the shard's keys blessed NO-EVICT (BLESS SET).
	blessed map[string]struct{}
	// memOn says the shard tracks its keys' memory (memtrack.go) in
	// memhist and its slot index's sums.
	memOn   bool
	memhist *KeysizeHist
	// scratch is where swapText has a new text made, under mu.
	scratch [24]byte
}

func NewShard() *Shard {
	return &Shard{}
}

func (s *Shard) Get(key string) (*Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.lookup(key)
}

func (s *Shard) Set(key string, entry *Entry) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	delta, _ := s.setLocked(key, entry)
	return delta
}

// footprint is what the shard charges for entry under key: the entry's
// memory usage plus the key and its table slot, rounded up.
func footprint[K string | []byte](key K, entry *Entry) int64 {
	return entry.MemoryUsage() + int64(len(key)) + 16
}

// setLocked installs entry under key and returns the memory delta and the
// entry it replaced, if any. The caller holds s.mu.
func (s *Shard) setLocked(key string, entry *Entry) (int64, *Entry) {
	return s.installLocked(key, entry, false)
}

// installLocked is setLocked, told whether the caller holds the value's lock.
func (s *Shard) installLocked(key string, entry *Entry, held bool) (int64, *Entry) {
	h := hashKey(key)
	return s.installAt(h, s.data.slot(h, key), key, entry, held)
}

// installAt is installLocked, told key's hash and its slot in the table, nil
// when it has none.
func (s *Shard) installAt(h uint64, slot **Entry, key string, entry *Entry, held bool) (int64, *Entry) {
	oldMem, oldTag := int64(0), int64(0)
	var old *Entry
	exists := slot != nil
	if exists {
		old = *slot
	}
	if old != entry {
		if entry.Key() != key {
			entry = entry.rehome(key)
		}
		if sv, ok := entry.Value().(*StringValue); ok && sv.Enc != StringEncRaw {
			entry.setValue(compactValue(sv))
		}
		entry.bind(s.plain)
		if exists {
			s.subExpiry(old, old.ExpiresAt.Load())
		}
		s.addExpiry(entry, entry.ExpiresAt.Load())
	}
	if exists {
		// Credit what was charged for the old entry, not its current size:
		// in-place changes since the last reaccounting were never charged.
		word := old.charge()
		oldMem, oldTag = word&chargeMask, sizeTagOf(word)
		s.memUsage -= oldMem
	} else {
		s.keyCount++
		if s.slots != nil {
			s.slots.add(key)
		}
	}

	if old != entry {
		entry.setCharge(0)
	}
	word := accountWord(key, entry, held)
	newMem := word & chargeMask
	entry.setCharge(word)
	s.moveKeysize(oldTag, sizeTagOf(word))
	s.memUsage += newMem
	if !exists {
		s.data.insert(h, entry)
	} else if old != entry {
		*slot = entry
	}
	if s.memOn {
		prev := oldMem | oldTag<<chargeBits
		if !exists {
			prev = 0
		}
		s.trackMemLocked(key, prev, word)
	}
	switch v := entry.Value().(type) {
	case *HashValue:
		s.hfe.schedule(key, v.NextFieldExpiry())
	case *SetValue:
		scheduleSetMembers(s.hfe, key, v)
	}

	return newMem - oldMem, old
}

// deleteLocked removes key and returns the bytes freed. The caller holds s.mu
// and has checked that the key is present.
func (s *Shard) deleteLocked(key string, entry *Entry) int64 {
	word := entry.charge()
	mem := word & chargeMask
	s.moveKeysize(sizeTagOf(word), 0)
	s.memUsage -= mem
	s.keyCount--
	s.subExpiry(entry, entry.ExpiresAt.Load())
	s.data.remove(hashKey(key), key)
	delete(s.blessed, key)
	if s.memOn {
		s.trackMemLocked(key, word, 0)
	}
	if s.slots != nil {
		s.slots.remove(key)
	}
	return mem
}

// reaccount charges the change in key's footprint since it was last
// accounted, for a value modified in place, and returns the delta. SizeOf
// is O(1) for every collection, so this is cheap enough to run after every
// write. The common no-change case only takes the read lock.
// reaccountIn charges the change in key's footprint since it was last
// accounted; a []byte key is looked up without being copied.
func reaccountIn[K string | []byte](s *Shard, h uint64, key K) int64 {
	s.mu.RLock()
	entry, ok := s.data.lookupAt(h, viewOf(key))
	same := ok && accountWord(key, entry, false) == entry.charge()
	s.mu.RUnlock()
	if !ok || same {
		return 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok = s.data.lookupAt(h, viewOf(key))
	if !ok {
		return 0
	}
	return rechargeLocked(s, key, entry)
}

// rechargeLocked charges entry's change in footprint and keysizes bin since
// it was last accounted and returns the memory delta. The caller holds s.mu.
func rechargeLocked[K string | []byte](s *Shard, key K, entry *Entry) int64 {
	cur := accountWord(key, entry, false)
	prev := entry.setCharge(cur)
	s.moveKeysize(sizeTagOf(prev), sizeTagOf(cur))
	if s.memOn {
		s.trackMemLocked(string(key), prev, cur)
	}
	delta := cur&chargeMask - prev&chargeMask
	s.memUsage += delta
	return delta
}

func (s *Shard) Delete(key string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, exists := s.data.lookup(key)
	if !exists {
		return 0, false
	}

	return s.deleteLocked(key, entry), true
}

// updateExpiry sets a key's absolute expiry under the shard lock so active
// expiration cannot race expiry writes (EXPIRE/PEXPIRE/PERSIST). Reports
// whether the key exists and is still live.
func (s *Shard) updateExpiry(key string, expiresAt int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, exists := s.data.lookup(key)
	if !exists || entry.IsExpired() {
		return false
	}
	s.subExpiry(entry, entry.ExpiresAt.Load())
	entry.ExpiresAt.Store(expiresAt)
	s.addExpiry(entry, expiresAt)
	return true
}

// clearExpiry removes a live key's expiry and reports whether it had one.
func (s *Shard) clearExpiry(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, exists := s.data.lookup(key)
	if !exists || entry.IsExpired() || entry.ExpiresAt.Load() == 0 {
		return false
	}
	s.subExpiry(entry, entry.ExpiresAt.Load())
	entry.ExpiresAt.Store(0)
	return true
}

func (s *Shard) Exists(key string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.get(key) != nil
}

func (s *Shard) Len() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keyCount
}

func (s *Shard) MemUsage() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.memUsage
}

func (s *Shard) Keys() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, s.data.len())
	for k := range s.data.all() {
		keys = append(keys, k)
	}
	return keys
}

func (s *Shard) Flush() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	freed := s.memUsage
	s.forgetMemLocked()
	if s.slots != nil {
		for key := range s.data.all() {
			s.slots.remove(key)
		}
	}
	s.data = keyTable{}
	s.keyCount = 0
	s.memUsage = 0
	s.expiring, s.expSumHi, s.expSumLo = 0, 0, 0
	s.vol = keyTable{}
	s.keysizes, s.subexpiry = nil, 0
	s.blessed = nil
	return freed
}

func (s *Shard) GetAll() map[string]*Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[string]*Entry, s.data.len())
	for k, v := range s.data.all() {
		result[k] = v
	}
	return result
}

func (s *Shard) addExpiry(e *Entry, at int64) {
	if at <= 0 {
		return
	}
	s.vol.insert(hashKey(e.Key()), e)
	s.expiring++
	var carry uint64
	s.expSumLo, carry = bits.Add64(s.expSumLo, uint64(at), 0)
	s.expSumHi += carry
}

func (s *Shard) subExpiry(e *Entry, at int64) {
	if at <= 0 {
		return
	}
	s.vol.remove(hashKey(e.Key()), e.Key())
	s.expiring--
	var borrow uint64
	s.expSumLo, borrow = bits.Sub64(s.expSumLo, uint64(at), 0)
	s.expSumHi -= borrow
}

// Reserve sizes the tables of every shard still empty for keys keys,
// expiring of them with an expiry, as a snapshot announces its databases'
// sizes, so loading does not grow each table step by step.
func (s *Store) Reserve(keys, expiring int) {
	if keys <= 0 {
		return
	}
	// Keys spread over the shards unevenly by a few percent.
	per := keys/NumShards + keys/NumShards/10 + 8
	perExp := 0
	if expiring > 0 {
		perExp = expiring/NumShards + expiring/NumShards/10 + 8
	}
	for _, sh := range &s.shards {
		sh.mu.Lock()
		sh.data.presize(per)
		sh.vol.presize(perExp)
		sh.mu.Unlock()
	}
}
