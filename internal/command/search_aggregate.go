package command

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/fpconv"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

func cmdFTAGGREGATE(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	idx, ok := searchIndexesFor(ctx).GetForQuery(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	req, err := searchRequestFor(ctx, idx, aggregateCommand)
	if err != nil {
		return ctx.WriteError(err)
	}
	query, err := search.ParseQuery(idx, ctx.ArgString(1), req.opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	for k := range req.steps {
		s := &req.steps[k]
		if strings.Contains(strings.ToLower(s.expr), "matched_terms") {
			req.opts.MatchedTerms = true
		}
	}
	found, err := req.find(ctx, idx, query)
	if err != nil {
		return ctx.WriteError(err)
	}
	agg, err := newAggregation(ctx.Store, idx, req, query, found)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ctx.profiled != nil {
		ctx.profiled.aggregation = agg
	}
	if !req.cursor.on {
		reply, _, err := agg.chunk(ctx, math.MaxInt)
		if err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteValue(reply)
	}
	manager := searchIndexesFor(ctx)
	c, err := manager.ReserveCursor(idx, req.cursor.maxIdle, agg)
	if err != nil {
		return ctx.WriteError(err)
	}
	c.Chunk = req.cursor.count
	return readCursor(ctx, manager, c, 0)
}

// aggregation is an FT.AGGREGATE: the flow of its rows, and what its reply
// needs to know of them. A cursor holds one between its reads.
type aggregation struct {
	flow
	req  *searchRequest
	idx  *search.Index
	keys *rowKeys
	docs *documentFeed
	// started is set once a reply was read.
	started bool
	// sortKey reads what WITHSORTKEYS sends, nil without a sort.
	sortKey func(r *search.Row) search.Sent
	// explains are the rows' scores explained (EXPLAINSCORE).
	explains map[*search.Row]*search.ScoreExplain
	// required are the names _REQUIRED_FIELDS gave. They are looked up
	// when there is a first row to send, and late is what that takes.
	required []string
	late     *rowReads
}

// newAggregation lays out the flow of a request's steps over the documents
// found, or fails on a step that cannot be. No row moves yet.
func newAggregation(st *store.Store, idx *search.Index, req *searchRequest, query search.Node, found foundDocuments) (*aggregation, error) {
	a := &aggregation{req: req, idx: idx, keys: newRowKeys(idx)}
	a.docs = newDocumentFeed(a, st, found)
	a.total = found.beyond
	a.required = req.requiredNames()
	pass := func(*search.Row) error { return nil }
	a.from("Index", a.docs.next)
	for _, name := range search.Yields(query) {
		a.keys.write(name)
	}
	if search.YieldsMetrics(query) {
		a.each("Metrics Applier", pass)
	}
	if req.addScores {
		a.keys.write("__score")
	}
	if req.addScores || req.withScores {
		a.each("Scorer", pass)
	}
	// WITHCOUNT reads every document before the first page, or before the
	// reply, unless something else does.
	readAll := req.depletes() && !slices.ContainsFunc(req.steps, func(s requestStep) bool { return s.countsOnly() })
	deplete := func() {
		if readAll {
			a.gather("Depleter", func(rows []*search.Row) ([]*search.Row, error) { return rows, nil })
			readAll = false
		}
	}
	filtered := false
	for i := range req.steps {
		s := &req.steps[i]
		var err error
		switch s.kind {
		case loadStep:
			err = a.addLoad(s, req.stepNames(i))
		case groupStep:
			err = a.addGroup(s)
		case arrangeStep:
			if s.countsOnly() {
				err = a.reads().sortBy(s.arrange.keys)
				a.count()
				break
			}
			sorted := s.arrange.sorted()
			switch {
			case sorted:
				err = a.addSort(s.arrange, !filtered && req.sortsByIndex(idx, query, s.arrange))
			case s.arrange.limit > 0 && req.ranksPage(query):
				a.addRanking(s.arrange)
				sorted = true
			}
			if s.arrange.offset > 0 || s.arrange.limit > 0 && !sorted {
				deplete()
				a.page(s.arrange.offset, s.arrange.limit)
			}
		case applyStep, filterStep:
			err = a.addExpr(s)
			filtered = filtered || s.kind == filterStep
		}
		if err != nil {
			return nil, err
		}
	}
	deplete()
	return a, nil
}

// countsOnly reports whether a step is a LIMIT 0 0, which lets no row by.
func (s *requestStep) countsOnly() bool {
	return s.kind == arrangeStep && s.arrange.limited && s.arrange.limit == 0
}

func (a *aggregation) reads() *rowReads { return &rowReads{keys: a.keys} }

// take puts the reads of a step before it.
func (a *aggregation) take(n *rowReads) {
	if len(n.fetch) == 0 {
		a.prepare(n.run)
		return
	}
	a.load(n.fetch, searchWorkers() > 0, func(r *search.Row) {
		for _, fn := range n.run {
			fn(r)
		}
	})
}

func (a *aggregation) addLoad(s *requestStep, later []string) error {
	if err := s.checkLoads(a.keys.grouped); err != nil {
		return err
	}
	if s.all {
		a.load(nil, searchWorkers() > 0, a.keys.loadAll(later))
		return nil
	}
	fields, run := a.keys.loads(s.loads)
	if len(fields) > 0 || a.keys.everything {
		a.load(fields, searchWorkers() > 0, run)
	} else {
		a.prepare([]func(*search.Row){run})
	}
	return nil
}

func (a *aggregation) addExpr(s *requestStep) error {
	expr, err := search.ParseExpr(s.expr)
	if err != nil {
		return err
	}
	n := a.reads()
	if err := n.readBy(expr); err != nil {
		return err
	}
	a.take(n)
	if s.kind == filterStep {
		a.filter(expr)
		return nil
	}
	a.apply(expr, s.name)
	a.keys.apply(s.name, expr)
	return nil
}

func (a *aggregation) addGroup(s *requestStep) error {
	// The reducers keep what their arguments say: the request keeps its own.
	reducers := slices.Clone(s.reducers)
	n := a.reads()
	groups, err := n.groupBy(s.props, reducers)
	if err != nil {
		return err
	}
	a.take(n)
	groupsOf := a.docs.found.groups
	a.docs.found.groups = nil
	if groupsOf == nil {
		groupsOf = search.NewGrouping(s.props, reducers)
	}
	a.digest("Grouper", func(r *search.Row) error {
		defer a.free(r)
		return groupsOf.Add(r)
	}, func() ([]*search.Row, error) {
		out, err := groupsOf.Rows()
		a.total = len(out)
		return out, err
	})
	a.keys, a.sortKey = groups, nil
	return nil
}

// addSort adds a SORTBY. One that reads an index in order counts only the
// rows it keeps.
func (a *aggregation) addSort(arr arrangement, byIndex bool) error {
	n := a.reads()
	if err := n.sortBy(arr.keys); err != nil {
		return err
	}
	a.take(n)
	keep := arr.kept()
	sorter := search.NewRowSorter(arr.keys, keep)
	a.digest("Sorter", func(r *search.Row) error {
		a.free(sorter.Add(r))
		return nil
	}, func() ([]*search.Row, error) {
		if byIndex {
			a.total = min(a.total, keep)
		}
		return sorter.Rows()
	})
	a.sortKey = a.keys.column(arr.keys[0].Field).value
	return nil
}

// addRanking adds the sort of a page of the best scores.
func (a *aggregation) addRanking(arr arrangement) {
	a.gather("Sorter", func(rows []*search.Row) ([]*search.Row, error) {
		if a.req.withScores || a.req.addScores {
			slices.SortStableFunc(rows, func(x, y *search.Row) int { return cmp.Compare(y.Score(), x.Score()) })
		}
		return rows[:min(arr.offset+arr.limit, len(rows))], nil
	})
}

// chunk replies with up to n rows and reports whether there may be more.
func (a *aggregation) chunk(ctx *Context, n int) (*resp.Value, bool, error) {
	if a.started {
		// Each read counts what it read, but for WITHCOUNT's of them all.
		a.docs.recheck(ctx.Store)
		a.gone = func(r *search.Row) bool {
			doc := r.Source()
			return doc != nil && !a.idx.Current(ctx.Store, []*search.Document{doc})[0]
		}
		if !a.req.counted {
			a.total = 0
		}
	}
	a.started = true
	rows, err := a.read(n)
	if err == nil {
		err = a.state.Err()
	}
	if err != nil {
		return nil, false, err
	}
	if len(rows) > 0 && a.late == nil {
		a.keys.settle()
		a.late = a.reads()
		for _, name := range a.required {
			if f := a.keys.schemaField(name); f != nil && f.Sortable {
				a.late.read(name, false)
			}
		}
	}
	total := a.total
	if a.req.pageTotal {
		total = a.req.totalOfPage(total)
	}
	resp3 := ctx.Writer.IsRESP3()
	order := a.keys.replyOrder()
	results := make([]*resp.Value, 0, len(rows))
	for _, r := range rows {
		for _, fn := range a.late.run {
			fn(r)
		}
		results = append(results, a.reply(r, order, resp3)...)
	}
	return expandFormat(searchReply(resp3, total, results), a.req.expand), len(rows) == n, nil
}

// foundDocuments are the documents a query found, with what it made of them
// or, when no step nor the reply reads that, alone.
type foundDocuments struct {
	hits []search.Hit
	docs []*search.Document
	// groups are those a GROUPBY made of the documents, and beyond counts
	// those a SORTBY left out, when the first step ran over columns.
	groups *search.Grouping
	beyond int
}

// find runs an FT.AGGREGATE's query, with its first step if that can run over
// columns. FT.PROFILE wants every step on its own.
func (r *searchRequest) find(ctx *Context, idx *search.Index, query search.Node) (found foundDocuments, err error) {
	if r.readsMatches(query) {
		found.hits, err = idx.Search(ctx.Store, query, r.opts)
		return found, err
	}
	if plan, ok := r.columnPlan(idx); ok && ctx.profiled == nil {
		if done, ok, err := plan.run(ctx.Store, idx, r, query); ok {
			return done, err
		}
	}
	found.docs, err = idx.Matches(ctx.Store, query, r.opts)
	return found, err
}

func (f *foundDocuments) len() int { return len(f.hits) + len(f.docs) }

func (f *foundDocuments) at(i int) search.Hit {
	if f.hits != nil {
		return f.hits[i]
	}
	return search.Hit{Doc: f.docs[i]}
}

// readsMatches reports whether an FT.AGGREGATE needs more of the documents than
// that they match: their scores, or the distances and terms they matched by.
func (r *searchRequest) readsMatches(query search.Node) bool {
	return r.addScores || r.withScores || r.opts.ExplainScore || r.opts.MatchedTerms ||
		search.YieldsMetrics(query) || len(search.Yields(query)) > 0
}

// documentFeed makes a flow's rows of the documents a query found.
type documentFeed struct {
	a     *aggregation
	st    *store.Store
	found foundDocuments
	at    int
	// content reads a document's fields the steps may want.
	content func(doc *search.Document) *search.Document
	rows    *search.RowMaker
	// current tells, once a cursor comes back, which of the next
	// documents are still as the query found them.
	recheckAt int
	current   []bool
	// done is set when a row was asked for past the last.
	done bool
}

// recheckSpan is how many documents are looked up again at a time.
const recheckSpan = 128

func newDocumentFeed(a *aggregation, st *store.Store, found foundDocuments) *documentFeed {
	f := &documentFeed{a: a, st: st, found: found, recheckAt: -1, rows: a.idx.RowMaker(found.len())}
	f.content = func(doc *search.Document) *search.Document { return a.idx.Content(f.st, doc.Key) }
	if found.len() > 0 && !a.idx.JSON {
		if names, ok := a.req.stepProperties(); ok {
			projection := a.idx.NewProjection(names, found.len())
			f.rows.Projected(projection)
			f.content = func(doc *search.Document) *search.Document { return projection.Document(f.st, doc) }
		}
	}
	if a.req.opts.ExplainScore {
		a.explains = make(map[*search.Row]*search.ScoreExplain, found.len())
	} else {
		a.release = f.rows.Free
	}
	return f
}

// recheck has the documents not read yet looked up again: those written or
// deleted since are passed over.
func (f *documentFeed) recheck(st *store.Store) {
	f.st, f.recheckAt, f.current = st, f.at, nil
}

func (f *documentFeed) stale() bool {
	if f.recheckAt < 0 {
		return false
	}
	if f.at-f.recheckAt >= len(f.current) {
		docs := make([]*search.Document, 0, recheckSpan)
		for i := f.at; i < min(f.at+recheckSpan, f.found.len()); i++ {
			docs = append(docs, f.found.at(i).Doc)
		}
		f.recheckAt, f.current = f.at, f.a.idx.Current(f.st, docs)
	}
	return !f.current[f.at-f.recheckAt]
}

func (f *documentFeed) next() (*search.Row, error) {
	for ; f.at < f.found.len(); f.at++ {
		if f.stale() {
			continue
		}
		h := f.found.at(f.at)
		doc := f.content(h.Doc)
		if doc == nil {
			continue
		}
		f.at++
		f.a.total++
		return f.a.newRow(f.rows.Row(doc), &h), nil
	}
	f.done = true
	return nil, nil
}

// newRow fills the row of a document found.
func (a *aggregation) newRow(r *search.Row, h *search.Hit) *search.Row {
	if a.req.multi {
		r.SetMulti(a.req.expand)
	}
	r.SetDocID(h.Doc.ID())
	r.SetSource(h.Doc)
	r.SetScore(h.Score)
	if a.req.opts.MatchedTerms {
		r.SetMatchedTerms(h.Terms)
	}
	for _, y := range h.Yields {
		r.Set(y[0], y[1])
	}
	if a.req.addScores {
		r.SetFloat("__score", h.Score)
	}
	if a.explains != nil {
		a.explains[r] = h.Explain
	}
	return r
}

// reply is what is sent for a row: in RESP3 one map, else the values that
// the options ask for, then the row.
func (a *aggregation) reply(r *search.Row, order []string, resp3 bool) []*resp.Value {
	var out []*resp.Value
	add := func(name string, v *resp.Value) {
		if resp3 {
			out = append(out, resp.SimpleString(name))
		}
		out = append(out, v)
	}
	if a.req.withScores {
		score := resp.DoubleValue(fpconv.D2string(r.Score()))
		if a.explains != nil {
			why := resp.NullBulkString()
			if e := a.explains[r]; e != nil {
				why = explainNodeOf(e).reply()
			}
			score = resp.ArrayValue([]*resp.Value{score, why})
		}
		add("score", score)
	}
	if a.req.withPayloads {
		add("payload", resp.NullBulkString())
	}
	if a.req.withSortKeys {
		var key search.Sent
		if a.sortKey != nil {
			key = a.sortKey(r)
		}
		add("sortkey", sentReply(key))
	}
	if len(a.required) > 0 {
		var pairs []*resp.Value
		for _, name := range a.required {
			v := sentReply(a.keys.column(name).required(r))
			if resp3 {
				pairs = append(pairs, resp.BulkString(name), v)
			} else {
				out = append(out, v)
			}
		}
		if resp3 {
			add("required_fields", resp.PairsValue(pairs))
		}
	}
	if !a.req.noContent {
		fields := aggregateRowReply(r, a.req.expand, order)
		if resp3 {
			add("extra_attributes", resp.PairsValue(fields))
		} else {
			add("", resp.ArrayValue(fields))
		}
	}
	if !resp3 {
		return out
	}
	add("values", resp.ArrayValue([]*resp.Value{}))
	return []*resp.Value{resp.PairsValue(out)}
}

// sortsByIndex reports whether a request whose total is its page's sorts by
// reading a number's index in order, only as far as the page needs. Redis
// does so before a FILTER too and loses the rows after those it drops;
// here such a request reads them all.
func (r *searchRequest) sortsByIndex(idx *search.Index, query search.Node, a arrangement) bool {
	if !r.pageTotal || len(a.keys) != 1 || search.IsNumericRange(query) {
		return false
	}
	f := idx.Field(a.keys[0].Field)
	return f != nil && f.Type == search.FieldNumeric
}

// ranksPage reports whether a page without a SORTBY is of the best scores:
// it is when the total is the page's and the query has terms to score.
func (r *searchRequest) ranksPage(query search.Node) bool {
	return r.pageTotal && search.QueryNeedsScore(query)
}

// checkLoads checks a LOAD as the steps are built.
func (s *requestStep) checkLoads(grouped bool) error {
	if grouped {
		return search.CodedError("SEARCH_QUERY_BAD ", "LOAD cannot be applied after projectors or reducers")
	}
	for _, l := range s.loads {
		if l[1] != l[0] && strings.EqualFold(l[1], "AS") {
			return argsError("Alias for LOAD cannot be `AS`")
		}
	}
	return nil
}

// listReply is a list value's reply, its items lists in turn.
func listReply(items []search.ListItem, expand bool) *resp.Value {
	list := make([]*resp.Value, 0, len(items))
	for _, item := range items {
		switch {
		case item.List:
			list = append(list, listReply(item.Items, expand))
		case item.Null:
			list = append(list, resp.NullBulkString())
		case item.Num && expand:
			list = append(list, expandNumber(item.F))
		default:
			list = append(list, resp.BulkString(item.Value))
		}
	}
	return resp.ArrayValue(list)
}

// aggregateRowReply is a row's fields in the order of the pipeline's
// lookup keys, then the fields LOAD * read.
func aggregateRowReply(r *search.Row, expand bool, order []string) []*resp.Value {
	fields := make([]*resp.Value, 0, 2*r.Len())
	names := make([]string, 0, r.Len())
	listed := make(map[string]bool, len(order))
	for _, name := range order {
		if _, ok := r.Value(name); ok {
			names = append(names, name)
			listed[name] = true
		}
	}
	for name := range r.Names() {
		if !listed[name] {
			names = append(names, name)
		}
	}
	for _, name := range names {
		v, _ := r.Value(name)
		ms, expanded := r.Expanded(name)
		switch {
		case expanded:
			fields = append(fields, resp.BulkString(name), expandJSONMatches(ms))
		case r.IsNull(name):
			fields = append(fields, resp.BulkString(name), resp.NullBulkString())
		case r.IsList(name):
			fields = append(fields, resp.BulkString(name), listReply(r.ListItems(name), expand))
		default:
			if f, ok := r.PlainNumber(name); ok && expand {
				fields = append(fields, resp.BulkString(name), expandNumber(f))
				continue
			}
			fields = append(fields, resp.BulkString(name), resp.BulkString(v))
		}
	}
	return fields
}

// searchWorkers is search-workers (WORKERS), 16 by default as in Redis 8.12.
func searchWorkers() int {
	v, _ := search.ConfigValue("WORKERS")
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}
