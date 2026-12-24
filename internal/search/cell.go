package search

import (
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// cell is a row's value of a property.
type cell struct {
	v       string
	f       float64
	present bool
	num     bool
	null    bool
	ref     bool
	lit     bool
	isArr   bool
	arr     []cell
	// duo marks a dialect 3 JSON value: v is the reply's text, f the
	// number it compares as.
	duo bool
	// sduo marks a JSON value replied as v and read as its first value,
	// the string ds.
	sduo bool
	ds   string
	// dnull marks a JSON value replied as v and compared as a null.
	dnull bool
	// jtext marks a serialized JSON array or object.
	jtext bool
	// js holds what a JSON value replies besides v, if anything.
	js *cellJSON
}

// cellJSON is what a JSON value's cell replies besides its text: its
// matches, which FORMAT EXPAND replies, and (before dialect 3) the
// serialized matches of a pair the text holds the first value of, which
// a list replies.
type cellJSON struct {
	exp []*store.JNode
	mid string
}

// matches returns the JSON matches FORMAT EXPAND replies for c.
func (c *cell) matches() ([]*store.JNode, bool) {
	if c.js == nil || c.js.exp == nil {
		return nil, false
	}
	return c.js.exp, true
}

// middle returns the serialized matches of a pair c replies (before
// dialect 3) as its first value, or "".
func (c *cell) middle() string {
	if c.js == nil {
		return ""
	}
	return c.js.mid
}

func (r *Row) cell(field string) cell {
	name := strings.TrimPrefix(field, "@")
	if c, ok := r.multiCell(name); ok {
		return c
	}
	c := r.plainCell(name)
	if ms, ok := r.expanded[name]; ok && c.present && !c.null {
		c.js = &cellJSON{exp: ms}
	}
	if m, ok := r.middle[name]; ok && c.present {
		if c.js == nil {
			c.js = &cellJSON{}
		}
		c.js.mid = m
	}
	return c
}

// multiCell is the value dialect 3 reads of a JSON document's field or
// path the row has not loaded: the pair (and with FORMAT EXPAND the
// matches) LOAD would give it, as RediSearch loads it for the step.
func (r *Row) multiCell(name string) (cell, bool) {
	if !r.multi || r.doc == nil || r.doc.JSON == nil || r.masked[name] {
		return cell{}, false
	}
	if _, ok := r.Value(name); ok {
		return cell{}, false
	}
	if _, ok := jsonMatches(r.idx, r.doc, name); !ok {
		return cell{}, false
	}
	tmp := &Row{doc: r.doc, idx: r.idx, multi: true, expand: r.expand}
	tmp.LoadAs(name, name)
	if _, ok := tmp.Value(name); !ok {
		return cell{}, false
	}
	return tmp.cell(name), true
}

func (r *Row) plainCell(name string) cell {
	v, ok := r.Get(name)
	if !ok {
		return cell{}
	}
	if r.duoNull[name] {
		return cell{v: v, present: true, dnull: true}
	}
	if r.IsNull(name) {
		return cell{present: true, null: true, ref: r.refs[name]}
	}
	if r.lists[name] {
		return cell{v: v, present: true, isArr: true, arr: r.arrays[name], ref: r.refs[name]}
	}
	if s, ok := r.duoText[name]; ok {
		return cell{v: v, present: true, sduo: true, ds: s}
	}
	f, num := r.Number(name)
	return cell{v: v, f: f, present: true, num: num, lit: r.lit[name], duo: r.duo[name], jtext: r.jsonText[name]}
}

// number is the number c is, or that its whole text reads as.
func (c cell) number() (float64, bool) {
	if !c.present || c.null || c.isArr {
		return 0, false
	}
	if c.num {
		return c.f, true
	}
	if c.sduo {
		return readNumber(c.ds)
	}
	if c.dnull {
		return 0, false
	}
	return readNumber(c.v)
}

// items are the numbers STDDEV and QUANTILE read: a value's, or each of a
// list's.
func (c cell) items() []cell {
	// A list an APPLY copied is a reference in RediSearch, which its
	// reducers take for one value, not a list.
	if c.isArr && !c.ref {
		return c.arr
	}
	return []cell{c}
}

// pair reports whether c is a dialect 3 JSON value's pair.
func (c cell) pair() bool { return c.sduo || c.dnull || c.num && c.duo }

// first is a JSON value's pair as its first value.
func (c cell) first() cell {
	switch {
	case c.sduo:
		return cell{v: c.ds, present: true}
	case c.dnull:
		return cell{present: true, null: true}
	case c.duo:
		return cell{v: FormatNumber(c.f), f: c.f, num: true, present: true}
	}
	return c
}
