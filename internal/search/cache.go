package search

import (
	"cmp"
	"math"
	"slices"
	"sort"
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
	mu         sync.Mutex
	generation uint64
	docs       map[string]*Document
	// dirty has its own lock, taken last: Touch is called from store hooks
	// that hold a shard lock, while a query holds mu and reads the store.
	dirtyMu sync.Mutex
	built   bool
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
	// inherited are the ids renamed documents take, during a sync.
	inherited map[string]int64
	// maxDocID is RediSearch's last document id, deleted documents'
	// included, as of the last sync: its iterators run to it.
	maxDocID int64
	// minID is the lowest document id the last rebuild gave.
	minID int64
	// engine holds what the score engine reads, rebuilt after writes.
	engine *engineView
	stats  *Stats
	// The postings: documents by index term, and by tag value of each TAG
	// field (by schema position). A document frequency is a posting's
	// length.
	terms map[string][]*Document
	tags  map[int]map[string][]*Document
	// termMasks are the fields each term was indexed in since its
	// postings began: RediSearch's inverted index keeps the fields of
	// every document it took, deleted ones included, until the term is
	// gone, and opens a reader for a field only by them.
	termMasks map[string]uint64
	// values are the NUMERIC and GEO fields' numbers, by schema position.
	values map[int]*valueIndex
	// termBlocks and tagBlocks are the terms' and the TAG fields' values'
	// inverted index blocks, which FT.INFO counts.
	termBlocks map[string]ivBlocks
	tagBlocks  map[int]map[string]ivBlocks
	// suffix holds the terms RediSearch's suffix trie does: every term a
	// document has had in a TEXT field WITHSUFFIXTRIE, but stems.
	suffix *suffixIndex
	// bytes estimates the memory the cache holds, for INFO search.
	bytes atomic.Int64
}

type docSet map[*Document]struct{}

func (c *docCache) reset() {
	c.bytes.Store(0)
	c.docs = make(map[string]*Document)
	c.terms = make(map[string][]*Document)
	c.termMasks = make(map[string]uint64)
	c.values = make(map[int]*valueIndex)
	c.termBlocks = make(map[string]ivBlocks)
	c.tagBlocks = make(map[int]map[string]ivBlocks)
	c.tags = make(map[int]map[string][]*Document)
	c.suffix = newSuffixIndex()
	c.stats = &Stats{
		termDocs: func(term string) int { return len(c.terms[term]) },
		tagDocs:  func(pos int, tag string) int { return len(c.tags[pos][tag]) },
	}
}

func addPosting(m map[string][]*Document, k string, d *Document) {
	m[k] = append(m[k], d)
}

func dropPosting(m map[string][]*Document, k string, d *Document) {
	list := m[k]
	for i, x := range list {
		if x == d {
			list[i] = list[len(list)-1]
			list[len(list)-1] = nil
			list = list[:len(list)-1]
			break
		}
	}
	if len(list) == 0 {
		delete(m, k)
	} else {
		m[k] = list
	}
}

// index adds (add) or removes a document and its postings.
func (c *docCache) index(idx *Index, d *Document, add bool) {
	c.engine = nil
	if add {
		c.docs[d.Key] = d
		c.stats.add(d, 1)
		c.bytes.Add(d.size())
		countIndexingOps(idx, d)
	} else {
		delete(c.docs, d.Key)
		c.stats.add(d, -1)
		c.bytes.Add(-d.size())
	}
	for t, tf := range d.terms {
		if add {
			addPosting(c.terms, t, d)
			c.termMasks[t] |= tf.mask
		} else {
			dropPosting(c.terms, t, d)
			if _, ok := c.terms[t]; !ok {
				delete(c.termMasks, t)
			}
		}
	}
	if add {
		if idx.suffixMask() != 0 && d.termOrder != nil {
			c.addSuffixTerms(idx, d)
		}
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
			m = make(map[string][]*Document)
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

// addSuffixTerms files d's terms of TEXT fields WITHSUFFIXTRIE in the
// suffix trie, in the order RediSearch 8.12's forward index iterates them:
// as the document first gave them (8.2 read them from a hash table).
func (c *docCache) addSuffixTerms(idx *Index, d *Document) {
	mask := idx.suffixMask()
	if mask == 0 {
		return
	}
	if d.termOrder != nil {
		for _, t := range d.termOrder {
			tf := d.terms[t]
			if tf.mask&mask == 0 || t == "" || t[0] == '+' || t[0] == '<' || t[0] == '~' || c.suffix.has(t) {
				continue
			}
			c.suffix.add(t)
		}
		return
	}
	for i := range idx.Fields {
		if idx.Fields[i].Type != FieldText {
			continue
		}
		for _, t := range d.field(i).strs {
			tf, ok := d.terms[t]
			if !ok || tf.mask&mask == 0 || t == "" || t[0] == '+' || t[0] == '<' || t[0] == '~' || c.suffix.has(t) {
				continue
			}
			c.suffix.add(t)
		}
	}
}

// cacheSet holds an index's caches by store. The stores are held weakly:
// a store nothing else uses (a replica's discarded copy, a test's) takes
// its cache with it.
type cacheSet struct {
	mu     sync.Mutex
	caches map[weak.Pointer[store.Store]]*docCache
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
	c.dirtyMu.Unlock()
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

func (idx *Index) Open(st *store.Store) {
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
}

// Documents returns the index's documents in st, in document id order,
// and their corpus statistics. The caller must not change them.
func (idx *Index) Documents(st *store.Store) ([]*Document, *Stats) {
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	docs := make([]*Document, 0, len(c.docs))
	for _, d := range c.docs {
		docs = append(docs, d)
	}
	SortByID(docs)
	return docs, c.stats
}

// SortByID orders documents by id.
func SortByID(docs []*Document) {
	sort.Slice(docs, func(i, j int) bool { return docs[i].id < docs[j].id })
}

// Before reports whether a was indexed before b.
func (d *Document) Before(b *Document) bool { return d.id < b.id }

// syncLocked brings the cache up to date with st.
func (c *docCache) syncLocked(idx *Index, st *store.Store) {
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
		st.ForEachLive(func(key string, entry *store.Entry) error { //nolint:errcheck // the callback never fails
			if idx.Covers(key) {
				doc, f := idx.load(key, entry, false, false)
				if count {
					idx.countLoad(key, f)
				}
				if f != nil && !f.kept {
					doc = nil
				}
				if doc != nil {
					all = append(all, doc)
					if dirty[key] > 0 {
						written = append(written, doc)
					} else {
						rest = append(rest, doc)
					}
				}
			}
			return nil
		})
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
		for _, d := range all {
			c.index(idx, d, true)
		}
		slices.SortFunc(all, func(a, b *Document) int { return cmp.Compare(a.id, b.id) })
		for _, d := range all {
			c.blocksAdd(idx, d)
		}
		c.minID = int64(-len(rest))
		c.generation = gen
		c.noteMaxDocID()
		return
	}
	// A renamed document takes the id it had under its old name.
	c.inherited = nil
	for _, r := range renames {
		id, ok := c.inherited[r[0]]
		if d := c.docs[r[0]]; d != nil {
			id, ok = d.id, true
		}
		if ok {
			if c.inherited == nil {
				c.inherited = make(map[string]int64)
			}
			c.inherited[r[1]] = id
		}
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
	for _, key := range c.bySeq(dirty) {
		settle(dirtySeq(dirty[key]))
		c.refreshLocked(idx, st, key, dirty[key])
	}
	settle(math.MaxInt64)
	c.inherited = nil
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

// refreshLocked reads key again. The document read takes its id from seq,
// the sequence number of the key's last write (the next one when seq is
// 0), less the writes before it that indexed nothing; a key that is gone
// or fails to index takes none and lowers the ids after it, as RediSearch
// numbers only what it indexes. (A gap changes how its iterators meet the
// documents.)
func (c *docCache) refreshLocked(idx *Index, st *store.Store, key string, seq int64) *Document {
	old, had := c.docs[key]
	if seq > 0 && seq&condID != 0 {
		// RediSearch left an indexed document as it was: the write took
		// no id.
		if had {
			c.skipped++
			seq = keepID
		} else {
			seq = dirtySeq(seq)
		}
	}
	if had {
		c.index(idx, old, false)
	}
	entry, ok := st.Peek(key)
	var doc *Document
	if ok {
		doc, ok = idx.Load(key, entry, false)
	}
	inherited, renamed := c.inherited[key]
	switch {
	case seq == keepID && ok && renamed:
		doc.id = inherited
		c.index(idx, doc, true)
		return doc
	case seq == keepID && had && ok:
		// Not reindexed: the document keeps its id.
		doc.id = old.id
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
			c.blocksGC(idx, old)
		}
		return nil
	}
	doc.id = seq - c.skipped
	c.index(idx, doc, true)
	// The new values go in before the garbage collector, run after the
	// write, takes the old ones out.
	c.blocksAdd(idx, doc)
	if had {
		c.blocksGC(idx, old)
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
	if ok && entry == doc.entry && entry.Value == doc.value && !hasFieldTTLs(entry.Value) {
		return doc
	}
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshLocked(idx, st, doc.Key, 0)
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

// Search runs a query over the index's documents in st: the postings give
// the candidates, which are then matched and scored. A KNN query keeps the
// k documents nearest its vector among those its filter matches.
func (idx *Index) Search(st *store.Store, n Node, opts QueryOptions) ([]Hit, error) {
	if err := idx.prepareShapes(n); err != nil {
		return nil, err
	}
	if n == nil {
		return nil, nil
	}
	qs := make(map[*qnode][]float64)
	if err := idx.checkVectors(st, n, opts, qs); err != nil {
		return nil, err
	}
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	root := n
	var knn *qnode
	if n.typ == qVector && n.knn {
		knn, root = n, nil
		if len(n.children) > 0 {
			root = n.children[0]
		}
	}
	if err := c.fillTerms(idx, root); err != nil {
		return nil, err
	}
	c.stats.vectors = qs
	c.stats.noTagScore = opts.NoTagScore
	defer func() { c.stats.noTagScore = false }()
	defer func() { c.stats.vectors = nil }()
	if hasSlopPhrase(root) {
		c.stats.slopDocs = newScoreEngine(idx, c, c.stats).matchedDocs(root)
		defer func() { c.stats.slopDocs = nil }()
	}
	var hits []Hit
	match := func(d *Document) {
		if root == nil {
			hits = append(hits, Hit{Doc: d})
			return
		}
		if c.stats.slopDocs != nil {
			// The iterators decide: a SLOP inside a NOT turns what
			// matches around.
			if c.stats.slopDocs[d] {
				_, score := idx.Match(root, d, opts, c.stats)
				hits = append(hits, Hit{Doc: d, Score: score, Yields: idx.rangeYields(root, d, qs, nil)})
			}
			return
		}
		if ok, score := idx.Match(root, d, opts, c.stats); ok {
			h := Hit{Doc: d, Score: score}
			h.Yields = idx.rangeYields(root, d, qs, nil)
			hits = append(hits, h)
		}
	}
	if cand, all := c.candidates(idx, root); all || root == nil {
		for _, d := range c.docs {
			match(d)
		}
	} else {
		for d := range cand {
			match(d)
		}
	}
	if opts.MatchedTerms && len(hits) > 0 {
		terms := newScoreEngine(idx, c, c.stats).matchedTerms(root)
		for i := range hits {
			hits[i].Terms = terms[hits[i].Doc]
		}
	}
	scorer := scorerOf(opts)
	if (needsEngine(root) || !scoredByMatch(scorer) || opts.ExplainScore) && len(hits) > 0 {
		engine := newScoreEngine(idx, c, c.stats)
		if opts.Extra != nil && opts.Extra.Payload != nil {
			engine.payload, engine.hasPayload = *opts.Extra.Payload, true
		}
		scores := engine.scores(root, scorer, opts.ExplainScore)
		for i := range hits {
			if s, ok := scores[hits[i].Doc]; ok {
				hits[i].Score, hits[i].Explain = s.score, s.explain
			}
		}
	}
	normalizeScores(scorer, hits)
	if knn != nil {
		if knn.byScore {
			for i := range hits {
				hits[i].Score = 0
			}
		}
		hits = idx.knn(knn, qs[knn], hits)
	}
	return hits, nil
}

// NearestFirst reports whether a query's results come nearest first: a
// KNN query without a filter.
func NearestFirst(n Node) bool { return n != nil && n.typ == qVector && n.knn && n.byScore }

// candidates returns a superset of the documents n can match; all is true
// when the postings cannot narrow it.
func (c *docCache) candidates(idx *Index, n Node) (docSet, bool) {
	union := func(out docSet, list []*Document) {
		for _, d := range list {
			out[d] = struct{}{}
		}
	}
	if n == nil {
		return docSet{}, false
	}
	switch n.typ {
	case qToken:
		out := make(docSet)
		union(out, c.terms[n.str])
		return out, false
	case qPrefix, qFuzzy, qWildcardQuery:
		out := make(docSet)
		for _, t := range n.terms {
			union(out, c.terms[t])
		}
		return out, false
	case qTag:
		f := idx.Field(n.field)
		if f == nil {
			return docSet{}, false
		}
		out := make(docSet)
		for _, ch := range n.children {
			want, affix := tagChild(f, ch)
			if affix == nil {
				union(out, c.tags[f.pos][want])
				continue
			}
			for t, list := range c.tags[f.pos] {
				if affixMatch(affix, want, t) {
					union(out, list)
				}
			}
		}
		return out, false
	case qNumeric, qGeo:
		return c.rangeCandidates(idx, n)
	case qPhrase:
		// Each result is matched against the whole query, so the child that
		// reaches the fewest documents is enough.
		var best *qnode
		least := math.MaxInt
		for _, child := range n.children {
			if most, bounded := c.reachBound(idx, child); bounded && most < least {
				best, least = child, most
			}
		}
		if best == nil {
			return nil, true
		}
		return c.candidates(idx, best)
	case qIDs:
		out := make(docSet)
		for k := range n.keys {
			if d := c.docs[k]; d != nil {
				out[d] = struct{}{}
			}
		}
		return out, false
	case qUnion:
		out := make(docSet)
		for _, child := range n.children {
			set, all := c.candidates(idx, child)
			if all {
				return nil, true
			}
			for d := range set {
				out[d] = struct{}{}
			}
		}
		return out, false
	}
	return nil, true
}

// rangeCandidates are the documents a NUMERIC or GEO filter reaches, unless
// they may be more than half the index.
func (c *docCache) rangeCandidates(idx *Index, n *qnode) (docSet, bool) {
	f := idx.Field(n.field)
	if f == nil || f.NoIndex {
		return nil, true
	}
	span := c.reach(f, n)
	if span.count > len(c.docs)/2 {
		return nil, true
	}
	out := make(docSet, span.count)
	for _, piece := range span.pieces {
		for _, v := range piece {
			out[v.doc] = struct{}{}
		}
	}
	return out, false
}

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

// reachBound is at least the number of candidates n has; bounded is false
// when they are all the documents.
func (c *docCache) reachBound(idx *Index, n *qnode) (most int, bounded bool) {
	if n == nil {
		return 0, true
	}
	switch n.typ {
	case qToken:
		return len(c.terms[n.str]), true
	case qPrefix, qFuzzy, qWildcardQuery:
		for _, t := range n.terms {
			most += len(c.terms[t])
		}
		return most, true
	case qTag:
		f := idx.Field(n.field)
		if f == nil {
			return 0, true
		}
		for _, ch := range n.children {
			want, affix := tagChild(f, ch)
			if affix == nil {
				most += len(c.tags[f.pos][want])
				continue
			}
			for t, list := range c.tags[f.pos] {
				if affixMatch(affix, want, t) {
					most += len(list)
				}
			}
		}
		return most, true
	case qNumeric, qGeo:
		f := idx.Field(n.field)
		if f == nil || f.NoIndex {
			return 0, false
		}
		most = c.reach(f, n).count
		return most, most <= len(c.docs)/2
	case qIDs:
		return len(n.keys), true
	case qPhrase:
		most = math.MaxInt
		for _, child := range n.children {
			if m, ok := c.reachBound(idx, child); ok {
				most, bounded = min(most, m), true
			}
		}
		return most, bounded
	case qUnion:
		for _, child := range n.children {
			m, ok := c.reachBound(idx, child)
			if !ok {
				return 0, false
			}
			most += m
		}
		return most, true
	}
	return 0, false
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
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	for _, list := range c.terms {
		records += len(list)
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
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	in := IndexInfo{Docs: len(c.docs), Terms: len(c.terms), Bytes: c.bytes.Load(), MaxDocID: c.maxDocID}
	for _, list := range c.terms {
		in.TextRecords += len(list)
	}
	for _, b := range c.termBlocks {
		in.Blocks += len(b)
	}
	for _, vals := range c.tags {
		in.TagValues += len(vals)
		for _, list := range vals {
			in.TagRecords += len(list)
		}
	}
	for _, vals := range c.tagBlocks {
		for _, b := range vals {
			in.Blocks += len(b)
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
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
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
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	out := make([]string, 0, len(c.tags[f.pos]))
	for t := range c.tags[f.pos] {
		if t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// size estimates the memory a cached document and its postings take.
func (d *Document) size() int64 {
	n := int64(128+len(d.Key)) + int64(len(d.gaps))*8
	for t := range d.terms {
		n += 48 + int64(len(t))
	}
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
			n += c.bytes.Load()
		}
	}
	return n
}

// Current reports, for each document, whether its key still holds it in
// st: a write or a delete since the query read it makes it stale.
func (idx *Index) Current(st *store.Store, docs []*Document) []bool {
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	out := make([]bool, len(docs))
	for i, d := range docs {
		out[i] = c.docs[d.Key] == d
	}
	return out
}
