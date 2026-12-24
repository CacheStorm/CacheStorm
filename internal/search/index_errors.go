package search

import (
	"sync"

	"github.com/cachestorm/cachestorm/internal/store"
)

// IndexErrorStats is what FT.INFO's "Index Errors" sections report: how
// many times a document failed to index, and the last failure.
type IndexErrorStats struct {
	Count   int64
	Last    string
	LastKey string
}

// indexErrors counts an index's indexing failures, as RediSearch's
// IndexError does: one for each time a document fails, for the index and
// for the schema field it failed on. FT.ALTER's copy of an index shares
// them.
type indexErrors struct {
	mu     sync.Mutex
	total  IndexErrorStats
	fields []IndexErrorStats
}

func (e *indexErrors) add(key string, f *loadFailure) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.total.Count++
	e.total.Last, e.total.LastKey = ReplyText(f.err), key
	if f.field >= 0 {
		for len(e.fields) <= f.field {
			e.fields = append(e.fields, IndexErrorStats{})
		}
		fs := &e.fields[f.field]
		fs.Count++
		fs.Last, fs.LastKey = ReplyText(f.err), key
	}
}

// IndexErrors returns the index's indexing failures.
func (idx *Index) IndexErrors() IndexErrorStats {
	if idx.errs == nil {
		return IndexErrorStats{}
	}
	idx.errs.mu.Lock()
	defer idx.errs.mu.Unlock()
	return idx.errs.total
}

// FieldErrors returns the indexing failures of the schema field at pos.
func (idx *Index) FieldErrors(pos int) IndexErrorStats {
	if idx.errs == nil {
		return IndexErrorStats{}
	}
	idx.errs.mu.Lock()
	defer idx.errs.mu.Unlock()
	if pos < len(idx.errs.fields) {
		return idx.errs.fields[pos]
	}
	return IndexErrorStats{}
}

// countLoad records a failure of a document idx (re)indexed.
func (idx *Index) countLoad(key string, f *loadFailure) {
	if f != nil && idx.errs != nil {
		idx.errs.add(key, f)
	}
}

// Indexed is a write RediSearch reindexes the key on (a hash or JSON write,
// RESTORE, COPY): it counts the document's failure, as RediSearch counts
// one each time it fails to index a document. Only a store the index
// keeps documents of counts, as Touch marks only those.
func (idx *Index) Indexed(st *store.Store, key string) {
	if idx.errs == nil || !idx.canFail() || !idx.Covers(key) || idx.lookup(st, false) == nil {
		return
	}
	entry, ok := st.Peek(key)
	if !ok {
		return
	}
	_, f := idx.load(key, entry, false, true)
	idx.countLoad(key, f)
}

// canFail reports whether a document can fail to index: a hash index of
// TEXT and TAG fields reads any value.
func (idx *Index) canFail() bool {
	if idx.JSON {
		return true
	}
	for i := range idx.Fields {
		switch idx.Fields[i].Type {
		case FieldNumeric, FieldGeo, FieldVector, FieldGeoShape:
			return true
		}
	}
	return false
}
