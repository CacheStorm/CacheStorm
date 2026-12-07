package command

import (
	"errors"
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// FT.SEARCH runs the APPLY, LOAD and FILTER steps an FT.AGGREGATE would,
// as RediSearch builds one pipeline for both: the steps run in the order
// given, with the sorter and pager (SORTBY and LIMIT, or a sort by score
// at the end) where the first of them stands. The values the steps write
// come in the reply before the document's fields, in the order RediSearch
// made their keys; a SORTABLE field a step read from the sorting vector
// replies with the document's own value, as RediSearch's output loader
// loads it again.

// searchPipe is what a search's steps left for its reply.
type searchPipe struct {
	// order is the keys the steps made, in the order RediSearch made them.
	order []string
	// owned are the keys whose value the steps wrote (APPLY, LOAD), which
	// win over the document's fields of their name.
	owned map[string]bool
	// loaded are the keys LOAD wrote; loadAll is set by a LOAD *, whose
	// values are the documents' text.
	loaded  map[string]bool
	loadAll bool
	// rows are the documents' rows, by key.
	rows map[string]*search.Row
	// loadedOrder are the keys LOAD * made as it loaded the rows, after
	// those made building the steps and the reply.
	loadedOrder []string
	// made are the keys an APPLY wrote with a value it made (not a copy of
	// a property or a literal), which SUMMARIZE summarizes as it does
	// loaded values when they are text.
	made map[string]bool
	// copyOf are the keys an APPLY wrote a copy of a property to: a
	// reference to its value, which HIGHLIGHT and SUMMARIZE change.
	copyOf map[string]string
}

// summarized reports whether SUMMARIZE summarizes a key's value the steps
// wrote: a loaded value, or text an APPLY made.
func (p *searchPipe) summarized(docKey, name string) bool {
	if p.loaded[name] {
		return true
	}
	if !p.made[name] {
		return false
	}
	r := p.rows[docKey]
	if r == nil {
		return false
	}
	_, num := r.Number(name)
	return !num
}

// value returns a key's value the steps wrote for a document.
func (p *searchPipe) value(docKey, name string) (string, bool, bool) {
	if p == nil || !p.owned[name] {
		return "", false, false
	}
	r := p.rows[docKey]
	if r == nil {
		return "", false, false
	}
	v, ok := r.Value(name)
	return v, r.IsNull(name), ok
}

// stepHit is a search result the steps run on.
type stepHit struct {
	doc    *search.Document
	score  float64
	yields [][2]string
}

// searchStep is a step of a search, in the order given.
type searchStep struct {
	kind   int
	expr   *search.Expr
	name   string
	loads  [][2]string
	all    bool
	filter bool
	// dead are keys the expression reads that no load fills: RediSearch
	// made them reading a field after LOAD *, then another key took their
	// name over.
	dead []string
}

// readsDocuments reports whether a LOAD step puts a loader in the
// pipeline: LOAD *, or a field RediSearch reads from the document.
func (st *searchStep) readsDocuments(idx *search.Index) bool {
	if st.all {
		return true
	}
	for _, l := range st.loads {
		if loadReadsDocument(idx, l[0]) {
			return true
		}
	}
	return false
}

const (
	stepEval = iota
	stepLoad
	stepArrange
)

// hasSteps reports whether a search has an APPLY, LOAD or FILTER step.
func (r *searchRequest) hasSteps(ctx *Context) bool {
	for i := range r.compiled.steps {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "APPLY", "LOAD", "FILTER":
			return true
		}
	}
	return false
}

// searchStepPlan is a search's steps built: their keys checked, before a
// row runs through them.
type searchStepPlan struct {
	steps    []searchStep
	pipeline *pipelineKeys
	// takenOver are the keys a step read from the sorting vector that a
	// later key of their name replaced: RediSearch's evaluator names the
	// old key "(null)".
	takenOver map[string]bool
	rows      []*search.Row
	hits      []stepHit
	byRow     map[*search.Row]int
	keys      []search.SortKey
	// drops are the rows a FILTER dropped: RediSearch 8.12's total counts
	// the documents it read less those.
	drops int
}

// buildSearchSteps builds a search's steps over hits, given in index order,
// as RediSearch's AREQ_BuildPipeline does: an APPLY or FILTER reads only
// keys loaded, written or SORTABLE, and the sorter's key is loaded if it is
// a field of the schema.
func buildSearchSteps(ctx *Context, idx *search.Index, req *searchRequest, query search.Node, hits []stepHit) (*searchStepPlan, error) {
	comp := req.compiled
	plan := &searchStepPlan{pipeline: newPipelineKeys(idx), hits: hits, byRow: make(map[*search.Row]int, len(hits)), takenOver: make(map[string]bool)}
	// svRead are the keys a step read from the sorting vector, read all
	// the keys a step read.
	svRead := make(map[string]bool)
	read := make(map[string]bool)
	// allRead are names whose key a step made reading a field after LOAD
	// *, with the steps that read that key: an APPLY of their name makes
	// another key, which LOAD * then fills instead.
	allRead := make(map[string][]int)
	takeOver := func(name string) {
		if readers, ok := allRead[name]; ok {
			for _, s := range readers {
				plan.steps[s].dead = append(plan.steps[s].dead, name)
			}
			delete(allRead, name)
		}
	}
	// normalized reports whether a field's sorting vector value differs
	// from its document's (TEXT or TAG not UNF), which a load replaces.
	normalized := func(name string) bool {
		f := idx.Field(name)
		return f != nil && f.Sortable && !f.UNF && (f.Type == search.FieldText || f.Type == search.FieldTag)
	}
	for i, h := range hits {
		r := idx.NewRow(h.doc)
		if comp.multiValues() {
			r.SetMulti(comp.expand)
		}
		r.SetDocID(int64(i + 1))
		r.SetScore(h.score)
		for _, y := range h.yields {
			r.Set(y[0], y[1])
		}
		plan.rows = append(plan.rows, r)
		plan.byRow[r] = i
	}
	pipeline := plan.pipeline
	if query != nil {
		for _, y := range search.Yields(query) {
			pipeline.write(y)
		}
	}
	arranged := false
	arrange := func() error {
		arranged = true
		// With LIMIT 0 0 a counter stands for the sorter: its key is
		// not looked up.
		if req.sortBy != "" && req.limit != 0 {
			fresh := !pipeline.known[req.sortBy]
			plan.keys = []search.SortKey{{Field: req.sortBy, Desc: req.sortDesc}}
			if err := pipeline.sortBy(plan.rows, plan.keys); err != nil {
				return err
			}
			// The sorter holds the key it found, whatever later steps
			// write to the name.
			req.sortKeyField, req.sortKeySet = pipeline.schema[req.sortBy], true
			if f := idx.Field(req.sortBy); fresh && f != nil && f.Sortable {
				// The sorter reads its key from the sorting vector.
				svRead[req.sortBy] = true
			}
		}
		plan.steps = append(plan.steps, searchStep{kind: stepArrange})
		return nil
	}
	n := ctx.ArgCount()
	for i := 2; i < n; i++ {
		last, ok := comp.spans[i]
		if !ok {
			continue
		}
		word := strings.ToUpper(ctx.ArgString(i))
		switch {
		case word == "SORTBY" || word == "LIMIT":
			if !arranged {
				if err := arrange(); err != nil {
					return nil, err
				}
			}
		case !comp.steps[i]:
		case word == "APPLY" || word == "FILTER":
			text, name := ctx.ArgString(i+1), ctx.ArgString(i+1)
			if word == "APPLY" && last >= i+3 {
				name = ctx.ArgString(i + 3)
			}
			expr, err := search.ParseExpr(text)
			if err != nil {
				return nil, err
			}
			var fresh, reads []string
			if err := expr.Lookup(func(name string) error {
				if !pipeline.known[name] {
					fresh = append(fresh, name)
				}
				reads = append(reads, name)
				return nil
			}); err != nil {
				return nil, err
			}
			loadAll := pipeline.all
			if err := pipeline.readExpr(plan.rows, expr); err != nil {
				return nil, err
			}
			for _, name := range fresh {
				svRead[name] = true
				if f := idx.Field(name); loadAll && (f == nil || !f.Sortable) {
					allRead[name] = nil
				}
			}
			for _, name := range reads {
				read[name] = true
				if readers, ok := allRead[name]; ok {
					allRead[name] = append(readers, len(plan.steps))
				}
			}
			step := searchStep{kind: stepEval, expr: expr, filter: word == "FILTER"}
			if !step.filter {
				step.name = name
				pipeline.write(name)
			}
			plan.steps = append(plan.steps, step)
			if !step.filter {
				if read[name] {
					// APPLY writes a key of its own over the one a step read.
					plan.takenOver[name] = true
				}
				takeOver(name)
			}
		case word == "LOAD":
			if err := checkLoadStep(ctx, i, false); err != nil {
				return nil, err
			}
			step := searchStep{kind: stepLoad}
			if i+1 < n && ctx.ArgString(i+1) == "*" {
				pipeline.prepareLoadAll(ctx, i)
				step.all = true
			} else {
				fields := spanArgs(ctx, i, last)
				for j := 0; j < len(fields); j++ {
					name := strings.TrimPrefix(fields[j], "@")
					as := name
					if j+2 < len(fields) && strings.EqualFold(fields[j+1], "AS") {
						as = fields[j+2]
						j += 2
					}
					if _, ok := allRead[as]; ok || svRead[as] && normalized(as) {
						// The load makes a key of its own.
						plan.takenOver[as] = true
					}
					if pipeline.loadKey(name, as) {
						step.loads = append(step.loads, [2]string{name, as})
					}
				}
			}
			plan.steps = append(plan.steps, step)
		}
		i = last
	}
	if !arranged {
		// Without a SORTBY or LIMIT the sorter by score ends the steps.
		if err := arrange(); err != nil {
			return nil, err
		}
	}
	// RETURN's loader makes its keys after the steps; NOCONTENT has none.
	for _, r := range req.returns {
		if req.noContent {
			break
		}
		if _, ok := allRead[r[1]]; ok || svRead[r[1]] && normalized(r[1]) {
			plan.takenOver[r[1]] = true
		}
	}
	req.stepKeys = pipeline
	return plan, nil
}

// run runs the rows through the steps as RediSearch's result processors
// pull them: every row through the steps before the sorter (which reads
// them all), then the page's rows through the steps after it, one by one.
// A step that fails to evaluate stops the rows; a missing value only sets
// the query's error, which RediSearch replies with if it is set once the
// first row comes out (or, with LIMIT 0 0, once the rows are counted).
// It returns the results in the order the sorter left them.
func (plan *searchStepPlan) run(req *searchRequest) ([]int, *searchPipe, error) {
	pipeline := plan.pipeline
	state := &search.EvalState{}
	failed := func() error {
		if err := queryError(plan, state); err != nil {
			return err
		}
		return errors.New("Generic error evaluating expression") //nolint:staticcheck // RediSearch's reply text
	}
	// through runs rows through steps as RediSearch's result processors
	// pull them: a LOAD that reads documents with search-workers on reads
	// every row before it (the sorter after it, or the reply, sets no
	// limit), so the steps before it run on all of them first. It returns
	// the rows that passed, or false when a step failed.
	through := func(rows []*search.Row, steps []searchStep) ([]*search.Row, bool) {
		at := 0
		src := func() (*search.Row, rpCode) {
			if at == len(rows) {
				return nil, rpEOF
			}
			at++
			return rows[at-1], rpOK
		}
		p := &rowPuller{src: src, fail: func(*search.Row, *search.Row) {}}
		for _, st := range steps {
			switch st.kind {
			case stepLoad:
				step := pullStep{run: func(r *search.Row) rpCode {
					if st.all {
						pipeline.loadRow(r)
						return rpOK
					}
					for _, l := range st.loads {
						r.LoadAs(l[0], l[1])
					}
					return rpOK
				}}
				if searchWorkers() > 0 && st.readsDocuments(pipeline.idx) {
					step.kind = rpBuffer
				}
				p.steps = append(p.steps, step)
			case stepEval:
				p.steps = append(p.steps, pullStep{run: func(r *search.Row) rpCode {
					for _, name := range st.dead {
						r.Forget(name)
					}
					if !st.filter {
						if !st.expr.Apply(r, st.name, state) {
							return rpErr
						}
						return rpOK
					}
					keep, ok := st.expr.Keep(r, state)
					switch {
					case !ok:
						return rpErr
					case !keep:
						plan.drops++
						return rpGone
					}
					return rpOK
				}})
			}
		}
		var out []*search.Row
		if p.drain(math.MaxInt, true, func(r *search.Row) { out = append(out, r) }) != nil {
			return nil, false
		}
		return out, true
	}
	at := 0
	for at < len(plan.steps) && plan.steps[at].kind != stepArrange {
		at++
	}
	before, after := plan.steps[:at], plan.steps[at+1:]
	rows, ok := through(plan.rows, before)
	if !ok {
		return nil, nil, failed()
	}
	pipe := &searchPipe{order: pipeline.order, owned: make(map[string]bool), loaded: make(map[string]bool),
		made: make(map[string]bool), rows: make(map[string]*search.Row), copyOf: make(map[string]string)}
	for name := range pipeline.written {
		pipe.owned[name] = true
	}
	for name := range pipeline.loadedKeys {
		pipe.owned[name], pipe.loaded[name] = true, true
	}
	for _, st := range plan.steps {
		if st.kind == stepLoad && st.all {
			pipe.loadAll = true
		}
		if st.kind == stepEval && !st.filter {
			// The last APPLY of a name decides its value.
			pipe.made[st.name] = !st.expr.Copies()
			delete(pipe.loaded, st.name)
			delete(pipe.copyOf, st.name)
			if prop, ok := st.expr.CopiedProperty(); ok && prop != st.name {
				pipe.copyOf[st.name] = prop
			}
		}
	}
	if req.limit == 0 {
		// LIMIT 0 0 only counts the rows.
		if err := queryError(plan, state); err != nil {
			return nil, nil, err
		}
		return nil, pipe, nil
	}
	var sorted []*search.Row
	if plan.keys != nil {
		var err error
		if sorted, err = search.SortRowsTopErr(rows, plan.keys, len(rows)); err != nil {
			return nil, nil, err
		}
	} else {
		sorted = search.SortRowsTopByScore(rows, len(rows))
	}
	// The pager passes the page on to the steps after the sorter.
	// RediSearch 8.12 runs the whole page before it replies, so a step
	// that fails, or a missing value, anywhere in it is the reply.
	page := sorted[min(req.offset, len(sorted)):]
	page = page[:min(req.limit, len(page))]
	out, ok := through(page, after)
	if !ok {
		return nil, nil, failed()
	}
	if err := queryError(plan, state); err != nil {
		return nil, nil, err
	}
	// LOAD * made keys for the fields of the rows it loaded, in the order
	// it loaded them.
	for _, name := range pipeline.loaded {
		if !pipeline.known[name] {
			pipe.loadedOrder = append(pipe.loadedOrder, name)
		}
	}
	order := make([]int, 0, len(out))
	for _, r := range out {
		i := plan.byRow[r]
		order = append(order, i)
		pipe.rows[plan.hits[i].doc.Key] = r
	}
	return order, pipe, nil
}

// missingValuePrefix starts the error RediSearch's evaluator sets for a
// property without a value.
const missingValuePrefix = "Could not find the value for a parameter name, consider using EXISTS if applicable for "

// queryError is the error the steps set: a missing value of a key a
// later key of its name took over names "(null)", as RediSearch's
// evaluator prints the name the old key no longer has.
func queryError(plan *searchStepPlan, state *search.EvalState) error {
	err := state.Err()
	if err == nil {
		return nil
	}
	if name, ok := strings.CutPrefix(err.Error(), missingValuePrefix); ok && plan.takenOver[name] {
		return errors.New(missingValuePrefix + "(null)") //nolint:staticcheck // RediSearch's reply text
	}
	return err
}
