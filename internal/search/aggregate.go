package search

import (
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Row is one FT.AGGREGATE row: named values in order, and the document it
// came from, whose fields steps may read without LOAD.
type Row struct {
	Names  []string
	Values []string
	doc    *Document
	idx    *Index
	// lists are the values a TOLIST or RANDOM_SAMPLE reducer made: their
	// items joined by NULs, replied as arrays.
	lists map[string]bool
	nulls map[string]bool
	// refs mark the nulls and lists an APPLY copied from a property:
	// RediSearch holds them as references, which its distinct counts
	// count, and its other reducers take for one value.
	refs map[string]bool
	// lit marks strings RediSearch made itself rather than read.
	lit map[string]bool
	// multi reads a JSON document's values as dialect 3 does
	// (FieldValueMulti), comparing them by their first value.
	multi bool
	// jsonText marks serialized JSON arrays and objects LOAD read.
	jsonText map[string]bool
	// duo marks the dialect 3 JSON values that compare as a number
	// other than their text.
	duo map[string]bool
	// duoText holds the first value of a dialect 3 JSON value whose first
	// value is a string: the row replies the serialized matches, and
	// compares, groups and computes with that first value.
	duoText map[string]string
	// duoNull marks a dialect 3 JSON value whose first value is null.
	duoNull map[string]bool
	// middle holds the serialized matches of a pair the row replies as
	// its first value (before dialect 3), which a list replies.
	middle map[string]string
	// expand keeps the JSON values LOAD read, for FORMAT EXPAND.
	expand   bool
	expanded map[string][]*store.JNode
	// masked are names a LOAD ... AS gave a field the document lacks:
	// they no longer read the document's field of that name.
	masked map[string]bool
	// arrays hold the items of the lists.
	arrays map[string][]cell
	// numv holds, at full precision, the values that are numbers to
	// RediSearch, which hashes and compares them as such.
	numv map[string]float64
	// docID orders a document's row as RediSearch's document id does.
	docID int64
	// noDocID marks a grouped row that sets no document id: RediSearch's
	// result keeps the one it held, which a sorter's ties then compare.
	noDocID bool
	// terms are the query terms the row's document matched; a sorter
	// drops them with the rest of its index result.
	terms    []string
	hasTerms bool
	// score is what a sorter by score reads (FT.HYBRID's merged score).
	score float64
}

// SetMatchedTerms gives the row its document's matched query terms.
func (r *Row) SetMatchedTerms(terms []string) { r.terms, r.hasTerms = terms, true }

// SetDocID gives the row its document's place in the index's order, from 1.
func (r *Row) SetDocID(id int64) { r.docID = id }

// SetNumber sets a row value RediSearch holds as a number, from its text.
func (r *Row) SetNumber(name, value string) {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		r.Set(name, value)
		return
	}
	r.SetFloat(name, f)
}

// SetFloat sets a number, shown as RediSearch prints numbers.
func (r *Row) SetFloat(name string, f float64) {
	r.Set(name, FormatNumber(f))
	if r.numv == nil {
		r.numv = make(map[string]float64)
	}
	r.numv[name] = f
}

// Number returns a value the row holds, or a document field it falls back
// to, when it is a number.
func (r *Row) Number(name string) (float64, bool) {
	if _, ok := r.Value(name); ok {
		f, ok := r.numv[name]
		return f, ok
	}
	if r.doc != nil && !r.masked[name] {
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
	if r.duo[name] {
		return 0, false
	}
	if _, ok := r.Value(name); !ok {
		return 0, false
	}
	f, ok := r.numv[name]
	return f, ok
}

// IsList reports whether a row value is a list.
func (r *Row) IsList(name string) bool { return r.lists[name] }

// ListItem is an item of a list value; Null items reply as null.
type ListItem struct {
	Value string
	Null  bool
	// Num marks a number, F.
	Num bool
	F   float64
	// List marks an item that is a list itself, of Items.
	List  bool
	Items []ListItem
}

// ListItems returns a list value's items.
func (r *Row) ListItems(name string) []ListItem { return listItems(r.arrays[name]) }

func listItems(cells []cell) []ListItem {
	out := make([]ListItem, 0, len(cells))
	for _, c := range cells {
		if c.isArr {
			out = append(out, ListItem{List: true, Items: listItems(c.arr)})
			continue
		}
		v, mid := c.v, c.middle()
		if mid != "" {
			v = mid
		}
		out = append(out, ListItem{Value: v, Null: c.null && mid == "", Num: c.num && !c.duo && !c.sduo, F: c.f})
	}
	return out
}

func (r *Row) setList(name string, items []cell) {
	vals := make([]string, len(items))
	for i, c := range items {
		vals[i] = c.v
	}
	r.Set(name, strings.Join(vals, "\x00"))
	if r.lists == nil {
		r.lists = make(map[string]bool)
	}
	if r.arrays == nil {
		r.arrays = make(map[string][]cell)
	}
	r.lists[name] = true
	r.arrays[name] = items
}

// IsNull reports whether a row value is null: a GROUPBY key the rows lack.
func (r *Row) IsNull(name string) bool { return r.nulls[name] }

func (r *Row) markLiteral(name string) {
	if r.lit == nil {
		r.lit = make(map[string]bool)
	}
	r.lit[name] = true
}

func (r *Row) markNull(name string) {
	if r.nulls == nil {
		r.nulls = make(map[string]bool)
	}
	r.nulls[name] = true
}

func (r *Row) markNullRef(name string) {
	r.markNull(name)
	r.markRef(name)
}

// markRef marks a value an APPLY copied from a property.
func (r *Row) markRef(name string) {
	if r.refs == nil {
		r.refs = make(map[string]bool)
	}
	r.refs[name] = true
}

// Get returns a row value by name (without the @), falling back to the
// document's fields.
func (r *Row) Get(name string) (string, bool) {
	for i, n := range r.Names {
		if n == name {
			return r.Values[i], true
		}
	}
	if r.doc != nil && !r.masked[name] {
		if r.multi {
			if r.doc.JSON != nil {
				// A SORTABLE field reads its sorting vector's value,
				// nothing for a null.
				if f := r.idx.fieldByName(name); f != nil && f.Sortable {
					v, ok := JSONSortOf(r.idx, r.doc, name, true)
					if !ok || v.Kind == JSONSortNull {
						return "", false
					}
					r.setSortValue(name, v)
					return r.Value(name)
				}
			}
			return FieldValueMulti(r.idx, r.doc, name)
		}
		if r.doc.JSON != nil {
			// A SORTABLE JSON field reads its sorting vector's value: an
			// array's first value, nothing for a null.
			if f := r.idx.fieldByName(name); f != nil && f.Sortable {
				v, ok := JSONSortOf(r.idx, r.doc, name, false)
				if !ok || v.Kind == JSONSortNull {
					return "", false
				}
				r.setSortValue(name, v)
				return r.Value(name)
			}
			// Any other field RediSearch loads implicitly as LOAD does:
			// an array or object serialized.
			if _, ok := firstJSONMatch(r.idx, r.doc, name); ok {
				r.LoadAs(name, name)
				return r.Value(name)
			}
		}
		return FieldValue(r.idx, r.doc, name)
	}
	return "", false
}

// setSortValue holds a JSON sorting vector value in the row: a pair
// (an array's) keeps its first value to compare.
func (r *Row) setSortValue(name string, v JSONSortValue) {
	inner := v
	if v.Kind == JSONSortDuo {
		inner = *v.Inner
	}
	defer func() {
		if v.Kind == JSONSortDuo && v.Out != v.Mid {
			// Before dialect 3 the row replies the first value, an
			// array the serialized matches.
			if r.middle == nil {
				r.middle = make(map[string]string)
			}
			r.middle[name] = v.Mid
		}
	}()
	switch {
	case inner.Kind == JSONSortNum && v.Kind == JSONSortDuo:
		r.setDuo(name, v.Out, inner.Num)
	case inner.Kind == JSONSortNum:
		r.SetFloat(name, inner.Num)
	case v.Kind == JSONSortDuo && inner.Kind == JSONSortNull:
		r.setDuoNull(name, v.Out)
		if !r.multi {
			// Before dialect 3 the reply sends the first value: a null.
			r.markNull(name)
		}
	case v.Kind == JSONSortDuo:
		r.setDuoText(name, v.Out, inner.Str)
	default:
		r.Set(name, v.Out)
	}
}

// Forget drops name from the row, and has it read nothing from the
// document: a key RediSearch made that no load fills.
func (r *Row) Forget(name string) {
	for i, n := range r.Names {
		if n == name {
			r.Set(name, "")
			r.Names = append(r.Names[:i], r.Names[i+1:]...)
			r.Values = append(r.Values[:i], r.Values[i+1:]...)
			break
		}
	}
	if r.masked == nil {
		r.masked = make(map[string]bool)
	}
	r.masked[name] = true
}

// JSONTyped reports whether name holds a JSON value whose type a copy
// would lose: a serialized array or object, or a pair replied as one text
// and compared as its first value.
func (r *Row) JSONTyped(name string) bool {
	_, ok := r.duoText[name]
	return ok || r.jsonText[name] || r.duo[name] || r.duoNull[name]
}

// SetMulti has the row read a JSON document's values as dialect 3 does,
// and with expand keep them for FORMAT EXPAND.
func (r *Row) SetMulti(expand bool) { r.multi, r.expand = true, expand }

// LoadMulti loads a JSON value as dialect 3 reads it, and reports
// whether it did: false for a row that does not read so, a hash document,
// or a SORTABLE field of one value.
func (r *Row) LoadMulti(name string) bool {
	if !r.multi || r.doc == nil || r.doc.JSON == nil {
		return false
	}
	if _, ok := jsonMatches(r.idx, r.doc, name); !ok {
		return false
	}
	r.LoadAs(name, name)
	return true
}

// Expanded returns the JSON values a LOAD gave name, for FORMAT EXPAND.
func (r *Row) Expanded(name string) ([]*store.JNode, bool) {
	ms, ok := r.expanded[name]
	return ms, ok
}

// Set adds or replaces a row value.
// setDuo sets a value that replies as text and compares as a number.
func (r *Row) setDuo(name, text string, f float64) {
	r.Set(name, text)
	if r.numv == nil {
		r.numv = make(map[string]float64)
	}
	if r.duo == nil {
		r.duo = make(map[string]bool)
	}
	r.numv[name], r.duo[name] = f, true
}

// setExpanded keeps the JSON matches FORMAT EXPAND replies for name.
func (r *Row) setExpanded(name string, ms []*store.JNode) {
	if r.expanded == nil {
		r.expanded = make(map[string][]*store.JNode)
	}
	r.expanded[name] = ms
}

// setCell sets a value as a reducer returns what it holds: a JSON value
// keeps its pair, its serialized form and its matches.
func (r *Row) setCell(name string, c cell) {
	switch {
	case c.isArr:
		r.setList(name, c.arr)
	case c.num && c.duo:
		r.setDuo(name, c.v, c.f)
	case c.sduo:
		r.setDuoText(name, c.v, c.ds)
	case c.dnull:
		r.setDuoNull(name, c.v)
		if c.middle() != "" {
			// Before dialect 3 the reply sends the first value.
			r.markNull(name)
		}
	case c.num:
		r.SetFloat(name, c.f)
	default:
		r.Set(name, c.v)
		if c.jtext {
			if r.jsonText == nil {
				r.jsonText = make(map[string]bool)
			}
			r.jsonText[name] = true
		}
		if c.lit {
			r.markLiteral(name)
		}
	}
	if ms, ok := c.matches(); ok {
		r.setExpanded(name, ms)
	}
	if m := c.middle(); m != "" {
		if r.middle == nil {
			r.middle = make(map[string]string)
		}
		r.middle[name] = m
	}
}

// setDuoText sets a value that replies as text and otherwise reads as
// its first value, a string.
func (r *Row) setDuoText(name, text, first string) {
	r.Set(name, text)
	if r.duoText == nil {
		r.duoText = make(map[string]string)
	}
	r.duoText[name] = first
}

// setDuoNull sets a value that replies as text and compares as a null.
func (r *Row) setDuoNull(name, text string) {
	r.Set(name, text)
	if r.duoNull == nil {
		r.duoNull = make(map[string]bool)
	}
	r.duoNull[name] = true
}

func (r *Row) Set(name, value string) {
	delete(r.jsonText, name)
	delete(r.duoText, name)
	delete(r.duoNull, name)
	delete(r.middle, name)
	delete(r.masked, name)
	delete(r.duo, name)
	delete(r.expanded, name)
	delete(r.nulls, name)
	delete(r.refs, name)
	delete(r.numv, name)
	delete(r.lit, name)
	delete(r.lists, name)
	delete(r.arrays, name)
	for i, n := range r.Names {
		if n == name {
			r.Values[i] = value
			return
		}
	}
	r.Names = append(r.Names, name)
	r.Values = append(r.Values, value)
}

// NewRow starts a row for doc.
func (idx *Index) NewRow(doc *Document) *Row { return &Row{doc: doc, idx: idx} }

// Load copies the named fields (attributes, hash fields or JSON paths)
// into the row; "*" loads every hash field or the JSON document.
func (r *Row) Load(names []string) {
	for _, n := range names {
		n = strings.TrimPrefix(n, "@")
		if n == "*" {
			r.LoadAll(nil)
			continue
		}
		r.LoadAs(n, n)
	}
}

// LoadAll copies every field of the document into the row (a JSON
// document as $), but those skip reports: RediSearch's LOAD * leaves the
// values a step of the query wrote.
func (r *Row) LoadAll(skip func(name string) bool) {
	if r.doc == nil {
		return
	}
	if r.doc.JSON != nil {
		if skip == nil || !skip("$") {
			if r.multi {
				r.Set("$", "["+jsonText(r.doc)+"]")
				if r.expand {
					if r.expanded == nil {
						r.expanded = make(map[string][]*store.JNode)
					}
					r.expanded["$"] = []*store.JNode{r.doc.JSON}
				}
			} else {
				r.Set("$", jsonText(r.doc))
			}
		}
		return
	}
	for _, kv := range r.doc.Fields {
		if skip == nil || !skip(kv[0]) {
			r.Set(kv[0], kv[1])
		}
	}
}

// LoadAs copies a field into the row under another name; __key is the
// document's key.
func (r *Row) LoadAs(name, as string) {
	if name == "__key" {
		r.Set(as, r.doc.Key)
		return
	}
	if r.multi {
		if ms, ok := jsonMatches(r.idx, r.doc, name); ok {
			// RediSearch's value pairs the serialized matches, which the
			// reply sends, with the first value, which compares.
			first, ok := firstJSONValue(ms)
			if !ok {
				// No value: the name reads nothing, not the document.
				if r.masked == nil {
					r.masked = make(map[string]bool)
				}
				r.masked[as] = true
				return
			}
			out, _ := FieldValueMulti(r.idx, r.doc, name)
			switch first.Kind {
			case store.JInt, store.JUint, store.JFloat:
				if f, err := strconv.ParseFloat(jsonOut(first), 64); err == nil {
					r.setDuo(as, out, f)
				} else {
					r.Set(as, out)
				}
			case store.JBool:
				f := 0.0
				if first.Bool {
					f = 1
				}
				r.setDuo(as, out, f)
			case store.JString:
				r.setDuoText(as, out, first.Str)
			case store.JNull:
				r.setDuoNull(as, out)
			default:
				r.Set(as, out)
			}
			if r.expand {
				if r.expanded == nil {
					r.expanded = make(map[string][]*store.JNode)
				}
				r.expanded[as] = ms
			}
			return
		}
	}
	if r.doc.JSON != nil && r.multi {
		// From dialect 3 a SORTABLE single value comes from the sorting
		// vector, which holds nothing for a null.
		if v, ok := JSONSortOf(r.idx, r.doc, name, true); !ok || v.Kind == JSONSortNull {
			r.mask(as, name)
			if as == name {
				if r.masked == nil {
					r.masked = make(map[string]bool)
				}
				r.masked[as] = true
			}
			return
		}
	}
	if r.doc.JSON != nil {
		if first, ok := firstJSONMatch(r.idx, r.doc, name); ok {
			// RediSearch loads the first match, also of a SORTABLE field
			// (before dialect 3 it reloads those): an array or object
			// serialized, a boolean as a number, a null as null.
			switch first.Kind {
			case store.JNull:
				r.Set(as, "")
				r.markNull(as)
			case store.JBool:
				if first.Bool {
					r.SetFloat(as, 1)
				} else {
					r.SetFloat(as, 0)
				}
			case store.JInt, store.JUint, store.JFloat:
				r.SetNumber(as, jsonOut(first))
			default:
				r.Set(as, jsonOut(first))
				if first.Kind == store.JArray || first.Kind == store.JObject {
					// A serialized array or object, which a sort fails to
					// read as a number.
					if r.jsonText == nil {
						r.jsonText = make(map[string]bool)
					}
					r.jsonText[as] = true
				}
			}
			return
		}
	}
	if v, ok := FieldValue(r.idx, r.doc, name); ok {
		if f := r.idx.Field(name); f != nil && f.Type == FieldNumeric {
			if nums := r.doc.field(f.pos).nums; len(nums) > 0 {
				r.SetFloat(as, nums[0])
				return
			}
		}
		r.Set(as, v)
		return
	}
	r.mask(as, name)
}

// mask has as, which a LOAD gave a field the document lacks, read
// nothing instead of the document's own field of that name.
func (r *Row) mask(as, name string) {
	if as != name {
		if r.masked == nil {
			r.masked = make(map[string]bool)
		}
		r.masked[as] = true
	}
}

// FieldValue returns what RETURN or LOAD shows for name: an attribute's
// value, a hash field, or a JSON path's first match.
func FieldValue(idx *Index, doc *Document, name string) (string, bool) {
	if doc.JSON != nil {
		if f := idx.Field(name); f != nil {
			if ms := f.path.Eval(doc.JSON); len(ms) > 0 {
				return jsonOut(ms[0].Node), true
			}
			return "", false
		}
		if strings.HasPrefix(name, "$") {
			p, err := parseJSONPathCached(name)
			if err == nil {
				if ms := p.Eval(doc.JSON); len(ms) > 0 {
					return jsonOut(ms[0].Node), true
				}
			}
		}
		return "", false
	}
	if f := idx.Field(name); f != nil {
		// A NUMERIC field reads as the number it holds.
		if nums := doc.field(f.pos).nums; f.Type == FieldNumeric && len(nums) > 0 {
			return FormatNumber(nums[0]), true
		}
		if raw := doc.field(f.pos).raw; len(raw) > 0 {
			return raw[0], true
		}
		return doc.HashField(f.Identifier)
	}
	return doc.HashField(name)
}

// FieldValueMulti is FieldValue as RediSearch replies a JSON document's
// values from dialect 3 on: every match of the path, serialized as a JSON
// array, and the whole document as [doc]; a SORTABLE field of a path that
// names one value keeps the value its sorting vector holds. A hash
// document's values are FieldValue's.
func FieldValueMulti(idx *Index, doc *Document, name string) (string, bool) {
	ms, ok := jsonMatches(idx, doc, name)
	if !ok {
		if doc.JSON != nil {
			// A SORTABLE field's single value, from its sorting vector,
			// which a null leaves empty.
			if v, ok := JSONSortOf(idx, doc, name, true); ok && v.Kind != JSONSortNull {
				return v.Out, true
			}
			return "", false
		}
		return FieldValue(idx, doc, name)
	}
	if _, ok := firstJSONValue(ms); !ok {
		// RediSearch loads no value without a first one (an empty
		// array).
		return "", false
	}
	out := []byte{'['}
	for i, m := range ms {
		if i > 0 {
			out = append(out, ',')
		}
		out = store.AppendJSON(out, m)
	}
	return string(append(out, ']')), true
}

// JSONMatches are the values a JSON document's field or path matches, as
// FORMAT EXPAND replies them; false for a hash document, or a SORTABLE
// field of one value, whose value is replied as it is.
func JSONMatches(idx *Index, doc *Document, name string) ([]*store.JNode, bool) {
	return jsonMatches(idx, doc, name)
}

func jsonMatches(idx *Index, doc *Document, name string) ([]*store.JNode, bool) {
	if doc.JSON == nil {
		return nil, false
	}
	var p *store.JSONPath
	if f := idx.fieldByName(name); f != nil {
		if f.Sortable {
			// The sorting vector holds a path's single value as it is, an
			// array or several values as RediSearch's pair of the first
			// value and the matches (JSON_LoadDocumentField).
			ms := f.path.Eval(doc.JSON)
			if len(ms) == 1 && ms[0].Node.Kind != store.JArray {
				return nil, false
			}
		}
		p = f.path
	} else if name == "$" {
		return []*store.JNode{doc.JSON}, true
	} else if strings.HasPrefix(name, "$") {
		var err error
		if p, err = parseJSONPathCached(name); err != nil {
			return nil, true
		}
	} else {
		return nil, true
	}
	ms := p.Eval(doc.JSON)
	out := make([]*store.JNode, len(ms))
	for i, m := range ms {
		out[i] = m.Node
	}
	return out, true
}

// JSON sort value kinds, as RediSearch's RSValue types.
const (
	JSONSortNum = iota
	JSONSortStr
	JSONSortNull
	JSONSortDuo
)

// JSONSortValue is the value RediSearch sorts a JSON document by, and Out
// what the reply shows (nothing for a null).
type JSONSortValue struct {
	Kind  int
	Num   float64
	Str   string
	Inner *JSONSortValue
	Out   string
	// Mid is a pair's serialized matches, which a reply sends for a pair
	// inside an array.
	Mid string
}

func jsonScalarValue(n *store.JNode) JSONSortValue {
	switch n.Kind {
	case store.JInt:
		return JSONSortValue{Kind: JSONSortNum, Num: float64(n.Int), Out: jsonOut(n)}
	case store.JUint:
		return JSONSortValue{Kind: JSONSortNum, Num: float64(n.Uint), Out: jsonOut(n)}
	case store.JFloat:
		return JSONSortValue{Kind: JSONSortNum, Num: n.Float, Out: jsonOut(n)}
	case store.JBool:
		if n.Bool {
			return JSONSortValue{Kind: JSONSortNum, Num: 1, Out: "1"}
		}
		return JSONSortValue{Kind: JSONSortNum, Num: 0, Out: "0"}
	case store.JNull:
		return JSONSortValue{Kind: JSONSortNull}
	case store.JString:
		return JSONSortValue{Kind: JSONSortStr, Str: n.Str, Out: n.Str}
	}
	out := jsonOut(n)
	return JSONSortValue{Kind: JSONSortStr, Str: out, Out: out}
}

// JSONSortOf is a JSON document's sort value for a field or path: a
// SORTABLE field's sorting vector value (an array's pair of its first
// value and its matches), or the value RediSearch loads, which from
// dialect 3 on (multi) pairs the first value with the serialized matches.
func JSONSortOf(idx *Index, doc *Document, name string, multi bool) (JSONSortValue, bool) {
	if doc.JSON == nil {
		return JSONSortValue{}, false
	}
	f := idx.fieldByName(name)
	var p *store.JSONPath
	switch {
	case f != nil:
		p = f.path
	case strings.HasPrefix(name, "$"):
		var err error
		if p, err = parseJSONPathCached(name); err != nil {
			return JSONSortValue{}, false
		}
	default:
		return JSONSortValue{}, false
	}
	var ms []*store.JNode
	for _, m := range p.Eval(doc.JSON) {
		ms = append(ms, m.Node)
	}
	if len(ms) == 0 {
		return JSONSortValue{}, false
	}
	duo := func(out string) (JSONSortValue, bool) {
		first, ok := firstJSONValue(ms)
		if !ok {
			return JSONSortValue{}, false
		}
		inner := jsonScalarValue(first)
		mid := out
		if !multi {
			out = inner.Out
		}
		return JSONSortValue{Kind: JSONSortDuo, Inner: &inner, Out: out, Mid: mid}, true
	}
	serialized := func() string {
		b := []byte{'['}
		for i, m := range ms {
			if i > 0 {
				b = append(b, ',')
			}
			b = store.AppendJSON(b, m)
		}
		return string(append(b, ']'))
	}
	single := len(ms) == 1 && ms[0].Kind != store.JArray
	switch {
	case f != nil && f.Sortable && single:
		// A null leaves the sorting vector empty: no sort key.
		if ms[0].Kind == store.JNull {
			return JSONSortValue{}, false
		}
		return jsonScalarValue(ms[0]), true
	case f != nil && f.Sortable:
		return duo(serialized())
	case multi:
		return duo(serialized())
	}
	return jsonScalarValue(ms[0]), true
}

// fieldByName is the schema field of the name (not its path), as
// RediSearch's lookups find them.
func (idx *Index) fieldByName(name string) *Field {
	for i := range idx.Fields {
		if idx.Fields[i].Name == name {
			return &idx.Fields[i]
		}
	}
	return nil
}

// CompareJSONSort is RediSearch 8.12's RSValue_Cmp with an error status:
// numbers compare as numbers (a NaN equal to any), strings as bytes, a
// null below all, a pair by its first value; a number against a string
// reads the string as Rust parses an f64 and fails when it cannot, and a
// string against a pair compares with the empty string.
func CompareJSONSort(a, b JSONSortValue) (int, error) {
	errConvert := errors.New("Error converting string") //nolint:staticcheck // RediSearch's reply text
	num := func(x, y float64) int {
		if x != x || y != y {
			return 0
		}
		return cmpNum(x, y)
	}
	switch {
	case a.Kind == JSONSortNull && b.Kind == JSONSortNull:
		return 0, nil
	case a.Kind == JSONSortNull:
		return -1, nil
	case b.Kind == JSONSortNull:
		return 1, nil
	case a.Kind == JSONSortDuo && b.Kind == JSONSortDuo:
		return CompareJSONSort(*a.Inner, *b.Inner)
	case a.Kind == JSONSortStr && b.Kind == JSONSortDuo:
		return strings.Compare(a.Str, ""), nil
	case a.Kind == JSONSortDuo && b.Kind == JSONSortStr:
		return strings.Compare("", b.Str), nil
	}
	toNum := func(v JSONSortValue) (float64, bool) {
		if v.Kind == JSONSortDuo {
			v = *v.Inner
		}
		switch v.Kind {
		case JSONSortNum:
			return v.Num, true
		case JSONSortStr:
			f, msg := rustParseFloat(v.Str)
			return f, msg == ""
		}
		return 0, false
	}
	switch {
	case a.Kind == JSONSortStr && b.Kind == JSONSortStr:
		return strings.Compare(a.Str, b.Str), nil
	case a.Kind == JSONSortNum && b.Kind == JSONSortNum:
		return num(a.Num, b.Num), nil
	}
	x, okA := toNum(a)
	y, okB := toNum(b)
	if !okA || !okB {
		return 0, errConvert
	}
	return num(x, y), nil
}

// JSONNull reports whether a JSON document's field or path first matches
// null, which RediSearch loads (before dialect 3) as a null.
func JSONNull(idx *Index, doc *Document, name string) bool {
	if doc.JSON == nil {
		return false
	}
	n, ok := firstJSONMatch(idx, doc, name)
	return ok && n.Kind == store.JNull
}

// firstJSONMatch is the first match of a JSON document's field or path.
func firstJSONMatch(idx *Index, doc *Document, name string) (*store.JNode, bool) {
	var p *store.JSONPath
	if f := idx.fieldByName(name); f != nil {
		p = f.path
	} else if strings.HasPrefix(name, "$") {
		var err error
		if p, err = parseJSONPathCached(name); err != nil {
			return nil, false
		}
	} else {
		return nil, false
	}
	ms := p.Eval(doc.JSON)
	if len(ms) == 0 {
		return nil, false
	}
	return ms[0].Node, true
}

// firstJSONValue is the value RediSearch compares a dialect 3 match list
// by: the first match, or that match's first item when it is an array;
// false when there is none.
func firstJSONValue(ms []*store.JNode) (*store.JNode, bool) {
	if len(ms) == 0 {
		return nil, false
	}
	n := ms[0]
	if n.Kind == store.JArray {
		if len(n.Arr) == 0 {
			return nil, false
		}
		n = n.Arr[0]
	}
	return n, true
}

// Reducer is one GROUPBY reducer.
type Reducer struct {
	Fn   string
	Args []string
	As   string
	// AsSet is set when AS gave the name, empty as it may be.
	AsSet bool
	// Tail holds the command's arguments after the reducer's own, which
	// RediSearch's double reader reads on into.
	Tail []string
	// Params are QUANTILE's percentile and resolution, or RANDOM_SAMPLE's
	// size, as the reducer's factory read them.
	Params    [2]float64
	HasParams bool
}

// Name is the field the reducer's value goes to.
func (red Reducer) Name() string {
	if red.As != "" || red.AsSet {
		return red.As
	}
	// RediSearch joins the arguments with commas: quantilen,0.5.
	return "__generated_alias" + strings.ToLower(red.Fn) + strings.ToLower(strings.Join(trimAt(red.Args), ","))
}

// Group groups rows by the props and runs the reducers on each group.
func Group(rows []*Row, props []string, reducers []Reducer) ([]*Row, error) {
	return group(rows, props, reducers, false)
}

// GroupExact groups rows as RediSearch 8.10 does: by the values
// themselves (8.2 groups by a 64-bit hash of them, which two groups can
// share), in the order they first come.
func GroupExact(rows []*Row, props []string, reducers []Reducer) ([]*Row, error) {
	return group(rows, props, reducers, true)
}

func group(rows []*Row, props []string, reducers []Reducer, exact bool) ([]*Row, error) {
	type group struct {
		key  []string
		null []bool
		ref  []bool
		num  []bool
		f    []float64
		duo  []bool
		ds   []*string
		dn   []bool
		exp  [][]*store.JNode
		// left marks a pair replied as its first value (before dialect 3).
		left []bool
		rows []*Row
	}
	// Groups come in the order RediSearch's hash table holds their hashes;
	// each item of a list value makes its own group, an empty list a null.
	// RediSearch 8.12 keys that hash per process, so its order differs
	// from one server to the next and no two groups share a hash; the
	// order here is the one its hash under a zero key gives.
	var table khashOrder
	groups := make(map[string]*group)
	byHash := make(map[uint64][]*group)
	var order []*group
	maxGroups := int(configInt("MAX_AGGREGATE_GROUPS", 1000000))
	cells := make([]cell, len(props))
	var key []byte
	var extract func(r *Row, i int, h uint64, expansion int) error
	extract = func(r *Row, i int, h uint64, expansion int) error {
		if i == len(props) {
			key = key[:0]
			for _, c := range cells {
				key = c.rsKey(key)
			}
			g, ok := groups[string(key)]
			if !ok {
				if len(groups) >= maxGroups {
					return groupLimitError(maxGroups)
				}
				g = &group{key: make([]string, len(props)), null: make([]bool, len(props)), ref: make([]bool, len(props)), num: make([]bool, len(props)), f: make([]float64, len(props)), duo: make([]bool, len(props)), ds: make([]*string, len(props)), dn: make([]bool, len(props)), exp: make([][]*store.JNode, len(props)), left: make([]bool, len(props))}
				for j, c := range cells {
					g.key[j], g.null[j], g.ref[j], g.num[j], g.f[j], g.duo[j] = c.v, c.null || !c.present, c.ref, c.num, c.f, c.duo
					if c.sduo {
						g.ds[j] = &c.ds
					}
					g.dn[j] = c.dnull
					g.exp[j], _ = c.matches()
					g.left[j] = c.middle() != ""
				}
				groups[string(key)] = g
				if exact {
					order = append(order, g)
				} else {
					if len(byHash[h]) == 0 {
						table.put(h)
					}
					byHash[h] = append(byHash[h], g)
				}
			}
			g.rows = append(g.rows, r)
			return nil
		}
		c := r.cell(props[i])
		if !c.present {
			c = cell{present: true, null: true}
		}
		switch {
		case !c.isArr:
			cells[i] = c
			return extract(r, i+1, c.stableHash(h), expansion)
		case len(c.arr) == 0:
			cells[i] = cell{present: true, null: true}
			return extract(r, i+1, cells[i].stableHash(h), expansion)
		default:
			if n := len(c.arr); n > 1 {
				if expansion > maxGroups/n {
					return groupLimitError(maxGroups)
				}
				expansion *= n
			}
			for _, item := range c.arr {
				cells[i] = item
				if err := extract(r, i+1, item.stableHash(h), expansion); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, r := range rows {
		if err := extract(r, 0, 0, 1); err != nil {
			return nil, err
		}
	}
	if !exact {
		for _, h := range table.order() {
			order = append(order, byHash[h]...)
		}
	}
	out := make([]*Row, 0, len(order))
	for _, g := range order {
		row := &Row{}
		for i, p := range props {
			name := strings.TrimPrefix(p, "@")
			if g.num[i] && g.duo[i] {
				// A dialect 3 JSON value keeps its reply text.
				row.setDuo(name, g.key[i], g.f[i])
			} else if g.ds[i] != nil {
				row.setDuoText(name, g.key[i], *g.ds[i])
			} else if g.dn[i] {
				row.setDuoNull(name, g.key[i])
				if g.left[i] {
					// Before dialect 3 the reply sends the first value.
					row.markNull(name)
				}
			} else if g.num[i] {
				row.SetFloat(name, g.f[i])
			} else {
				row.Set(name, g.key[i])
			}
			if g.exp[i] != nil {
				// FORMAT EXPAND replies a JSON value's matches.
				row.setExpanded(name, g.exp[i])
			}
			switch {
			case g.ref[i]:
				row.markNullRef(name)
			case g.null[i]:
				row.markNull(name)
			}
		}
		for _, red := range reducers {
			v, err := reduce(red, g.rows)
			if err != nil {
				return nil, err
			}
			name := red.Name()
			switch {
			case v.keep != nil:
				row.setCell(name, *v.keep)
			case v.isArr:
				row.setList(name, v.arr)
			case v.num:
				row.SetFloat(name, v.f)
			case v.null:
				row.Set(name, "")
				row.markNull(name)
			default:
				row.Set(name, v.v)
			}
		}
		row.noDocID = true
		out = append(out, row)
	}
	// A grouper yields into the result its downstream lends it, which still
	// holds the document id of the last row it read; it sets none itself.
	if len(out) > 0 {
		out[0].docID, out[0].noDocID = bufferDocID(rows), false
	}
	return out, nil
}

func groupLimitError(n int) error {
	return CodedError("SEARCH_LIMIT_OVER ", "Aggregate GROUPBY exceeded MAX_AGGREGATE_GROUPS limit of "+strconv.Itoa(n)+" groups")
}

func trimAt(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.TrimPrefix(a, "@")
	}
	return out
}

// SortKey is one SORTBY property.
type SortKey struct {
	Field string
	Desc  bool
}

// SortRows orders rows by the keys: numbers numerically, otherwise as
// strings, missing values last.
func SortRows(rows []*Row, keys []SortKey) {
	sort.SliceStable(rows, func(i, j int) bool {
		for _, k := range keys {
			a, okA := rows[i].Get(k.Field)
			b, okB := rows[j].Get(k.Field)
			if okA != okB {
				return okA
			}
			c := CompareValues(a, b)
			if c != 0 {
				if k.Desc {
					return c > 0
				}
				return c < 0
			}
		}
		return false
	})
}

// CompareValues compares numerically when both parse as numbers.
func CompareValues(a, b string) int {
	x, errA := strconv.ParseFloat(a, 64)
	y, errB := strconv.ParseFloat(b, 64)
	if errA == nil && errB == nil {
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	}
	return strings.Compare(a, b)
}

// FormatNumber prints a number as RediSearch replies with it.
func FormatNumber(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if math.IsNaN(f) {
		if math.Signbit(f) {
			return "-nan"
		}
		return "nan"
	}
	if f == math.Trunc(f) && (math.Abs(f) < 1<<63 || f == -1<<63) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', 12, 64)
}

// Yields returns the fields a query's vector clauses return distances as.
func Yields(n Node) []string {
	if n == nil {
		return nil
	}
	var out []string
	if n.yield != "" {
		out = append(out, n.yield)
	}
	for _, c := range n.children {
		out = append(out, Yields(c)...)
	}
	return out
}

// Value returns a value the row holds, without reading the document.
func (r *Row) Value(name string) (string, bool) {
	for i, n := range r.Names {
		if n == name {
			return r.Values[i], true
		}
	}
	return "", false
}
