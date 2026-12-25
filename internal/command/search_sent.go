package command

import (
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
)

// A node that answers for a shard sends the coordinator, before a result's
// fields, the value it was sorted by (WITHSORTKEYS) and those of the names
// _REQUIRED_FIELDS lists. A name stands for the column the request made
// under it. While that is of a SORTABLE field the value is the index's own;
// otherwise, or if the index keeps nothing of the document, it is what the
// result's row holds by the time it is sent.

func sentReply(s search.Sent) *resp.Value {
	if v, ok := s.Wire(); ok {
		return resp.BulkString(v)
	}
	return resp.NullBulkString()
}

// sentColumn is a column as its values are sent.
type sentColumn struct {
	name string
	// field is the schema's the column is of, nil for none.
	field *search.Field
	// copied is set for an APPLY that only copies another column.
	copied bool
}

func (k *rowKeys) column(name string) sentColumn {
	c := sentColumn{name: name}
	c.field, _ = k.field(name)
	if key := k.keys[name]; key != nil {
		c.copied = key.copied
	}
	return c
}

// kept reports whether the index has the column's values.
func (c sentColumn) kept() bool { return c.field != nil && c.field.Sortable }

// value is what a row sends for the column. A copy of a JSON value's matches
// is not sent.
func (c sentColumn) value(r *search.Row) search.Sent {
	if c.kept() {
		if v, ok := r.Kept(c.field); ok {
			return v
		}
	}
	if c.copied && r.HoldsMatches(c.name) {
		return search.Sent{}
	}
	return r.Sent(c.name)
}

// required is value for _REQUIRED_FIELDS, which sends a NUMERIC field's text
// as a number.
func (c sentColumn) required(r *search.Row) search.Sent {
	v := c.value(r)
	if c.field != nil && c.field.Type == search.FieldNumeric {
		v = v.AsNumber()
	}
	return v
}

// requiredNames are the names whose values are sent. With WITHSORTKEYS the
// first is the sort's, which is sent as the sort key only.
func (r *searchRequest) requiredNames() []string {
	if r.withSortKeys && len(r.required) > 0 {
		return r.required[1:]
	}
	return r.required
}

// sentColumns are the columns of an FT.SEARCH's results, as far as a
// coordinator is sent them.
type sentColumns struct {
	req  *searchRequest
	keys *rowKeys
	// fill does what the request does to a row between its steps and its
	// reply.
	fill []func(r *search.Row)
	// sort is the column SORTBY sorted by.
	sort sentColumn
	// source is the field RETURN reads for each of its names.
	source map[string]string
	// joined are SORTABLE fields only _REQUIRED_FIELDS names, which join
	// the results' fields.
	joined []*search.Field
}

// newSentColumns works the columns out, nil when nothing is sent of them.
func newSentColumns(idx *search.Index, req *searchRequest, yields []string) *sentColumns {
	if !req.withSortKeys && len(req.required) == 0 {
		return nil
	}
	c := &sentColumns{req: req, keys: req.stepKeys, sort: req.sortColumn, source: make(map[string]string)}
	if c.keys == nil {
		c.keys = newRowKeys(idx)
		for _, name := range yields {
			c.keys.write(name)
		}
		if req.sortBy != "" {
			n := &rowReads{keys: c.keys}
			n.read(req.sortBy, true)
			c.fill = n.run
			c.sort = c.keys.column(req.sortBy)
		}
	}
	switch {
	case req.noContent:
	case req.returnSet:
		var list [][2]string
		for _, l := range req.returns {
			// What the SORTBY or a step read is not read again, but for
			// the index's value of a hash field.
			if key := c.keys.keys[l[1]]; key == nil || !key.fetched && !idx.JSON {
				list = append(list, l)
				c.source[l[1]] = l[0]
			}
		}
		_, load := c.keys.loads(list)
		c.fill = append(c.fill, load)
	default:
		c.fill = append(c.fill, c.keys.loadAll(nil))
	}
	for _, name := range req.requiredNames() {
		if f := idx.NamedField(name); f != nil && f.Sortable && !c.keys.has(name) {
			c.keys.add(name, f)
			c.joined = append(c.joined, f)
		}
	}
	return c
}

// row is a result's row with every column filled. The steps' own row stays
// as it is.
func (c *sentColumns) row(idx *search.Index, doc *search.Document, yields [][2]string) *search.Row {
	var r *search.Row
	if c.req.pipe != nil && c.req.pipe.rows[doc.Key] != nil {
		r = c.req.pipe.rows[doc.Key].Clone()
	} else {
		r = idx.NewRow(doc)
		if c.req.multi {
			r.SetMulti(c.req.expand)
		}
	}
	for _, y := range yields {
		r.SetNumber(y[0], y[1])
	}
	for _, fill := range c.fill {
		fill(r)
	}
	return r
}

// joinedFields are the fields _REQUIRED_FIELDS adds to a result's, a name
// and a value each, without those the document lacks.
func (c *sentColumns) joinedFields(idx *search.Index, doc *search.Document) []*resp.Value {
	if c == nil {
		return nil
	}
	var out []*resp.Value
	for _, f := range c.joined {
		if _, has := doc.HashField(f.Name); has {
			continue
		}
		if v := sortedReply(idx, doc, f, c.req); v != nil {
			out = append(out, resp.BulkString(f.Name), v)
		}
	}
	return out
}

// sortedReply is the value the index keeps of a SORTABLE field, as a result
// shows it, and of another JSON field its first value: nil for none, a null
// for values that start with one.
func sortedReply(idx *search.Index, doc *search.Document, f *search.Field, req *searchRequest) *resp.Value {
	if doc.JSON == nil {
		if v, ok := idx.Kept(doc, f).Reply(); ok {
			return resp.BulkString(v)
		}
		return nil
	}
	v, ok := search.JSONSortOf(idx, doc, f.Name, req.multi)
	switch {
	case !ok:
		return nil
	case v.Kind == search.JSONSortNull:
		return resp.NullBulkString()
	case req.expand:
		if matches, ok := search.JSONMatches(idx, doc, f.Name); ok {
			return expandJSONMatches(matches)
		}
		if v.Kind == search.JSONSortNum {
			return expandNumber(v.Num)
		}
	case !req.multi && v.Kind == search.JSONSortDuo && v.Inner.Kind == search.JSONSortNull:
		return resp.NullBulkString()
	}
	return resp.BulkString(v.Out)
}
