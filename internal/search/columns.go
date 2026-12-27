package search

import (
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Source is a property as a step reads it of the documents: a field's value,
// in lower case with Fold.
type Source struct {
	Field *Field
	Fold  bool
}

// Columnar reports whether a cache can keep the source as a column: numbers,
// and the texts of tags and of SORTABLE fields.
func (s Source) Columnar() bool {
	f := s.Field
	return f != nil && f.path == nil && (f.Type == FieldNumeric || f.Type == FieldTag || f.Type == FieldText && f.Sortable)
}

// table numbers the documents of a cache with slots, small numbers used again
// once a document is gone, and holds their properties in columns by slot. A
// query over many documents reads the columns it needs from end to end, not
// the documents.
type table struct {
	docs []*Document
	free []uint32
	// order has the slots of all documents in the order of their ids.
	order []uint32
	// mortal marks the documents whose key had a time to live when they were
	// read, and timed counts those whose fields have one.
	mortal  []bool
	mortals int
	timed   int
	// columns are made by the first query that needs them, under mu, and
	// from then on kept up to date.
	mu      sync.Mutex
	columns map[columnKey]*column
	// bytes estimates the memory all this takes.
	bytes atomic.Int64
}

// slotCost is what a document takes in a table without columns, wordCost a
// text of a column besides itself.
const (
	slotCost = 13
	wordCost = 48
)

type columnKey struct {
	pos  int
	fold bool
}

// column is a property of every document by slot: its number, NaN for none, or
// the place of its text among words, 0 for none.
type column struct {
	key     columnKey
	numeric bool
	nums    []float64
	// codes are the texts' places in words, uses how many documents have
	// each word, and unused the places no document uses.
	codes  []uint32
	words  []string
	uses   []uint32
	unused []uint32
	places map[string]uint32
	// name is the hash field to read, for a field whose text the index does
	// not keep.
	name string
	// unfilled counts the documents indexed before the field was added.
	unfilled int
	bytes    *atomic.Int64
}

func (t *table) add(d *Document, at int) {
	if last := len(t.free) - 1; last >= 0 {
		d.slot = t.free[last]
		t.free = t.free[:last]
	} else {
		d.slot = uint32(len(t.docs))
		t.docs = append(t.docs, nil)
		t.mortal = append(t.mortal, false)
	}
	t.docs[d.slot] = d
	if at == len(t.order) {
		t.order = append(t.order, d.slot)
	} else {
		t.order = slices.Insert(t.order, at, d.slot)
	}
	if d.entry != nil && d.entry.ExpiresAt.Load() != 0 {
		t.mortal[d.slot] = true
		t.mortals++
	}
	if d.timed = hasFieldTTLs(d.value); d.timed {
		t.timed++
	}
	t.bytes.Add(slotCost)
	for _, c := range t.columns {
		c.grow(len(t.docs))
		c.put(d)
	}
}

// remove gives up a document's slot, but for its place in order.
func (t *table) remove(d *Document) {
	for _, c := range t.columns {
		c.drop(d)
	}
	if t.mortal[d.slot] {
		t.mortal[d.slot] = false
		t.mortals--
	}
	if d.timed {
		t.timed--
	}
	t.bytes.Add(-slotCost)
	t.docs[d.slot] = nil
	t.free = append(t.free, d.slot)
}

// column returns the column of a source, nil when some document was indexed
// before its field was added.
func (t *table) column(s Source) *column {
	key := columnKey{s.Field.pos, s.Fold && s.Field.Type != FieldNumeric}
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.columns[key]
	if c == nil {
		c = &column{key: key, numeric: s.Field.Type == FieldNumeric, bytes: &t.bytes}
		if !s.Field.Sortable {
			c.name = s.Field.Identifier
		}
		if !c.numeric {
			c.words, c.uses, c.places = []string{""}, []uint32{0}, make(map[string]uint32)
		}
		c.grow(len(t.docs))
		for _, d := range t.docs {
			if d != nil {
				c.put(d)
			}
		}
		if t.columns == nil {
			t.columns = make(map[columnKey]*column)
		}
		t.columns[key] = c
	}
	if c.unfilled > 0 {
		return nil
	}
	return c
}

func (c *column) grow(n int) {
	if c.numeric {
		c.bytes.Add(8 * int64(n-len(c.nums)))
		for len(c.nums) < n {
			c.nums = append(c.nums, math.NaN())
		}
		return
	}
	if more := n - len(c.codes); more > 0 {
		c.bytes.Add(4 * int64(more))
		c.codes = append(c.codes, make([]uint32, more)...)
	}
}

// text is what the column holds of a document.
func (c *column) text(d *Document) (string, bool) {
	var v string
	if c.name != "" {
		hash, ok := d.value.(*store.HashValue)
		if !ok {
			return "", false
		}
		hash.RLock()
		b, ok := hash.Get(c.name)
		v = string(b)
		hash.RUnlock()
		if !ok {
			return "", false
		}
	} else if raw := d.field(c.key.pos).raw; len(raw) > 0 {
		v = raw[0]
	} else {
		return "", false
	}
	if c.key.fold {
		v = strings.ToLower(v)
	}
	return v, true
}

func (c *column) put(d *Document) {
	if c.key.pos >= len(d.fields) {
		c.unfilled++
		return
	}
	if c.numeric {
		if nums := d.field(c.key.pos).nums; len(nums) > 0 {
			c.nums[d.slot] = nums[0]
		}
		return
	}
	v, ok := c.text(d)
	if !ok {
		return
	}
	code := c.places[v]
	if code == 0 {
		if last := len(c.unused) - 1; last >= 0 {
			code = c.unused[last]
			c.unused = c.unused[:last]
			c.words[code] = v
		} else {
			code = uint32(len(c.words))
			c.words, c.uses = append(c.words, v), append(c.uses, 0)
		}
		c.places[v] = code
		c.bytes.Add(int64(len(v)) + wordCost)
	}
	c.uses[code]++
	c.codes[d.slot] = code
}

func (c *column) drop(d *Document) {
	if c.key.pos >= len(d.fields) {
		c.unfilled--
		return
	}
	if c.numeric {
		c.nums[d.slot] = math.NaN()
		return
	}
	code := c.codes[d.slot]
	if code == 0 {
		return
	}
	c.codes[d.slot] = 0
	if c.uses[code]--; c.uses[code] == 0 {
		c.bytes.Add(-int64(len(c.words[code])) - wordCost)
		delete(c.places, c.words[code])
		c.words[code] = ""
		c.unused = append(c.unused, code)
	}
}

// cell is a document's value as a row has it.
func (c *column) cell(slot uint32) cell {
	if c.numeric {
		if f := c.nums[slot]; f == f {
			return cell{f: f, num: true, present: true}
		}
		return cell{}
	}
	if code := c.codes[slot]; code != 0 {
		return cell{v: c.words[code], present: true}
	}
	return cell{}
}

// living leaves out of slots those whose key is past its time. slots may be
// the table's own.
func (t *table) living(slots []uint32) []uint32 {
	if t.mortals == 0 {
		return slots
	}
	left := make([]uint32, 0, len(slots))
	for _, s := range slots {
		if !t.mortal[s] || !t.docs[s].entry.IsExpired() {
			left = append(left, s)
		}
	}
	return left
}

// slots are those of the documents a query matches, in the order of their ids.
// They may be the table's own.
func (e *scoreEngine) slots(root *qnode) []uint32 {
	w := e.build(root, allFields)
	if w == nil {
		return nil
	}
	if isEverything(w) {
		return e.c.table.order
	}
	slots := make([]uint32, 0, min(w.size(), len(e.c.all)))
	for d := w.seek(firstID); d != nil; d = w.seek(d.id + 1) {
		slots = append(slots, d.slot)
	}
	return slots
}

// ColumnStep is what comes before a step over columns: it puts a value under a
// name, a document's own (Source) or an expression's, or with Filter drops the
// documents the expression is false for.
type ColumnStep struct {
	Name   string
	Source Source
	Expr   *Expr
	Filter bool
}

// columnar reports whether the steps, and the names read after them, take only
// what columns can hold.
func columnar(steps []ColumnStep, names []string) bool {
	known := make(map[string]bool)
	all := func(names []string) bool {
		return !slices.ContainsFunc(names, func(name string) bool { return !known[name] })
	}
	for _, s := range steps {
		switch {
		case s.Expr == nil:
			known[s.Name] = s.Source.Columnar()
		case s.Expr.gap != nil || !all(s.Expr.Properties()):
			return false
		case !s.Filter:
			known[s.Name] = true
		}
	}
	return all(names)
}

// overColumns runs a query and the steps and gives run the columns of the
// names and the slots of the documents that are left. With living it passes
// over those whose key is past its time. It leaves to the other ways, with ok
// false, what the columns do not hold.
func (idx *Index) overColumns(st *store.Store, n Node, opts QueryOptions, steps []ColumnStep, names []string, living bool,
	run func(t *table, columns []*column, slots []uint32)) (ok bool, err error) {
	if idx.JSON || n == nil || FindsNearest(n) || !columnar(steps, names) {
		return false, nil
	}
	if err := idx.prepareShapes(n); err != nil {
		return true, err
	}
	vectors := make(map[*qnode][]float64)
	if err := idx.checkVectors(st, n, opts, vectors); err != nil {
		return true, err
	}
	c, done := idx.reading(st)
	defer done()
	if c.table.timed > 0 {
		return false, nil
	}
	if err := c.fillTerms(idx, n); err != nil {
		return true, err
	}
	slots := newScoreEngine(idx, c, vectors).slots(n)
	if living {
		slots = c.table.living(slots)
	}
	b := &batch{t: &c.table, sources: make(map[string]Source), made: make(map[string]*column)}
	for _, s := range steps {
		if slots, ok = b.step(s, slots); !ok {
			return false, nil
		}
	}
	columns := make([]*column, len(names))
	for i, name := range names {
		if columns[i] = b.column(name); columns[i] == nil {
			return false, nil
		}
	}
	run(&c.table, columns, slots)
	return true, nil
}

// First returns the keep first of the documents a query matches and the steps
// leave, sorted by the keys as a RowSorter or SortHits puts them, and how many
// there are.
func (idx *Index) First(st *store.Store, n Node, opts QueryOptions, steps []ColumnStep, keys []SortKey, keep int, living bool) (docs []*Document, total int, ok bool, err error) {
	if len(keys) == 0 || len(keys) > maxSortKeys {
		return nil, 0, false, nil
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = strings.TrimPrefix(k.Field, "@")
	}
	ok, err = idx.overColumns(st, n, opts, steps, names, living, func(t *table, columns []*column, slots []uint32) {
		total = len(slots)
		sorter := columnSorter{keys: keys, columns: columns, slots: slots}
		for _, place := range sorter.first(keep) {
			docs = append(docs, t.docs[slots[place]])
		}
	})
	return docs, total, ok, err
}

// columnSorter sorts documents by their places in slots.
type columnSorter struct {
	keys    []SortKey
	columns []*column
	slots   []uint32
}

// compare is positive when the document at a sorts before the one at b, as
// compareByKeys has it.
func (s *columnSorter) compare(a, b uint32) int {
	x, y := s.slots[a], s.slots[b]
	for i, c := range s.columns {
		order := 0
		if c.numeric {
			f, g := c.nums[x], c.nums[y]
			switch {
			case f != f && g != g:
			case f != f:
				return -1
			case g != g:
				return 1
			default:
				order = orderNumbers(f, g)
			}
		} else if p, q := c.codes[x], c.codes[y]; p != q {
			switch {
			case p == 0:
				return -1
			case q == 0:
				return 1
			}
			order = strings.Compare(c.words[p], c.words[q])
		}
		if order != 0 {
			if s.keys[i].Desc {
				return order
			}
			return -order
		}
	}
	if s.keys[len(s.keys)-1].Desc {
		return int(int64(a) - int64(b))
	}
	return int(int64(b) - int64(a))
}

// first returns the places of the keep first, the first one first.
func (s *columnSorter) first(keep int) []uint32 {
	if keep <= 0 {
		return nil
	}
	if keep >= len(s.slots) {
		all := make([]uint32, len(s.slots))
		for i := range all {
			all[i] = uint32(i)
		}
		slices.SortFunc(all, func(a, b uint32) int { return s.compare(b, a) })
		return all
	}
	best := extremes[uint32]{items: make([]uint32, 0, keep), cmp: s.compare}
	for i := range keep {
		best.push(uint32(i))
	}
	if c := s.columns[0]; c.numeric {
		// Most numbers are plainly behind the last one kept.
		sign := -1.0
		if s.keys[0].Desc {
			sign = 1
		}
		last := sign * c.nums[s.slots[best.items[0]]]
		for i := keep; i < len(s.slots); i++ {
			if sign*c.nums[s.slots[i]] < last {
				continue
			}
			if _, full := best.offer(uint32(i), keep); full {
				last = sign * c.nums[s.slots[best.items[0]]]
			}
		}
		return best.descending()
	}
	for i := keep; i < len(s.slots); i++ {
		best.offer(uint32(i), keep)
	}
	return best.descending()
}

// GroupAll gives a new Grouping all the documents a query matches and the steps
// leave at once. With ok false it was given none.
func (idx *Index) GroupAll(st *store.Store, n Node, opts QueryOptions, steps []ColumnStep, g *Grouping) (ok bool, err error) {
	names := slices.Clone(g.props)
	for _, red := range g.reducers {
		for _, name := range red.reads() {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return idx.overColumns(st, n, opts, steps, names, true, func(_ *table, columns []*column, slots []uint32) {
		by := make(map[string]*column, len(names))
		for i, name := range names {
			by[name] = columns[i]
		}
		g.addAll(by, slots)
	})
}

// reads are the properties a reducer takes values of.
func (red Reducer) reads() []string {
	var names []string
	if len(red.Args) > 0 {
		names = append(names, strings.TrimPrefix(red.Args[0], "@"))
	}
	if strings.EqualFold(red.Fn, "FIRST_VALUE") && len(red.Args) > 2 {
		names = append(names, strings.TrimPrefix(red.Args[2], "@"))
	}
	return names
}

// grouped are documents told apart by some of their values: each has the
// number of its group, and firsts the place of the first of every group.
type grouped struct {
	of     []uint32
	firsts []uint32
}

// split divides the groups further by a column.
func (g *grouped) split(c *column, slots []uint32) {
	firsts := make([]uint32, 0, len(g.firsts))
	if !c.numeric && len(g.firsts) <= 1 && len(c.words) <= 4*len(slots)+64 {
		numbers := make([]uint32, len(c.words))
		for i, s := range slots {
			n := &numbers[c.codes[s]]
			if *n == 0 {
				firsts = append(firsts, uint32(i))
				*n = uint32(len(firsts))
			}
			g.of[i] = *n - 1
		}
		g.firsts = firsts
		return
	}
	type part struct {
		group uint32
		value uint64
	}
	numbers := make(map[part]uint32, len(g.firsts))
	for i, s := range slots {
		p := part{g.of[i], c.identity(s)}
		n, ok := numbers[p]
		if !ok {
			n = uint32(len(firsts))
			numbers[p] = n
			firsts = append(firsts, uint32(i))
		}
		g.of[i] = n
	}
	g.firsts = firsts
}

// identity tells a column's values apart. No number has that of none, a NaN.
func (c *column) identity(slot uint32) uint64 {
	if c.numeric {
		return math.Float64bits(c.nums[slot])
	}
	return uint64(c.codes[slot])
}

func (c *column) has(slot uint32) bool {
	if c.numeric {
		return c.nums[slot] == c.nums[slot]
	}
	return c.codes[slot] != 0
}

// addAll does what Add would with a row for each slot.
func (g *Grouping) addAll(columns map[string]*column, slots []uint32) {
	if len(slots) == 0 {
		return
	}
	parts := grouped{of: make([]uint32, len(slots)), firsts: []uint32{0}}
	for _, name := range g.props {
		parts.split(columns[name], slots)
		if len(parts.firsts) > g.limit {
			g.failed = groupLimitError(g.limit)
			return
		}
	}
	groups := make([]rowGroup, len(parts.firsts))
	keys := make([]cell, len(groups)*len(g.props))
	tallies := make([]tally, len(groups)*len(g.reducers))
	for i, first := range parts.firsts {
		group := &groups[i]
		group.key, keys = keys[:len(g.props):len(g.props)], keys[len(g.props):]
		group.tallies, tallies = tallies[:len(g.reducers):len(g.reducers)], tallies[len(g.reducers):]
		for k, name := range g.props {
			if group.key[k] = columns[name].cell(slots[first]); !group.key[k].present {
				group.key[k] = cell{present: true, null: true}
			}
		}
		g.order = append(g.order, group)
	}
	for k, red := range g.reducers {
		made, err := parts.tally(red, columns, slots)
		if err != nil {
			g.failed = err
			return
		}
		for i := range groups {
			groups[i].tallies[k] = made[i]
		}
	}
}

// numberTally is a tally of numbers.
type numberTally interface {
	tally
	number(f float64)
}

// tally runs a reducer on every group.
func (g *grouped) tally(red Reducer, columns map[string]*column, slots []uint32) ([]tally, error) {
	out := make([]tally, len(g.firsts))
	for i := range out {
		t, err := newTally(red)
		if err != nil {
			return nil, err
		}
		out[i] = t
	}
	if _, ok := out[0].(*rowCount); ok {
		counts := make([]rowCount, len(out))
		for _, n := range g.of {
			counts[n]++
		}
		for i := range out {
			out[i] = &counts[i]
		}
		return out, nil
	}
	reads := red.reads()
	c := columns[reads[0]]
	if _, ok := out[0].(numberTally); ok && c.numeric {
		byGroup := make([]numberTally, len(out))
		for i := range out {
			byGroup[i] = out[i].(numberTally)
		}
		for i, s := range slots {
			if f := c.nums[s]; f == f {
				byGroup[g.of[i]].number(f)
			}
		}
		return out, nil
	}
	switch out[0].(type) {
	case *distinct:
		counts := make([]rowCount, len(out))
		for _, i := range g.kinds(c, slots) {
			counts[g.of[i]]++
		}
		for i := range out {
			out[i] = &counts[i]
		}
		return out, nil
	case *collection:
		for _, i := range g.kinds(c, slots) {
			list := out[g.of[i]].(*collection)
			list.items = append(list.items, c.cell(slots[i]))
		}
		return out, nil
	}
	row := &Row{}
	for i, s := range slots {
		row.values = row.values[:0]
		for _, name := range reads {
			if v := columns[name].cell(s); v.present {
				row.set(name, v)
			}
		}
		out[g.of[i]].add(row)
	}
	return out, nil
}

// kinds are the places where a group first has a value of a column.
func (g *grouped) kinds(c *column, slots []uint32) []uint32 {
	parts := grouped{of: slices.Clone(g.of), firsts: g.firsts}
	parts.split(c, slots)
	return slices.DeleteFunc(parts.firsts, func(i uint32) bool { return !c.has(slots[i]) })
}
