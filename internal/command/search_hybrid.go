package command

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
)

// FT.HYBRID (RediSearch 8.4+) runs a text query and a vector query over
// an index and fuses their results: by Reciprocal Rank Fusion (the sum of
// 1/(constant+rank) over the lists a document is in) or linearly (alpha
// times the text score plus beta times the normalized vector score). The
// fused rows then go through FT.AGGREGATE-like steps.
//
// The text subquery keeps the WINDOW best by score. The merged documents are
// the text subquery's, then those only the vector one found, and the tail's
// lookup table decides which fields a row has and in which order they are
// sent.

const (
	hybridDefaultWindow   = 20
	hybridDefaultK        = 10
	hybridDefaultConstant = 60
	hybridDefaultAlpha    = 0.3
	hybridDefaultBeta     = 0.7
	hybridDialectError    = "DIALECT is not supported in FT.HYBRID or any of its subqueries. Please check the documentation on search-default-dialect configuration."
)

const (
	hsApply = iota
	hsFilter
	hsGroup
	hsArrange
	hsLoad
)

type hybridStep struct {
	kind     int
	expr     string
	alias    string
	props    []string
	reducers []search.Reducer
	// arrange
	keys          []search.SortKey
	limited       bool
	offset, limit int64
	// load
	load    []string
	loadAll bool
}

type hybridRequest struct {
	query      string
	scorer     string
	textAlias  string
	hasTAlias  bool
	field      string
	vecParam   string
	isRange    bool
	k          int64
	radius     float64
	vecParams  [][2]string // EF_RUNTIME, EPSILON, then FILTER's POLICY and BATCH_SIZE
	filter     string
	hasFilter  bool
	vecAlias   string
	hasVAlias  bool
	linear     bool
	constant   float64
	window     int64
	alpha      float64
	beta       float64
	scoreAlias string
	hasSAlias  bool

	plan      []*hybridStep
	params    map[string]string
	hasParams bool
	nosort    bool
	explain   bool
	expand    bool
	noRows    bool
	loadAll   bool
	grouped   bool
}

// arrange returns the plan's arrange step after its last GROUPBY, adding
// one at the end if there is none.
func (h *hybridRequest) arrange() *hybridStep {
	for i := len(h.plan) - 1; i >= 0; i-- {
		switch h.plan[i].kind {
		case hsGroup:
			i = -1
			continue
		case hsArrange:
			return h.plan[i]
		}
	}
	st := &hybridStep{kind: hsArrange}
	h.plan = append(h.plan, st)
	return st
}

// cmdFTHYBRID is FT.HYBRID index [2] SEARCH query [SCORER s]
// [YIELD_SCORE_AS a] VSIM @field $param [KNN n K k ...|RANGE n RADIUS r ...]
// [FILTER [n] expr ...] [YIELD_SCORE_AS a] [options].
func cmdFTHYBRID(ctx *Context) error {
	args := make([]string, ctx.ArgCount()-1)
	for i := range args {
		args[i] = ctx.ArgString(i + 1)
	}
	return runHybrid(ctx, ctx.ArgString(0), args, nil, time.Now())
}

// runHybrid runs FT.HYBRID on the named index with the arguments after
// its name; with prof, FT.PROFILE's, its reply carries the profile.
func runHybrid(ctx *Context, name string, args []string, prof *hybridProfile, start time.Time) error {
	idx, ok := searchIndexesFor(ctx).GetForQuery(name)
	if !ok {
		return ctx.WriteError(hybridError(hcNoIndex, "Index not found: "+name))
	}
	h, err := parseHybrid(args)
	if err != nil {
		return ctx.WriteError(err)
	}
	run, err := h.prepare(ctx, idx)
	if err != nil {
		return ctx.WriteError(err)
	}
	run.prof = prof
	return run.execute(ctx, start)
}

// formatCG is C's %g.
func formatCG(f float64) string { return search.FormatCG(f) }

// hkey is a key of a RediSearch lookup table: a row field's name, hidden
// or not, and where its value comes from.
type hkey struct {
	name   string
	hidden bool
	// sv is the SORTABLE field a key reads from a row's sorting vector,
	// which only a row a loader read has.
	sv *search.Field
	// path is what a loader reads into the key; "" for none.
	path string
	// dead marks a key a later step's output replaced.
	dead bool
}

type hlookup struct {
	keys []*hkey
	idx  *search.Index // the schema, until a GROUPBY
}

func (l *hlookup) find(name string) *hkey {
	for _, k := range l.keys {
		if k.name == name {
			return k
		}
	}
	return nil
}

func (l *hlookup) schemaField(name string) *search.Field {
	if l.idx == nil {
		return nil
	}
	for i := range l.idx.Fields {
		if l.idx.Fields[i].Name == name {
			return &l.idx.Fields[i]
		}
	}
	return nil
}

// read finds a key, or makes one for a SORTABLE schema field.
func (l *hlookup) read(name string) *hkey {
	if k := l.find(name); k != nil {
		return k
	}
	if f := l.schemaField(name); f != nil && f.Sortable {
		k := &hkey{name: name, sv: f}
		l.keys = append(l.keys, k)
		return k
	}
	return nil
}

// write makes a key for a step's output; an existing one is replaced in
// place with override, else it is an error (nil).
func (l *hlookup) write(name string, override bool) *hkey {
	if k := l.find(name); k != nil {
		if !override {
			return nil
		}
		// The replaced key loses its name: a step that read it names it
		// (null).
		k.dead = true
		nk := &hkey{name: name}
		for i := range l.keys {
			if l.keys[i] == k {
				l.keys[i] = nk
			}
		}
		return nk
	}
	k := &hkey{name: name}
	l.keys = append(l.keys, k)
	return k
}

// valueAvailable reports whether a SORTABLE field's sorting vector value
// is its own (not normalized), which a loader then need not read.
func valueAvailable(f *search.Field) bool {
	return f.Sortable && (f.UNF || (f.Type != search.FieldText && f.Type != search.FieldTag))
}

// load makes a key a loader reads from the document; it reports whether
// the document must be read for it.
func (l *hlookup) load(name, path string) (*hkey, bool) {
	if k := l.find(name); k != nil {
		return k, false
	}
	k := &hkey{name: name, path: path}
	l.keys = append(l.keys, k)
	if f := l.schemaField(path); f != nil && f.Sortable {
		k.sv = f
		if valueAvailable(f) {
			k.path = ""
			return k, false
		}
	}
	return k, true
}

// hybridRun is a prepared FT.HYBRID.
type hybridRun struct {
	h          *hybridRequest
	idx        *search.Index
	textHits   []search.Hit
	vecHits    []search.Hit
	metric     string
	textKeys   *hlookup
	vecKeys    *hlookup
	loads      []*hybridStep
	tail       *hlookup
	scoreKey   *hkey
	steps      []*tailStep
	resultKeys *hlookup
	// What FT.PROFILE describes: the subqueries' queries and options,
	// the text matches before the window, and the tail's trace.
	prof        *hybridProfile
	textNode    search.Node
	vecNode     search.Node
	textOpts    search.QueryOptions
	vecOpts     search.QueryOptions
	textMatched int
	trace       aggregateTrace
	textLoaders []loaderStep
	vecLoaders  []loaderStep
}

// tailStep is a built step of the tail pipeline.
type tailStep struct {
	*hybridStep
	expr     *search.Expr
	out      *hkey
	loadKeys []*hkey
	lookup   *hlookup // the group's
	// reads are the keys an APPLY or FILTER reads.
	reads []*hkey
}

const missingValueMsg = "Could not find the value for a parameter name, consider using EXISTS if applicable for "

func (h *hybridRequest) dialect() int {
	return max(search.DefaultDialect(), 2)
}

// prepare checks the subqueries against the index, runs them, and builds
// the tail's lookup tables and steps, failing as RediSearch does before a
// query runs.
func (h *hybridRequest) prepare(ctx *Context, idx *search.Index) (*hybridRun, error) {
	run := &hybridRun{h: h, idx: idx}
	params := h.params
	if params == nil {
		params = map[string]string{}
	}
	// The text subquery.
	opts := search.QueryOptions{Dialect: h.dialect(), Params: params, RediSearch810: true, NoTagScore: true, ExplainScore: h.explain}
	if h.scorer != "" {
		s, err := search.ParseScorer(h.scorer)
		if err != nil {
			return nil, hybridError(hcQueryBad, "No such scorer "+cString(h.scorer))
		}
		opts.Scorer = s
	}
	text, err := search.ParseQuery(idx, h.query, opts)
	if err != nil {
		return nil, err
	}
	if v, _ := search.HybridCheck(text); v {
		return nil, hybridError("SEARCH_VECTOR_NOT_ALLOWED", "Vector expressions are not allowed in FT.HYBRID SEARCH")
	}
	if err := idx.CheckEmptyTags(text); err != nil {
		return nil, err
	}
	// The vector subquery.
	fopts := search.QueryOptions{Dialect: h.dialect(), Params: params}
	filterText := "*"
	if h.hasFilter {
		filterText = h.filter
	}
	var filter search.Node
	{
		filter, err = search.ParseQuery(idx, filterText, fopts)
		if err != nil && !strings.HasPrefix(err.Error(), "Parameter not found") {
			return nil, err
		}
	}
	// The filter's parameters are evaluated after the vector clause's.
	filterErr := err
	f := idx.Field(h.field)
	if f == nil {
		return nil, hybridError(hcSyntax, "Unknown field `"+h.field+"`")
	}
	if f.Vector == nil {
		return nil, hybridError(hcSyntax, "Expected a VECTOR field `"+h.field+"`")
	}
	// A KNN evaluates its own parameter before its filter's; a range,
	// which follows its filter, after.
	if h.isRange && filterErr != nil {
		return nil, filterErr
	}
	blob, ok := params[cString(h.vecParam)]
	if !ok {
		return nil, hybridError(hcParamNF, "Parameter not found `"+cString(h.vecParam)+"`")
	}
	if filterErr != nil {
		return nil, filterErr
	}
	if filter != nil {
		v, w := search.HybridCheck(filter)
		if w {
			return nil, hybridError("SEARCH_WEIGHT_NOT_ALLOWED", "Weight attributes are not allowed in FT.HYBRID VSIM FILTER")
		}
		if v {
			return nil, hybridError("SEARCH_VECTOR_NOT_ALLOWED", "Vector expressions are not allowed in FT.HYBRID VSIM FILTER")
		}
		if err := idx.CheckEmptyTags(filter); err != nil {
			return nil, err
		}
	}
	// The subqueries' pipelines: their LOAD steps, then the vector
	// iterator's options.
	for _, st := range h.plan {
		if st.kind == hsLoad {
			run.loads = append(run.loads, st)
		}
	}
	if len(run.loads) == 0 {
		run.loads = []*hybridStep{{kind: hsLoad, load: []string{"@__key", "@__score"}}}
	}
	run.textKeys = &hlookup{idx: idx}
	if h.hasTAlias {
		run.textKeys.write(cString(h.textAlias), false)
	}
	if run.textLoaders, err = run.addLoads(run.textKeys); err != nil {
		return nil, err
	}
	// A filter of every document is no filter: the vector index is
	// searched alone.
	vq := search.HybridVectorQuery{Field: h.field, Range: h.isRange, Radius: h.radius, Filter: filter,
		Filtered: h.hasFilter && (h.isRange || !idx.HybridWildcardFilter(ctx.Store, filter, fopts))}
	// The vector iterator reads the query vector and resolves its options,
	// unless the vector index is empty or a KNN's filter reduces to the
	// empty iterator; the yield's name is checked in any case.
	emptyFilter := h.hasFilter && !h.isRange && idx.HybridFilterEmpty(ctx.Store, filter, fopts)
	if idx.VectorCount(ctx.Store, h.field) > 0 && !emptyFilter {
		qv, ok := f.Vector.DecodeVector([]byte(blob))
		if !ok {
			return nil, hybridError(hcQueryBad, fmt.Sprintf("Error parsing vector similarity query: query vector blob size (%d) does not match index's expected size (%d).", len(blob), f.Vector.BlobSize()))
		}
		vq.Vector = qv
		if err := h.checkVectorOptions(f); err != nil {
			return nil, err
		}
	}
	if h.hasVAlias && idx.Field(cString(h.vecAlias)) != nil {
		return nil, hybridError(hcExists, "Property `"+cString(h.vecAlias)+"` already exists in schema")
	}
	run.vecKeys = &hlookup{idx: idx}
	vk := run.vecKeys.write("__"+h.field+"_score", false)
	vk.hidden = true
	if h.hasVAlias {
		*vk = hkey{name: cString(h.vecAlias)}
	}
	if run.vecLoaders, err = run.addLoads(run.vecKeys); err != nil {
		return nil, err
	}
	run.metric = f.Vector.Metric
	// Run the subqueries: they read the index before the tail is built.
	window := h.window
	if !h.isRange && h.k > window {
		h.k = window
	}
	vq.K = int(h.k)
	hits, err := idx.Search(ctx.Store, text, opts)
	if err != nil {
		return nil, err
	}
	run.textNode, run.textOpts, run.vecOpts, run.textMatched = text, opts, fopts, len(hits)
	var vecFilter search.Node
	if h.hasFilter {
		vecFilter = filter
	}
	run.vecNode = search.HybridVectorNode(h.field, blob, int(h.k), h.isRange, h.radius, h.vecSimParams(), vecFilter, "__"+h.field+"_score")
	sort.SliceStable(hits, func(i, j int) bool {
		if a, b := hits[i].Score, hits[j].Score; a > b || a < b {
			return a > b
		}
		return hits[i].Doc.ID() < hits[j].Doc.ID()
	})
	if int64(len(hits)) > window {
		hits = hits[:window]
	}
	run.textHits = hits
	if err := run.buildTail(); err != nil {
		return nil, err
	}
	vhits, err := idx.HybridVector(ctx.Store, vq, fopts)
	if err != nil {
		return nil, err
	}
	run.vecHits = vhits
	return run, nil
}

// addLoads adds the LOAD steps' keys to a subquery's lookup.
func (run *hybridRun) addLoads(l *hlookup) ([]loaderStep, error) {
	var loaders []loaderStep
	for _, st := range run.loads {
		if st.load == nil {
			loaders = append(loaders, loaderStep{all: true})
			continue
		}
		var fields []string
		for c := search.NewArguments(st.load); c.Left() > 0; {
			raw, _ := c.Text()
			path, err := extractKeyName(raw, "LOAD")
			if err != nil {
				return nil, err
			}
			name := path
			if c.Accept("AS") {
				as, wrong := c.Text()
				if wrong != "" {
					return nil, errLoadName
				}
				if strings.EqualFold(as, "AS") {
					return nil, hybridError(hcParse, "Alias for LOAD cannot be `AS`")
				}
				name = as
			}
			if k, need := l.load(cString(name), cString(path)); need {
				fields = append(fields, k.path)
			}
		}
		if fields != nil {
			loaders = append(loaders, loaderStep{fields: fields})
		}
	}
	return loaders, nil
}

// loaderStep is a loader a subquery's LOAD step adds: the fields it is
// the first to load, or every field for LOAD *.
type loaderStep struct {
	fields []string
	all    bool
}

// checkVectorOptions checks the vector clause's options: a FILTER makes a KNN a hybrid search, which alone takes a
// policy and a batch size.
func (h *hybridRequest) checkVectorOptions(f *search.Field) error {
	qt := search.VecKNN
	switch {
	case h.isRange:
		qt = search.VecRange
	case h.hasFilter:
		// A FILTER, even of every document, gives the vector iterator
		// a child: the search is a hybrid one.
		qt = search.VecHybrid
	}
	_, err := search.ResolveVectorParams(f.Vector, h.vecSimParams(), qt)
	return err
}

// vecSimParams are the vector clause's parameters as the vector library
// takes them.
func (h *hybridRequest) vecSimParams() [][2]string {
	params := make([][2]string, len(h.vecParams))
	for i, p := range h.vecParams {
		params[i] = p
		if p[0] == "HYBRID_POLICY" && strings.EqualFold(p[1], "ADHOC") {
			params[i][1] = "adhoc_bf"
		}
	}
	return params
}

// buildTail builds the tail's lookup table and steps.
func (run *hybridRun) buildTail() error {
	h := run.h
	tail := &hlookup{idx: run.idx}
	if !h.loadAll {
		for _, src := range []*hlookup{run.textKeys, run.vecKeys} {
			for _, k := range src.keys {
				if tail.find(k.name) == nil {
					c := *k
					c.path = ""
					tail.keys = append(tail.keys, &c)
				}
			}
		}
	}
	if h.hasSAlias {
		run.scoreKey = tail.write(cString(h.scoreAlias), false)
		if run.scoreKey == nil {
			return hybridError(hcFieldDup, "Could not create score alias, name already exists in query, score alias: "+cString(h.scoreAlias))
		}
	} else {
		run.scoreKey = tail.read("__score")
	}
	run.tail = tail
	plan := make([]*hybridStep, 0, len(h.plan)+1)
	for _, st := range h.plan {
		if st.kind != hsLoad {
			plan = append(plan, st)
		}
	}
	if !h.nosort {
		found := false
		for i := len(plan) - 1; i >= 0 && plan[i].kind != hsGroup; i-- {
			if plan[i].kind == hsArrange {
				found = true
				break
			}
		}
		if !found {
			plan = append(plan, &hybridStep{kind: hsArrange})
		}
	}
	cur := tail
	for _, st := range plan {
		ts := &tailStep{hybridStep: st}
		switch st.kind {
		case hsApply, hsFilter:
			expr, err := search.ParseExpr(st.expr)
			if err != nil {
				return hybridError(hcExpr, err.Error())
			}
			err = expr.Lookup(func(name string) error {
				k := cur.read(name)
				if k == nil {
					return hybridError(hcPropNF, "Property not loaded nor in pipeline: `"+name+"`")
				}
				ts.reads = append(ts.reads, k)
				return nil
			})
			if err != nil {
				var coded interface{ SearchCode() string }
				if errors.As(err, &coded) {
					return err
				}
				return hybridError(hcExpr, err.Error())
			}
			ts.expr = expr
			if st.kind == hsApply {
				ts.out = cur.write(cString(st.alias), true)
			}
		case hsGroup:
			seen := map[string]bool{}
			for _, p := range st.props {
				name := cString(p[1:])
				if seen[name] {
					return hybridError(hcFieldDup, "Property `"+name+"` specified more than once")
				}
				seen[name] = true
				if cur.read(name) == nil {
					if cur.schemaField(name) == nil {
						return hybridError(hcPropNF, "No such property `"+name+"`")
					}
					k, need := cur.load(name, name)
					if need {
						ts.loadKeys = append(ts.loadKeys, k)
					}
				}
			}
			out := &hlookup{}
			for _, p := range st.props {
				out.write(cString(p[1:]), true)
			}
			for _, red := range st.reducers {
				if err := checkHybridReducer(red); err != nil {
					return err
				}
				for _, prop := range hybridReducerProps(red) {
					name, err := extractKeyName(prop, strings.ToUpper(red.Fn))
					if err != nil {
						return err
					}
					name = cString(name)
					if cur.read(name) == nil {
						if cur.schemaField(name) == nil {
							return hybridError(hcPropNF, "Property not loaded nor in pipeline: `"+name+"`")
						}
						k, need := cur.load(name, name)
						if need {
							ts.loadKeys = append(ts.loadKeys, k)
						}
					}
				}
				if out.write(red.Name(), false) == nil {
					return hybridError(hcFieldDup, "Property `"+red.Name()+"` specified more than once")
				}
			}
			ts.lookup = out
			cur = out
		case hsArrange:
			// With LIMIT 0 0 the step only counts, reading no key.
			for _, k := range st.keys {
				if run.h.noRows {
					break
				}
				if cur.read(k.Field) != nil {
					continue
				}
				f := cur.schemaField(k.Field)
				if f == nil {
					return hybridError(hcPropNF, "Property `"+k.Field+"` not loaded nor in schema")
				}
				key, need := cur.load(k.Field, k.Field)
				if need {
					ts.loadKeys = append(ts.loadKeys, key)
				}
			}
		}
		run.steps = append(run.steps, ts)
	}
	run.resultKeys = cur
	return nil
}

var hybridReducers = map[string]bool{
	"COUNT": true, "COUNT_DISTINCT": true, "COUNT_DISTINCTISH": true, "SUM": true, "AVG": true,
	"MIN": true, "MAX": true, "STDDEV": true, "QUANTILE": true, "TOLIST": true, "FIRST_VALUE": true,
	"RANDOM_SAMPLE": true, "HLL": true, "HLL_SUM": true,
}

func checkHybridReducer(red search.Reducer) error {
	fn := strings.ToUpper(red.Fn)
	if !hybridReducers[fn] {
		return hybridError(hcReducerNF, "No such reducer: "+cString(red.Fn))
	}
	if fn == "COUNT" {
		if len(red.Args) != 0 {
			return hybridError("SEARCH_ATTR_BAD", "Count accepts 0 values only")
		}
		return nil
	}
	if len(red.Args) == 0 {
		return hybridError(hcParse, "Missing arguments for "+cString(red.Fn))
	}
	return nil
}

// hybridReducerProps are the properties a reducer reads.
func hybridReducerProps(red search.Reducer) []string {
	if strings.EqualFold(red.Fn, "COUNT") || len(red.Args) == 0 {
		return nil
	}
	out := []string{red.Args[0]}
	if strings.EqualFold(red.Fn, "FIRST_VALUE") && len(red.Args) >= 3 && strings.EqualFold(red.Args[1], "BY") {
		out = append(out, red.Args[2])
	}
	return out
}

// hrow is a row of the tail.
type hrow struct {
	r   *search.Row
	key string
	id  int64
	sv  bool
	// explain is the row's EXPLAINSCORE score reply.
	explain func(resp3 bool) *resp.Value
}

// hybridNormalize maps a distance to [0, 1] as RediSearch's vector
// normalizer does for the field's metric.
func hybridNormalize(metric string, d float64) float64 {
	switch metric {
	case "IP":
		return (1 + d) / 2
	case "COSINE":
		return (1 + (1 - d)) / 2
	}
	return 1 / (1 + d)
}

// copyValue copies a value from one row to another, as a number when it
// is one.
func copyValue(dst *search.Row, dstName string, src *search.Row, srcName string) {
	v, ok := src.Value(srcName)
	if !ok {
		return
	}
	if f, ok := src.Number(srcName); ok {
		dst.SetFloat(dstName, f)
		return
	}
	dst.Set(dstName, v)
}

// subRow is a subquery's row: its lookup's values for a document.
func (run *hybridRun) subRow(ctx *Context, l *hlookup, doc *search.Document, alias string, score float64, hasScore bool) *search.Row {
	r := run.idx.NewRow(nil)
	r.Detach()
	full := run.idx.Content(ctx.Store, doc.Key)
	for i, k := range l.keys {
		if i == 0 && hasScore && k.name == alias {
			r.SetFloat(k.name, score)
			continue
		}
		if full == nil {
			continue
		}
		path := k.path
		if path == "" && k.sv != nil {
			path = k.sv.Name
		}
		if path == "" {
			continue
		}
		src := run.idx.NewRow(full)
		src.LoadAs(path, "\x00tmp")
		copyValue(r, k.name, src, "\x00tmp")
	}
	return r
}

// loadAllRow reads a document's every field for LOAD *, adding the keys it
// makes to the lookup.
func (run *hybridRun) loadAllRow(ctx *Context, l *hlookup, r *search.Row, doc *search.Document) {
	full := run.idx.Content(ctx.Store, doc.Key)
	if full == nil {
		return
	}
	src := run.idx.NewRow(full)
	src.Load([]string{"*"})
	for name := range src.Names() {
		if l.find(name) == nil {
			l.keys = append(l.keys, &hkey{name: name})
		}
		if _, ok := r.Value(name); !ok {
			v, _ := src.Value(name)
			r.Set(name, v)
		}
	}
}

type mergedDoc struct {
	doc  *search.Document
	rows [2]*search.Row
	has  [2]bool
	vals [2]float64
	// textExplain is the text scorer's explanation, with EXPLAINSCORE.
	textExplain *search.ScoreExplain
}

// execute merges the subqueries' results, runs the tail and replies.
func (run *hybridRun) execute(ctx *Context, start time.Time) error {
	h := run.h
	window := int(h.window)
	textAlias, vecAlias := "", run.vecKeys.keys[0].name
	if h.hasTAlias {
		textAlias = cString(h.textAlias)
	}
	sources := [2][]search.Hit{run.textHits, run.vecHits}
	if len(sources[1]) > window {
		sources[1] = sources[1][:window]
	}
	merged := map[string]*mergedDoc{}
	var order []string
	tailKeys := run.tail
	for s, hits := range sources {
		l := run.textKeys
		if s == 1 {
			l = run.vecKeys
		}
		for rank, hit := range hits {
			var r *search.Row
			if s == 0 {
				r = run.subRow(ctx, l, hit.Doc, textAlias, hit.Score, h.hasTAlias)
			} else {
				r = run.subRow(ctx, l, hit.Doc, vecAlias, hybridNormalize(run.metric, hit.Distance), true)
			}
			if h.loadAll {
				run.loadAllRow(ctx, l, r, hit.Doc)
				// Keys the tail lacks are made as rows bring them.
				for _, k := range l.keys {
					if _, ok := r.Value(k.name); ok && tailKeys.find(k.name) == nil {
						c := *k
						c.path = ""
						tailKeys.keys = append(tailKeys.keys, &c)
					}
				}
			}
			m, ok := merged[hit.Doc.Key]
			if !ok {
				m = &mergedDoc{doc: hit.Doc}
				merged[hit.Doc.Key] = m
				order = append(order, hit.Doc.Key)
			}
			m.rows[s], m.has[s] = r, true
			if s == 0 {
				m.textExplain = hit.Explain
			}
			if h.linear {
				if s == 0 {
					m.vals[s] = hit.Score
				} else {
					m.vals[s] = hybridNormalize(run.metric, hit.Distance)
				}
			} else {
				m.vals[s] = float64(rank + 1)
			}
		}
	}
	rows := make([]*hrow, 0, len(order))
	for _, key := range order {
		m := merged[key]
		var score float64
		for s := 0; s < 2; s++ {
			if !m.has[s] {
				continue
			}
			if h.linear {
				w := h.alpha
				if s == 1 {
					w = h.beta
				}
				score += w * m.vals[s]
			} else {
				score += 1 / (h.constant + m.vals[s])
			}
		}
		r := run.idx.NewRow(nil)
		r.Detach()
		for s := 0; s < 2; s++ {
			if !m.has[s] {
				continue
			}
			src := m.rows[s]
			for name := range src.Names() {
				if tailKeys.find(name) != nil {
					copyValue(r, name, src, name)
				}
			}
		}
		if run.scoreKey != nil {
			r.SetFloat(run.scoreKey.name, score)
		}
		r.SetScore(score)
		r.SetDocID(m.doc.ID())
		hr := &hrow{r: r, key: key, id: m.doc.ID()}
		if h.explain {
			hr.explain = run.explainScore(m, score)
		}
		rows = append(rows, hr)
	}
	total := len(rows)
	rows, total, warn, err := run.runTail(ctx, rows, total)
	if err != nil {
		return ctx.WriteError(err)
	}
	return run.reply(ctx, rows, total, warn, start)
}

// tailError is how an evaluation error ends the tail: a warning for a
// value a row lacks, else the reply's error.
func tailError(err error) (warning string, fatal error) {
	msg := err.Error()
	if strings.HasPrefix(msg, "Could not find the value") {
		return hcValueNF + " " + msg + " (POST PROCESSING)", nil
	}
	if strings.HasPrefix(msg, "Error converting string") {
		// A comparison's: RediSearch 8.10 cuts it short and gives it no
		// code.
		return "", errors.New("Error converting string") //nolint:staticcheck // RediSearch's reply text
	}
	if strings.HasPrefix(msg, "Could not convert") || strings.HasPrefix(msg, "Invalid numeric value") {
		return "", hybridError("SEARCH_NUMERIC_VALUE_INVALID", "Invalid numeric value")
	}
	if strings.HasPrefix(msg, "Invalid type") {
		return "", hybridError(hcParse, msg)
	}
	return "", hybridError(hcExpr, msg)
}

// runTail runs the tail's steps over the merged rows. A step that fails
// on a row ends the rows there; a sorter or grouper after it gets none.
func (run *hybridRun) runTail(ctx *Context, rows []*hrow, total int) ([]*hrow, int, string, error) {
	state := &search.EvalState{}
	failed := false
	warning := ""
	fail := func(err error) error {
		w, fatal := tailError(err)
		if fatal != nil {
			return fatal
		}
		failed, warning = true, w
		return nil
	}
	tr := &run.trace
	tr.matched = len(rows)
	// traceOf is where a FILTER or APPLY step records its passing input
	// positions or the one it failed at.
	traceOf := map[*tailStep]int{}
	for _, ts := range run.steps {
		switch ts.kind {
		case hsFilter:
			traceOf[ts] = len(tr.filters)
			tr.filters = append(tr.filters, filterTrace{failAt: -1})
		case hsApply:
			traceOf[ts] = len(tr.applies)
			tr.applies = append(tr.applies, -1)
		}
	}
	inputs := map[*tailStep]int{}
	for si := 0; si < len(run.steps); si++ {
		ts := run.steps[si]
		if failed && (ts.kind == hsGroup || ts.kind == hsArrange) {
			return nil, total, warning, nil
		}
		run.loadRows(ctx, rows, ts.loadKeys)
		switch ts.kind {
		case hsApply, hsFilter:
			// A run of APPLY and FILTER steps takes each row through all
			// of them before the next row.
			end := si
			for end+1 < len(run.steps) && (run.steps[end+1].kind == hsApply || run.steps[end+1].kind == hsFilter) {
				end++
			}
			// Every row a FILTER drops comes off the reply's total.
			kept := rows[:0]
		rowLoop:
			for _, hr := range rows {
				for _, st := range run.steps[si : end+1] {
					pos := inputs[st]
					inputs[st]++
					if st.kind == hsFilter {
						ft := &tr.filters[traceOf[st]]
						keep, ok := st.expr.Keep(hr.r, state)
						if !ok {
							ft.failAt = pos
							if err := fail(run.evalErr(state)); err != nil {
								return nil, total, "", err
							}
							break rowLoop
						}
						if !keep {
							total--
							continue rowLoop
						}
						ft.passed = append(ft.passed, pos)
						continue
					}
					if !st.expr.Apply(hr.r, st.out.name, state) {
						tr.applies[traceOf[st]] = pos
						if err := fail(run.evalErr(state)); err != nil {
							return nil, total, "", err
						}
						break rowLoop
					}
				}
				kept = append(kept, hr)
			}
			rows = kept
			si = end
		case hsGroup:
			props := make([]string, len(ts.props))
			for i, p := range ts.props {
				props[i] = cString(p[1:])
			}
			reducers := make([]search.Reducer, len(ts.reducers))
			for i, red := range ts.reducers {
				reducers[i] = red
				reducers[i].Args = append([]string{}, red.Args...)
				for _, j := range []int{0, 2} {
					if j < len(red.Args) && (j == 0 || strings.EqualFold(red.Fn, "FIRST_VALUE")) {
						reducers[i].Args[j] = "@" + cString(strings.TrimPrefix(red.Args[j], "@"))
					}
				}
			}
			in := make([]*search.Row, len(rows))
			for i, hr := range rows {
				in[i] = hr.r
			}
			out, err := search.Group(in, props, reducers)
			if err != nil {
				return nil, total, "", hybridError(hcReducerNF, err.Error())
			}
			tr.groups = append(tr.groups, len(out))
			rows = make([]*hrow, len(out))
			for i, r := range out {
				r.Detach()
				rows[i] = &hrow{r: r}
			}
			total = len(rows)
		case hsArrange:
			keep := int(ts.offset + ts.limit)
			if keep == 0 {
				keep = 10
			}
			if run.h.noRows {
				rows = nil
				continue
			}
			in := make([]*search.Row, len(rows))
			ids := map[*search.Row]*hrow{}
			for i, hr := range rows {
				in[i] = hr.r
				ids[hr.r] = hr
			}
			var sorted []*search.Row
			if len(ts.keys) > 0 {
				var failed bool
				if sorted, failed = search.SortRowsTopStrict(in, ts.keys, keep); failed {
					return nil, total, "", errors.New("Error converting string") //nolint:staticcheck // RediSearch's reply text
				}
			} else {
				sorted = search.SortRowsTopByScore(in, keep)
			}
			rows = rows[:0]
			for _, r := range sorted {
				rows = append(rows, ids[r])
			}
			if ts.offset > 0 {
				from := min(int(ts.offset), len(rows))
				rows = rows[from:]
				if ts.limit > 0 {
					rows = rows[:min(len(rows), int(ts.limit))]
				}
			}
		}
	}
	if run.h.noRows {
		rows = nil
	}
	return rows, total, warning, nil
}

func (run *hybridRun) evalErr(state *search.EvalState) error {
	if err := state.Err(); err != nil {
		for _, ts := range run.steps {
			for _, k := range ts.reads {
				if k.dead && err.Error() == missingValueMsg+k.name {
					return search.CodedError("SEARCH_VALUE_NOT_FOUND ", missingValueMsg+"(null)")
				}
			}
		}
		return err
	}
	return errors.New("Generic error evaluating expression") //nolint:staticcheck // RediSearch's reply text
}

// loadRows is a tail loader: it reads the keys from each row's document
// and gives the row its sorting vector.
func (run *hybridRun) loadRows(ctx *Context, rows []*hrow, keys []*hkey) {
	if len(keys) == 0 {
		return
	}
	for _, hr := range rows {
		if hr.key == "" {
			continue
		}
		full := run.idx.Content(ctx.Store, hr.key)
		if full == nil {
			continue
		}
		src := run.idx.NewRow(full)
		for _, k := range keys {
			if k.path != "" {
				tmp := run.idx.NewRow(full)
				tmp.LoadAs(k.path, "\x00tmp")
				copyValue(hr.r, k.name, tmp, "\x00tmp")
			}
		}
		if !hr.sv {
			hr.sv = true
			run.applySortingVector(hr, src)
		}
	}
}

// applySortingVector gives a row the values of the SORTABLE keys of the
// tail's lookups, as its document's sorting vector holds them.
func (run *hybridRun) applySortingVector(hr *hrow, src *search.Row) {
	lookups := []*hlookup{run.tail}
	for _, ts := range run.steps {
		if ts.lookup != nil {
			lookups = append(lookups, ts.lookup)
		}
	}
	for _, l := range lookups {
		for _, k := range l.keys {
			if k.sv == nil || k.path != "" {
				continue
			}
			if _, ok := hr.r.Value(k.name); ok {
				continue
			}
			v, ok := src.Get(k.sv.Name)
			if !ok {
				continue
			}
			if f, ok := src.Number(k.sv.Name); ok && k.sv.Type == search.FieldNumeric {
				hr.r.SetFloat(k.name, f)
				continue
			}
			if k.sv.Sortable && !k.sv.UNF && (k.sv.Type == search.FieldText || k.sv.Type == search.FieldTag) {
				v = strings.ToLower(v)
			}
			hr.r.Set(k.name, v)
		}
	}
}

// hybridValue replies with a row value: a string, or with FORMAT EXPAND a
// number as a number.
func (run *hybridRun) hybridValue(r *search.Row, name string, resp3 bool) *resp.Value {
	switch {
	case r.IsNull(name):
		return resp.NullBulkString()
	case r.IsList(name):
		return listReply(r.ListItems(name), false)
	}
	v, _ := r.Value(name)
	if run.h.expand {
		if f, ok := r.Number(name); ok {
			if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
				return resp.IntegerValue(int64(f))
			}
			if resp3 {
				return resp.DoubleValue(fpconvDtoa(f))
			}
			return resp.BulkString(fpconvDtoa(f))
		}
	}
	return resp.BulkString(v)
}

func (run *hybridRun) reply(ctx *Context, rows []*hrow, total int, warning string, start time.Time) error {
	resp3 := ctx.Writer.IsRESP3()
	results := make([]*resp.Value, 0, len(rows))
	for _, hr := range rows {
		var fields []*resp.Value
		if hr.explain != nil {
			fields = append(fields, resp.SimpleString("score"), hr.explain(resp3))
		}
		for _, k := range run.resultKeys.keys {
			if k.hidden {
				continue
			}
			if _, ok := hr.r.Value(k.name); !ok {
				continue
			}
			fields = append(fields, resp.BulkString(k.name), run.hybridValue(hr.r, k.name, resp3))
		}
		if resp3 {
			results = append(results, resp.PairsValue(fields))
		} else {
			if fields == nil {
				fields = []*resp.Value{}
			}
			results = append(results, resp.ArrayValue(fields))
		}
	}
	warnings := []*resp.Value{}
	if warning != "" {
		warnings = append(warnings, resp.SimpleString(warning))
	}
	ms := float64(time.Since(start).Nanoseconds()) / 1e6
	execTime := resp.BulkString(fpconvDtoa(ms))
	if resp3 {
		execTime = resp.DoubleValue(fpconvDtoa(ms))
	}
	kv := []*resp.Value{
		resp.SimpleString("total_results"), resp.IntegerValue(int64(total)),
		resp.SimpleString("results"), resp.ArrayValue(results),
		resp.SimpleString("warnings"), resp.ArrayValue(warnings),
		resp.SimpleString("execution_time"), execTime,
	}
	if run.prof != nil {
		// FT.PROFILE's: under "Profile" in RESP3, after the reply's
		// fields in RESP2.
		profile := run.profile(ctx, resp3, start)
		if resp3 {
			kv = append(kv, resp.SimpleString("Profile"), profile)
		} else {
			kv = append(kv, profile)
		}
	}
	if resp3 {
		return ctx.WriteValue(resp.PairsValue(kv))
	}
	return ctx.WriteValue(resp.ArrayValue(kv))
}

// explainNode is a node of RediSearch's score explanation.
type explainNode struct {
	str      string
	children []*explainNode
}

func (n *explainNode) reply() *resp.Value {
	if len(n.children) == 0 {
		return resp.SimpleString(n.str)
	}
	out := make([]*resp.Value, len(n.children))
	for i, c := range n.children {
		out[i] = c.reply()
	}
	return resp.ArrayValue([]*resp.Value{resp.SimpleString(n.str), resp.ArrayValue(out)})
}

// explainNodeOf converts a search scorer's explanation.
func explainNodeOf(x *search.ScoreExplain) *explainNode {
	n := &explainNode{str: x.Str}
	for _, c := range x.Children {
		n.children = append(n.children, explainNodeOf(c))
	}
	return n
}

// explainScore is EXPLAINSCORE's tree for a fused document: the formula,
// the fusion, and each branch, the text scorer's own explanation nested
// under its name.
func (run *hybridRun) explainScore(m *mergedDoc, score float64) func(resp3 bool) *resp.Value {
	h := run.h
	var terms []string
	for s, label := range []string{"text", "vector"} {
		switch {
		case !m.has[s]:
			terms = append(terms, "0 ["+label+": no match]")
		case h.linear:
			w := h.alpha
			if s == 1 {
				w = h.beta
			}
			terms = append(terms, fmt.Sprintf("%.4f * %.4f", w, m.vals[s]))
		default:
			terms = append(terms, fmt.Sprintf("1 / (constant %.2f + rank %.0f)", h.constant, m.vals[s]))
		}
	}
	final := &explainNode{str: "final score: " + strings.Join(terms, " + ") + " = " + strconv.FormatFloat(score, 'g', 17, 64)}
	hybrid := &explainNode{}
	if h.linear {
		hybrid.str = fmt.Sprintf("Hybrid score (LINEAR: alpha=%.4f, beta=%.4f, window=%d)", h.alpha, h.beta, h.window)
	} else {
		hybrid.str = fmt.Sprintf("Hybrid score (RRF: window=%d, constant=%.2f)", h.window, h.constant)
	}
	final.children = []*explainNode{hybrid}
	scorer := h.scorer
	if scorer == "" {
		scorer = search.DefaultScorer()
	}
	text := &explainNode{}
	switch {
	case !m.has[0] && h.linear:
		text.str = "text contribution = <no match>"
	case !m.has[0]:
		text.str = "text rank = <no match>"
	case h.linear:
		text.str = fmt.Sprintf("text contribution = %.4f * %.4f = %.4f", h.alpha, m.vals[0], h.alpha*m.vals[0])
		text.children = []*explainNode{{str: "Text scorer: " + scorer, children: []*explainNode{{str: fmt.Sprintf("normalized text score = %.4f", m.vals[0])}}}}
	default:
		text.str = fmt.Sprintf("text rank = %.0f", m.vals[0])
		text.children = []*explainNode{{str: "Text scorer: " + scorer}}
	}
	if m.has[0] && m.textExplain != nil {
		// The scorer's own explanation, under its name.
		ts := text.children[0]
		ts.children = append(ts.children, explainNodeOf(m.textExplain))
	}
	vec := &explainNode{str: "vector branch (KNN)"}
	if h.isRange {
		vec.str = fmt.Sprintf("vector branch (RANGE: radius=%.4f)", h.radius)
		for _, p := range h.vecParams {
			if p[0] == "EPSILON" {
				vec.str = fmt.Sprintf("vector branch (RANGE: radius=%.4f, epsilon=%s)", h.radius, cString(p[1]))
			}
		}
		vec.children = append(vec.children, &explainNode{str: "matched within radius = " + strconv.FormatBool(m.has[1])})
	}
	switch {
	case !m.has[1] && h.linear:
		vec.children = append(vec.children, &explainNode{str: "vector contribution = <no match>"})
	case !m.has[1]:
		vec.children = append(vec.children, &explainNode{str: "vector rank = <no match>"})
	case h.linear:
		vec.children = append(vec.children,
			&explainNode{str: fmt.Sprintf("vector contribution = %.4f * %.4f = %.4f", h.beta, m.vals[1], h.beta*m.vals[1])},
			&explainNode{str: fmt.Sprintf("normalized vector score = %.4f", m.vals[1])})
	default:
		vec.children = append(vec.children, &explainNode{str: fmt.Sprintf("vector rank = %.0f", m.vals[1])})
	}
	hybrid.children = []*explainNode{text, vec}
	return func(resp3 bool) *resp.Value {
		v := resp.BulkString(fpconvDtoa(score))
		if resp3 {
			v = resp.DoubleValue(fpconvDtoa(score))
		}
		return resp.ArrayValue([]*resp.Value{v, final.reply()})
	}
}
