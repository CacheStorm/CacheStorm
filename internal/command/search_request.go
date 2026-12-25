package command

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/search"
)

// searchRequest is what an FT.SEARCH, FT.AGGREGATE or FT.EXPLAIN asks for.
// Its arguments are read once, into the options below and the steps the
// results go through.
type searchRequest struct {
	// searching is set for a search, whose reply is documents, not rows.
	searching                           bool
	noContent, withScores, withSortKeys bool
	withPayloads, addScores             bool
	opts                                search.QueryOptions
	// language and scorer are the names given, nil without one; the index
	// checks refuse those there are not.
	language, scorer *string
	filters          []fieldFilter
	inKeys           map[string]bool
	returns          [][2]string
	returnSet        bool
	// hl holds HIGHLIGHT's and SUMMARIZE's settings, once one was given.
	hl          fieldList
	highlighted bool
	// multi replies a JSON document's values as dialect 3 does, expand
	// as FORMAT EXPAND does (RESP3 values).
	multi, expand bool
	// pageTotal is set when the total need not count every match:
	// WITHOUTCOUNT, or dialect 4 without WITHCOUNT (counted).
	pageTotal, counted bool
	// required are the names _REQUIRED_FIELDS gave: a row sends their
	// values before its fields, as a shard does to its coordinator.
	required []string
	cursor   cursorSettings
	steps    []requestStep
	// sortBy, offset and limit are FT.SEARCH's one sort and page, which
	// its arrange step stands for.
	sortBy            string
	sortSet, sortDesc bool
	offset, limit     int

	// pipe is what the search's APPLY, LOAD and FILTER steps left, and
	// stepKeys the keys they made.
	pipe     *searchPipe
	stepKeys *rowKeys
	// sortKeyField is the schema field of the sorter's key, when the
	// steps' sorter found one (sortKeySet).
	sortKeyField *search.Field
	sortKeySet   bool
}

type stepKind int

const (
	loadStep stepKind = iota
	applyStep
	filterStep
	groupStep
	// arrangeStep sorts and pages the rows. The SORTBYs and LIMITs up to
	// the next GROUPBY are one step, where the first of them stands.
	arrangeStep
)

// requestStep is a step the results go through, in the order given.
type requestStep struct {
	kind stepKind
	// all is LOAD *; loads are a LOAD's fields otherwise, each a source
	// and the name it is loaded as.
	all   bool
	loads [][2]string
	// expr is an APPLY's or FILTER's expression, name what APPLY writes.
	expr, name string
	// props are a GROUPBY's properties, with their '@'.
	props    []string
	reducers []search.Reducer
	arrange  arrangement
}

// arrangement is an arrange step's sort and page. A sort without a LIMIT
// or MAX keeps 10 rows.
type arrangement struct {
	keys          []search.SortKey
	offset, limit int
	// limited is set by a LIMIT, which pages the rows; MAX only bounds a
	// sort.
	limited bool
	// settled is set once no other SORTBY may follow.
	settled bool
}

func (a *arrangement) sorted() bool { return len(a.keys) > 0 }

// fieldFilter is a FILTER or GEOFILTER option.
type fieldFilter struct {
	field            string
	node             search.Node
	geo              bool
	lon, lat, radius float64
	// empty marks a value left empty, which is 0 to dialect 1 only.
	empty bool
}

type cursorSettings struct {
	on      bool
	count   int
	maxIdle time.Duration
}

// requestKind is the command whose arguments are read. FT.EXPLAIN takes
// those of either of the others: it is read as an aggregation until a
// HIGHLIGHT or SUMMARIZE makes it a search.
type requestKind int

const (
	searchCommand requestKind = iota
	aggregateCommand
	explainCommand
)

func argsError(text string) error { return search.CodedError("SEARCH_PARSE_ARGS ", text) }

func badArgs(name string, wrong search.ArgError) error {
	return argsError("Bad arguments for " + cString(name) + ": " + string(wrong))
}

// requestReader reads a request's arguments, a clause at a time.
type requestReader struct {
	*search.Arguments
	*searchRequest
	kind requestKind
	// returned are the arguments of the last RETURN.
	returned []string
	// arranging is the index of the arrange step SORTBY and LIMIT set, or
	// -1.
	arranging int
	// countOnly is set by a LIMIT 0 0 anywhere: the results are counted,
	// never sorted or sent.
	countOnly bool
	paramsSet bool
}

// readSearchRequest reads the arguments after the index name and the
// query.
func readSearchRequest(ctx *Context, kind requestKind) (*searchRequest, error) {
	args := make([]string, 0, ctx.ArgCount())
	for i := 2; i < ctx.ArgCount(); i++ {
		args = append(args, ctx.ArgString(i))
	}
	r := &requestReader{
		Arguments:     search.NewArguments(args),
		searchRequest: &searchRequest{limit: 10, opts: search.QueryOptions{Params: map[string]string{}}, searching: kind == searchCommand},
		kind:          kind,
		arranging:     -1,
	}
	// The query's own options come first, then the steps; the options that
	// commonOption reads stand among either.
	if err := r.readClauses(r.queryOption, r.commonOption); err != nil {
		return nil, err
	}
	if err := r.checkOptions(); err != nil {
		return nil, err
	}
	if err := r.readClauses(r.step, r.commonOption); err != nil {
		return nil, err
	}
	if r.Left() > 0 {
		return nil, search.CodedError("SEARCH_ARG_UNRECOGNIZED ",
			"Unknown argument `"+cString(r.Peek())+"` at position "+strconv.Itoa(r.At()+3)+" for <main>")
	}
	return r.finish(), nil
}

// readClauses reads what the readers know, up to the first argument none
// does.
func (r *requestReader) readClauses(readers ...func() (bool, error)) error {
	for r.Left() > 0 {
		read := false
		for _, reader := range readers {
			var err error
			if read, err = reader(); err != nil {
				return err
			}
			if read {
				break
			}
		}
		if !read {
			return nil
		}
	}
	return nil
}

// checkOptions checks the query's options against each other.
func (r *requestReader) checkOptions() error {
	for _, f := range r.filters {
		if f.empty && r.dialect() > 1 {
			return argsError("Numeric/Geo filter value/s cannot be empty")
		}
	}
	// A later DIALECT 4 no longer changes what the total counts.
	r.pageTotal = r.pageTotal || !r.counted && r.dialect() >= 4
	switch {
	case r.opts.ExplainScore && !r.withScores:
		return argsError("EXPLAINSCORE must be accompanied with WITHSCORES")
	case r.addScores && r.searching:
		return argsError("ADDSCORES is not supported on FT.SEARCH")
	case !r.returnSet:
		return nil
	case r.kind == explainCommand:
		// The steps after a RETURN are those of a search.
		r.searching = true
	case r.kind == aggregateCommand:
		return argsError("RETURN is not supported on FT.AGGREGATE")
	}
	var err error
	r.returns, err = readNames(r.returned, "RETURN")
	return err
}

// finish works out what only the whole request tells.
func (r *requestReader) finish() *searchRequest {
	req := r.searchRequest
	req.multi = req.dialect() >= 3 || req.expand
	for i := range req.steps {
		if s := &req.steps[i]; s.kind == arrangeStep {
			if r.countOnly {
				s.arrange = arrangement{limited: true}
			}
			if r.searching {
				req.offset = s.arrange.offset
				if s.arrange.limited {
					req.limit = s.arrange.limit
				}
			}
		}
	}
	return req
}

// depletes reports whether WITHCOUNT makes the request read every row
// before it pages or sends the first; a SORTBY or GROUPBY does so anyway.
func (r *searchRequest) depletes() bool {
	return r.counted && !slices.ContainsFunc(r.steps, func(s requestStep) bool { return s.kind == groupStep || s.arrange.sorted() })
}

// totalOfPage is the total of a request that need not count every match:
// that of its page, 10 rows without a LIMIT.
func (r *searchRequest) totalOfPage(total int) int {
	offset, limit := 0, 10
	for k := range r.steps {
		s := &r.steps[k]
		switch {
		case s.kind == groupStep:
			offset, limit = 0, 10
		case s.arrange.limited:
			offset, limit = s.arrange.offset, s.arrange.limit
		}
	}
	return min(max(total-offset, 0), limit)
}

// dialect is the dialect the query is read in.
func (r *searchRequest) dialect() int {
	if r.opts.Dialect == 0 {
		return search.DefaultDialect()
	}
	return r.opts.Dialect
}

// flag is what an option of one word sets.
func (r *requestReader) flag(word string) *bool {
	switch word {
	case "NOCONTENT":
		return &r.noContent
	case "WITHSCORES":
		return &r.withScores
	case "WITHPAYLOADS":
		return &r.withPayloads
	case "WITHSORTKEYS":
		return &r.withSortKeys
	case "VERBATIM":
		return &r.opts.Verbatim
	case "NOSTOPWORDS":
		return &r.opts.NoStopwords
	case "INORDER":
		return &r.opts.InOrder
	case "EXPLAINSCORE":
		return &r.opts.ExplainScore
	case "ADDSCORES":
		return &r.addScores
	}
	return nil
}

// queryOption reads an option of the query itself. FT.AGGREGATE has no
// GEOFILTER, and its FILTER is a step.
func (r *requestReader) queryOption() (bool, error) {
	if r.searching {
		switch {
		case r.Accept("FILTER"):
			return true, r.numericFilter()
		case r.Accept("GEOFILTER"):
			return true, r.geoFilter()
		}
	}
	word := strings.ToUpper(r.Peek())
	text := func(set func(string)) (bool, error) {
		r.Take(1)
		s, wrong := r.Text()
		if wrong != "" {
			return true, badArgs(word, wrong)
		}
		set(s)
		return true, nil
	}
	list := func(set func([]string)) (bool, error) {
		r.Take(1)
		names, wrong := r.List()
		if wrong != "" {
			return true, badArgs(word, wrong)
		}
		set(names)
		return true, nil
	}
	if flag := r.flag(word); flag != nil {
		r.Take(1)
		*flag = true
		return true, nil
	}
	switch word {
	case "LANGUAGE":
		return text(func(s string) { s = cString(s); r.language = &s })
	case "SCORER":
		return text(func(s string) { s = cString(s); r.scorer = &s })
	case "EXPANDER":
		return text(func(s string) { s = cString(s); r.extra().Expander = &s })
	case "PAYLOAD":
		return text(func(s string) { s = cString(s); r.extra().Payload = &s })
	case "SLOP":
		r.Take(1)
		n, wrong := r.Truncated(math.MinInt32, math.MaxInt32)
		if wrong != "" {
			return true, badArgs(word, wrong)
		}
		// A negative slop is no slop.
		r.opts.Slop, r.opts.HasSlop = int(n), n >= 0
		return true, nil
	case "INFIELDS":
		return list(func(names []string) { r.opts.InFields = names })
	case "INKEYS":
		return list(func(keys []string) {
			r.opts.InKeys, r.inKeys = append([]string{}, keys...), make(map[string]bool, len(keys))
			for _, k := range keys {
				r.inKeys[k] = true
			}
		})
	case "RETURN":
		return list(func(fields []string) { r.returnSet, r.returned = true, fields })
	}
	switch {
	case r.Accept("WITHCOUNT"):
		r.counted, r.pageTotal = true, false
		return true, nil
	case r.Accept("WITHOUTCOUNT"):
		r.counted, r.pageTotal = false, true
		return true, nil
	}
	for _, clause := range []string{"HIGHLIGHT", "SUMMARIZE"} {
		if !r.Accept(clause) {
			continue
		}
		if r.kind == aggregateCommand {
			return true, argsError(clause + " is not supported on FT.AGGREGATE")
		}
		r.searching, r.highlighted = true, true
		return true, r.hl.readClause(r.Arguments, clause == "HIGHLIGHT")
	}
	return false, nil
}

// readNames reads the fields a RETURN or LOAD lists, each with AS and
// another name if it wants one.
func readNames(fields []string, clause string) ([][2]string, error) {
	var out [][2]string
	for args := search.NewArguments(fields); args.Left() > 0; {
		s, _ := args.Text()
		name := cString(s)
		if clause == "LOAD" {
			name = strings.TrimPrefix(name, "@")
		}
		as := name
		if args.Accept("AS") {
			s, wrong := args.Text()
			if wrong != "" {
				return nil, argsError(clause + " path AS name - must be accompanied with NAME")
			}
			if as = cString(s); clause == "RETURN" && strings.EqualFold(as, "AS") {
				return nil, argsError("Alias for RETURN cannot be `AS`")
			}
		}
		out = append(out, [2]string{name, as})
	}
	return out, nil
}

func (r *requestReader) numericFilter() error {
	args, wrong := r.Take(3)
	if wrong != "" {
		return argsError("FILTER requires 3 arguments")
	}
	low, lowIn, ok := filterBound(args[1], false)
	if !ok {
		return argsError("Bad lower range: " + strings.TrimPrefix(cString(args[1]), "("))
	}
	high, highIn, ok := filterBound(args[2], true)
	if !ok {
		return argsError("Bad upper range: " + strings.TrimPrefix(cString(args[2]), "("))
	}
	field := cString(args[0])
	r.filters = append(r.filters, fieldFilter{
		field: field,
		node:  search.NumericFilter(field, low, high, lowIn, highIn),
		empty: args[1] == "" || args[2] == "",
	})
	return nil
}

// filterBound reads a FILTER's bound, which '(' before it leaves out. Only
// the low one may be -inf, and only the high one inf.
func filterBound(s string, high bool) (value float64, included, ok bool) {
	s, open := strings.CutPrefix(cString(s), "(")
	switch strings.ToLower(s) {
	case "-inf":
		return math.Inf(-1), !open, !high
	case "inf", "+inf":
		return math.Inf(1), !open, high
	}
	value, ok = search.FastFloatWhole(s)
	return value, !open, ok && !math.IsInf(value, 0)
}

func (r *requestReader) geoFilter() error {
	args, wrong := r.Take(5)
	if wrong != "" {
		return argsError("GEOFILTER requires 5 arguments")
	}
	f := fieldFilter{field: cString(args[0]), geo: true}
	for i, into := range []*float64{&f.lon, &f.lat, &f.radius} {
		s := args[i+1]
		if s == "" {
			f.empty = true
			continue
		}
		v, ok := search.ParseNumber(s)
		if !ok {
			return badArgs([]string{"<lon>", "<lat>", "<radius>"}[i], search.ArgType)
		}
		*into = v
	}
	unit := cString(args[4])
	node, err := search.GeoFilter(f.field, f.lon, f.lat, f.radius, unit)
	if err != nil {
		return argsError("Unknown distance unit " + unit)
	}
	f.node = node
	r.filters = append(r.filters, f)
	return nil
}

// commonOption reads an option that may stand anywhere, among the steps
// too.
func (r *requestReader) commonOption() (bool, error) {
	atLeastOne := func(high int64) (int64, bool) {
		n, wrong := r.Integer(1, math.MaxInt64)
		return n, wrong == "" && n <= high
	}
	switch {
	case r.Accept("LIMIT"):
		return true, r.readLimit()
	case r.Accept("SORTBY"):
		if r.searching {
			return true, r.searchSort()
		}
		return true, r.sort()
	case r.Accept("PARAMS"):
		return true, r.readParams()
	case r.Accept("TIMEOUT"):
		if r.Left() == 0 {
			return true, argsError("Need argument for TIMEOUT")
		}
		if _, wrong := r.Integer(0, math.MaxInt64); wrong != "" {
			return true, argsError("TIMEOUT requires a non negative integer")
		}
	case r.Accept("DIALECT"):
		if r.Left() == 0 {
			return true, argsError("Need an argument for DIALECT")
		}
		n, ok := atLeastOne(4)
		if !ok {
			return true, argsError("DIALECT requires a non negative integer >=1 and <= 4")
		}
		if r.expand && n < 3 {
			return true, search.CodedError("SEARCH_LIMIT_OVER ", "EXPAND format requires dialect 3 or greater")
		}
		r.opts.Dialect = int(n)
	case r.Accept("BM25STD_TANH_FACTOR"):
		if r.Left() == 0 {
			return true, argsError("Need an argument for BM25STD_TANH_FACTOR")
		}
		if _, ok := atLeastOne(math.MaxInt64); !ok {
			return true, argsError("BM25STD_TANH_FACTOR must be between 1 and 10000 inclusive")
		}
	case r.Accept("FORMAT"):
		s, wrong := r.Text()
		if wrong != "" {
			return true, search.CodedError("SEARCH_VALUE_BAD ", "Need an argument for FORMAT")
		}
		switch format := cString(s); strings.ToUpper(format) {
		case "EXPAND", "STRING":
			r.expand = strings.EqualFold(format, "EXPAND")
		default:
			return true, argsError("FORMAT " + format + " is not supported")
		}
	case r.Accept("WITHCURSOR"):
		return true, r.readCursor()
	case r.Accept("_REQUIRED_FIELDS"):
		names, wrong := r.List()
		if wrong != "" {
			return true, badArgs("_REQUIRED_FIELDS", wrong)
		}
		r.required = names
	case r.Accept("_INDEX_PREFIXES"):
		// A coordinator's: the prefixes of its index.
		r.List()
	case r.Accept("_NUM_SSTRING"), r.Accept("WITHRAWIDS"):
	default:
		return false, nil
	}
	return true, nil
}

func (r *requestReader) readParams() error {
	pairs, wrong := r.List()
	if wrong != "" {
		return badArgs("PARAMS", wrong)
	}
	fail := func(text string) error { return search.CodedError("SEARCH_ADD_ARGS ", text) }
	if r.paramsSet {
		return fail("Multiple PARAMS are not allowed. Parameters can be defined only once")
	}
	if len(pairs) == 0 || len(pairs)%2 != 0 {
		return fail("Parameters must be specified in PARAM VALUE pairs")
	}
	for i := 0; i < len(pairs); i += 2 {
		if _, again := r.opts.Params[pairs[i]]; again {
			return fail("Duplicate parameter `" + cString(pairs[i]) + "`")
		}
		r.opts.Params[pairs[i]] = pairs[i+1]
	}
	r.paramsSet = true
	return nil
}

// readCursor reads WITHCURSOR's COUNT and MAXIDLE.
func (r *requestReader) readCursor() error {
	c := cursorSettings{on: true, count: search.CursorReadSize, maxIdle: search.CursorMaxIdle()}
	for {
		word := strings.ToUpper(r.Peek())
		if word != "COUNT" && word != "MAXIDLE" {
			r.cursor = c
			return nil
		}
		r.Take(1)
		n, wrong := r.Integer(1, math.MaxUint32)
		switch {
		case wrong != "":
			return badArgs(word, wrong)
		case word == "COUNT":
			c.count = int(min(n, math.MaxInt32))
		default:
			c.maxIdle = min(time.Duration(n)*time.Millisecond, search.CursorMaxIdle())
		}
	}
}

// arrangement is the arrange step that SORTBY and LIMIT set, added here if the
// steps since the last GROUPBY have none.
func (r *requestReader) arrangement() *arrangement {
	if r.arranging < 0 {
		r.arranging = len(r.steps)
		r.steps = append(r.steps, requestStep{kind: arrangeStep})
	}
	return &r.steps[r.arranging].arrange
}

func (r *requestReader) readLimit() error {
	if r.Left() < 2 {
		return argsError("LIMIT requires two arguments")
	}
	offset, wrong := r.Integer(0, math.MaxInt64)
	var count int64
	if wrong == "" {
		count, wrong = r.Integer(0, math.MaxInt64)
	}
	if wrong != "" {
		return argsError("LIMIT needs two numeric arguments")
	}
	over := func(text string, args ...any) error {
		return search.CodedError("SEARCH_LIMIT_OVER ", fmt.Sprintf(text, args...))
	}
	// Without a maximum configured, it is 2^31.
	bound := func(configured int64) int64 {
		if configured < 0 {
			return 1 << 31
		}
		return configured
	}
	most, furthest := bound(search.MaxAggregateResults()), bound(search.MaxSearchResults())
	if r.searching {
		most = furthest
	}
	switch {
	case count == 0 && offset != 0:
		return over("The `offset` of the LIMIT must be 0 when `num` is 0")
	case count > most:
		return over("LIMIT exceeds maximum of %d", most)
	case offset > furthest:
		return over("OFFSET exceeds maximum of %d", furthest)
	}
	r.countOnly = r.countOnly || count == 0
	a := r.arrangement()
	a.limited, a.offset, a.limit = true, int(min(offset, math.MaxInt32)), int(min(count, math.MaxInt32))
	return nil
}

// searchSort reads FT.SEARCH's SORTBY: one property, named without '@',
// and its order.
func (r *requestReader) searchSort() error {
	a := r.arrangement()
	if a.sorted() || a.settled {
		return argsError("Multiple SORTBY steps are not allowed")
	}
	name, wrong := r.Text()
	if wrong != "" {
		return argsError("Bad SORTBY arguments")
	}
	desc := !r.Accept("ASC") && r.Accept("DESC")
	if r.Accept("MAX") {
		return argsError("SORTBY MAX is not supported by FT.SEARCH")
	}
	a.keys, a.settled = []search.SortKey{{Field: cString(name), Desc: desc}}, true
	r.sortBy, r.sortSet, r.sortDesc = a.keys[0].Field, true, desc
	return nil
}

// mostSortKeys is how many properties a SORTBY may name.
const mostSortKeys = 8

// sort reads FT.AGGREGATE's SORTBY: a counted list of properties, each
// with its order, and MAX.
func (r *requestReader) sort() error {
	if r.arranging >= 0 && r.arrangement().settled {
		return argsError("Multiple SORTBY steps are not allowed. Sort multiple fields in a single step")
	}
	list, wrong := r.List()
	if wrong != "" {
		return badArgs("SORTBY", wrong)
	}
	var keys []search.SortKey
	for _, s := range list {
		s = cString(s)
		name, property := strings.CutPrefix(s, "@")
		desc := strings.EqualFold(s, "DESC")
		switch {
		case property && len(keys) == mostSortKeys:
			return search.CodedError("SEARCH_LIMIT_OVER ", fmt.Sprintf("Cannot sort by more than %d fields", mostSortKeys))
		case property:
			keys = append(keys, search.SortKey{Field: name})
		case !desc && !strings.EqualFold(s, "ASC"):
			return argsError("MISSING ASC or DESC after sort field (" + s + ")")
		case len(keys) > 0:
			keys[len(keys)-1].Desc = desc
		}
	}
	most, bounded := int64(0), r.Accept("MAX")
	if bounded {
		if most, wrong = r.Count(); wrong != "" {
			return badArgs("MAX", search.ArgType)
		}
	}
	if len(keys) == 0 && !bounded && r.arranging < 0 {
		// A SORTBY 0 on its own is no step.
		return nil
	}
	a := r.arrangement()
	a.keys, a.settled = keys, true
	if bounded {
		a.limit = int(min(most, math.MaxInt32))
	}
	return nil
}

// step reads a LOAD, APPLY, FILTER or GROUPBY.
func (r *requestReader) step() (bool, error) {
	var s requestStep
	var err error
	switch {
	case r.Accept("LOAD"):
		s, err = r.load()
	case r.Accept("APPLY"):
		s, err = r.expression(applyStep)
	case r.Accept("FILTER"):
		s, err = r.expression(filterStep)
	case r.Accept("GROUPBY"):
		s, err = r.group()
		r.arranging = -1
	default:
		return false, nil
	}
	r.steps = append(r.steps, s)
	return true, err
}

func (r *requestReader) load() (requestStep, error) {
	if r.Accept("*") {
		return requestStep{kind: loadStep, all: true}, nil
	}
	fields, wrong := r.List()
	if wrong == search.ArgType {
		return requestStep{}, argsError("Bad arguments for LOAD: Expected number of fields or `*`")
	}
	if wrong != "" {
		return requestStep{}, badArgs("LOAD", wrong)
	}
	loads, err := readNames(fields, "LOAD")
	return requestStep{kind: loadStep, loads: loads}, err
}

func (r *requestReader) expression(kind stepKind) (requestStep, error) {
	s, wrong := r.Text()
	if wrong != "" {
		return requestStep{}, badArgs("APPLY/FILTER", wrong)
	}
	step := requestStep{kind: kind, expr: s}
	if kind == applyStep {
		// Without AS the value is named after its expression.
		step.name = cString(s)
		if r.Accept("AS") {
			if s, wrong = r.Text(); wrong != "" {
				return requestStep{}, argsError("AS needs argument")
			}
			step.name = cString(s)
		}
	}
	return step, nil
}

func (r *requestReader) group() (requestStep, error) {
	step := requestStep{kind: groupStep}
	if r.searching || r.returnSet {
		return step, search.CodedError("SEARCH_QUERY_BAD ", "option `GROUPBY` is mutually exclusive with simple (i.e. search) options")
	}
	props, wrong := r.List()
	if wrong != "" {
		return step, badArgs("GROUPBY", wrong)
	}
	for _, p := range props {
		p = cString(p)
		if !strings.HasPrefix(p, "@") {
			return step, argsError("Bad arguments for GROUPBY: Unknown property `" + p + "`. Did you mean `@" + p + "`?")
		}
		step.props = append(step.props, p)
	}
	for r.Accept("REDUCE") {
		fn, wrong := r.Text()
		if wrong != "" {
			return step, badArgs("REDUCE", "SUCCESS") // Redis' own words
		}
		red := search.Reducer{Fn: cString(fn)}
		if red.Args, wrong = r.List(); wrong != "" {
			return step, badArgs(red.Fn, wrong)
		}
		if r.Accept("AS") {
			as, wrong := r.Text()
			if wrong != "" {
				return step, badArgs("AS", wrong)
			}
			red.As, red.AsSet = cString(as), true
		}
		step.reducers = append(step.reducers, red)
	}
	return step, nil
}
