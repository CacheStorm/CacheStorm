package search

import (
	"math"
	"strconv"
	"strings"
)

// Reply key kinds, as RediSearch's reeval_key tells a value apart when it
// sends a sort key or a _REQUIRED_FIELDS value to the coordinator.
const (
	// KeyNone is a missing value, a null, an array or a map: a nil reply.
	KeyNone = iota
	// KeyNum is a number: "#" and the number as %.17g prints it.
	KeyNum
	// KeyStr is a string: "$" and the string.
	KeyStr
)

// ReplyKey is a value RediSearch sends a coordinator, as reeval_key reads
// an RSValue: a JSON pair (a trio) as its first value.
type ReplyKey struct {
	Kind int
	Str  string
	Num  float64
}

// Coerce is the value a key RediSearch knows as NUMERIC sends: a string
// read as a number, 0 when it reads as none (RSValue_ToNumber).
func (k ReplyKey) Coerce() ReplyKey {
	if k.Kind != KeyStr {
		return k
	}
	f, _ := parseCNumber(k.Str)
	return ReplyKey{Kind: KeyNum, Num: f}
}

// Format is the key's text in the reply, and false for a nil reply.
func (k ReplyKey) Format() (string, bool) {
	switch k.Kind {
	case KeyNum:
		return "#" + formatG17(k.Num), true
	case KeyStr:
		return "$" + k.Str, true
	}
	return "", false
}

// formatG17 is C's %.17g.
func formatG17(f float64) string {
	switch {
	case math.IsNaN(f):
		if math.Signbit(f) {
			return "-nan"
		}
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', 17, 64)
}

// ReplyKey is a row's value of name as reeval_key sends it.
func (r *Row) ReplyKey(name string) ReplyKey {
	c := r.plainCell(name).first()
	switch {
	case !c.present || c.null || c.isArr:
		return ReplyKey{}
	case c.num:
		return ReplyKey{Kind: KeyNum, Num: c.f}
	}
	return ReplyKey{Kind: KeyStr, Str: c.v}
}

// SortableField is the SORTABLE field of the name (not its path or hash
// field), whose key reads the document's sorting vector.
func (idx *Index) SortableField(name string) *Field {
	if f := idx.fieldByName(name); f != nil && f.Sortable {
		return f
	}
	return nil
}

// SortingValue is a document's sorting vector value of a SORTABLE field:
// a number, or the text, lowercased unless UNF; a JSON array as its first
// value.
func SortingValue(idx *Index, doc *Document, f *Field) ReplyKey {
	if doc.JSON != nil {
		v, ok := JSONSortOf(idx, doc, f.Name, false)
		if !ok {
			return ReplyKey{}
		}
		if v.Kind == JSONSortDuo {
			v = *v.Inner
		}
		switch v.Kind {
		case JSONSortNum:
			return ReplyKey{Kind: KeyNum, Num: v.Num}
		case JSONSortStr:
			return ReplyKey{Kind: KeyStr, Str: v.Str}
		}
		return ReplyKey{}
	}
	df := doc.field(f.pos)
	if f.Type == FieldNumeric {
		if len(df.nums) == 0 {
			return ReplyKey{}
		}
		return ReplyKey{Kind: KeyNum, Num: df.nums[0]}
	}
	if len(df.raw) == 0 {
		return ReplyKey{}
	}
	s := df.raw[0]
	if !f.UNF && (f.Type == FieldText || f.Type == FieldTag) {
		s = strings.ToLower(s)
	}
	return ReplyKey{Kind: KeyStr, Str: s}
}

// HasSortingVector reports whether a document has a sorting vector:
// RediSearch makes one when it indexes a value of a SORTABLE field, and a
// key of a SORTABLE field reads it (a field without a value as nil).
func HasSortingVector(idx *Index, doc *Document) bool {
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.Sortable && SortingValue(idx, doc, f).Kind != KeyNone {
			return true
		}
	}
	return false
}

// LoadedKey is a document's field as a loader with the schema loads it: a
// NUMERIC field as a number, a JSON value as its (first) value.
func LoadedKey(idx *Index, doc *Document, name string, multi bool) ReplyKey {
	if doc.JSON != nil {
		v, ok := JSONSortOf(idx, doc, name, multi)
		if !ok {
			return ReplyKey{}
		}
		if v.Kind == JSONSortDuo {
			v = *v.Inner
		}
		switch v.Kind {
		case JSONSortNum:
			return ReplyKey{Kind: KeyNum, Num: v.Num}
		case JSONSortStr:
			return ReplyKey{Kind: KeyStr, Str: v.Str}
		}
		return ReplyKey{}
	}
	f := idx.Field(name)
	if f != nil && f.Type == FieldNumeric {
		if nums := doc.field(f.pos).nums; len(nums) > 0 {
			return ReplyKey{Kind: KeyNum, Num: nums[0]}
		}
		return ReplyKey{}
	}
	v, ok := FieldValue(idx, doc, name)
	if !ok {
		return ReplyKey{}
	}
	return ReplyKey{Kind: KeyStr, Str: v}
}

// NamedField is the schema field of the name (not its path), as
// RediSearch's lookups find a key's field.
func (idx *Index) NamedField(name string) *Field { return idx.fieldByName(name) }
