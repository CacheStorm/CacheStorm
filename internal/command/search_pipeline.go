package command

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// pipelineKeys follows RediSearch's lookup tables, which decide what each
// FT.AGGREGATE step may read and in which order a row's fields are sent.
// Until the first GROUPBY a step may also read a SORTABLE field of the
// schema (any field after LOAD *), and a SORTBY, GROUPBY or reducer loads
// any schema field itself; the fields it reads join the row.
type pipelineKeys struct {
	idx   *search.Index
	root  bool
	all   bool
	known map[string]bool
	order []string
	// written are the keys a step of the query wrote, which LOAD * leaves.
	written map[string]bool
	// loaded are the fields LOAD * found that no step named, in the order
	// RediSearch's loader first met them: its lookup adds them as rows
	// come, after every key the steps made.
	loaded    []string
	loadedSet map[string]bool
	// loadedKeys are the names a LOAD loaded: a later LOAD of the same name
	// leaves it, as one of a name a step wrote.
	loadedKeys map[string]bool
	// schema are the keys a read or a load made from a field of the
	// schema, by name: a SORTABLE field's reads its sorting vector, a
	// NUMERIC field's is a number to a coordinator, whatever a step
	// writes to it later.
	schema map[string]*search.Field
}

// streamOp is a step of a streamed run: an APPLY or FILTER, a LOAD, or the
// page of a LIMIT.
type streamOp struct {
	kind          int
	expr          *search.Expr
	name          string
	filter        bool
	trace         filterTrace
	in            int
	loads         [][2]string
	offset, limit int
	// buffers marks a LOAD that reads documents: with search-workers on,
	// RediSearch's safe loader reads rows ahead before it loads them.
	buffers bool
}

const (
	opEval = iota
	opLoad
	opLoadAll
	opPage
)

func newPipelineKeys(idx *search.Index) *pipelineKeys {
	return &pipelineKeys{idx: idx, root: true, known: make(map[string]bool), written: make(map[string]bool)}
}

// aggregateProperties are the properties an FT.AGGREGATE's steps name, false
// when it loads whole documents.
func aggregateProperties(ctx *Context, comp *compiledArgs) ([]string, bool) {
	var names []string
	add := func(name string) {
		if name = strings.TrimPrefix(name, "@"); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for i := 2; i < ctx.ArgCount(); i++ {
		last, ok := comp.spans[i]
		if !ok {
			continue
		}
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "LOAD":
			if i+1 < ctx.ArgCount() && ctx.ArgString(i+1) == "*" {
				return nil, false
			}
			fields, _, err := countedArgs(ctx, i)
			if err != nil {
				return nil, false
			}
			for j := 0; j < len(fields); j++ {
				add(fields[j])
				if j+2 < len(fields) && strings.EqualFold(fields[j+1], "AS") {
					j += 2
				}
			}
		case "APPLY", "FILTER":
			if i+1 < ctx.ArgCount() {
				if expr, err := search.ParseExpr(ctx.ArgString(i + 1)); err == nil {
					for _, name := range expr.Properties() {
						add(name)
					}
				}
			}
		case "GROUPBY", "SORTBY":
			// The reducers are part of GROUPBY's span.
			for j := i + 1; j <= last; j++ {
				if arg := ctx.ArgString(j); strings.HasPrefix(arg, "@") {
					add(arg)
				}
			}
		}
	}
	return names, true
}

// loadKey adds the key name a LOAD of the field src makes and reports
// whether the LOAD reads it: not when a step wrote the name or a LOAD
// already read it (RediSearch keeps the first value). The key takes the
// schema field src names.
func (p *pipelineKeys) loadKey(src, name string) bool {
	if !p.known[name] {
		p.fromSchema(name, p.schemaField(src))
	}
	p.add(name)
	if p.written[name] || p.loadedKeys[name] {
		return false
	}
	if p.loadedKeys == nil {
		p.loadedKeys = make(map[string]bool)
	}
	p.loadedKeys[name] = true
	return true
}

// write adds a key a step of the query writes.
func (p *pipelineKeys) write(name string) {
	p.add(name)
	p.written[name] = true
	// RediSearch makes the key anew, without its schema field.
	delete(p.schema, name)
}

// prepareLoadAll readies a LOAD * at args[i]: the query's keys are made
// before a row loads, so it leaves those a later APPLY of the segment
// writes too.
func (p *pipelineKeys) prepareLoadAll(ctx *Context, i int) {
	for _, name := range segmentApplyNames(ctx, i) {
		p.written[name] = true
	}
	p.all = p.root
}

// loadRow runs LOAD * on a row.
func (p *pipelineKeys) loadRow(r *search.Row) {
	if p.loadedSet == nil {
		p.loadedSet = make(map[string]bool)
	}
	r.LoadAll(func(name string) bool { return p.written[name] })
	for name := range r.Names() {
		if !p.known[name] && !p.loadedSet[name] {
			p.loadedSet[name] = true
			p.loaded = append(p.loaded, name)
			p.fromSchema(name, p.schemaField(name))
		}
	}
}

// fromSchema notes a key made from a schema field (nil for none).
func (p *pipelineKeys) fromSchema(name string, f *search.Field) {
	if f == nil {
		return
	}
	if p.schema == nil {
		p.schema = make(map[string]*search.Field)
	}
	p.schema[name] = f
}

// replyOrder is the order a row's fields are sent in.
func (p *pipelineKeys) replyOrder() []string {
	out := p.order
	for _, name := range p.loaded {
		if !p.known[name] {
			out = append(out[:len(out):len(out)], name)
		}
	}
	return out
}

// pagedRows are the rows a LIMIT the reply applies at its end lets
// through: the later steps see only those.
func pagedRows(rows []*search.Row, offset, limit int) []*search.Row {
	if limit <= 0 {
		return rows
	}
	from := min(offset, len(rows))
	return rows[from:min(from+limit, len(rows))]
}

func (p *pipelineKeys) add(name string) {
	if !p.known[name] {
		p.known[name] = true
		p.order = append(p.order, name)
	}
}

// schemaField finds a field by its attribute name, as the lookup's schema
// cache does.
func (p *pipelineKeys) schemaField(name string) *search.Field {
	if !p.root {
		return nil
	}
	for i := range p.idx.Fields {
		if p.idx.Fields[i].Name == name {
			return &p.idx.Fields[i]
		}
	}
	return nil
}

// read resolves a property a step reads; load lets it load any schema
// field. A field read from the schema is copied into the rows: a SORTABLE
// one as its sorting vector holds it, lowercased unless UNF.
func (p *pipelineKeys) read(rows []*search.Row, name string, load bool) bool {
	if p.known[name] {
		return true
	}
	f := p.schemaField(name)
	if f == nil {
		return false
	}
	sortable := f.Sortable || p.all
	if !sortable && !load {
		return false
	}
	// After LOAD * the rows hold the document's own value, but for a name
	// a step writes, which LOAD * left.
	lower := f.Sortable && !f.UNF && (!p.all || p.written[name]) && (f.Type == search.FieldText || f.Type == search.FieldTag)
	for _, r := range rows {
		if r.LoadMulti(name) {
			// A JSON value read as dialect 3 reads it.
			continue
		}
		if v, ok := r.Get(name); ok {
			if r.JSONTyped(name) || r.IsNull(name) {
				// A JSON value the read loaded with its type, or a null.
				continue
			}
			if lower {
				v = strings.ToLower(v)
			}
			if n, ok := r.Number(name); ok {
				r.SetFloat(name, n)
			} else {
				r.Set(name, v)
			}
		}
	}
	p.fromSchema(name, f)
	p.add(name)
	return true
}

func (p *pipelineKeys) readExpr(rows []*search.Row, expr *search.Expr) error {
	return expr.Lookup(func(name string) error {
		if !p.read(rows, name, false) {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+name+"`")
		}
		return nil
	})
}

// group checks a GROUPBY's properties and reducers and starts the group's
// lookup.
func (p *pipelineKeys) group(rows []*search.Row, props []string, reducers []search.Reducer) error {
	// The group's lookup takes its keys as RediSearch writes them: each
	// property, then each reducer's alias after its properties are read,
	// and a name it already holds is an error.
	known, order := make(map[string]bool), []string(nil)
	write := func(name string) error {
		if known[name] {
			return errors.New("Property `" + name + "` specified more than once") //nolint:staticcheck // RediSearch's reply text
		}
		known[name] = true
		order = append(order, name)
		return nil
	}
	for _, prop := range props {
		name := strings.TrimPrefix(prop, "@")
		if !p.read(rows, name, true) {
			return errors.New("No such property `" + name + "`") //nolint:staticcheck // RediSearch's reply text
		}
		if err := write(name); err != nil {
			return err
		}
	}
	for i := range reducers {
		red := &reducers[i]
		if err := buildReducer(red, func(name string) bool { return p.read(rows, name, true) }); err != nil {
			return err
		}
		if err := write(red.Name()); err != nil {
			return err
		}
	}
	p.root, p.all = false, false
	p.known, p.order, p.loaded, p.loadedSet, p.loadedKeys, p.schema = known, order, nil, nil, nil, nil
	p.written = make(map[string]bool, len(known))
	for name := range known {
		p.written[name] = true
	}
	return nil
}

// sortBy checks a SORTBY's properties.
func (p *pipelineKeys) sortBy(rows []*search.Row, keys []search.SortKey) error {
	for _, k := range keys {
		if !p.read(rows, k.Field, true) {
			return errors.New("Property `" + k.Field + "` not loaded nor in schema") //nolint:staticcheck // RediSearch's reply text
		}
	}
	return nil
}

// aggregateArrange is a GROUPBY segment's arrange step: RediSearch merges
// the SORTBY and LIMIT of a segment into one step that runs where the
// first of them stands. A sorter keeps offset+limit rows, or 10 without a
// LIMIT or MAX; a LIMIT pages the rows there, so a FILTER after it filters
// the page.
type aggregateArrange struct {
	keys          []search.SortKey
	offset, limit int
	sorted        bool
	limited       bool
	filterAfter   bool
	last          bool
}

// scanArrange reads the arrange step of the segment that starts at args[i]
// (a SORTBY or LIMIT) and runs to the next GROUPBY.
func scanArrange(ctx *Context, i int) (*aggregateArrange, error) {
	a := &aggregateArrange{last: true}
	seenSort := false
	for n := ctx.ArgCount(); i < n; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "GROUPBY":
			a.last = false
			return a, nil
		case "FILTER":
			a.filterAfter = true
			i++
		case "SORTBY":
			if seenSort {
				return nil, errors.New("Multiple SORTBY steps are not allowed. Sort multiple fields in a single step") //nolint:staticcheck // RediSearch's reply text
			}
			seenSort = true
			props, last, err := countedArgs(ctx, i)
			if err != nil {
				return nil, err
			}
			i = last
			a.keys = nil
			for _, p := range props {
				switch {
				case strings.HasPrefix(p, "@"):
					a.keys = append(a.keys, search.SortKey{Field: p[1:]})
				case strings.EqualFold(p, "ASC"), strings.EqualFold(p, "DESC"):
					if len(a.keys) > 0 {
						a.keys[len(a.keys)-1].Desc = strings.EqualFold(p, "DESC")
					}
				default:
					return nil, errors.New("MISSING ASC or DESC after sort field (" + p + ")")
				}
			}
			a.sorted = len(a.keys) > 0
			if i+1 < n && strings.EqualFold(ctx.ArgString(i+1), "MAX") {
				if i+2 >= n {
					return nil, errors.New("Bad arguments for MAX: Expected an argument, but none provided") //nolint:staticcheck // RediSearch's reply text
				}
				c := &hcur{args: []string{ctx.ArgString(i + 2)}, end: 1, rstr: true}
				m, rc := c.unsigned(false)
				if rc != acOK {
					return nil, errors.New("Bad arguments for MAX: Could not convert argument to expected type") //nolint:staticcheck // RediSearch's reply text
				}
				a.limit = int(min(m, math.MaxInt32))
				i += 2
			}
		case "LIMIT":
			off, num, err := parseLimit(ctx, i)
			if err != nil {
				return nil, err
			}
			a.offset, a.limit, a.limited = off, num, true
			i += 2
		default:
			i = aggregateStepEnd(ctx, i)
		}
	}
	return a, nil
}

// aggregateStepEnd returns the index of the last argument of the step at
// args[i].
func aggregateStepEnd(ctx *Context, i int) int {
	if ctx.searchArgs != nil {
		if last, ok := ctx.searchArgs.spans[i]; ok {
			return last
		}
		return i
	}
	n := ctx.ArgCount()
	switch strings.ToUpper(ctx.ArgString(i)) {
	case "LOAD":
		if i+1 < n && ctx.ArgString(i+1) == "*" {
			return i + 1
		}
		if _, last, err := countedArgs(ctx, i); err == nil {
			return last
		}
	case "PARAMS":
		if _, last, err := countedArgs(ctx, i); err == nil {
			return last
		}
	case "APPLY":
		if i+3 < n && strings.EqualFold(ctx.ArgString(i+2), "AS") {
			return i + 3
		}
		return i + 1
	case "TIMEOUT", "DIALECT", "FILTER":
		return i + 1
	case "WITHCURSOR":
		for i+2 < n && (strings.EqualFold(ctx.ArgString(i+1), "COUNT") || strings.EqualFold(ctx.ArgString(i+1), "MAXIDLE")) {
			i += 2
		}
	}
	return i
}

// segmentApplyNames are the names the APPLY steps after args[i] write, up
// to the next GROUPBY.
func segmentApplyNames(ctx *Context, i int) []string {
	var names []string
	n := ctx.ArgCount()
	for i = aggregateStepEnd(ctx, i) + 1; i < n; i = aggregateStepEnd(ctx, i) + 1 {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "GROUPBY":
			return names
		case "APPLY":
			if i+1 < n {
				name := ctx.ArgString(i + 1)
				if i+3 < n && strings.EqualFold(ctx.ArgString(i+2), "AS") {
					name = ctx.ArgString(i + 3)
				}
				names = append(names, name)
			}
		case "SORTBY", "PARAMS":
			if _, last, err := countedArgs(ctx, i); err == nil {
				i = last
				if i+2 < n && strings.EqualFold(ctx.ArgString(i+1), "MAX") {
					i += 2
				}
			}
			i = max(i, aggregateStepEnd(ctx, i))
		case "LIMIT":
			i += 2
		}
	}
	return names
}

// rsReducers are RediSearch's reducers (RDCR_GetFactory).
var rsReducers = map[string]bool{
	"COUNT": true, "SUM": true, "TOLIST": true, "MIN": true, "MAX": true, "AVG": true,
	"COUNT_DISTINCT": true, "COUNT_DISTINCTISH": true, "QUANTILE": true, "STDDEV": true,
	"FIRST_VALUE": true, "RANDOM_SAMPLE": true, "HLL": true, "HLL_SUM": true,
}

// rsMaxSampleSize is RediSearch's MAX_SAMPLE_SIZE.
const rsMaxSampleSize = 1000

// buildReducer checks a reducer as RediSearch's factories build it: its
// name, then its arguments in order, reading each property it names
// (read reports whether the pipeline or the schema has it).
func buildReducer(red *search.Reducer, read func(string) bool) error {
	name := cString(red.Fn)
	fn := strings.ToUpper(name)
	if !rsReducers[fn] {
		return errors.New("No such reducer: " + name) //nolint:staticcheck // RediSearch's reply text
	}
	if fn == "COUNT" {
		if len(red.Args) != 0 {
			return errors.New("Count accepts 0 values only") //nolint:staticcheck // RediSearch's reply text
		}
		return nil
	}
	c := &hcur{args: append(append([]string{}, red.Args...), red.Tail...), end: len(red.Args), rstr: true}
	key := func() error {
		s, rc := c.str()
		if rc != acOK {
			return errors.New("Missing arguments for " + name) //nolint:staticcheck // RediSearch's reply text
		}
		s = strings.TrimPrefix(cString(s), "@")
		if !read(s) {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+s+"`")
		}
		return nil
	}
	consumed := func() error {
		if !c.atEnd() {
			return fmt.Errorf("Unknown argument `%s` at position %d for %s", cString(c.peek()), c.pos, name) //nolint:staticcheck // RediSearch's reply text
		}
		return nil
	}
	if err := key(); err != nil {
		return err
	}
	switch fn {
	case "FIRST_VALUE":
		if c.advanceIfC("BY") {
			if err := key(); err != nil {
				return err
			}
			if !c.advanceIfC("ASC") {
				c.advanceIfC("DESC")
			}
		}
		return consumed()
	case "QUANTILE":
		pct, rc := c.double(false, false, false)
		if rc != acOK {
			return badArgs(name, rc)
		}
		if !(pct >= 0 && pct <= 1) {
			return errors.New("Percentage must be between 0.0 and 1.0") //nolint:staticcheck // RediSearch's reply text
		}
		red.Params, red.HasParams = [2]float64{pct, 500}, true
		if !c.atEnd() {
			res, rc := c.unsigned(false)
			if rc != acOK {
				return badArgs("<resolution>", rc)
			}
			if res < 1 || res > rsMaxSampleSize {
				return errors.New("Invalid resolution") //nolint:staticcheck // RediSearch's reply text
			}
			red.Params[1] = float64(res)
		}
		return consumed()
	case "RANDOM_SAMPLE":
		size, rc := c.unsigned(false)
		if rc != acOK {
			return badArgs("<sample size>", rc)
		}
		if size > rsMaxSampleSize {
			return errors.New("Sample size too large") //nolint:staticcheck // RediSearch's reply text
		}
		red.Params, red.HasParams = [2]float64{float64(size)}, true
	}
	return nil
}
