package command

import (
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// rowKeys are the names a request's steps may read from its rows, up to a
// GROUPBY, which starts anew. A step also reads, by its name in the schema,
// a SORTABLE field, any field after LOAD *, and in a SORTBY, a GROUPBY or a
// reducer every field: the value then joins the row.
//
// They are worked out before a row comes. What a step needs done to each row
// is returned as functions for the flow to run where the step stands.
type rowKeys struct {
	idx *search.Index
	// grouped is set after a GROUPBY, whose rows have no document.
	grouped bool
	// everything is set after LOAD *.
	everything bool
	keys       map[string]*rowKey
	// order is that of the names in the reply.
	order []string
	// reserved are names an APPLY writes at some point, which LOAD *
	// leaves alone even before it.
	reserved map[string]bool
	// met are the fields LOAD * came across that no step names, which the
	// reply sends last, in the order they came.
	met      map[string]*search.Field
	metOrder []string
}

// rowKey is a name the rows have a value under.
type rowKey struct {
	// field is the schema's when the value was read or loaded from one:
	// for a sort or a coordinator the key keeps to it.
	field *search.Field
	// written is set when the request made the value, loaded when a LOAD
	// read it. Neither is loaded over. fetched is set when a step read
	// the document for it.
	written, loaded, fetched bool
	// copied is set for a value an APPLY only copied from another name.
	copied bool
}

func newRowKeys(idx *search.Index) *rowKeys {
	return &rowKeys{idx: idx, keys: make(map[string]*rowKey), reserved: make(map[string]bool), met: make(map[string]*search.Field)}
}

func (k *rowKeys) has(name string) bool { return k.keys[name] != nil }

// owns reports whether the request writes a value under name.
func (k *rowKeys) owns(name string) bool {
	key := k.keys[name]
	return key != nil && key.written || k.reserved[name]
}

// field is the schema field the values under name are of, nil for none;
// known is false when no row can have such a value.
func (k *rowKeys) field(name string) (f *search.Field, known bool) {
	if key := k.keys[name]; key != nil {
		return key.field, true
	}
	f, known = k.met[name]
	return f, known
}

func (k *rowKeys) add(name string, f *search.Field) *rowKey {
	key := &rowKey{field: f}
	k.keys[name] = key
	k.order = append(k.order, name)
	return key
}

// replyOrder is the order the names of a row are sent in.
func (k *rowKeys) replyOrder() []string {
	order := slices.Clone(k.order)
	for _, name := range k.metOrder {
		if !k.has(name) {
			order = append(order, name)
		}
	}
	return order
}

// settle ends what LOAD * does to the names read after it, which come after
// those it came across.
func (k *rowKeys) settle() {
	for _, name := range k.metOrder {
		if !k.has(name) {
			k.add(name, k.met[name])
		}
	}
	k.everything = false
}

// schemaField is the field of a name, as long as rows have documents.
func (k *rowKeys) schemaField(name string) *search.Field {
	if k.grouped {
		return nil
	}
	return k.idx.NamedField(name)
}

// write notes that the request writes name.
func (k *rowKeys) write(name string) {
	key := k.keys[name]
	if key == nil {
		key = k.add(name, nil)
	}
	key.written, key.field = true, nil
}

// apply notes that an APPLY writes expr's value as name.
func (k *rowKeys) apply(name string, expr *search.Expr) {
	k.write(name)
	k.keys[name].copied = expr.Copies()
}

// load notes that a LOAD reads the field src as name, and reports whether
// it does: a value the request wrote or loaded stays.
func (k *rowKeys) load(src, name string) bool {
	key := k.keys[name]
	if key == nil {
		key = k.add(name, k.schemaField(src))
	}
	if key.loaded || k.owns(name) {
		return false
	}
	key.loaded = true
	if !k.idx.JSON {
		key.field = k.schemaField(src)
	}
	return true
}

// loads notes a LOAD of fields, each with the name to load it as. It
// returns those that take reading the documents and what the LOAD does to a
// row.
func (k *rowKeys) loads(list [][2]string) (fields []string, run func(r *search.Row)) {
	var taken [][2]string
	for _, l := range list {
		if !k.load(l[0], l[1]) {
			continue
		}
		taken = append(taken, l)
		if !k.keptAsIs(l[0]) && !k.keys[l[1]].fetched {
			fields = append(fields, l[0])
		}
	}
	return fields, func(r *search.Row) {
		for _, l := range taken {
			r.LoadAs(l[0], l[1])
		}
	}
}

// loadAll notes a LOAD *, which the APPLYs of later names follow, and
// returns what it does to a row.
func (k *rowKeys) loadAll(later []string) func(r *search.Row) {
	for _, name := range later {
		k.reserved[name] = true
	}
	k.everything = !k.grouped
	return func(r *search.Row) {
		r.LoadAll(k.owns)
		for name := range r.Names() {
			if _, seen := k.met[name]; !seen && !k.has(name) {
				k.met[name] = k.schemaField(name)
				k.metOrder = append(k.metOrder, name)
			}
		}
	}
}

// rowReads are the names a step reads that the rows do not have yet.
type rowReads struct {
	keys *rowKeys
	// fetch are the fields to read from the documents, which takes a
	// loader; run is what to do to each row.
	fetch []string
	run   []func(r *search.Row)
}

// read looks a name up for a step; any lets it read a field that is not
// SORTABLE.
func (n *rowReads) read(name string, any bool) bool {
	k := n.keys
	if k.has(name) {
		return true
	}
	f := k.schemaField(name)
	if f == nil {
		return false
	}
	fetch := !f.Sortable && !k.everything
	if fetch {
		if !any {
			return false
		}
		n.fetch = append(n.fetch, name)
	}
	// A SORTABLE text is kept in lower case unless UNF. LOAD * read the
	// document's own, but for a name it leaves to an APPLY.
	fold := folded(f) && (!k.everything || k.owns(name))
	k.add(name, f).fetched = fetch
	n.run = append(n.run, func(r *search.Row) {
		if !r.TakeKept(f, fold) {
			takeValue(r, name, fold)
		}
	})
	return true
}

// folded reports whether a field's values are kept in another case than
// the document has them in.
func folded(f *search.Field) bool {
	return f != nil && f.Sortable && !f.UNF && (f.Type == search.FieldText || f.Type == search.FieldTag)
}

// takeValue copies a field of the row's document into the row.
func takeValue(r *search.Row, name string, fold bool) {
	if r.LoadMulti(name) {
		return
	}
	v, ok := r.Get(name)
	if !ok || r.JSONTyped(name) || r.IsNull(name) {
		return
	}
	if f, ok := r.Number(name); ok {
		r.SetFloat(name, f)
		return
	}
	if fold {
		v = strings.ToLower(v)
	}
	r.Set(name, v)
}

// readBy looks up what an expression reads.
func (n *rowReads) readBy(expr *search.Expr) error {
	return expr.Lookup(func(name string) error {
		if !n.read(name, false) {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+name+"`")
		}
		return nil
	})
}

// sortBy looks up what a SORTBY compares.
func (n *rowReads) sortBy(keys []search.SortKey) error {
	for _, key := range keys {
		if !n.read(key.Field, true) {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property `"+key.Field+"` not loaded nor in schema")
		}
	}
	return nil
}

// groupBy looks up what a GROUPBY reads, settles its reducers' arguments
// and returns the names its groups have: each property, then each reducer's
// alias.
func (n *rowReads) groupBy(props []string, reducers []search.Reducer) (*rowKeys, error) {
	groups := newRowKeys(n.keys.idx)
	groups.grouped = true
	name := func(name string) error {
		if groups.has(name) {
			return search.CodedError("SEARCH_FIELD_DUP ", "Property `"+name+"` specified more than once")
		}
		groups.write(name)
		return nil
	}
	for _, prop := range props {
		prop = strings.TrimPrefix(prop, "@")
		if !n.read(prop, true) {
			return nil, search.CodedError("SEARCH_PROP_NOT_FOUND ", "No such property `"+prop+"`")
		}
		if err := name(prop); err != nil {
			return nil, err
		}
	}
	for i := range reducers {
		if err := settleReducer(&reducers[i], n); err != nil {
			return nil, err
		}
		if err := name(reducers[i].Name()); err != nil {
			return nil, err
		}
	}
	return groups, nil
}

// keptAsIs reports whether the index keeps a field's values as the
// document has them, so that a LOAD of it reads no document.
func (k *rowKeys) keptAsIs(name string) bool {
	f := k.idx.NamedField(name)
	return f != nil && f.Sortable && (f.UNF || f.Type == search.FieldNumeric)
}
