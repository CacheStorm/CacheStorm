package search

import (
	"slices"

	"github.com/cachestorm/cachestorm/internal/store"
)

// HashEvent is a hash write's keyspace event as RediSearch 8.12 receives
// it: the event and the fields it changed. Known is false for an event
// that named none (an extension command's), which reindexes the key.
// Gained are, of an hexpire's fields, those that had no expiry before.
type HashEvent struct {
	Event  string
	Fields []string
	Gained []string
	Known  bool
}

// HashUpdate is what RediSearch 8.12 does with a hash event for an index
// (getHashUpdateAction).
type HashUpdate int

const (
	// HashSkip leaves a document the index holds as it is: the event
	// changed no field the index reads.
	HashSkip HashUpdate = iota
	// HashInPlace updates a document the index holds keeping its id: the
	// event changed only its score, payload or vector fields, and the key
	// has no expiry.
	HashInPlace
	// HashFull indexes the key again, under a new document id.
	HashFull
	// HashExpiry only changes field expiries: the document keeps its id.
	HashExpiry
)

// HashUpdateFor tells what RediSearch 8.12 does with ev, a hash event on
// key in st, for idx. A key it does not hold a document of yet is indexed
// whatever ev changed (TouchCond).
func (idx *Index) HashUpdateFor(st *store.Store, key string, ev HashEvent) HashUpdate {
	switch ev.Event {
	case "hexpire", "hpersist":
		// Only the expiries change, unless the index has INDEXMISSING
		// fields (whose index needs documents in id order) or one of its
		// fields gained its first expiry (which its postings record).
		for i := range idx.Fields {
			if idx.Fields[i].IndexMissing || slices.Contains(ev.Gained, idx.Fields[i].Identifier) {
				return HashFull
			}
		}
		return HashExpiry
	}
	if !ev.Known || idx.JSON || idx.HasFilter {
		return HashFull
	}
	partial := configValue("OPTIMIZE_PARTIAL_UPDATE")
	optimize := partial == nil || *partial == "true"
	var vectors []*Field
	inPlace := false
	for _, name := range ev.Fields {
		for i := range idx.Fields {
			f := &idx.Fields[i]
			if f.Identifier != name {
				continue
			}
			if !optimize || f.Type != FieldVector || f.IndexMissing {
				return HashFull
			}
			vectors = append(vectors, f)
		}
		if idx.HasLanguageField && idx.LanguageField == name {
			return HashFull
		}
		inPlace = inPlace || idx.HasScoreField && idx.ScoreField == name || idx.HasPayloadField && idx.PayloadField == name
	}
	if len(vectors) == 0 && !inPlace {
		return HashSkip
	}
	// An update in place needs a key with no expiry, and vectors of the
	// field's size.
	entry, ok := st.Peek(key)
	if !ok || entry.ExpiresAt.Load() != 0 {
		return HashFull
	}
	h, ok := entry.Value().(*store.HashValue)
	if !ok || h.HasFieldTTLs() {
		return HashFull
	}
	for _, f := range vectors {
		h.RLock()
		blob, has := h.Get(f.Identifier)
		h.RUnlock()
		if !has || f.Vector == nil || len(blob) != f.Vector.blobSize() {
			return HashFull
		}
	}
	return HashInPlace
}
