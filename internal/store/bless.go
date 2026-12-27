package store

import "sort"

// Redis 8.12's BLESS: a key blessed NO-EVICT is never evicted. The flag
// belongs to the key, not its value: it stays when the value is
// overwritten or changed in place, moves with RENAME, MOVE and COPY, and
// goes when the key is deleted (or expires). Each shard keeps its blessed
// keys by name, so an overwrite keeps the flag by itself and deleteLocked
// and Flush drop it.

// blessedLocked reports whether key is blessed; the caller holds s.mu.
func (s *Shard) blessedLocked(key string) bool {
	_, ok := s.blessed[key]
	return ok
}

// setBlessedLocked blesses or unblesses key; the caller holds s.mu.
func (s *Shard) setBlessedLocked(key string, on bool) {
	if on {
		if s.blessed == nil {
			s.blessed = make(map[string]struct{})
		}
		s.blessed[key] = struct{}{}
		return
	}
	delete(s.blessed, key)
}

// SetNoEvict blesses (on) or unblesses key. exists is false when the key
// is missing (or expired); changed is false when its flag already was so.
func (s *Store) SetNoEvict(key string, on bool) (changed, exists bool) {
	shard := s.GetShard(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	entry := shard.data.get(key)
	if entry == nil || entry.IsExpired() {
		return false, false
	}
	if shard.blessedLocked(key) == on {
		return false, true
	}
	shard.setBlessedLocked(key, on)
	return true, true
}

// NoEvict reports whether key exists and is blessed NO-EVICT.
func (s *Store) NoEvict(key string) (blessed, exists bool) {
	shard := s.GetShard(key)
	shard.mu.RLock()
	defer shard.mu.RUnlock()
	entry := shard.data.get(key)
	if entry == nil || entry.IsExpired() {
		return false, false
	}
	return shard.blessedLocked(key), true
}

// BlessedCount is how many keys of the store are blessed.
func (s *Store) BlessedCount() int64 {
	var n int64
	for _, shard := range &s.shards {
		shard.mu.RLock()
		n += int64(len(shard.blessed))
		shard.mu.RUnlock()
	}
	return n
}

// BlessedKeys lists the store's live blessed keys in byte order.
func (s *Store) BlessedKeys() []string {
	var out []string
	for _, shard := range &s.shards {
		shard.mu.RLock()
		for key := range shard.blessed {
			if entry := shard.data.get(key); entry != nil && !entry.IsExpired() {
				out = append(out, key)
			}
		}
		shard.mu.RUnlock()
	}
	sort.Strings(out)
	return out
}
