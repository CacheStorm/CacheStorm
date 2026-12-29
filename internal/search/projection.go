package search

import (
	"slices"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Projection reads from a hash only the fields a query names. The numbers and
// the SORTABLE values come from what the index keeps of the document.
type Projection struct {
	idx *Index
	// read are the hash fields to read, and known those and the ones the
	// index has: a known field the document lacks is not looked for again.
	read, known []string
	// fields is how many schema fields a document must have been indexed
	// with to stand for the hash.
	fields int
	docs   *pool[Document]
}

// NewProjection prepares to read the named properties, attributes or hash
// fields, of about n documents. A property left out is still found, one read
// at a time.
func (idx *Index) NewProjection(names []string, n int) *Projection {
	p := &Projection{idx: idx, docs: newPool[Document](n)}
	var held []string
	for _, name := range names {
		f := idx.Field(name)
		switch {
		case f == nil || f.Name != name:
			p.read = append(p.read, name)
		case f.Type == FieldNumeric || f.Sortable && (f.Type == FieldText || f.Type == FieldTag):
			held = append(held, f.Name)
			p.fields = max(p.fields, f.pos+1)
		default:
			p.read = append(p.read, f.Identifier)
		}
	}
	slices.Sort(p.read)
	p.read = slices.Compact(p.read)
	p.known = slices.Concat(held, p.read)
	return p
}

// Document returns doc, as the index has it, with the fields the projection
// reads; nil when its key is gone.
func (p *Projection) Document(st *store.Store, doc *Document) *Document {
	// The index hears of a key's writes, but not of the time that passes: only
	// a key or a field that can expire is looked up again.
	hash, ok := doc.value.(*store.HashValue)
	if !ok || doc.entry == nil || doc.entry.IsExpired() || hash.HasFieldTTLs() {
		entry, there := st.Peek(doc.Key)
		if !there {
			return nil
		}
		hash, ok = entry.Value().(*store.HashValue)
	}
	if !ok || p.idx.JSON || len(doc.fields) < p.fields {
		return p.idx.Content(st, doc.Key)
	}
	out := p.docs.next()
	out.Key, out.id, out.fields, out.live, out.known = doc.Key, doc.id, doc.fields, hash, p.known
	if len(p.read) > 0 {
		if out.Fields == nil {
			out.Fields = make([][2]string, 0, len(p.read))
		}
		hash.RLock()
		for _, name := range p.read {
			if v, ok := hash.Get(name); ok {
				out.Fields = append(out.Fields, [2]string{name, string(v)})
			}
		}
		hash.RUnlock()
	}
	return out
}
