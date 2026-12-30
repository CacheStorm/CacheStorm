package search

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/cachestorm/cachestorm/internal/store"
)

// docCache holds an index's documents read from one store, so a query reads
// only the keys written since the last one. Writes mark keys dirty; a
// wholesale change of the store (its generation) rebuilds the cache, and a
// document whose key changed in any other way is caught when a query
// returns it (Fresh).
type docCache struct {
	// mu is held shared by the queries, which change nothing here, and alone
	// to bring the cache up to date.
	mu         sync.RWMutex
	generation uint64
	docs       map[string]*Document
	// dirty has its own lock, taken last: Touch is called from store hooks
	// that hold a shard lock, while a query holds mu and reads the store.
	dirtyMu sync.Mutex
	built   bool
	// catching is set while catchUp runs.
	catching bool
	// overflowed marks a rebuild that too many writes asked for: they
	// counted their documents' failures, so it counts none.
	overflowed bool
	// dirty holds the keys written since the last query, each with the
	// sequence number of its last write, which makes its document id.
	dirty map[string]int64
	seq   int64
	// condLost are the conditional writes (condID) a later write took the
	// place of before the next query, by key and sequence number: whether
	// they took an id turns on whether the key was indexed.
	condLost []condWrite
	// skipped counts the writes that indexed nothing (a document that
	// fails to index, a deleted key): RediSearch gives them no id, so
	// the writes after them take ids that many lower. A write overwritten
	// before the next query still counts as indexed, as RediSearch indexes
	// every write.
	skipped int64
	// renames are the keys renamed since the last query, in order, whose
	// documents move to their new names with their ids.
	renames [][2]string
	// heirs are, during a sync, the names the renames gave and took.
	heirs map[string]heir
	// maxDocID is RediSearch's last document id, deleted documents'
	// included, as of the last sync.
	maxDocID int64
	// minID is the lowest document id the last rebuild gave.
	minID int64
	stats *Stats
	// The postings: documents by index term, and by tag value of each TAG
	// field (by schema position). A document frequency is a posting's
	// length.
	terms map[string]*termPostings
	list  termList
	tags  map[int]map[string]postings
	// all are the documents by id.
	all postings
	// table has the documents' properties in columns.
	table table
	// emptied are terms that lost their last document during a sync. They
	// go at its end, unless a document has them again.
	emptied []*termPostings
	// values are the NUMERIC and GEO fields' numbers, by schema position.
	values map[int]*valueIndex
	// blocks are those of the terms and the TAG values, for FT.INFO.
	blocks blockCount
	// suffix holds the terms RediSearch's suffix trie does: every term a
	// document has had in a TEXT field WITHSUFFIXTRIE, but stems.
	suffix *suffixIndex
	// bytes estimates the memory the cache holds, for INFO search.
	bytes atomic.Int64
}

// heir is what a name holds after the renames: the document that had the id,
// or, without had, none the index knows.
type heir struct {
	id  int64
	had bool
}

func (c *docCache) reset() {
	c.bytes.Store(0)
	c.docs = make(map[string]*Document)
	c.terms = make(map[string]*termPostings)
	c.list = termList{}
	c.all = nil
	c.table = table{}
	c.emptied = nil
	c.values = make(map[int]*valueIndex)
	c.blocks = blockCount{tags: make(map[tagKey]blockList), left: make(map[string]blockList)}
	c.tags = make(map[int]map[string]postings)
	c.suffix = newSuffixIndex()
	c.stats = &Stats{}
}

func addPosting(m map[string]postings, k string, d *Document) { m[k] = m[k].add(d) }

func dropPosting(m map[string]postings, k string, d *Document) {
	if left := m[k].remove(d); len(left) > 0 {
		m[k] = left
	} else {
		delete(m, k)
	}
}

// index adds (add) or removes a document and its postings.
func (c *docCache) index(idx *Index, d *Document, add bool) {
	if add {
		c.docs[d.Key] = d
		at := len(c.all)
		if at > 0 && c.all[at-1].id > d.id {
			at = c.all.from(d.id)
		}
		c.all = slices.Insert(c.all, at, d)
		c.table.add(d, at)
		c.stats.add(d, 1)
		c.bytes.Add(d.size())
		countIndexingOps(idx, d)
	} else {
		delete(c.docs, d.Key)
		c.stats.add(d, -1)
		c.bytes.Add(-d.size())
		d.gone = true
		for i := range d.terms.list {
			p := c.list.at(d.terms.list[i].in)
			if p.drop(); p.live == 0 {
				c.emptied = append(c.emptied, p)
			}
		}
		if d.unfiled {
			return
		}
		if at := c.all.place(d); at >= 0 {
			c.all = slices.Delete(c.all, at, at+1)
			c.table.remove(d)
			c.table.order = slices.Delete(c.table.order, at, at+1)
		}
	}
	if add {
		for i, w := range d.terms.read {
			var p *termPostings
			if in := d.terms.list[i].in; in != 0 {
				p = c.list.at(in)
			} else {
				p = c.terms[w.text]
			}
			if p == nil {
				p = &termPostings{text: w.text, blocks: c.blocks.left[w.text]}
				delete(c.blocks.left, w.text)
				c.terms[w.text] = p
				c.list.add(p)
			}
			p.add(d, i, w.freq)
		}
		d.terms.read = nil
		c.addSuffixTerms(idx, d)
	}
	for i := range idx.Fields {
		if nums := filedValues(&idx.Fields[i], d.field(i).nums); len(nums) > 0 {
			x := c.values[i]
			if x == nil {
				x = &valueIndex{}
				c.values[i] = x
			}
			if add {
				x.add(d, nums)
			} else {
				x.remove(d, nums)
			}
		}
		if idx.Fields[i].Type != FieldTag {
			continue
		}
		m := c.tags[i]
		if m == nil {
			m = make(map[string]postings)
			c.tags[i] = m
		}
		seen := make(map[string]bool)
		for _, t := range d.field(i).strs {
			if seen[t] {
				continue
			}
			seen[t] = true
			if add {
				addPosting(m, t, d)
			} else {
				dropPosting(m, t, d)
			}
		}
	}
}

// forgetTerms drops the terms no document has any more.
func (c *docCache) forgetTerms() {
	for _, p := range c.emptied {
		if p.live == 0 && c.terms[p.text] == p {
			delete(c.terms, p.text)
			c.list.drop(p)
			if len(p.blocks) > 0 {
				c.blocks.left[p.text] = p.blocks
			}
		}
	}
	c.emptied = nil
}

// unfileMany is how many documents are taken out of the lists together.
const unfileMany = 8

// unfile takes the documents the keys hold out of the lists of values and of
// all documents, when they are many: a list closes up once for all of them.
// index then takes them out of the others.
func (c *docCache) unfile(idx *Index, jobs []reading) {
	var old []*Document
	for i := range jobs {
		if d := c.docs[jobs[i].key]; d != nil {
			old = append(old, d)
		}
	}
	if len(old) < unfileMany {
		return
	}
	slices.SortFunc(old, func(a, b *Document) int { return cmp.Compare(a.id, b.id) })
	places := make([]uint32, 0, len(old))
	for _, d := range old {
		d.unfiled = true
		if at := c.all.place(d); at >= 0 {
			places = append(places, uint32(at))
			c.table.remove(d)
		}
	}
	slices.Sort(places)
	c.all, c.table.order = without(c.all, places), without(c.table.order, places)
	for i := range idx.Fields {
		if nums := &idx.Fields[i]; nums.Type != FieldTag {
			for _, d := range old {
				if x := c.values[i]; x != nil {
					x.remove(d, filedValues(nums, d.field(i).nums))
				}
			}
			continue
		}
		m := c.tags[i]
		tags := make(map[string][]uint32)
		for _, d := range old {
			for _, t := range d.field(i).strs {
				at := m[t].place(d)
				if list := tags[t]; at >= 0 && (len(list) == 0 || list[len(list)-1] != uint32(at)) {
					tags[t] = append(list, uint32(at))
				}
			}
		}
		for t, places := range tags {
			slices.Sort(places)
			if left := without(m[t], places); len(left) > 0 {
				m[t] = left
			} else {
				delete(m, t)
			}
		}
	}
}

// addSuffixTerms files d's terms of TEXT fields WITHSUFFIXTRIE in the
// suffix trie, in the order RediSearch 8.12's forward index iterates them:
// as the document first gave them (8.2 read them from a hash table).
func (c *docCache) addSuffixTerms(idx *Index, d *Document) {
	mask := idx.suffixMask()
	if mask == 0 {
		return
	}
	for i := range d.terms.list {
		term := c.list.at(d.terms.list[i].in).text
		if d.terms.list[i].mask&mask == 0 || term == "" || term[0] == '+' || term[0] == '<' || term[0] == '~' || c.suffix.has(term) {
			continue
		}
		c.suffix.add(term)
	}
}

// cacheSet holds an index's caches by store. The stores are held weakly:
// a store nothing else uses (a replica's discarded copy, a test's) takes
// its cache with it.
type cacheSet struct {
	mu     sync.Mutex
	caches map[weak.Pointer[store.Store]]*docCache
	// latest is the index as FT.ALTER left it, nil before the first one. Its
	// schema is what documents are read by, also for a query that began with
	// an older one.
	latest atomic.Pointer[Index]
}

// lookup returns st's cache, creating it when create is set.
func (idx *Index) lookup(st *store.Store, create bool) *docCache {
	idx.cacheSet.mu.Lock()
	defer idx.cacheSet.mu.Unlock()
	if idx.cacheSet.caches == nil {
		if !create {
			return nil
		}
		idx.cacheSet.caches = make(map[weak.Pointer[store.Store]]*docCache)
	}
	key := weak.Make(st)
	c := idx.cacheSet.caches[key]
	if c == nil && create {
		for k := range idx.cacheSet.caches {
			if k.Value() == nil {
				delete(idx.cacheSet.caches, k)
			}
		}
		c = &docCache{dirty: make(map[string]int64)}
		c.reset()
		idx.cacheSet.caches[key] = c
	}
	return c
}

func (idx *Index) cache(st *store.Store) *docCache { return idx.lookup(st, true) }

// rebuildAll makes every cache read its store again on its next query.
func (cs *cacheSet) rebuildAll() {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, c := range cs.caches {
		c.dirtyMu.Lock()
		c.built = false
		c.dirtyMu.Unlock()
	}
}

// maxDirty bounds the keys marked between two queries: past it the cache
// is rebuilt on the next query instead of growing without limit.
const maxDirty = 1 << 16

// Touch marks key as written in st. It creates nothing: a store no
// command of the index has read yet has no cache to keep current.
func (idx *Index) Touch(st *store.Store, key string) {
	if !idx.Covers(key) {
		return
	}
	c := idx.lookup(st, false)
	if c == nil {
		return
	}
	c.dirtyMu.Lock()
	if len(c.dirty) >= maxDirty {
		c.built = false
		c.overflowed = true
		clear(c.dirty)
		c.condLost = nil
	} else {
		if old := c.dirty[key]; old > 0 && old&condID != 0 {
			c.condLost = append(c.condLost, condWrite{key, dirtySeq(old)})
		}
		c.seq++
		c.dirty[key] = c.seq
	}
	behind := c.behind()
	c.dirtyMu.Unlock()
	if behind {
		go idx.catchUp(c, st)
	}
}

// keepID marks a dirty key written by a command RediSearch does not
// reindex it for: its document keeps its id.
const keepID = -1

// condID marks, in a dirty key's sequence number, a hash write RediSearch
// 8.12 reindexes the key for only when it holds no document of it yet: a
// write that changed no field the index reads, or only fields it updates
// in place (SCORE_FIELD, PAYLOAD_FIELD, VECTOR). An indexed document keeps
// its id and the write takes none.
const condID int64 = 1 << 62

type condWrite struct {
	key string
	seq int64
}

// dirtySeq is a dirty key's sequence number without its marks.
func dirtySeq(v int64) int64 {
	if v > 0 {
		return v &^ condID
	}
	return v
}

// TouchCond marks key written by a hash write RediSearch 8.12 reindexes
// only a key it holds no document of for (condID).
func (idx *Index) TouchCond(st *store.Store, key string) {
	if !idx.Covers(key) {
		return
	}
	c := idx.lookup(st, false)
	if c == nil {
		return
	}
	c.dirtyMu.Lock()
	defer c.dirtyMu.Unlock()
	switch old, ok := c.dirty[key]; {
	case ok && old > 0:
		// The key is reindexed for an earlier write, after which RediSearch
		// holds its document.
	case len(c.dirty) >= maxDirty:
		c.built = false
		c.overflowed = true
		clear(c.dirty)
		c.condLost = nil
	case !c.built:
		// A rebuild cannot tell what the index held: the write reindexes.
		c.seq++
		c.dirty[key] = c.seq
	default:
		c.seq++
		c.dirty[key] = c.seq | condID
	}
	if c.behind() {
		go idx.catchUp(c, st)
	}
}

// TouchKept marks key changed in st by a command RediSearch does not
// reindex it for (an expiry, a rename): the document is read again but
// keeps its id, as RediSearch only updates its entry.
func (idx *Index) TouchKept(st *store.Store, key string) {
	if !idx.Covers(key) {
		return
	}
	c := idx.lookup(st, false)
	if c == nil {
		return
	}
	c.dirtyMu.Lock()
	if _, ok := c.dirty[key]; !ok {
		if len(c.dirty) >= maxDirty {
			c.built = false
			c.overflowed = true
			clear(c.dirty)
			c.condLost = nil
		} else {
			c.dirty[key] = keepID
		}
	}
	c.dirtyMu.Unlock()
}

// TouchRenamed marks key from renamed to: RediSearch moves the document
// to its new name, keeping its id (a write the old name had since the
// last query becomes the new name's).
func (idx *Index) TouchRenamed(st *store.Store, from, to string) {
	c := idx.lookup(st, false)
	if c == nil {
		return
	}
	if !idx.Covers(to) {
		idx.TouchKept(st, from)
		return
	}
	if !idx.Covers(from) {
		// A key the index did not hold arrives: it is indexed anew.
		idx.Touch(st, to)
		return
	}
	c.dirtyMu.Lock()
	defer c.dirtyMu.Unlock()
	if len(c.dirty) >= maxDirty {
		c.built = false
		c.overflowed = true
		clear(c.dirty)
		c.condLost = nil
		return
	}
	if seq := c.dirty[from]; seq > 0 {
		// A conditional write before the rename counts as one that
		// reindexed.
		c.dirty[to] = dirtySeq(seq)
	} else {
		c.dirty[to] = keepID
		c.renames = append(c.renames, [2]string{from, to})
	}
	c.dirty[from] = keepID
}

// Open makes the index keep track of st from now on, indexing what it
// holds: FT.CREATE calls it, so documents written later are numbered in
// the order they are written.
// OpenEmpty is Open for FT.CREATE ... SKIPINITIALSCAN: the index starts
// with no documents, and only keys written from now on enter it. A rebuild
// (after a restart, a load or FLUSHALL) reads every key, as RediSearch
// indexes every key it loads.
func (idx *Index) OpenEmpty(st *store.Store) {
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dirtyMu.Lock()
	c.built = true
	c.dirty = make(map[string]int64)
	c.dirtyMu.Unlock()
	c.reset()
	c.stats.score = float64(float32(idx.Score))
	c.generation = st.Generation()
}

// reading returns st's cache, up to date with the writes made before the call,
// for a query to read until it calls done.
func (idx *Index) reading(st *store.Store) (c *docCache, done func()) {
	c = idx.cache(st)
	c.mu.RLock()
	if c.current(st) {
		return c, c.mu.RUnlock
	}
	c.mu.RUnlock()
	c.sync(idx, st)
	// What another query brings in before the lock is held again is newer yet.
	c.mu.RLock()
	return c, c.mu.RUnlock
}

// current reports whether nothing was written since the last sync.
func (c *docCache) current(st *store.Store) bool {
	c.dirtyMu.Lock()
	defer c.dirtyMu.Unlock()
	return c.built && !c.overflowed && len(c.dirty) == 0 && len(c.renames) == 0 && len(c.condLost) == 0 && c.generation == st.Generation()
}

func (idx *Index) Open(st *store.Store) {
	_, done := idx.reading(st)
	done()
}

// Documents returns the index's documents in st, in document id order,
// and their corpus statistics. The caller must not change them.
func (idx *Index) Documents(st *store.Store) ([]*Document, *Stats) {
	c, done := idx.reading(st)
	defer done()
	docs := make([]*Document, 0, len(c.docs))
	for _, d := range c.docs {
		docs = append(docs, d)
	}
	SortByID(docs)
	stats := *c.stats
	return docs, &stats
}

// SortByID orders documents by id.
func SortByID(docs []*Document) {
	sort.Slice(docs, func(i, j int) bool { return docs[i].id < docs[j].id })
}

// Before reports whether a was indexed before b.
func (d *Document) Before(b *Document) bool { return d.id < b.id }

// sync brings the cache up to date with st. One that breaks off leaves the
// cache to be read anew.
func (c *docCache) sync(idx *Index, st *store.Store) {
	c.mu.Lock()
	defer c.mu.Unlock()
	whole := false
	defer func() {
		if !whole {
			c.dirtyMu.Lock()
			c.built = false
			c.dirtyMu.Unlock()
		}
	}()
	c.syncLocked(idx, st)
	whole = true
}

// syncLocked brings the cache up to date with st.
func (c *docCache) syncLocked(idx *Index, st *store.Store) {
	if latest := idx.cacheSet.latest.Load(); latest != nil {
		idx = latest
	}
	c.dirtyMu.Lock()
	built := c.built
	dirty := c.dirty
	renames := c.renames
	c.renames = nil
	lost := c.condLost
	c.condLost = nil
	// A rebuild RediSearch would run (FT.CREATE's scan, a load, FT.ALTER)
	// counts the documents that fail.
	count := !c.overflowed
	c.overflowed = false
	c.dirty = make(map[string]int64)
	c.built = true
	c.dirtyMu.Unlock()
	c.stats.score = float64(float32(idx.Score))
	if gen := st.Generation(); !built || c.generation != gen {
		// A rebuild numbers the documents written since the last query
		// by their writes, after the others.
		c.reset()
		c.stats.score = float64(float32(idx.Score))
		var all, rest, written []*Document
		var jobs []reading
		st.ForEachLive(func(key string, entry *store.Entry) error { //nolint:errcheck // the callback never fails
			if idx.Covers(key) {
				if entry.Cold() {
					var ok bool
					if entry, ok = st.Peek(key); !ok {
						return nil
					}
				}
				jobs = append(jobs, reading{key: strings.Clone(key), entry: entry})
			}
			return nil
		})
		c.readAll(idx, jobs)
		for i := range jobs {
			j := &jobs[i]
			if count {
				idx.countLoad(j.key, j.fail)
			}
			if j.doc == nil {
				continue
			}
			all = append(all, j.doc)
			if dirty[j.key] > 0 {
				written = append(written, j.doc)
			} else {
				rest = append(rest, j.doc)
			}
		}
		sort.Slice(rest, func(i, j int) bool { return rest[i].Key < rest[j].Key })
		for i, d := range rest {
			d.id = int64(i - len(rest))
		}
		loaded := make(map[string]*Document, len(written))
		for _, d := range written {
			loaded[d.Key] = d
		}
		for _, key := range c.bySeq(dirty) {
			switch d := loaded[key]; {
			case d != nil:
				d.id = dirtySeq(dirty[key]) - c.skipped
			case dirty[key] > 0:
				c.skipped++
			}
		}
		slices.SortFunc(all, func(a, b *Document) int { return cmp.Compare(a.id, b.id) })
		for _, d := range all {
			c.index(idx, d, true)
			c.addBlocks(idx, d)
		}
		c.minID = int64(-len(rest))
		c.generation = gen
		c.noteMaxDocID()
		return
	}
	// A renamed document takes the id it had under its old name, which holds
	// it no more.
	c.heirs = make(map[string]heir, 2*len(renames))
	for _, r := range renames {
		h, moved := c.heirs[r[0]]
		if d := c.docs[r[0]]; d != nil && !moved {
			h = heir{d.id, true}
		}
		c.heirs[r[0]] = heir{}
		c.heirs[r[1]] = h
	}
	// A conditional write a later one took the place of took an id only
	// when the key held no document then: as the later write comes after
	// it, the documents still are as they were.
	slices.SortFunc(lost, func(a, b condWrite) int { return cmp.Compare(a.seq, b.seq) })
	settle := func(upTo int64) {
		for len(lost) > 0 && lost[0].seq < upTo {
			if _, had := c.docs[lost[0].key]; had {
				c.skipped++
			}
			lost = lost[1:]
		}
	}
	jobs := make([]reading, 0, len(dirty))
	for _, key := range c.bySeq(dirty) {
		entry, _ := st.Peek(key)
		jobs = append(jobs, reading{key: strings.Clone(key), entry: entry})
	}
	c.readAll(idx, jobs)
	c.unfile(idx, jobs)
	var unnumbered []reading
	for i := range jobs {
		key, seq := jobs[i].key, dirty[jobs[i].key]
		if _, had := c.before(key); seq == keepID && !had && jobs[i].doc != nil {
			unnumbered = append(unnumbered, jobs[i])
			continue
		}
		settle(dirtySeq(seq))
		c.refreshLocked(idx, key, seq, jobs[i].doc)
	}
	settle(math.MaxInt64)
	// These take the next ids, which follow from how many writes before them
	// indexed nothing.
	for i := range unnumbered {
		c.refreshLocked(idx, unnumbered[i].key, 0, unnumbered[i].doc)
	}
	c.heirs = nil
	c.forgetTerms()
	c.noteMaxDocID()
}

// noteMaxDocID records the last document id given: the rebuilt documents
// and the writes since, less those that indexed nothing.
func (c *docCache) noteMaxDocID() {
	c.dirtyMu.Lock()
	given := c.seq - c.skipped
	c.dirtyMu.Unlock()
	c.maxDocID = -c.minID + max(given, 0)
}

// bySeq orders the dirty keys by their last writes.
func (c *docCache) bySeq(dirty map[string]int64) []string {
	keys := make([]string, 0, len(dirty))
	for key := range dirty {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return dirtySeq(dirty[keys[i]]) < dirtySeq(dirty[keys[j]]) })
	return keys
}

// before returns the id of the document a key held before the writes a sync
// brings in, but for the renames, if the index knows one.
func (c *docCache) before(key string) (id int64, had bool) {
	if h, moved := c.heirs[key]; moved {
		return h.id, h.had
	}
	if d := c.docs[key]; d != nil {
		return d.id, true
	}
	return 0, false
}

// refreshLocked puts doc, the document key holds now or nil without one, in the
// place of the one it held. The document takes its id from seq,
// the sequence number of the key's last write (the next one when seq is
// 0), less the writes before it that indexed nothing; a key that is gone
// or fails to index takes none and lowers the ids after it, as RediSearch
// numbers only what it indexes. (A gap changes how its iterators meet the
// documents.)
func (c *docCache) refreshLocked(idx *Index, key string, seq int64, doc *Document) *Document {
	old, had := c.docs[key]
	id, held := c.before(key)
	if seq > 0 && seq&condID != 0 {
		// RediSearch left an indexed document as it was: the write took
		// no id.
		if held {
			c.skipped++
			seq = keepID
		} else {
			seq = dirtySeq(seq)
		}
	}
	if had {
		c.index(idx, old, false)
	}
	ok := doc != nil
	switch {
	case seq == keepID && ok && held:
		// Not reindexed: the document keeps its id.
		doc.id = id
		c.index(idx, doc, true)
		return doc
	case seq == keepID && !ok:
		return nil
	case seq == keepID || seq == 0:
		c.dirtyMu.Lock()
		c.seq++
		seq = c.seq
		c.dirtyMu.Unlock()
	}
	if !ok {
		c.skipped++
		if had {
			c.removeBlocks(idx, old)
		}
		return nil
	}
	doc.id = seq - c.skipped
	c.index(idx, doc, true)
	// The new values go in before the garbage collector, run after the
	// write, takes the old ones out.
	c.addBlocks(idx, doc)
	if had {
		c.removeBlocks(idx, old)
	}
	return doc
}

// filedValues are the numbers a field files: a NUMERIC field's own, a GEO
// field's points as the numbers of their cells.
func filedValues(f *Field, nums []float64) []float64 {
	switch {
	case f.NoIndex:
		return nil
	case f.Type == FieldNumeric:
		return nums
	case f.Type == FieldGeo:
		return geoValues(nums)
	}
	return nil
}

// Fresh returns doc as its key holds it now: doc itself when the key is
// unchanged, a reloaded document when it changed, nil when it is gone.
func (idx *Index) Fresh(st *store.Store, doc *Document) *Document {
	entry, ok := st.Peek(doc.Key)
	if ok && entry == doc.entry && entry.Value() == doc.value && !hasFieldTTLs(entry.Value()) {
		return doc
	}
	c := idx.cache(st)
	c.sync(idx, st)
	c.mu.Lock()
	defer c.mu.Unlock()
	var now *Document
	if entry, ok = st.Peek(doc.Key); ok {
		if d := c.docs[doc.Key]; d != nil && entry == d.entry && entry.Value() == d.value && !hasFieldTTLs(entry.Value()) {
			return d
		}
		now, _ = idx.Load(doc.Key, entry, false)
	}
	now = c.refreshLocked(idx, doc.Key, 0, now)
	c.forgetTerms()
	return now
}

func hasFieldTTLs(v store.Value) bool {
	h, ok := v.(*store.HashValue)
	return ok && h.HasFieldTTLs()
}

// Hit is a document a query matched, its score, and the fields a vector
// query yields for it (a distance, by name).
type Hit struct {
	Doc      *Document
	Score    float64
	Distance float64
	Yields   [][2]string
	// Terms are the query terms the document matched, when asked for.
	Terms []string
	// Explain is the explanation of Score, with EXPLAINSCORE.
	Explain *ScoreExplain
}

// Search runs a query over the index's documents in st and scores those it
// matches, in the order of their ids. A KNN query keeps the k documents
// nearest its vector among those its filter matches.
func (idx *Index) Search(st *store.Store, n Node, opts QueryOptions) ([]Hit, error) {
	hits, _, err := idx.search(st, n, opts, -1, nil)
	return hits, err
}

// Best runs a query as Search does and returns the keep hits with the highest
// scores, the best first and the one indexed first among equals, and how many
// hits there are.
func (idx *Index) Best(st *store.Store, n Node, opts QueryOptions, keep int) (hits []Hit, total int, err error) {
	return idx.search(st, n, opts, max(keep, 0), nil)
}

// Matches returns only the documents Search finds, which takes no scoring.
func (idx *Index) Matches(st *store.Store, n Node, opts QueryOptions) ([]*Document, error) {
	var docs []*Document
	hits, _, err := idx.search(st, n, opts, -1, &docs)
	for i := range hits {
		docs = append(docs, hits[i].Doc)
	}
	return docs, err
}

// search is Best, or Search with a negative keep. With docs it may put the
// documents there in place of the hits.
func (idx *Index) search(st *store.Store, n Node, opts QueryOptions, keep int, docs *[]*Document) ([]Hit, int, error) {
	if err := idx.prepareShapes(n); err != nil {
		return nil, 0, err
	}
	if n == nil {
		return nil, 0, nil
	}
	qs := make(map[*qnode][]float64)
	if err := idx.checkVectors(st, n, opts, qs); err != nil {
		return nil, 0, err
	}
	c, done := idx.reading(st)
	defer done()
	root := n
	var knn *qnode
	if n.typ == qVector && n.knn {
		knn, root = n, nil
		if len(n.children) > 0 {
			root = n.children[0]
		}
	}
	if err := c.fillTerms(idx, root); err != nil {
		return nil, 0, err
	}
	var hits []Hit
	if root == nil {
		hits = make([]Hit, len(c.all))
		for i, d := range c.all {
			hits[i].Doc = d
		}
	} else {
		e := newScoreEngine(idx, c, qs)
		e.noTagScore = opts.NoTagScore
		if knn == nil && keep >= 0 {
			if best, total, ok := e.best(root, opts, keep); ok {
				return best, total, nil
			}
		}
		if knn == nil && docs != nil {
			*docs = e.documents(root)
			return nil, len(*docs), nil
		}
		hits = e.hits(root, opts)
	}
	if knn != nil {
		hits = idx.knn(knn, qs[knn], hits)
		if root == nil {
			newScoreEngine(idx, c, nil).rateNearest(hits, opts)
		}
	}
	total := len(hits)
	if keep >= 0 {
		sortBest(hits)
		hits = hits[:min(keep, total)]
	}
	return hits, total, nil
}

// sortBest puts the best hits first. As RediSearch compares them, scores
// neither below nor above each other, NaNs among them, tie and go by document
// id.
func sortBest(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if a, b := hits[i].Score, hits[j].Score; a > b || a < b {
			return a > b
		}
		return hits[i].Doc.id < hits[j].Doc.id
	})
}

func (e *scoreEngine) takePayload(opts QueryOptions) {
	if opts.Extra != nil && opts.Extra.Payload != nil {
		e.payload, e.hasPayload = *opts.Extra.Payload, true
	}
}

// hit is the document w found, scored.
func (e *scoreEngine) hit(w walker, d *Document, scorer string, opts QueryOptions) Hit {
	found := w.match()
	s := e.score(scorer, found, d, opts.ExplainScore)
	h := Hit{Doc: d, Score: s.score, Explain: s.explain}
	e.describe(&h, found, opts)
	return h
}

// describe adds what the query asks to know of a match besides its score.
func (e *scoreEngine) describe(h *Hit, found *match, opts QueryOptions) {
	if opts.MatchedTerms {
		h.Terms = found.terms(nil)
	}
	if len(e.vectors) > 0 {
		h.Yields = e.rangeYields(found, h.Doc, nil)
	}
}

// hits are the documents a query matches, scored.
func (e *scoreEngine) hits(root *qnode, opts QueryOptions) []Hit {
	w := e.whole(root)
	if w == nil {
		return nil
	}
	e.takePayload(opts)
	scorer := scorerOf(opts)
	hits := make([]Hit, 0, min(w.size(), len(e.c.all)))
	for d := w.seek(firstID); d != nil; d = w.seek(d.id + 1) {
		hits = append(hits, e.hit(w, d, scorer, opts))
	}
	normalizeScores(scorer, hits)
	return hits
}

// documents are those a query matches.
func (e *scoreEngine) documents(root *qnode) []*Document {
	w := e.whole(root)
	if w == nil {
		return nil
	}
	docs := make([]*Document, 0, min(w.size(), len(e.c.all)))
	for d := w.seek(firstID); d != nil; d = w.seek(d.id + 1) {
		docs = append(docs, d)
	}
	return docs
}

// best are the keep best of the documents a query matches, the best first, and
// how many it matches. It leaves two cases to hits, with ok false: a score that
// is not a number has no place in an order, and BM25STD.NORM's depend on the
// best one, which can round scores to equals.
func (e *scoreEngine) best(root *qnode, opts QueryOptions, keep int) (hits []Hit, total int, ok bool) {
	scorer := scorerOf(opts)
	if scorer == scorerBM25Norm {
		return nil, 0, false
	}
	w := e.whole(root)
	if w == nil {
		return nil, 0, true
	}
	e.takePayload(opts)
	// ranked is a kept document's score and the place of its hit in kept,
	// which only those are given.
	type ranked struct {
		score float64
		id    int64
		at    int
	}
	top := extremes[ranked]{cmp: func(a, b ranked) int {
		if a.score != b.score {
			if a.score < b.score {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.id, a.id)
	}}
	var kept []Hit
	for d := w.seek(firstID); d != nil; d = w.seek(d.id + 1) {
		total++
		if keep == 0 {
			continue
		}
		found := w.match()
		h := Hit{Doc: d}
		s := e.score(scorer, found, d, opts.ExplainScore)
		h.Score, h.Explain = s.score, s.explain
		if scorer == scorerBM25Tanh {
			one := []Hit{h}
			normalizeScores(scorer, one)
			h = one[0]
		}
		if math.IsNaN(h.Score) {
			return nil, 0, false
		}
		item := ranked{h.Score, d.id, len(kept)}
		if len(kept) == keep {
			// The documents come by id, so a tie goes to the one that is there.
			if h.Score <= top.items[0].score {
				continue
			}
			item.at = top.items[0].at
			top.replaceLeast(item)
		} else {
			kept = append(kept, Hit{})
			top.push(item)
		}
		e.describe(&h, found, opts)
		kept[item.at] = h
	}
	hits = make([]Hit, 0, len(kept))
	for len(top.items) > 0 {
		hits = append(hits, kept[top.popGreatest().at])
	}
	return hits, total, true
}

// rateNearest scores the nearest documents of a query without any filter,
// which have matched no word: only their own scores tell.
func (e *scoreEngine) rateNearest(hits []Hit, opts QueryOptions) {
	e.takePayload(opts)
	scorer := scorerOf(opts)
	nothing := match{kind: matchValue, weight: 1}
	for i := range hits {
		s := e.score(scorer, &nothing, hits[i].Doc, opts.ExplainScore)
		hits[i].Score, hits[i].Explain = s.score, s.explain
	}
	normalizeScores(scorer, hits)
}

// FindsNearest reports whether a query is one for the nearest vectors.
func FindsNearest(n Node) bool { return n != nil && n.typ == qVector && n.knn }

// reach finds what a NUMERIC or GEO filter's numbers are in f's index. A
// circle's are those of the boxes that cover it, so some may be outside it.
func (c *docCache) reach(f *Field, n *qnode) valueSpan {
	var span valueSpan
	x := c.values[f.pos]
	switch {
	case n.typ == qNumeric && f.Type == FieldNumeric:
		x.find(n.numRange(), &span)
	case n.typ == qGeo && f.Type == FieldGeo && geoOnGrid(n.lon, n.lat) && n.radius >= 0:
		for _, box := range geoBoxes(store.GeoPoint{Lon: n.lon, Lat: n.lat}, n.radius*geoMeters[n.unit]) {
			x.find(numRange{lo: box[0], hi: box[1], hiOpen: true}, &span)
		}
	}
	return span
}

// Content returns the key's document as it is now, with its content for a
// reply; nil when the key is gone.
func (idx *Index) Content(st *store.Store, key string) *Document {
	entry, ok := st.Peek(key)
	if !ok {
		return nil
	}
	doc, ok := idx.Load(key, entry, true)
	if !ok {
		return nil
	}
	return doc
}

// Summary returns the number of documents, distinct terms and term
// postings of the index in st, for FT.INFO.
func (idx *Index) Summary(st *store.Store) (docs, terms, records int) {
	c, done := idx.reading(st)
	defer done()
	for _, list := range c.terms {
		records += list.live
	}
	return len(c.docs), len(c.terms), records
}

// indexUsage is what FT.INFO reports of an index's use.
type indexUsage struct {
	uses     atomic.Int64
	admin    atomic.Int64
	dialects atomic.Uint32
}

// IndexInfo is what FT.INFO reports of an index's contents and use.
type IndexInfo struct {
	Docs, Terms int
	// MaxDocID is the highest document id given, deleted ones included.
	MaxDocID int64
	// Blocks counts the inverted indexes' blocks: the terms', the tag
	// values' and the runs NUMERIC and GEO fields' numbers are cut into.
	Blocks                  int
	TextRecords, TagRecords int
	TagValues               int
	// NumericRecords are the values NUMERIC and GEO fields index (a
	// document's each), NumericFields the fields that hold any.
	NumericRecords, NumericFields int
	// Vectors counts, by schema position, the documents holding a vector.
	Vectors        map[int]int
	Bytes          int64
	Uses, AdminOps int64
	// Dialects has bit d-1 set when a query used dialect d.
	Dialects uint32
}

// Info returns idx's figures in st.
func (idx *Index) Info(st *store.Store) IndexInfo {
	c, done := idx.reading(st)
	defer done()
	in := IndexInfo{Docs: len(c.docs), Terms: len(c.terms), Bytes: c.bytes.Load() + c.table.bytes.Load(), MaxDocID: c.maxDocID}
	for _, list := range c.terms {
		in.TextRecords += list.live
	}
	in.Blocks = c.blockTotal()
	for _, vals := range c.tags {
		in.TagValues += len(vals)
		for _, list := range vals {
			in.TagRecords += len(list)
		}
	}
	numeric := make(map[int]int)
	in.Vectors = make(map[int]int)
	for _, d := range c.docs {
		for i, f := range idx.Fields {
			if f.Type == FieldVector && len(d.field(i).vec) > 0 {
				in.Vectors[i]++
			}
		}
	}
	for i, x := range c.values {
		if x.size > 0 {
			in.NumericRecords += x.size
			numeric[i] += x.size
		}
		in.Blocks += len(x.runs)
	}
	in.NumericFields = len(numeric)
	if idx.usage != nil {
		in.Uses, in.AdminOps, in.Dialects = idx.usage.uses.Load(), idx.usage.admin.Load(), idx.usage.dialects.Load()
	}
	return in
}

// taggedFields are the positions of the TAG fields that hold a value in st.
func (idx *Index) taggedFields(st *store.Store) map[int]bool {
	c, done := idx.reading(st)
	defer done()
	out := make(map[int]bool)
	for pos, vals := range c.tags {
		if len(vals) > 0 {
			out[pos] = true
		}
	}
	return out
}

// TagValues returns the distinct values of a TAG field in st, sorted.
func (idx *Index) TagValues(st *store.Store, f *Field) []string {
	c, done := idx.reading(st)
	defer done()
	out := make([]string, 0, len(c.tags[f.pos]))
	for t := range c.tags[f.pos] {
		if t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// termCost is what a term of a document takes there and in the term's postings.
const termCost = 32

// size estimates the memory a cached document and its postings take.
func (d *Document) size() int64 {
	n := int64(128+len(d.Key)) + int64(len(d.gaps))*8
	n += int64(len(d.terms.places) + len(d.terms.order))
	n += int64(len(d.terms.list)) * termCost
	for _, f := range d.fields {
		n += 96 + int64(len(f.nums))*8
		for _, t := range f.strs {
			n += 16 + int64(len(t))
		}
		for _, r := range f.raw {
			n += 16 + int64(len(r))
		}
	}
	return n
}

// MemoryUsage estimates the memory the index's caches hold.
func (idx *Index) MemoryUsage() int64 {
	idx.cacheSet.mu.Lock()
	defer idx.cacheSet.mu.Unlock()
	var n int64
	for k, c := range idx.cacheSet.caches {
		if k.Value() != nil {
			n += c.bytes.Load() + c.table.bytes.Load()
		}
	}
	return n
}

// Current reports, for each document, whether its key still holds it in
// st: a write or a delete since the query read it makes it stale.
func (idx *Index) Current(st *store.Store, docs []*Document) []bool {
	c, done := idx.reading(st)
	defer done()
	out := make([]bool, len(docs))
	for i, d := range docs {
		now := c.docs[d.Key]
		out[i] = now != nil && now.id == d.id
	}
	return out
}
