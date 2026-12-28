package search

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// SetMatchedTerms gives the row its document's matched query terms.
func (r *Row) SetMatchedTerms(terms []string) { r.terms, r.hasTerms = terms, true }

// SetDocID gives the row its document's place in the index's order, from 1.
func (r *Row) SetDocID(id int64) { r.docID = id }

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
func (r *Row) ListItems(name string) []ListItem {
	if e := r.held(name); e != nil {
		return listItems(e.arr)
	}
	return nil
}

func listItems(cells []cell) []ListItem {
	out := make([]ListItem, 0, len(cells))
	for _, c := range cells {
		if c.isArr {
			out = append(out, ListItem{List: true, Items: listItems(c.arr)})
			continue
		}
		v, mid := c.text(), c.middle()
		if mid != "" {
			v = mid
		}
		out = append(out, ListItem{Value: v, Null: c.null && mid == "", Num: c.num && !c.duo && !c.sduo, F: c.f})
	}
	return out
}

// Get returns a row value by name (without the @), falling back to the
// document's fields.
func (r *Row) Get(name string) (string, bool) {
	if e := r.held(name); e != nil {
		return e.shown(), true
	}
	if r.doc != nil && !r.isMasked(name) {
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
			r.setMiddle(name, v.Mid)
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

// NewRow starts a row for doc.
func (idx *Index) NewRow(doc *Document) *Row { return &Row{doc: doc, idx: idx} }

// RowMaker starts rows as NewRow does, for a query of about n documents, and
// takes back those that are done with to start others in their place.
type RowMaker struct {
	idx  *Index
	rows *pool[Row]
	docs *pool[Document]
}

// RowMaker returns one for rows of documents read as a whole.
func (idx *Index) RowMaker(n int) *RowMaker { return &RowMaker{idx: idx, rows: newPool[Row](n)} }

// Row starts a row for doc.
func (m *RowMaker) Row(doc *Document) *Row {
	r := m.rows.next()
	r.doc, r.idx = doc, m.idx
	return r
}

// Projected has the maker take back the documents p makes with their rows.
func (m *RowMaker) Projected(p *Projection) { m.docs = p.docs }

// Free takes back a row the maker started. Neither it nor its document may be
// used again; the values read from it may.
func (m *RowMaker) Free(r *Row) {
	if r.idx != m.idx {
		return
	}
	if doc := r.doc; m.docs != nil && doc != nil && doc.live != nil {
		*doc = Document{Fields: doc.Fields[:0]}
		m.docs.free = append(m.docs.free, doc)
	}
	*r = Row{values: r.values[:0]}
	m.rows.free = append(m.rows.free, r)
}

// pool hands out empty values, allocated many at a time or given back.
type pool[T any] struct {
	left   int
	values []T
	free   []*T
}

func newPool[T any](n int) *pool[T] { return &pool[T]{left: n} }

func (p *pool[T]) next() *T {
	if last := len(p.free) - 1; last >= 0 {
		v := p.free[last]
		p.free = p.free[:last]
		return v
	}
	if len(p.values) == 0 {
		p.values = make([]T, max(1, min(p.left, 128)))
	}
	v := &p.values[0]
	p.values, p.left = p.values[1:], p.left-1
	return v
}

// TakeKept copies into the row the value the index keeps of its document's
// field f, in lower case with fold. It reports whether it did: a JSON
// document's values, and those the index has none of, take reading.
func (r *Row) TakeKept(f *Field, fold bool) bool {
	if r.doc == nil || r.doc.JSON != nil || r.held(f.Name) != nil || r.isMasked(f.Name) {
		return false
	}
	switch kept := r.doc.field(f.pos); {
	case f.Type == FieldNumeric && len(kept.nums) > 0:
		r.SetFloat(f.Name, kept.nums[0])
	case len(kept.raw) > 0 && fold:
		r.Set(f.Name, strings.ToLower(kept.raw[0]))
	case len(kept.raw) > 0:
		r.Set(f.Name, kept.raw[0])
	default:
		return false
	}
	return true
}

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
				r.wholeJSON()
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
				r.masked = append(r.masked, as)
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
				if first.Bool() {
					f = 1
				}
				r.setDuo(as, out, f)
			case store.JString:
				r.setDuoText(as, out, first.Str())
			case store.JNull:
				r.setDuoNull(as, out)
			default:
				r.setDuoText(as, out, jsonOut(first))
			}
			if r.expand {
				r.setExpanded(as, ms)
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
				r.masked = append(r.masked, as)
			}
		} else {
			r.setSortValue(as, v)
		}
		return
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
				if first.Bool() {
					r.SetFloat(as, 1)
				} else {
					r.SetFloat(as, 0)
				}
			case store.JInt, store.JUint, store.JFloat:
				r.SetNumber(as, jsonOut(first))
			default:
				// A sort fails to read a serialized array or object as a
				// number.
				r.set(as, cell{v: jsonOut(first), jtext: first.Kind == store.JArray || first.Kind == store.JObject})
			}
			return
		}
	}
	if v, ok := FieldValue(r.idx, r.doc, name); ok {
		if f := r.idx.Field(name); f != nil && f.Type == FieldNumeric && f.Name == name {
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
		r.masked = append(r.masked, as)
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
	f := idx.Field(name)
	if f != nil && f.Name != name && (doc.full || doc.live != nil) {
		// The hash field's own name, not its attribute's, reads the text.
		return doc.HashField(name)
	}
	if f != nil {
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
			// value and the matches.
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

// JSON sort value kinds.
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
		return JSONSortValue{Kind: JSONSortNum, Num: float64(n.Int()), Out: jsonOut(n)}
	case store.JUint:
		return JSONSortValue{Kind: JSONSortNum, Num: float64(n.Uint()), Out: jsonOut(n)}
	case store.JFloat:
		return JSONSortValue{Kind: JSONSortNum, Num: n.Float(), Out: jsonOut(n)}
	case store.JBool:
		if n.Bool() {
			return JSONSortValue{Kind: JSONSortNum, Num: 1, Out: "1"}
		}
		return JSONSortValue{Kind: JSONSortNum, Num: 0, Out: "0"}
	case store.JNull:
		return JSONSortValue{Kind: JSONSortNull}
	case store.JString:
		return JSONSortValue{Kind: JSONSortStr, Str: n.Str(), Out: n.Str()}
	}
	out := jsonOut(n)
	return JSONSortValue{Kind: JSONSortStr, Str: out, Out: out}
}

// keptJSONValue is a single value as the index keeps it for a SORTABLE
// field: a boolean as its name, a number as a double.
func keptJSONValue(n *store.JNode) JSONSortValue {
	v := jsonScalarValue(n)
	switch {
	case n.Kind == store.JBool:
		name := strconv.FormatBool(n.Bool())
		return JSONSortValue{Kind: JSONSortStr, Str: name, Out: name}
	case v.Kind == JSONSortNum:
		v.Out = FormatNumber(v.Num)
	}
	return v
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
		return keptJSONValue(ms[0]), true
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

// CompareJSONSort orders two sort values as RediSearch 8.12 does: numbers compare as numbers (a NaN equal to any), strings as bytes, a
// null below all, a pair by its first value; a number against a string
// reads the string as Rust parses an f64 and fails when it cannot, and a
// string against a pair compares with the empty string.
func CompareJSONSort(a, b JSONSortValue) (int, error) {
	errConvert := errors.New("Error converting string") //nolint:staticcheck // RediSearch's reply text
	num := func(x, y float64) int {
		if x != x || y != y {
			return 0
		}
		return orderNumbers(x, y)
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
			f, msg := readFloat(v.Str)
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

// JSONText is the string a JSON document's field or path first matches,
// false when that is no string.
func JSONText(idx *Index, doc *Document, name string) (string, bool) {
	n, ok := firstJSONMatch(idx, doc, name)
	if !ok || n.Kind != store.JString {
		return "", false
	}
	return n.Str(), true
}

// MultiValued reports whether name, a field of a JSON index or a path, may
// match several values of a document.
func (idx *Index) MultiValued(name string) bool {
	if f := idx.fieldByName(name); f != nil {
		return f.path != nil && !f.path.Static()
	}
	if !strings.HasPrefix(name, "$") {
		return false
	}
	p, err := parseJSONPathCached(name)
	return err == nil && !p.Static()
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
		if len(n.Arr()) == 0 {
			return nil, false
		}
		n = n.Arr()[0]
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

// Group groups rows by the values of the props and runs the reducers on each
// group. Groups come in the order of their first rows (Redis hashes them under
// a key it picks at its start, so its order is another on every server). Each
// item of a list value makes its own group, an empty list a null.
func Group(rows []*Row, props []string, reducers []Reducer) ([]*Row, error) {
	g := NewGrouping(props, reducers)
	for _, r := range rows {
		if err := g.Add(r); err != nil {
			return nil, err
		}
	}
	return g.Rows()
}

// Grouping is a GROUPBY at work. It keeps none of the rows it is given.
type Grouping struct {
	props    []string
	reducers []Reducer
	groups   map[string]*rowGroup
	order    []*rowGroup
	limit    int
	// cells and key are the values of the group a row is in, and what they
	// are told apart by.
	cells []cell
	key   []byte
	// failed is the error of a reducer there is none of.
	failed error
}

type rowGroup struct {
	key     []cell
	tallies []tally
}

// NewGrouping starts a GROUPBY.
func NewGrouping(props []string, reducers []Reducer) *Grouping {
	g := &Grouping{
		props:    make([]string, len(props)),
		reducers: reducers,
		groups:   make(map[string]*rowGroup),
		limit:    int(configInt("MAX_AGGREGATE_GROUPS", 1000000)),
		cells:    make([]cell, len(props)),
	}
	for i, p := range props {
		g.props[i] = strings.TrimPrefix(p, "@")
	}
	return g
}

// Add puts a row in its group, or in several when a property is a list: in
// one for each item.
func (g *Grouping) Add(r *Row) error { return g.add(r, 0, 1) }

func (g *Grouping) add(r *Row, i, expansion int) error {
	if i == len(g.props) {
		return g.count(r)
	}
	c := r.cell(g.props[i])
	if !c.present || c.isArr && len(c.arr) == 0 {
		c = cell{present: true, null: true}
	}
	if !c.isArr {
		g.cells[i] = c
		return g.add(r, i+1, expansion)
	}
	if n := len(c.arr); n > 1 {
		if expansion > g.limit/n {
			return groupLimitError(g.limit)
		}
		expansion *= n
	}
	for _, item := range c.arr {
		g.cells[i] = item
		if err := g.add(r, i+1, expansion); err != nil {
			return err
		}
	}
	return nil
}

// count has the reducers of the group the cells name take a row.
func (g *Grouping) count(r *Row) error {
	g.key = g.key[:0]
	for i := range g.cells {
		g.key = g.cells[i].appendIdentity(g.key)
	}
	group, ok := g.groups[string(g.key)]
	if !ok {
		if len(g.groups) >= g.limit {
			return groupLimitError(g.limit)
		}
		group = &rowGroup{key: slices.Clone(g.cells), tallies: make([]tally, 0, len(g.reducers))}
		for _, red := range g.reducers {
			t, err := newTally(red)
			if err != nil {
				g.failed = err
				break
			}
			group.tallies = append(group.tallies, t)
		}
		g.groups[string(g.key)] = group
		g.order = append(g.order, group)
	}
	for _, t := range group.tallies {
		t.add(r)
	}
	return nil
}

// Rows are the groups.
func (g *Grouping) Rows() ([]*Row, error) {
	if g.failed != nil {
		return nil, g.failed
	}
	out := make([]*Row, 0, len(g.order))
	rows := newPool[Row](len(g.order))
	for _, group := range g.order {
		row := rows.next()
		row.values = make([]rowValue, 0, len(g.props)+len(g.reducers))
		for i, name := range g.props {
			row.setCell(name, group.key[i])
			if group.key[i].ref && group.key[i].null {
				row.markRef(name)
			}
		}
		for i, t := range group.tallies {
			row.setCell(g.reducers[i].Name(), t.result())
		}
		row.grouped = true
		out = append(out, row)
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
