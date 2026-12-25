package search

import (
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Sent is a value as a coordinator is sent it, for WITHSORTKEYS and
// _REQUIRED_FIELDS: a number, a text, or neither, which the zero Sent is.
type Sent struct {
	kind sentKind
	num  float64
	text string
}

type sentKind uint8

const (
	sentNothing sentKind = iota
	sentNumber
	sentText
)

// SentNumber is a number to send.
func SentNumber(f float64) Sent { return Sent{kind: sentNumber, num: f} }

// SentText is a text to send.
func SentText(s string) Sent { return Sent{kind: sentText, text: s} }

// Wire is the value as it is sent, "#" and the number with 17 digits or "$"
// and the text; false for a null.
func (s Sent) Wire() (string, bool) {
	switch s.kind {
	case sentNumber:
		return "#" + formatC(s.num, 'g', 17), true
	case sentText:
		return "$" + s.text, true
	}
	return "", false
}

// Reply is the value as a result's field shows it, false for a null.
func (s Sent) Reply() (string, bool) {
	if s.kind == sentNumber {
		return FormatNumber(s.num), true
	}
	return s.text, s.kind == sentText
}

// AsNumber is a text read as the number it starts with, 0 if none.
func (s Sent) AsNumber() Sent {
	if s.kind != sentText {
		return s
	}
	f, _ := readNumber(s.text)
	return SentNumber(f)
}

// Rewrite is a text put through f.
func (s Sent) Rewrite(f func(string) string) Sent {
	if s.kind == sentText {
		s.text = f(s.text)
	}
	return s
}

// Sent is the value the row holds under name: of a JSON value's matches the
// first, nothing for a list.
func (r *Row) Sent(name string) Sent {
	e := r.held(name)
	if e == nil {
		return Sent{}
	}
	switch c := e.first(); {
	case c.null || c.isArr:
		return Sent{}
	case c.num:
		return SentNumber(c.f)
	default:
		return SentText(c.text())
	}
}

// Kept is the value the index keeps of a SORTABLE field for the row's
// document, as the query found it; false when it keeps none of the
// document's.
func (r *Row) Kept(f *Field) (Sent, bool) {
	doc := r.source
	if doc == nil || r.idx.JSON && doc.JSON == nil {
		doc = r.doc
	}
	if doc == nil {
		return Sent{}, false
	}
	for i := range r.idx.Fields {
		g := &r.idx.Fields[i]
		if !g.Sortable {
			continue
		}
		_, kept := JSONSortOf(r.idx, doc, g.Name, false)
		if kept || r.idx.Kept(doc, g) != (Sent{}) {
			return r.idx.Kept(doc, f), true
		}
	}
	return Sent{}, false
}

// Kept is the value the index keeps of a SORTABLE field: a text in lower
// case unless the field is UNF, and of several JSON values the first.
func (idx *Index) Kept(doc *Document, f *Field) Sent {
	var s Sent
	if doc.JSON != nil {
		v, ok := JSONSortOf(idx, doc, f.Name, false)
		if ok && v.Kind == JSONSortDuo {
			v = *v.Inner
		}
		switch {
		case !ok || v.Kind == JSONSortNull:
		case v.Kind == JSONSortNum:
			s = SentNumber(v.Num)
		default:
			s = SentText(v.Str)
		}
	} else if held := doc.field(f.pos); f.Type == FieldNumeric {
		if len(held.nums) > 0 {
			s = SentNumber(held.nums[0])
		}
	} else if len(held.raw) > 0 {
		s = SentText(held.raw[0])
	}
	if !f.UNF && (f.Type == FieldText || f.Type == FieldTag) {
		s = s.Rewrite(strings.ToLower)
	}
	return s
}

// NamedField is the schema field of a name, not of the hash field or path
// it reads.
func (idx *Index) NamedField(name string) *Field { return idx.fieldByName(name) }

// HoldsMatches reports whether name holds the matches of a JSON path, which
// read as the first of them.
func (r *Row) HoldsMatches(name string) bool {
	e := r.held(name)
	return e != nil && e.pair()
}

// Clone is a copy of the row that can change without it.
func (r *Row) Clone() *Row {
	c := *r
	c.values, c.masked = slices.Clone(r.values), slices.Clone(r.masked)
	return &c
}

// wholeJSON is the document as dialect 3 loads it: a list of one, which
// reads as the document.
func (r *Row) wholeJSON() {
	text := jsonText(r.doc)
	r.setDuoText("$", "["+text+"]", text)
	if r.expand {
		r.setExpanded("$", []*store.JNode{r.doc.JSON})
	}
}
