package store

import "unsafe"

// PrefetchMax is how many keys Prefetch takes at once.
const PrefetchMax = 64

// prefetchShardKeys is how many keys a shard must have for Prefetch to be
// worth its cost: what a smaller store holds is in the cache.
const prefetchShardKeys = 32

// Prefetch has the processor fetch what looking up keys will read, all of them
// at the same time, where the lookups wait for the memory one after another.
// It is for commands that are about to run and changes nothing.
func (s *Store) Prefetch(keys [][]byte) {
	if !canPrefetch || len(keys) < 2 {
		return
	}
	keys = keys[:min(len(keys), PrefetchMax)]
	var (
		at     [PrefetchMax]unsafe.Pointer
		shards [PrefetchMax]*Shard
		wants  [PrefetchMax]uint64
		n      int
	)
	for i, key := range keys {
		h := hashKey(viewOf(key))
		sh := s.shards[shardOf(h)]
		if !sh.mu.TryRLock() {
			continue
		}
		if i == 0 && sh.data.n < prefetchShardKeys {
			sh.mu.RUnlock()
			return
		}
		if sh.data.n > 0 {
			if seg := sh.data.segmentOf(h); len(seg.groups) > 0 {
				at[n] = unsafe.Pointer(&seg.groups[home(h, seg.depth, len(seg.groups))])
				shards[n], wants[n] = sh, ctrlOf(h)*everyByte
				n++
			}
		}
		sh.mu.RUnlock()
	}
	prefetchAll(&at[0], n)
	found := 0
	for i := range n {
		// The group may not be the table's any more, but then nothing
		// writes it, and while it is the lock keeps others from doing so.
		sh := shards[i]
		if !sh.mu.TryRLock() {
			continue
		}
		if e := (*tableGroup)(at[i]).first(wants[i]); e != nil {
			at[found] = unsafe.Pointer(e)
			found++
		}
		sh.mu.RUnlock()
	}
	prefetchAll(&at[0], found)
	held := 0
	var ents [PrefetchMax]*Entry
	for _, p := range at[:found] {
		if data := (*Entry)(p).heldPointer(); data != nil {
			at[held] = data
			ents[held] = (*Entry)(p)
			held++
		}
	}
	prefetchAll(&at[0], held)
	packed := 0
	for _, e := range ents[:held] {
		if p := packedOf(e.Value()); p != nil {
			at[packed] = p
			packed++
		}
	}
	prefetchAll(&at[0], packed)
}

// packedOf returns where the elements of a small hash, set or sorted set are.
func packedOf(v Value) unsafe.Pointer {
	switch v := v.(type) {
	case *HashValue:
		if v.mu.TryRLock() {
			defer v.mu.RUnlock()
			return unsafe.Pointer(v.lpData)
		}
	case *SetValue:
		if v.mu.TryRLock() {
			defer v.mu.RUnlock()
			return unsafe.Pointer(v.lpData)
		}
	case *SortedSetValue:
		if v.mu.TryRLock() {
			defer v.mu.RUnlock()
			return unsafe.Pointer(v.zlData)
		}
	}
	return nil
}
