package store

// ScanPosBits is how many bits of a SCAN cursor are the position within a
// shard; the bits above name the shard.
const ScanPosBits = 56

// ScanShard returns keys of shard idx from position pos on, at least count
// of them unless the shard ends first, and the position the next page starts
// at, 0 when the shard is done. A position is a place in the order of the
// keys' hashes (keyTable.scanPage), so a page costs its own keys whatever
// the size of the shard, and a key present for the whole scan is returned
// once. With withEntries the entries are returned too.
func (s *Store) ScanShard(idx int, pos uint64, count int, withEntries bool) ([]string, []*Entry, uint64) {
	return s.AppendScanShard(nil, nil, idx, pos, count, withEntries)
}

// AppendScanShard is ScanShard appending to keys and entries, so a scan over
// many shards fills one pair of slices.
func (s *Store) AppendScanShard(keys []string, entries []*Entry, idx int, pos uint64, count int, withEntries bool) ([]string, []*Entry, uint64) {
	sh := s.shards[idx]
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	next := sh.data.scanPage(pos, count, func(e *Entry) bool {
		if e.IsExpired() {
			return false
		}
		keys = append(keys, e.Key())
		if withEntries {
			entries = append(entries, e)
		}
		return true
	})
	return keys, entries, next
}
