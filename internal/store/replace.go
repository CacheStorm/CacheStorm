package store

import (
	"fmt"
	"strings"
)

func (d *Databases) NewStaging() *Databases {
	base := NewStore()
	if d.DB(0).SlotIndexed() {
		base.EnableSlotIndex()
	}
	if tracker := d.DB(0).MemoryTracker(); tracker != nil {
		base.ConfigureMemory(tracker.Max(), EvictionNoEviction, 80, 90, 5)
	}
	return NewDatabases(base, d.Count())
}

func (d *Databases) ReplaceFrom(src *Databases) error {
	if d == src || d.Count() != src.Count() {
		return fmt.Errorf("invalid replacement databases")
	}
	owners := make(map[*Store]bool)
	d.ForEach(func(_ int, st *Store) { owners[st] = true })
	aliased := false
	src.ForEach(func(_ int, st *Store) {
		if owners[st] {
			aliased = true
		}
	})
	if aliased {
		return fmt.Errorf("replacement shares live stores")
	}
	d.mu.Lock()
	type invalidation struct {
		st   *Store
		tag  string
		keys []string
	}
	var invalidations []invalidation
	type notification struct {
		st  *Store
		key string
	}
	var notifications []notification
	for i := range d.slots {
		dst, incoming := d.slots[i].Load(), src.Existing(i)
		if dst == nil && incoming == nil {
			continue
		}
		if dst == nil {
			dst = d.dbLocked(i)
		}
		for _, tag := range dst.tagIndex.Tags() {
			invalidations = append(invalidations, invalidation{dst, tag, dst.tagIndex.GetKeys(tag)})
		}
		var delta, moved int64
		for j, shard := range &dst.shards {
			shard.mu.Lock()
			if dst.keyNotifier.HasWaiters() {
				for key := range shard.data.all() {
					notifications = append(notifications, notification{dst, strings.Clone(key)})
				}
			}
			delta -= shard.memUsage
			shard.forgetMemLocked()
			if shard.slots != nil {
				for key := range shard.data.all() {
					shard.slots.remove(key)
				}
			}
			if incoming == nil {
				shard.data = keyTable{}
				shard.keyCount, shard.memUsage = 0, 0
				shard.expiring, shard.expSumHi, shard.expSumLo = 0, 0, 0
				shard.vol = keyTable{}
				shard.keysizes, shard.subexpiry = nil, 0
			} else {
				from := incoming.shards[j]
				from.mu.Lock()
				from.forgetMemLocked()
				shard.data, shard.keyCount, shard.memUsage = from.data, from.keyCount, from.memUsage
				shard.expiring, shard.expSumHi, shard.expSumLo = from.expiring, from.expSumHi, from.expSumLo
				shard.vol = from.vol
				shard.keysizes, shard.subexpiry = from.keysizes, from.subexpiry
				for key, entry := range shard.data.all() {
					entry.bind(dst.plain)
					if shard.slots != nil {
						shard.slots.add(strings.Clone(key))
					}
					if from.slots != nil {
						from.slots.remove(key)
					}
				}
				from.data = keyTable{}
				from.keyCount, from.memUsage = 0, 0
				from.expiring, from.expSumHi, from.expSumLo = 0, 0, 0
				from.vol = keyTable{}
				from.keysizes, from.subexpiry = nil, 0
				from.mu.Unlock()
			}
			delta += shard.memUsage
			moved += shard.memUsage
			shard.mu.Unlock()
		}
		dst.trackMemory(delta)
		if incoming != nil {
			incoming.trackMemory(-moved)
		}
		// The tag hierarchy and the tag count go with the keys: a full sync
		// or a reload brings the hierarchy as TAGLINK commands, applied to
		// the staging databases.
		dst.tagIndex.hierarchy.Lock()
		dst.tagIndex.children = make(map[string]map[string]struct{})
		dst.tagIndex.edges = make(map[[2]string]edgeVersion)
		dst.tagIndex.clock = 0
		dst.tagIndex.digest.Store(0)
		dst.tagIndex.tags.Store(0)
		dst.tagIndex.members.Store(0)
		if incoming != nil {
			from := incoming.tagIndex
			from.hierarchy.Lock()
			dst.tagIndex.children, from.children = from.children, dst.tagIndex.children
			dst.tagIndex.edges, from.edges = from.edges, dst.tagIndex.edges
			dst.tagIndex.clock, from.clock = from.clock, 0
			dst.tagIndex.digest.Store(from.digest.Swap(0))
			dst.tagIndex.tags.Store(from.tags.Swap(0))
			dst.tagIndex.members.Store(from.members.Swap(0))
			from.hierarchy.Unlock()
		}
		dst.tagIndex.hierarchy.Unlock()
		for j, shard := range &dst.tagIndex.shards {
			shard.mu.Lock()
			if incoming == nil {
				shard.index = make(map[string]*strSet)
			} else {
				from := incoming.tagIndex.shards[j]
				from.mu.Lock()
				shard.index = from.index
				from.index = make(map[string]*strSet)
				from.mu.Unlock()
			}
			shard.mu.Unlock()
		}
		dst.TouchAllWatched()
		dst.generation.Add(1)
	}
	d.mu.Unlock()
	for _, item := range notifications {
		item.st.keyNotifier.NotifyKey(item.key)
	}
	for _, item := range invalidations {
		item.st.fireTagInvalidate(item.tag, item.keys)
	}
	for i := range d.slots {
		if dst := d.slots[i].Load(); dst != nil {
			for _, shard := range &dst.shards {
				for key, entry := range shard.GetAll() {
					key = strings.Clone(key)
					dst.scheduleHashValue(key, entry.Value())
					if !entry.IsExpired() {
						dst.published(key, entry.Value())
					}
				}
			}
		}
	}
	return nil
}
