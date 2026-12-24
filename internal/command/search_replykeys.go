package command

import (
	"strconv"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// RediSearch's shards send a coordinator, before a row's fields, the
// value of its sort key (WITHSORTKEYS) and of each field _REQUIRED_FIELDS
// names: getReplyKey reads a SORTABLE field's key from the sorting vector
// and any other from the row, and reeval_key sends a number as "#" and
// %.17g, a string as "$" and the string, anything else as nil. A value
// _REQUIRED_FIELDS names of a key RediSearch knows as NUMERIC is read as
// a number.

// replyKeyValue is a reply key's reply.
func replyKeyValue(k search.ReplyKey) *resp.Value {
	if s, ok := k.Format(); ok {
		return resp.BulkString(s)
	}
	return resp.NullBulkString()
}

// searchReplyKey is the value a search's reply row sends for a key: the
// sort key when sortKey, a _REQUIRED_FIELDS name otherwise. text is what
// HIGHLIGHT or SUMMARIZE made of the row's text.
func searchReplyKey(idx *search.Index, req *searchRequest, doc *search.Document, yields [][2]string, name string, sortKey bool, text func(name, v string) string) search.ReplyKey {
	k, sv := rowReplyKey(idx, req, doc, yields, name, sortKey)
	if k.Kind == search.KeyStr && text != nil && !sv {
		k.Str = text(name, k.Str)
	}
	return k
}

func rowReplyKey(idx *search.Index, req *searchRequest, doc *search.Document, yields [][2]string, name string, sortKey bool) (search.ReplyKey, bool) {
	if name == "" {
		return search.ReplyKey{}, false
	}
	// A query's yields, such as a vector's distance, are numbers.
	if v, ok := yieldValue(yields, name); ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return search.ReplyKey{Kind: search.KeyNum, Num: f}, false
		}
		return search.ReplyKey{Kind: search.KeyStr, Str: v}, false
	}
	p := req.pipe
	applied := p != nil && p.owned[name] && !p.loaded[name]
	// The key's field: one the steps made it from, or (a key the reply
	// makes) the schema's.
	f := idx.NamedField(name)
	if keys := req.stepKeys; keys != nil {
		if of, known := keys.field(name); known {
			f = of
		}
	}
	if sortKey && req.sortKeySet {
		f = req.sortKeyField
	}
	if f != nil && f.Sortable && search.HasSortingVector(idx, doc) {
		return search.SortingValue(idx, doc, f), true
	}
	numeric := func(k search.ReplyKey) search.ReplyKey {
		if !sortKey && f != nil && f.Type == search.FieldNumeric {
			return k.Coerce()
		}
		return k
	}
	if name == "$" && doc.JSON != nil && !req.returnSet && !req.noContent {
		// The document the reply loads, as its value.
		return search.ReplyKey{Kind: search.KeyStr, Str: string(store.AppendJSON(nil, doc.JSON))}, false
	}
	// The reply loads every field of a hash, over the values a LOAD wrote
	// under their names, but not over those an APPLY wrote.
	loadsAll := !req.returnSet && !req.noContent && doc.JSON == nil
	if p != nil && p.owned[name] {
		if !applied && loadsAll {
			if v, ok := doc.HashField(name); ok {
				return numeric(search.ReplyKey{Kind: search.KeyStr, Str: v}), false
			}
		}
		if r := p.rows[doc.Key]; r != nil {
			return numeric(r.ReplyKey(name)), false
		}
		return search.ReplyKey{}, false
	}
	if p != nil && !loadsAll {
		// A field a LOAD * of the steps loaded.
		if _, met := req.stepKeys.met[name]; met {
			if r := p.rows[doc.Key]; r != nil {
				return numeric(r.ReplyKey(name)), false
			}
		}
	}
	if req.returnSet {
		for _, rt := range req.returns {
			if rt[1] == name {
				return search.LoadedKey(idx, doc, rt[0], req.multi), false
			}
		}
	} else if loadsAll {
		if v, ok := doc.HashField(name); ok {
			return numeric(search.ReplyKey{Kind: search.KeyStr, Str: v}), false
		}
	}
	if name == req.sortBy {
		// The sorter loaded the field.
		if p != nil {
			if r := p.rows[doc.Key]; r != nil {
				return r.ReplyKey(name), false
			}
		}
		return search.LoadedKey(idx, doc, name, req.multi), false
	}
	return search.ReplyKey{}, false
}

// requiredFrom is the first _REQUIRED_FIELDS name a row sends: the first
// is the sort key, which WITHSORTKEYS sent already.
func requiredFrom(withSortKeys bool) int {
	if withSortKeys {
		return 1
	}
	return 0
}

// indexedKey is the value the index keeps of a row's SORTABLE field, false
// for another field or a row without a document that has such values.
func indexedKey(idx *search.Index, r *search.Row, f *search.Field) (search.ReplyKey, bool) {
	if f == nil || !f.Sortable {
		return search.ReplyKey{}, false
	}
	doc := r.Source()
	if doc == nil || !search.HasSortingVector(idx, doc) {
		return search.ReplyKey{}, false
	}
	return search.SortingValue(idx, doc, f), true
}

// requiredKey is a _REQUIRED_FIELDS value of an aggregation's row: the
// index's for a SORTABLE field, a number for a NUMERIC one, and none for a
// name no step knows, though the document may have it.
func requiredKey(idx *search.Index, keys *rowKeys, r *search.Row, name string) search.ReplyKey {
	f, known := keys.field(name)
	if !known {
		return search.ReplyKey{}
	}
	if key, ok := indexedKey(idx, r, f); ok {
		return key
	}
	key := r.ReplyKey(name)
	if f != nil && f.Type == search.FieldNumeric {
		key = key.Coerce()
	}
	return key
}

// sortKeyReader reads the key a row was sorted by. Whatever a later step
// writes to its name, a SORTABLE field's stays the index's.
func sortKeyReader(idx *search.Index, keys *rowKeys, name string) func(*search.Row) search.ReplyKey {
	f, _ := keys.field(name)
	return func(r *search.Row) search.ReplyKey {
		if key, ok := indexedKey(idx, r, f); ok {
			return key
		}
		return r.ReplyKey(name)
	}
}

// requiredJSONFields are the SORTABLE fields _REQUIRED_FIELDS names that
// a JSON document's reply, which loads only "$", sends after it:
// RediSearch made their keys looking the names up.
func requiredJSONFields(idx *search.Index, req *searchRequest, yields [][2]string) [][2]string {
	var out [][2]string
	seen := map[string]bool{"$": true, req.sortBy: true}
	for _, name := range req.required {
		if seen[name] || idx.SortableField(name) == nil {
			continue
		}
		if _, ok := yieldValue(yields, name); ok {
			continue
		}
		seen[name] = true
		out = append(out, [2]string{name, name})
	}
	return out
}
