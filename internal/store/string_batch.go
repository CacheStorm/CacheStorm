package store

import (
	"math"
	"math/bits"
	"sync"
)

// StringPair is a key and the text it is set to. The store keeps copies of
// both, so they may be views of something that changes later.
type StringPair struct {
	Key  string
	Data []byte
}

// BatchSetOptions are MSETEX's conditions and expiry for SetStringBatchOpts.
type BatchSetOptions struct {
	// NX sets nothing if any key exists, XX if any key is missing.
	NX, XX bool
	// ExpireAtMS, when not 0, is every key's expiry (unix ms); KeepTTL keeps
	// each key's current one instead.
	ExpireAtMS int64
	KeepTTL    bool
}

// SetStringBatch is MSET (or MSETNX with nx).
func (s *Store) SetStringBatch(pairs []StringPair, nx bool) (bool, error) {
	return s.SetStringBatchOpts(pairs, BatchSetOptions{NX: nx})
}

// batchPlan is what SetStringBatchOpts works out before it writes.
type batchPlan struct {
	// items are the distinct keys in the order they are first named, each with
	// the last text given for it.
	items []batchItem
	// index finds the items by hash: a power of two of places, each one more
	// than the number of an item or 0, a taken one followed by the next.
	index []uint16
	// shards has a bit for each shard that has a key.
	shards [NumShards / 64]uint64
}

type batchItem struct {
	hash uint64
	key  string
	text []byte
	// slot is where the key is, nil when it is not there.
	slot **Entry
	// created and old are for the events: whether the key was new, or else the
	// type of what it held.
	created bool
	old     DataType
}

// maxPooledBatch is the largest plan kept for the next batch.
const maxPooledBatch = 1024

var batchPlans = sync.Pool{New: func() any { return new(batchPlan) }}

func (p *batchPlan) release() {
	if cap(p.items) > maxPooledBatch {
		return
	}
	clear(p.items)
	p.items, p.shards = p.items[:0], [NumShards / 64]uint64{}
	batchPlans.Put(p)
}

// gather takes in the pairs.
func (p *batchPlan) gather(pairs []StringPair) error {
	// An item's number has to fit in the index.
	const indexed = math.MaxUint16 - 1
	places := 0
	if len(pairs) > 8 && len(pairs) <= indexed {
		places = 1 << bits.Len(uint(2*len(pairs)-1))
		if cap(p.index) < places {
			p.index = make([]uint16, places)
		}
		p.index = p.index[:places]
		clear(p.index)
	}
	var large map[string]int
	if len(pairs) > indexed {
		large = make(map[string]int, len(pairs))
	}
	for _, pair := range pairs {
		if len(pair.Key) > MaxKeySize {
			return ErrKeyTooLarge
		}
		if CompactStringSize(len(pair.Data)) > MaxValueSize {
			return ErrValueTooLarge
		}
		hash := hashKey(pair.Key)
		at := -1
		switch {
		case large != nil:
			if i, ok := large[pair.Key]; ok {
				at = i
			} else {
				large[pair.Key] = len(p.items)
			}
		case places > 0:
			place := int(hash) & (places - 1)
			for ; p.index[place] != 0; place = (place + 1) & (places - 1) {
				if i := int(p.index[place]) - 1; p.items[i].hash == hash && p.items[i].key == pair.Key {
					at = i
					break
				}
			}
			if at < 0 {
				p.index[place] = uint16(len(p.items) + 1)
			}
		default:
			for i := range p.items {
				if p.items[i].hash == hash && p.items[i].key == pair.Key {
					at = i
					break
				}
			}
		}
		if at >= 0 {
			p.items[at].text = pair.Data
			continue
		}
		p.items = append(p.items, batchItem{hash: hash, key: pair.Key, text: pair.Data})
		shard := shardOf(hash)
		p.shards[shard/64] |= 1 << (shard % 64)
	}
	return nil
}

// lock takes the locks of the plan's shards, in ascending order like everyone.
func (p *batchPlan) lock(s *Store) {
	for i, w := range p.shards {
		for ; w != 0; w &= w - 1 {
			s.shards[i*64+bits.TrailingZeros64(w)].mu.Lock()
		}
	}
}

func (p *batchPlan) unlock(s *Store) {
	for i, w := range p.shards {
		for ; w != 0; w &= w - 1 {
			s.shards[i*64+bits.TrailingZeros64(w)].mu.Unlock()
		}
	}
}

// SetStringBatchOpts sets every pair at once, or none when a condition
// fails, which it reports as false.
func (s *Store) SetStringBatchOpts(pairs []StringPair, opts BatchSetOptions) (bool, error) {
	if len(pairs) == 0 {
		return false, nil
	}
	plan := batchPlans.Get().(*batchPlan)
	defer plan.release()
	if err := plan.gather(pairs); err != nil {
		return false, err
	}
	remaining := -1
	// overshoot: eviction met only blessed keys, so the write may take
	// memory up to 1.25 times the limit.
	overshoot := false
	for {
		plan.lock(s)
		newMem, oldMem := int64(0), int64(0)
		expired := ""
		for i := range plan.items {
			item := &plan.items[i]
			item.slot = s.shards[shardOf(item.hash)].data.slot(item.hash, item.key)
			live := false
			if item.slot != nil {
				previous := *item.slot
				if live = !previous.IsExpired(); !live && !s.passiveExpiry.Load() {
					expired = previous.Key()
					break
				}
				oldMem += previous.charged()
			}
			if (opts.NX && live) || (opts.XX && !live) {
				plan.unlock(s)
				return false, nil
			}
			size := entryMetadataSize(nil) + int64(len(item.key)) + 16 + CompactStringSize(len(item.text))
			if size > math.MaxInt64-newMem {
				plan.unlock(s)
				return false, ErrValueTooLarge
			}
			newMem += size
		}
		if expired != "" {
			plan.unlock(s)
			s.DeleteIfExpired(expired)
			continue
		}
		delta := newMem - oldMem
		reserved := s.memTracker != nil && !s.clock.loading.Load()
		if reserved && !s.memTracker.TryReserve(delta) && (!overshoot || !s.memTracker.TryReserveBlessed(delta)) {
			tooLarge := !s.memTracker.withinLimit(newMem)
			plan.unlock(s)
			if tooLarge || !s.evictor.evicts() {
				return false, ErrMemoryLimit
			}
			if !s.mayEvictAgain(&remaining) {
				return false, ErrMemoryLimit
			}
			if !s.evictor.evictOne(pairs[0].Key, false) {
				if !overshoot && s.evictor.BlessedBlocked() {
					overshoot = true
					continue
				}
				return false, ErrMemoryLimit
			}
			continue
		}
		actual := s.installBatch(plan, opts)
		if reserved {
			actual -= delta
		}
		s.trackMemory(actual)
		plan.unlock(s)
		if s.Notifying(NotifyString | NotifyNew | NotifyGeneric | NotifyOverwritten | NotifyTypeChanged) {
			s.notifyBatch(pairs, plan, opts)
		}
		waiters := s.keyNotifier.HasWaiters()
		for i := range plan.items {
			s.IncrementVersion(plan.items[i].key)
			if waiters {
				s.keyNotifier.NotifyKey(plan.items[i].key)
			}
		}
		return true, nil
	}
}

// installBatch writes the plan's items, whose slots were just looked up, and
// returns how much memory that took. The caller holds the locks.
func (s *Store) installBatch(plan *batchPlan, opts BatchSetOptions) int64 {
	actual, inserted, notifying := int64(0), false, s.Notifying(NotifyNew|NotifyOverwritten|NotifyTypeChanged)
	access := newAccess(nowUnix())
	for i := range plan.items {
		item := &plan.items[i]
		shard := s.shards[shardOf(item.hash)]
		if item.slot == nil {
			inserted = true
		} else if inserted {
			// A key that was added may have moved the others.
			item.slot = shard.data.slot(item.hash, item.key)
		}
		var entry *Entry
		if len(item.key) <= inlineKeyMax && len(item.text) <= inlineTextMax {
			entry = newEntryText(item.key, item.text, StringEncAuto)
		} else {
			entry = newEntryHolding(item.key, NewCompactString(item.text, StringEncAuto))
		}
		entry.setAccess(access)
		item.created = true
		if item.slot != nil {
			if previous := *item.slot; !previous.IsExpired() {
				item.created = false
				if notifying {
					item.old = previous.Value().Type()
				}
				entry.inheritAccess(previous)
				if opts.KeepTTL {
					entry.ExpiresAt.Store(previous.ExpiresAt.Load())
				}
			}
		}
		if opts.ExpireAtMS != 0 {
			entry.ExpiresAt.Store(opts.ExpireAtMS)
		}
		change, previous := shard.installAt(item.hash, item.slot, item.key, entry, false)
		actual += change
		if previous != nil {
			if tags := previous.TagList(); len(tags) > 0 {
				s.tagIndex.RemoveKey(item.key, tags)
			}
		}
	}
	return actual
}

// notifyBatch publishes the events of a batch that was written. Each pair is
// a write of its own: a key named twice is new the first time and overwritten
// the second.
func (s *Store) notifyBatch(pairs []StringPair, plan *batchPlan, opts BatchSetOptions) {
	items := make(map[string]*batchItem, len(plan.items))
	for i := range plan.items {
		items[plan.items[i].key] = &plan.items[i]
	}
	for _, pair := range pairs {
		if item := items[pair.Key]; item.created {
			s.notifyNew(pair.Key)
			item.created, item.old = false, DataTypeString
		} else {
			s.NotifyOverwrite(pair.Key, item.old, DataTypeString)
			item.old = DataTypeString
		}
		// MSETEX reports each key's expiry before its set.
		if opts.ExpireAtMS != 0 {
			s.Notify(NotifyGeneric, "expire", pair.Key)
		}
		s.Notify(NotifyString, "set", pair.Key)
	}
}
