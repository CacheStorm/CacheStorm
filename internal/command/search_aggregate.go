package command

import (
	"errors"
	"math"
	"slices"
	"sort"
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
	found, err := idx.Search(ctx.Store, query, req.opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !search.NearestFirst(query) {
		sort.Slice(found, func(i, j int) bool { return found[i].Doc.Before(found[j].Doc) })
	}
	// An error in any step wins over what the steps before it do to rows:
	// they run without rows first.
	if err := req.checkSteps(ctx.Store, idx, query); err != nil {
		return ctx.WriteError(err)
	}
	agg, err := runAggregate(ctx.Store, idx, req, query, found, ctx.aggTrace)
	if err != nil {
		return ctx.WriteError(err)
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

// checkSteps checks what the steps read and write, without rows.
func (r *searchRequest) checkSteps(st *store.Store, idx *search.Index, query search.Node) error {
	var err error
	switch {
	case !r.searching:
		_, err = runAggregate(st, idx, r, query, nil, nil)
	case r.hasSteps():
		_, err = buildSearchSteps(idx, r, query, nil)
	default:
		err = r.checkSortKey(idx, query)
	}
	if err == nil && r.searching {
		err = r.checkReply(idx)
	}
	return err
}

// runAggregate runs the documents found through the request's steps.
func runAggregate(st *store.Store, idx *search.Index, req *searchRequest, query search.Node, found []search.Hit, trace *aggregateTrace) (*aggregation, error) {
	// A row's DocID is how many documents the query had read when it came:
	// the reply's total counts the documents read before the first row it
	// sends, unless a GROUPBY or SORTBY read them all first.
	rows := make([]*search.Row, 0, len(found))
	content := func(doc *search.Document) *search.Document { return idx.Content(st, doc.Key) }
	if len(found) > 0 && !idx.JSON {
		if names, ok := req.stepProperties(); ok {
			projection := idx.NewProjection(names, len(found))
			content = func(doc *search.Document) *search.Document { return projection.Document(st, doc) }
		}
	}
	var explains map[*search.Row]*search.ScoreExplain
	if req.opts.ExplainScore {
		explains = make(map[*search.Row]*search.ScoreExplain, len(found))
	}
	newRow := idx.RowMaker(len(found))
	for i, h := range found {
		d := content(h.Doc)
		if d == nil {
			continue
		}
		r := newRow(d)
		if req.multi {
			r.SetMulti(req.expand)
		}
		r.SetDocID(int64(i + 1))
		r.SetScore(h.Score)
		if req.opts.MatchedTerms {
			r.SetMatchedTerms(h.Terms)
		}
		for _, y := range h.Yields {
			r.Set(y[0], y[1])
		}
		if req.addScores {
			r.SetFloat("__score", h.Score)
		}
		if explains != nil {
			explains[r] = h.Explain
		}
		rows = append(rows, r)
		r.SetSource(h.Doc)
	}
	if trace != nil {
		trace.matched = len(rows)
	}
	pipeline := newPipelineKeys(idx)
	for _, y := range search.Yields(query) {
		pipeline.write(y)
	}
	if req.addScores {
		pipeline.write("__score")
	}
	grouped, sorted, groups := false, false, 0
	// sortKey reads the key of the last SORTBY, when no GROUPBY follows it.
	var sortKey func(*search.Row) search.ReplyKey
	// countOnly marks a page of no rows: no step after it runs.
	countOnly := false
	offset, limit := 0, -1
	// heap is how many rows a SORTBY that read a number's index in order
	// asked it for, or -1.
	heap := -1
	// readCap is how many documents the query read before a LIMIT
	// that pages rows mid-pipeline filled its page, or -1.
	readCap := -1
	// failed holds the rows an APPLY or FILTER could not evaluate. The
	// rows stream through the steps, so an error stops the reply where
	// the row comes, unless a GROUPBY or SORTBY needs every row first.
	failed := make(map[*search.Row]error)
	// The evaluator keeps its first error from row to row; a query
	// replies with it when it is set once the first row comes out, or
	// once a GROUPBY or SORTBY has read every row. statusAt holds the
	// error set after each row's last evaluation.
	state := &search.EvalState{}
	statusAt := make(map[*search.Row]error)
	// rowErr holds the error each row's own evaluation set: the status is
	// cleared after each cursor read, which then replies with an error a
	// row it read set.
	rowErr := make(map[*search.Row]rowStatus)
	var lastRow *search.Row
	lastHits, lastClears := 0, 0
	settle := func() {
		if lastRow == nil {
			return
		}
		hits := state.Hits()
		clears, atClear := state.Clears()
		st := rowStatus{cleared: clears > lastClears}
		if st.cleared && hits > atClear || !st.cleared && hits > lastHits {
			st.err = state.LastErr()
		}
		// A row the steps after a GROUPBY or SORTBY ran on is read
		// with the page it is on; one before them, with the first.
		st.afterArrange = grouped || sorted
		if st.cleared || st.err != nil {
			rowErr[lastRow] = st
		}
		lastRow = nil
	}
	// failedAfter are the failed rows the steps after a GROUPBY or
	// SORTBY failed on: a cursor reads them with their page.
	failedAfter := make(map[*search.Row]bool)
	// dropped are the rows a FILTER dropped.
	dropped := make(map[*search.Row]bool)
	evalFailed := func(r *search.Row) {
		err := state.Err()
		if err == nil {
			err = errors.New("Generic error evaluating expression") //nolint:staticcheck // Redis' reply text
		}
		failed[r] = err
		if grouped || sorted {
			failedAfter[r] = true
		}
	}
	barrier := func() error {
		for _, r := range rows {
			if err, ok := failed[r]; ok {
				return err
			}
		}
		if err := state.Err(); err != nil {
			return err
		}
		clear(statusAt)
		return nil
	}
	// streamed is the end of the last run of APPLY, FILTER and LOAD steps:
	// the loop only stops at the page among them. pageDropped are rows a
	// FILTER after that page dropped.
	streamed := 0
	pageDropped := make(map[*search.Row]bool)
	// dropsAt are, by row that passed its steps, the rows the FILTERs
	// had dropped by then; arrangeDrops those dropped before the last
	// GROUPBY (none, as the groups count) or SORTBY.
	dropsAt := make(map[*search.Row]int)
	arrangeDrops := 0
	// pager is the last page an arrange step cut with steps after it:
	// the rows that reached it, and its offset and limit.
	var pager struct {
		rows          []*search.Row
		offset, limit int
	}
	// The total is the documents the index read by the time every row is
	// serialized, less the rows a FILTER dropped (after the last GROUPBY,
	// which sets it to its groups). With search-workers on, a LOAD
	// buffers every row before it.
	drops, loads := 0, false
	for i := range req.steps {
		s := &req.steps[i]
		if i < streamed && s.kind != arrangeStep {
			continue
		}
		switch s.kind {
		case loadStep:
			if err := s.checkLoads(grouped); err != nil {
				return nil, err
			}
			// A loader after a page reads no more than the page.
			paged := limit > 0 || pager.limit > 0
			if s.all {
				loads = loads || !paged
				// The query's keys are made before a row loads, so
				// LOAD * leaves those a later APPLY writes too.
				pipeline.prepareLoadAll(req.stepNames(i))
				for _, r := range pagedRows(rows, offset, limit) {
					pipeline.loadRow(r)
				}
				continue
			}
			for _, l := range s.loads {
				if !pipeline.loadKey(l[0], l[1]) {
					continue
				}
				loads = loads || !paged && loadReadsDocument(idx, l[0])
				for _, r := range rows {
					r.LoadAs(l[0], l[1])
				}
			}
		case groupStep:
			// The reducers keep what their arguments say, and the steps
			// are run more than once.
			reducers := slices.Clone(s.reducers)
			err := pipeline.group(rows, s.props, reducers)
			if err == nil {
				err = barrier()
			}
			if err == nil {
				rows, err = search.Group(rows, s.props, reducers)
			}
			if err != nil {
				return nil, err
			}
			grouped, groups, sortKey = true, len(rows), nil
			drops, arrangeDrops, heap = 0, 0, -1
			if trace != nil {
				trace.groups = append(trace.groups, len(rows))
			}
		case arrangeStep:
			arr := s.arrange
			last, filterAfter := true, false
			rest := req.steps[i+1:]
			for k := range rest {
				later := &rest[k]
				if later.kind == groupStep {
					last = false
					break
				}
				filterAfter = filterAfter || later.kind == filterStep
			}
			sortKey = nil
			if arr.sorted() {
				if err := pipeline.sortBy(rows, arr.keys); err != nil {
					return nil, err
				}
				if err := barrier(); err != nil {
					return nil, err
				}
				keep := arr.offset + arr.limit
				if keep == 0 {
					keep = 10
				}
				var err error
				if rows, err = search.SortRowsTopErr(rows, arr.keys, keep); err != nil {
					return nil, err
				}
				sorted, arrangeDrops = true, drops
				sortKey = sortKeyReader(idx, pipeline, arr.keys[0].Field)
				filtered := slices.ContainsFunc(req.steps[:i], func(s requestStep) bool { return s.kind == filterStep })
				if !filtered && req.sortsByIndex(idx, query, arr) {
					heap = keep
				}
			}
			ranks := !arr.sorted() && arr.limit > 0 && req.ranksPage(query)
			if ranks {
				// The page is of the best scores, in order.
				if err := barrier(); err != nil {
					return nil, err
				}
				if req.withScores || req.addScores {
					sort.SliceStable(rows, func(i, j int) bool { return rows[i].Score() > rows[j].Score() })
				}
				rows = rows[:min(arr.offset+arr.limit, len(rows))]
				sorted, arrangeDrops = true, drops
			}
			switch {
			case arr.limited && arr.limit == 0 && !last:
				// A page of no rows lets no row on to the next GROUPBY.
				rows = rows[:0]
			case arr.limited && arr.limit == 0:
				// A page of no rows only counts them: the steps after
				// it get none.
				offset, limit = 0, 0
				countOnly = true
			case arr.offset == 0 && (arr.limit == 0 || arr.sorted() || ranks):
			case last && !filterAfter:
				offset, limit = arr.offset, arr.limit
			default:
				if !grouped {
					pager.rows = append(pager.rows[:0], rows...)
					pager.offset, pager.limit = arr.offset, arr.limit
				}
				from := min(arr.offset, len(rows))
				to := min(from+arr.limit, len(rows))
				// The rows the page skips still came through the
				// steps before it: an error there ends the query.
				for _, r := range rows[:from] {
					if _, ok := failed[r]; ok {
						from, to = 0, 1
						rows = []*search.Row{r}
						break
					}
				}
				// A full page stops the query: it reads no document
				// after the page's last row.
				if !grouped && to > from && to-from == arr.limit {
					if at := int(rows[to-1].DocID()); at > 0 && (readCap < 0 || at < readCap) {
						readCap = at
					}
				}
				rows = rows[from:to]
			}
			if len(pageDropped) > 0 {
				rows = slices.DeleteFunc(rows, func(r *search.Row) bool { return pageDropped[r] })
				clear(pageDropped)
			}
		case applyStep, filterStep:
			// A run of APPLY, FILTER and LOAD steps, with a page among
			// them, streams each row through all of them before the next
			// row: the evaluator's error status carries from row to row,
			// and the page stops pulling rows once full. The page itself
			// is cut when the loop gets to it.
			var ops []*streamOp
			paged := limit > 0 || pager.limit > 0
			j := i
		collect:
			for ; j < len(req.steps); j++ {
				switch s := req.steps[j]; s.kind {
				case applyStep, filterStep:
					expr, err := search.ParseExpr(s.expr)
					if err != nil {
						return nil, err
					}
					if err := pipeline.readExpr(rows, expr); err != nil {
						return nil, err
					}
					op := &streamOp{kind: opEval, expr: expr, filter: s.kind == filterStep, trace: filterTrace{failAt: -1}}
					if !op.filter {
						op.name = s.name
						pipeline.write(s.name)
					}
					ops = append(ops, op)
				case loadStep:
					if err := s.checkLoads(grouped); err != nil {
						return nil, err
					}
					if s.all {
						pipeline.prepareLoadAll(req.stepNames(j))
						ops = append(ops, &streamOp{kind: opLoadAll, buffers: true})
						loads = loads || !paged
						continue
					}
					op := &streamOp{kind: opLoad}
					for _, l := range s.loads {
						if pipeline.loadKey(l[0], l[1]) {
							op.loads = append(op.loads, l)
							op.buffers = op.buffers || loadReadsDocument(idx, l[0])
							loads = loads || op.buffers && !paged
						}
					}
					ops = append(ops, op)
				case arrangeStep:
					if s.arrange.sorted() || s.arrange.limit <= 0 {
						break collect
					}
					if req.ranksPage(query) {
						break collect
					}
					paged = true
					ops = append(ops, &streamOp{kind: opPage, offset: s.arrange.offset, limit: s.arrange.limit})
				case groupStep:
					break collect
				}
			}
			streamed = j
			// removed are the rows a FILTER dropped before a page:
			// those it dropped after one the page cut counted.
			removed := make(map[*search.Row]bool)
			afterPage := make(map[*search.Row]bool)
			ri := 0
			// Rows a LIMIT the reply applies at its end drops, and
			// every row after a page of none, never reach the steps.
			src := func() (*search.Row, rpCode) {
				for ri < len(rows) {
					r := rows[ri]
					ri++
					if countOnly || limit > 0 && (ri-1 < offset || ri-1 >= offset+limit) {
						continue
					}
					if _, ok := failed[r]; ok {
						for _, op := range ops {
							if op.filter && op.trace.failAt < 0 {
								op.trace.failAt = op.in
							}
						}
						continue
					}
					return r, rpOK
				}
				return nil, rpEOF
			}
			begin := func(r *search.Row) {
				if lastRow != r {
					settle()
					lastRow, lastHits = r, state.Hits()
					lastClears, _ = state.Clears()
				}
			}
			p := &rowPuller{src: src, fail: func(r, from *search.Row) {
				failed[r] = failed[from]
				if grouped || sorted {
					failedAfter[r] = true
				}
			}}
			for _, op := range ops {
				switch op.kind {
				case opPage:
					if req.depletes() {
						p.steps = append(p.steps, pullStep{kind: rpBuffer, all: true, run: func(*search.Row) rpCode { return rpOK }})
					}
					p.steps = append(p.steps, pullStep{kind: rpPage, offset: op.offset, limit: op.limit, run: func(r *search.Row) rpCode {
						afterPage[r] = true
						return rpOK
					}})
				case opLoad, opLoadAll:
					step := pullStep{run: func(r *search.Row) rpCode {
						if op.kind == opLoadAll {
							pipeline.loadRow(r)
							return rpOK
						}
						for _, l := range op.loads {
							r.LoadAs(l[0], l[1])
						}
						return rpOK
					}}
					if op.buffers && searchWorkers() > 0 {
						step.kind = rpBuffer
					}
					p.steps = append(p.steps, step)
				case opEval:
					p.steps = append(p.steps, pullStep{run: func(r *search.Row) rpCode {
						begin(r)
						pos := op.in
						op.in++
						if !op.filter {
							if !op.expr.Apply(r, op.name, state) {
								evalFailed(r)
								return rpErr
							}
							statusAt[r] = state.Err()
							return rpOK
						}
						keep, ok := op.expr.Keep(r, state)
						if !ok {
							evalFailed(r)
							if op.trace.failAt < 0 {
								op.trace.failAt = pos
							}
							return rpErr
						}
						statusAt[r] = state.Err()
						if !keep {
							drops++
							dropped[r] = true
							// The page counted the row: it goes once
							// the page is cut.
							if afterPage[r] {
								pageDropped[r] = true
							} else {
								removed[r] = true
							}
							return rpGone
						}
						op.trace.passed = append(op.trace.passed, pos)
						return rpOK
					}})
				}
			}
			// A GROUPBY or SORTBY after the run reads every row; else
			// the reply reads as many as a cursor read sends.
			chunk := math.MaxInt
			if req.cursor.on && j == len(req.steps) {
				chunk = req.cursor.count
			}
			p.drain(chunk, false, func(r *search.Row) { dropsAt[r] = drops })
			rows = slices.DeleteFunc(rows, func(r *search.Row) bool { return removed[r] })
			settle()
			if trace != nil {
				for _, op := range ops {
					if op.filter {
						trace.filters = append(trace.filters, op.trace)
					}
				}
			}
		}
	}
	hits := make([]*search.Document, len(found))
	for i, h := range found {
		hits[i] = h.Doc
	}
	var required []string
	if from := requiredFrom(req.withSortKeys); len(req.required) > from {
		required = req.required[from:]
	}
	if len(rows) > 0 {
		// The names are looked up as the first row is sent: a SORTABLE
		// field found in the schema joins the row.
		for _, name := range required {
			if !pipeline.known[name] && !pipeline.loadedSet[name] {
				pipeline.read(rows, name, false)
			}
		}
	}
	agg := &aggregation{idx: idx, hits: hits, order: pipeline.replyOrder(), rows: rows, failed: failed, failedAfter: failedAfter, dropped: dropped, statusAt: statusAt, rowErr: rowErr, finalStatus: state.Err(), found: len(found), next: offset, end: len(rows), limitEnd: -1, req: req}
	agg.dropsAt, agg.arrangeDrops = dropsAt, arrangeDrops
	agg.explains, agg.sortKey = explains, sortKey
	if len(required) > 0 {
		agg.required = required
		agg.requiredKey = aggregateRequiredKey(idx, pipeline)
	}
	if limit >= 0 {
		agg.end, agg.limitEnd = min(len(rows), offset+limit), offset+limit
	}
	if readCap >= 0 && readCap < agg.found {
		agg.found = readCap
	}
	if grouped || sorted {
		agg.ranked, agg.total = true, len(found)
		if grouped {
			agg.total = groups
		}
		if heap >= 0 {
			agg.total = min(agg.total, heap)
		}
	}
	if req.counted {
		agg.fixedTotal = len(found) - drops
		if grouped {
			agg.fixedTotal = groups - drops
		}
		return agg, nil
	}
	all := len(found)
	if agg.ranked {
		all = agg.total
	}
	buffered := loads && searchWorkers() > 0
	if buffered && !grouped && !sorted && limit < 0 && pager.limit > 0 {
		// The page stands before steps that dropped some of its rows:
		// the loader read as far as the page needed, and the rows a
		// FILTER after it dropped come off the total.
		after := make(map[*search.Row]bool)
		for _, r := range pager.rows {
			if dropped[r] {
				after[r] = true
			}
		}
		agg.fixedTotal = newLoaderReads(len(found), pager.offset, pager.limit, pager.rows, after).next(math.MaxInt)
		agg.loader = newLoaderReads(len(found), pager.offset, pager.limit, pager.rows, after)
	} else {
		agg.fixedTotal = aggregateTotal812(all, all, drops, readCap, grouped, sorted, buffered, offset, limit, rows, pageDropped)
		if buffered && !grouped && !sorted && readCap < 0 {
			agg.loader = newLoaderReads(len(found), offset, limit, rows, pageDropped)
		}
	}
	return agg, nil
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

// aggregation holds an FT.AGGREGATE's rows; a cursor sends them in
// chunks. RediSearch streams rows that no GROUPBY or SORTBY gathers, and
// each reply's total counts the documents the query read for it: in RESP2
// until its first row, in RESP3 until its last row, or all that were left
// once the query ran out of documents. A gathered reply sends its total
// once.
type aggregation struct {
	idx    *search.Index
	order  []string
	rows   []*search.Row
	hits   []*search.Document
	failed map[*search.Row]error
	// failedAfter are the failed rows a step after a GROUPBY or SORTBY
	// failed on.
	failedAfter map[*search.Row]bool
	// dropped are the rows a FILTER dropped.
	dropped map[*search.Row]bool
	// rowErr are, by row, whether its evaluation cleared the status and the
	// error it set after that.
	rowErr map[*search.Row]rowStatus
	// statusAt and finalStatus are the evaluator's error after each row
	// and at the end, which the first reply sends instead of rows.
	statusAt    map[*search.Row]error
	finalStatus error
	found       int
	next        int
	end         int
	limitEnd    int
	pos         int
	ranked      bool
	total       int
	sent        bool
	req         *searchRequest
	// explains are the rows' scores explained (EXPLAINSCORE), and sortKey
	// reads what WITHSORTKEYS sends, nil without a sort.
	explains map[*search.Row]*search.ScoreExplain
	sortKey  func(*search.Row) search.ReplyKey
	// fixedTotal is the total a reply of every row sends (RediSearch
	// 8.12's, counted once the rows are serialized).
	fixedTotal int
	// required are the names _REQUIRED_FIELDS gave, whose values each
	// row sends before its fields; requiredKey reads one.
	required    []string
	requiredKey func(r *search.Row, name string) search.ReplyKey
	// dropsAt are, by row, the rows the FILTERs had dropped when it
	// passed them, and arrangeDrops those before the last GROUPBY or
	// SORTBY: a cursor's first read stops the pipeline at its last row.
	dropsAt      map[*search.Row]int
	arrangeDrops int
	// loader follows the safe loader's reads when a LOAD buffers rows.
	loader *loaderReads
}

// chunk replies with up to n rows and reports whether rows remain.
func (a *aggregation) chunk(ctx *Context, n int) (*resp.Value, bool, error) {
	resp3 := ctx.Writer.IsRESP3()
	first := !a.sent
	a.sent = true
	if !first && !a.ranked {
		a.dropStale(ctx.Store, n)
	}
	from := min(a.next, a.end)
	to := max(from, min(a.end, from+min(n, a.end)))
	cursor := n != math.MaxInt
	if !cursor {
		// RediSearch 8.12 runs every row through the steps before it
		// replies, so a step that failed on any is the reply.
		for _, r := range a.rows {
			if err, ok := a.failed[r]; ok {
				return nil, false, err
			}
		}
	}
	if first && !cursor && a.finalStatus != nil {
		// RediSearch 8.12 serializes the rows before it replies: an error
		// any of them set is the reply.
		return nil, false, a.finalStatus
	}
	if first && !cursor && to > from && a.statusAt[a.rows[from]] != nil {
		return nil, false, a.statusAt[a.rows[from]]
	}
	full := to-from == n
	pos := a.pos
	switch {
	case to > from && (full || to == a.limitEnd):
		a.pos = int(a.rows[to-1].DocID())
	case to == from && !first && from >= a.limitEnd && a.limitEnd >= 0:
	default:
		a.pos = a.found
	}
	if cursor {
		// A cursor read replies with an error any row it read set, its
		// own (RediSearch 8.12 clears the status between reads), or one
		// a step failed with.
		lo, hi := pos, a.pos
		if a.ranked {
			lo, hi = -1, math.MaxInt
			if !first {
				hi = -1
			}
		}
		for _, r := range a.rows[from:to] {
			if err, ok := a.failed[r]; ok {
				return nil, false, err
			}
		}
		var failAt *search.Row
		for r := range a.failed {
			if a.ranked && a.failedAfter[r] {
				continue
			}
			if at := int(r.DocID()); at > lo && at <= hi && (failAt == nil || at < int(failAt.DocID())) {
				failAt = r
			}
		}
		if failAt != nil {
			return nil, false, a.failed[failAt]
		}
		// The status the read's rows left: exists() clears it. Rows the
		// steps after a GROUPBY or SORTBY ran on count on their page.
		var inRead []*search.Row
		onPage := make(map[*search.Row]int, to-from)
		for i, r := range a.rows[from:to] {
			onPage[r] = i
		}
		for r, st := range a.rowErr {
			if at := int(r.DocID()); at > lo && at <= hi && (!a.ranked || !st.afterArrange) {
				inRead = append(inRead, r)
			} else if _, ok := onPage[r]; ok && st.afterArrange {
				inRead = append(inRead, r)
			}
		}
		key := func(r *search.Row) int {
			if i, ok := onPage[r]; ok && a.rowErr[r].afterArrange {
				return math.MaxInt32 + i
			}
			return int(r.DocID())
		}
		sort.Slice(inRead, func(i, j int) bool { return key(inRead[i]) < key(inRead[j]) })
		var status error
		for _, r := range inRead {
			st := a.rowErr[r]
			if st.cleared {
				status = nil
			}
			if st.err != nil && (status == nil || st.cleared) {
				status = st.err
			}
		}
		if status != nil {
			return nil, false, status
		}
	}
	// Documents written or deleted since the query are skipped unread.
	read := func(lo, hi int) int {
		if first || hi <= lo {
			return hi - lo
		}
		n := 0
		for _, live := range a.idx.Current(ctx.Store, a.hits[lo:hi]) {
			if live {
				n++
			}
		}
		return n
	}
	var total int
	if !a.ranked {
		total = read(pos, a.pos)
		if cursor {
			// RediSearch 8.12 counts a cursor read's documents read less
			// those a FILTER dropped.
			for r := range a.dropped {
				if at := int(r.DocID()); at > pos && at <= a.pos {
					total--
				}
			}
		} else if !resp3 && to > from {
			total = read(pos, int(a.rows[from].DocID()))
		}
	}
	if a.ranked && first {
		total = a.total
		if cursor {
			// RediSearch 8.12's total is less the rows a FILTER after the
			// GROUPBY or SORTBY dropped: those before the read's last row
			// when the read is full, as the pipeline stops there.
			total = a.fixedTotal
			if to > from && to-from == n {
				if d, ok := a.dropsAt[a.rows[to-1]]; ok {
					total = a.total - max(d, a.arrangeDrops)
				}
			}
		}
	}
	if first && n == math.MaxInt || a.req.counted {
		total = a.fixedTotal
	}
	if cursor && a.loader != nil {
		total = a.loader.next(n)
	}
	if a.req.pageTotal {
		total = a.req.totalOfPage(total)
	}
	a.next = to
	results := make([]*resp.Value, 0, to-from)
	for _, r := range a.rows[from:to] {
		results = append(results, a.reply(r, resp3)...)
	}
	return expandFormat(searchReply(resp3, total, results), a.req.expand), full, nil
}

// reply is what is sent for a row: in RESP3 one map, else the values that
// the options ask for, then the row.
func (a *aggregation) reply(r *search.Row, resp3 bool) []*resp.Value {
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
		var key search.ReplyKey
		if a.sortKey != nil {
			key = a.sortKey(r)
		}
		add("sortkey", replyKeyValue(key))
	}
	if len(a.required) > 0 {
		var pairs []*resp.Value
		for _, name := range a.required {
			v := replyKeyValue(a.requiredKey(r, name))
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
		fields := aggregateRowReply(r, a.req.expand, a.order)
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

// dropStale removes, from the next n rows, those whose document was
// written or deleted since the query: RediSearch's index iterator skips
// deleted documents, and a written one is indexed again under a new id.
func (a *aggregation) dropStale(st *store.Store, n int) {
	from := a.next
	for kept := 0; kept < n && from < len(a.rows); {
		window := a.rows[from:min(len(a.rows), from+min(n-kept, len(a.rows)))]
		docs := make([]*search.Document, len(window))
		for i, r := range window {
			docs[i] = r.Source()
		}
		live := a.idx.Current(st, docs)
		j := from
		for i, r := range window {
			if live[i] {
				a.rows[j] = r
				j++
			}
		}
		kept += j - from
		a.rows = append(a.rows[:j], a.rows[from+len(window):]...)
		from = j
	}
	a.end = len(a.rows)
	if a.limitEnd >= 0 {
		a.end = min(a.end, a.limitEnd)
	}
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

// aggregateTotal812 is the total RediSearch 8.12 replies an aggregation
// with, once its rows are serialized: the groups of the last GROUPBY, or
// the documents its index read, less the rows a FILTER dropped since. A
// SORTBY reads every document; a buffering loader (LOAD with search
// workers) reads them all too, or as many as a page with an offset asks
// for; else the index stops where the last page filled.
func aggregateTotal812(found, groups, drops, readCap int, grouped, sorted, buffered bool, offset, limit int, rows []*search.Row, pageDropped map[*search.Row]bool) int {
	switch {
	case grouped:
		return groups - drops
	case sorted:
		return found - drops
	}
	n := found
	switch {
	case buffered:
		// LIMIT 0 0 only counts: the query reads every document.
		if limit > 0 {
			return newLoaderReads(found, offset, limit, rows, pageDropped).next(math.MaxInt)
		}
	case readCap >= 0:
		n = readCap
	case limit >= 0 && offset+limit <= len(rows) && offset+limit > 0:
		n = int(rows[offset+limit-1].DocID())
	}
	return n - drops
}

// loadReadsDocument reports whether RediSearch 8.12 reads a LOAD key from
// the document, which puts a loader in the pipeline: a SORTABLE number,
// or a SORTABLE UNF text or tag, comes from the sorting vector instead.
func loadReadsDocument(idx *search.Index, name string) bool {
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.Name == name {
			return !f.Sortable || f.Type != search.FieldNumeric && !f.UNF
		}
	}
	return true
}

// rowStatus is what a row's evaluation did to RediSearch's error status:
// whether exists() cleared it, and the error set after that.
type rowStatus struct {
	cleared      bool
	err          error
	afterArrange bool
}

// loaderReads follow Redis 8.12's safe loader, which reads the index
// ahead of its FILTERs in batches as big as the reply's result limit
// leaves: what is left of offset+limit (no more than a cursor read's
// count past the offset), one less for each row the pager skips, while
// it skips the offset; after that what the read still sends (the rest of
// the index without a cursor). The pager stops it at the page's last row
// and a cursor read at its count; a read's total is the documents it read
// less the rows the FILTERs dropped before it stopped.
type loaderReads struct {
	// kept are the positions of the rows that reached the pager; a
	// FILTER after it dropped those in paged, which the pager counted.
	kept, paged   map[int]bool
	found         int
	offset, limit int // limit < 0: no page
	at, end       int
	budget        int
	started       bool
}

func newLoaderReads(found, offset, limit int, rows []*search.Row, pageDropped map[*search.Row]bool) *loaderReads {
	s := &loaderReads{kept: make(map[int]bool, len(rows)), paged: make(map[int]bool, len(pageDropped)), found: found, offset: offset, limit: limit}
	for _, r := range rows {
		if at := int(r.DocID()); at > 0 {
			s.kept[at] = true
			if pageDropped[r] {
				s.paged[at] = true
			}
		}
	}
	return s
}

// next runs a read of up to n rows and returns its total.
func (s *loaderReads) next(n int) int {
	start, emitted, drops := s.end, 0, 0
	if !s.started {
		s.started = true
		if s.offset > 0 {
			s.budget = s.offset + min(n, s.found)
			if s.limit >= 0 {
				s.budget = s.offset + min(s.limit, n)
			}
		}
	}
	for emitted < n && (s.offset > 0 || s.limit != 0) {
		if s.at == s.end {
			batch := min(n-emitted, s.found-s.end)
			if s.offset > 0 {
				batch = min(s.budget, s.found-s.end)
			}
			if batch <= 0 {
				break
			}
			s.end += batch
		}
		s.at++
		switch {
		case !s.kept[s.at]:
			drops++
		case s.offset > 0:
			s.offset--
			s.budget--
		case s.paged[s.at]:
			drops++
			s.limit--
		default:
			emitted++
			if s.limit > 0 {
				s.limit--
			}
		}
	}
	return s.end - start - drops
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
