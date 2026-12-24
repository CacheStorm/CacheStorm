package search

import (
	"iter"
	"slices"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Row is one FT.AGGREGATE row: named values in order, and the document it
// came from, whose fields steps may read without LOAD. Rows have few values,
// so a name is looked for among them one by one.
type Row struct {
	values []rowValue
	doc    *Document
	// source is the document as the index had it when the query matched it.
	source *Document
	idx    *Index
	// masked are names a LOAD ... AS gave a field the document lacks:
	// they no longer read the document's field of that name.
	masked []string
	// multi reads a JSON document's values as dialect 3 does
	// (FieldValueMulti), comparing them by their first value.
	multi bool
	// expand keeps the JSON values LOAD read, for FORMAT EXPAND.
	expand bool
	// grouped marks a row a GROUPBY made, which has no document id.
	grouped  bool
	hasTerms bool
	// docID orders a document's row as RediSearch's document id does.
	docID int64
	// terms are the query terms the row's document matched.
	terms []string
	// score is what a sorter by score reads (FT.HYBRID's merged score).
	score float64
}

// rowValue is a value a row holds under a name.
type rowValue struct {
	name string
	cell
	// nullReply marks a JSON value that replies as a null, though it is a
	// pair (before dialect 3, one whose first match is null).
	nullReply bool
}

// shown is the value as Get gives it: a list's items are joined by NULs.
func (e *rowValue) shown() string {
	if !e.isArr {
		return e.text()
	}
	items := make([]string, len(e.arr))
	for i, c := range e.arr {
		items[i] = c.text()
	}
	return strings.Join(items, "\x00")
}

// held returns the value the row holds under name, or nil. It is good until
// the row changes.
func (r *Row) held(name string) *rowValue {
	for i := range r.values {
		if r.values[i].name == name {
			return &r.values[i]
		}
	}
	return nil
}

func (r *Row) isMasked(name string) bool { return slices.Contains(r.masked, name) }

// set adds or replaces a value.
func (r *Row) set(name string, c cell) *rowValue {
	c.present = true
	if r.masked != nil {
		r.masked = slices.DeleteFunc(r.masked, func(n string) bool { return n == name })
	}
	e := r.held(name)
	if e == nil {
		if r.values == nil {
			r.values = make([]rowValue, 0, 2)
		}
		r.values = append(r.values, rowValue{name: name})
		e = &r.values[len(r.values)-1]
	}
	e.cell, e.nullReply = c, false
	return e
}

// Set adds or replaces a string.
func (r *Row) Set(name, value string) { r.set(name, cell{v: value}) }

// SetFloat sets a number.
func (r *Row) SetFloat(name string, f float64) { r.set(name, cell{f: f, num: true}) }

// SetNumber sets a number from its text.
func (r *Row) SetNumber(name, value string) {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		r.Set(name, value)
		return
	}
	r.SetFloat(name, f)
}

// setCell sets a value with all it holds, but for whether it is a reference.
func (r *Row) setCell(name string, c cell) {
	kept := cell{js: c.js}
	switch {
	case c.isArr:
		kept.isArr, kept.arr = true, c.arr
	case c.pair():
		kept.v, kept.f, kept.num, kept.duo = c.v, c.f, c.num, c.duo
		kept.sduo, kept.ds, kept.dnull = c.sduo, c.ds, c.dnull
	case c.null || !c.present:
		kept = cell{null: true}
	case c.num:
		kept.f, kept.num = c.f, true
	default:
		kept.v, kept.jtext, kept.lit = c.v, c.jtext, c.lit
	}
	// Before dialect 3 the reply sends the first match: a null.
	r.set(name, kept).nullReply = c.dnull && c.middle() != ""
}

// setDuo sets a value that replies as text and compares as a number.
func (r *Row) setDuo(name, text string, f float64) {
	r.set(name, cell{v: text, f: f, num: true, duo: true})
}

// setDuoText sets a value that replies as text and otherwise reads as
// its first value, a string.
func (r *Row) setDuoText(name, text, first string) {
	r.set(name, cell{v: text, sduo: true, ds: first})
}

// setDuoNull sets a value that replies as text and compares as a null.
func (r *Row) setDuoNull(name, text string) { r.set(name, cell{v: text, dnull: true}) }

// setExpanded keeps the JSON matches FORMAT EXPAND replies for name.
func (r *Row) setExpanded(name string, ms []*store.JNode) {
	if e := r.held(name); e != nil {
		e.js = &cellJSON{exp: ms, mid: e.middle()}
	}
}

// setMiddle keeps the serialized matches of a pair the row replies as its
// first value (before dialect 3), which a list replies.
func (r *Row) setMiddle(name, text string) {
	if e := r.held(name); e != nil {
		ms, _ := e.matches()
		e.js = &cellJSON{exp: ms, mid: text}
	}
}

// markNull makes a value a null, or has a pair reply as one.
func (r *Row) markNull(name string) {
	e := r.held(name)
	switch {
	case e == nil:
	case e.dnull:
		e.nullReply = true
	default:
		e.cell = cell{present: true, null: true, ref: e.ref}
	}
}

// markRef marks a null or a list an APPLY copied from a property. RediSearch
// holds them as references, which its distinct counts count, and its other
// reducers take for one value.
func (r *Row) markRef(name string) {
	if e := r.held(name); e != nil {
		e.ref = e.null || e.isArr
	}
}

// Value returns a value the row holds.
func (r *Row) Value(name string) (string, bool) {
	if e := r.held(name); e != nil {
		return e.shown(), true
	}
	return "", false
}

// Has reports whether the row holds a value under name.
func (r *Row) Has(name string) bool { return r.held(name) != nil }

// SetSource gives the row the indexed document it came from.
func (r *Row) SetSource(doc *Document) { r.source = doc }

// Source returns the indexed document the row came from, nil for a group.
func (r *Row) Source() *Document { return r.source }

// Names are the names of the values the row holds, in order.
func (r *Row) Names() iter.Seq[string] {
	return func(yield func(string) bool) {
		for i := range r.values {
			if !yield(r.values[i].name) {
				return
			}
		}
	}
}

// Len is how many values the row holds.
func (r *Row) Len() int { return len(r.values) }

// Number returns a value the row holds, or a document field it falls back
// to, when it is a number.
func (r *Row) Number(name string) (float64, bool) {
	if e := r.held(name); e != nil {
		return e.f, e.num
	}
	if r.doc != nil && !r.isMasked(name) {
		if f := r.idx.Field(name); f != nil && f.Type == FieldNumeric {
			if nums := r.doc.field(f.pos).nums; len(nums) > 0 {
				return nums[0], true
			}
		}
	}
	return 0, false
}

// PlainNumber returns a row value that is a number, not a JSON value's
// pair (which FORMAT EXPAND replies as its matches).
func (r *Row) PlainNumber(name string) (float64, bool) {
	if e := r.held(name); e != nil && e.isNumber() {
		return e.f, true
	}
	return 0, false
}

// IsList reports whether a row value is a list.
func (r *Row) IsList(name string) bool {
	e := r.held(name)
	return e != nil && e.isArr
}

// IsNull reports whether a row value is null: a GROUPBY key the rows lack.
func (r *Row) IsNull(name string) bool {
	e := r.held(name)
	return e != nil && (e.null || e.nullReply)
}

// JSONTyped reports whether name holds a JSON value whose type a copy
// would lose: a serialized array or object, or a pair replied as one text
// and compared as its first value.
func (r *Row) JSONTyped(name string) bool {
	e := r.held(name)
	return e != nil && (e.jtext || e.pair())
}

// Expanded returns the JSON values a LOAD gave name, for FORMAT EXPAND.
func (r *Row) Expanded(name string) ([]*store.JNode, bool) {
	if e := r.held(name); e != nil {
		return e.matches()
	}
	return nil, false
}

// Remove drops a row value.
func (r *Row) Remove(name string) {
	r.values = slices.DeleteFunc(r.values, func(e rowValue) bool { return e.name == name })
}

// Forget drops name from the row, and has it read nothing from the
// document: a key RediSearch made that no load fills.
func (r *Row) Forget(name string) {
	r.Remove(name)
	r.masked = append(r.masked, name)
}
