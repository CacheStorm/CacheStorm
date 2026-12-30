package search

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/store"
)

// backlog is how many written keys an index lets wait for its next query.
// Past it the documents are read again right away, beside the writes.
const backlog = 512

// maxReaders bounds the goroutines that read documents at a time, and
// readsAtOnce is how many each takes at a time.
const (
	maxReaders  = 6
	readsAtOnce = 16
)

// reading is a key to read a document of, and what came of it.
type reading struct {
	key   string
	entry *store.Entry
	doc   *Document
	fail  *loadFailure
}

// readAll reads the documents of the keys whose entries are given, and finds
// the postings of their terms that c has. The caller holds c alone.
func (c *docCache) readAll(idx *Index, jobs []reading) {
	read := func(jobs []reading) {
		for i := range jobs {
			if j := &jobs[i]; j.entry != nil {
				j.doc, j.fail = idx.load(j.key, j.entry, false, false)
				if j.fail != nil && !j.fail.kept {
					j.doc = nil
				}
				if j.doc != nil {
					terms := &j.doc.terms
					for i, w := range terms.read {
						if p := c.terms[w.text]; p != nil {
							terms.list[i].in = p.number
						}
					}
				}
			}
		}
	}
	readers := min(maxReaders, runtime.GOMAXPROCS(0), len(jobs)/readsAtOnce)
	if readers < 2 {
		read(jobs)
		return
	}
	var taken atomic.Int64
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				to := int(taken.Add(readsAtOnce))
				from := to - readsAtOnce
				if from >= len(jobs) {
					return
				}
				read(jobs[from:min(to, len(jobs))])
			}
		}()
	}
	wg.Wait()
}

// behind reports whether so many writes wait that catchUp is to start. The
// caller holds dirtyMu. A cache to be read as a whole waits for its query: its
// keys may still be on their way in.
func (c *docCache) behind() bool {
	if c.catching || !c.built || len(c.dirty) < backlog {
		return false
	}
	c.catching = true
	return true
}

// catchUp brings st's cache up to date until few writes are left.
func (idx *Index) catchUp(c *docCache, st *store.Store) {
	for {
		c.dirtyMu.Lock()
		if !c.built || len(c.dirty) < backlog {
			c.catching = false
			c.dirtyMu.Unlock()
			return
		}
		c.dirtyMu.Unlock()
		_, done := idx.reading(st)
		done()
	}
}
