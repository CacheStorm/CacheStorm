package command

import (
	"math"
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// An FT.SEARCH with APPLY, LOAD or FILTER steps runs them over its results
// as an FT.AGGREGATE does, its sort and page standing where the first
// SORTBY or LIMIT does, or last. What the steps write is replied before the
// document's fields, in the order they came to write it. A SORTABLE field
// that a step read from the index replies as the document has it.

// searchPipe is what a search's steps left for its reply.
type searchPipe struct {
	// order is the keys the steps made, in the order they made them.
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

// readNames are the names the steps read or wrote.
func (p *searchPipe) readNames() []string {
	if p == nil {
		return nil
	}
	return p.order
}

// read reports whether a step read name of the index and none wrote it.
func (p *searchPipe) read(name string) bool {
	return p != nil && !p.owned[name] && slices.Contains(p.order, name)
}

// loadedMatches are the JSON values a LOAD or a step read as name, for FORMAT EXPAND.
func (p *searchPipe) loadedMatches(docKey, name string) []*store.JNode {
	if r := p.rows[docKey]; r != nil && (p.loaded[name] || !p.owned[name]) {
		ms, _ := r.Expanded(name)
		return ms
	}
	return nil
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
	// id is the document's id in the index, which doc need not hold.
	id     int64
	doc    *search.Document
	score  float64
	yields [][2]string
}

// stepSearch is a search with steps, laid out as a flow.
type stepSearch struct {
	flow
	req  *searchRequest
	idx  *search.Index
	keys *rowKeys
	hits []stepHit
	next int
	// exprs are the APPLY and FILTER steps, in order.
	exprs []*searchExpr
	// loadsAll is set by a LOAD *.
	loadsAll bool
	// indexed are the names a step read from the index's own values, and
	// used those an expression reads at all.
	indexed, used map[string]bool
	// loose are names an expression read of a document that LOAD * had
	// read whole, with the steps that did. An APPLY that writes the name
	// later takes it from them: LOAD * leaves it unread, and they find
	// nothing there.
	loose map[string][]*searchExpr
	// renamed are the names whose value a step read before another step
	// put its own under them. An error over the first cannot name it.
	renamed map[string]bool
}

// searchExpr is an APPLY, or a FILTER when it writes no name.
type searchExpr struct {
	*search.Expr
	name   string
	filter bool
	// lost are the names it reads that nothing fills.
	lost []string
}

// newStepSearch lays out a search's steps over hits, given in the index's
// order, or fails on a step that cannot be.
func newStepSearch(idx *search.Index, req *searchRequest, query search.Node, hits []stepHit) (*stepSearch, error) {
	s := &stepSearch{req: req, idx: idx, keys: newRowKeys(idx), hits: hits, indexed: make(map[string]bool), used: make(map[string]bool),
		loose: make(map[string][]*searchExpr), renamed: make(map[string]bool)}
	s.from("Index", s.nextHit)
	for _, name := range search.Yields(query) {
		s.keys.write(name)
	}
	arranged := false
	arrange := func() error {
		arranged = true
		// A page whose query scores nothing is of the first results.
		return s.arrange(!req.pageTotal || search.QueryNeedsScore(query) || search.FindsNearest(query))
	}
	for i := range req.steps {
		var err error
		switch step := &req.steps[i]; step.kind {
		case arrangeStep:
			err = arrange()
		case applyStep, filterStep:
			err = s.addExpr(step)
		case loadStep:
			err = s.addLoad(step, req.stepNames(i))
		}
		if err != nil {
			return nil, err
		}
	}
	if !arranged {
		if err := arrange(); err != nil {
			return nil, err
		}
	}
	if !req.noContent {
		for _, r := range req.returns {
			s.reload(r[1])
		}
	}
	req.stepKeys = s.keys
	return s, nil
}

func (s *stepSearch) nextHit() (*search.Row, error) {
	if s.next == len(s.hits) {
		return nil, nil
	}
	h := &s.hits[s.next]
	s.next++
	s.total++
	r := s.idx.NewRow(h.doc)
	if s.req.multi {
		r.SetMulti(s.req.expand)
	}
	r.SetDocID(h.id)
	r.SetScore(h.score)
	for _, y := range h.yields {
		r.Set(y[0], y[1])
	}
	return r, nil
}

// arrange adds the search's sort, by score without a SORTBY if it ranks,
// and its page.
func (s *stepSearch) arrange(ranks bool) error {
	req := s.req
	if req.limit == 0 {
		s.count()
		return nil
	}
	if req.sortBy != "" {
		keys := []search.SortKey{{Field: req.sortBy, Desc: req.sortDesc}}
		if f := s.idx.Field(req.sortBy); f != nil && f.Sortable && !s.keys.has(req.sortBy) {
			s.indexed[req.sortBy] = true
		}
		n := &rowReads{keys: s.keys}
		if err := n.sortBy(keys); err != nil {
			return err
		}
		s.prepare(n.run)
		// What a later step writes to the name does not change the key.
		req.sortColumn = s.keys.column(req.sortBy)
		s.gather("Sorter", func(rows []*search.Row) ([]*search.Row, error) {
			return search.SortRowsTopErr(rows, keys, len(rows))
		})
	} else if ranks {
		s.gather("Sorter", func(rows []*search.Row) ([]*search.Row, error) {
			return search.SortRowsTopByScore(rows, len(rows)), nil
		})
	} else {
		s.gather("Sorter", func(rows []*search.Row) ([]*search.Row, error) { return rows, nil })
	}
	s.page(req.offset, req.limit)
	return nil
}

func (s *stepSearch) addExpr(step *requestStep) error {
	parsed, err := search.ParseExpr(step.expr)
	if err != nil {
		return err
	}
	e := &searchExpr{Expr: parsed, name: step.name, filter: step.kind == filterStep}
	var reads []string
	fresh := make(map[string]bool)
	if err := e.Lookup(func(name string) error {
		reads = append(reads, name)
		fresh[name] = !s.keys.has(name)
		return nil
	}); err != nil {
		return err
	}
	n := &rowReads{keys: s.keys}
	if err := n.readBy(parsed); err != nil {
		return err
	}
	s.prepare(n.run)
	for _, name := range reads {
		s.used[name] = true
		if fresh[name] {
			s.indexed[name] = true
			if f := s.idx.Field(name); s.keys.everything && (f == nil || !f.Sortable) {
				s.loose[name] = nil
			}
		}
		if readers, ok := s.loose[name]; ok {
			s.loose[name] = append(readers, e)
		}
	}
	s.exprs = append(s.exprs, e)
	s.each("", func(r *search.Row) error {
		for _, name := range e.lost {
			r.Forget(name)
		}
		return nil
	})
	if e.filter {
		s.filter(parsed)
		return nil
	}
	s.apply(parsed, e.name)
	s.keys.apply(e.name, parsed)
	if s.used[e.name] {
		s.renamed[e.name] = true
	}
	for _, reader := range s.loose[e.name] {
		reader.lost = append(reader.lost, e.name)
	}
	delete(s.loose, e.name)
	return nil
}

func (s *stepSearch) addLoad(step *requestStep, later []string) error {
	if err := step.checkLoads(false); err != nil {
		return err
	}
	if step.all {
		s.loadsAll = true
		s.load(nil, searchWorkers() > 0, s.keys.loadAll(later))
		return nil
	}
	for _, l := range step.loads {
		s.reload(l[1])
	}
	fields, run := s.keys.loads(step.loads)
	if len(fields) > 0 {
		s.load(fields, searchWorkers() > 0, run)
	} else {
		s.prepare([]func(*search.Row){run})
	}
	return nil
}

// reload notes that name is loaded: over a value a step read of the index,
// which has it in another case, it is another value.
func (s *stepSearch) reload(name string) {
	if _, ok := s.loose[name]; ok || s.indexed[name] && folded(s.idx.Field(name)) {
		s.renamed[name] = true
	}
}

// run runs the results through the steps. It returns the numbers of those
// on the page, in order, and what the steps wrote.
func (s *stepSearch) run() ([]int, *searchPipe, error) {
	rows, err := s.read(math.MaxInt)
	if err == nil {
		err = s.state.Err()
	}
	if err != nil {
		return nil, nil, s.named(err)
	}
	keys := s.keys
	pipe := &searchPipe{order: keys.order, loadAll: s.loadsAll, owned: make(map[string]bool), loaded: make(map[string]bool),
		made: make(map[string]bool), rows: make(map[string]*search.Row, len(rows)), copyOf: make(map[string]string)}
	for name := range keys.reserved {
		pipe.owned[name] = true
	}
	for name, key := range keys.keys {
		if key.written || key.loaded {
			pipe.owned[name] = true
		}
		pipe.loaded[name] = key.loaded
	}
	for _, e := range s.exprs {
		if e.filter {
			continue
		}
		// The last APPLY of a name decides its value.
		pipe.made[e.name] = !e.Copies()
		delete(pipe.loaded, e.name)
		delete(pipe.copyOf, e.name)
		if prop, ok := e.CopiedProperty(); ok && prop != e.name {
			pipe.copyOf[e.name] = prop
		}
	}
	pipe.loadedOrder = keys.replyOrder()[len(keys.order):]
	places := make(map[int64]int, len(s.hits))
	for i := range s.hits {
		places[s.hits[i].id] = i
	}
	order := make([]int, len(rows))
	for i, r := range rows {
		order[i] = places[r.DocID()]
		pipe.rows[s.hits[order[i]].doc.Key] = r
	}
	return order, pipe, nil
}

// missingValuePrefix starts the error of a property a row has no value for.
const missingValuePrefix = "Could not find the value for a parameter name, consider using EXISTS if applicable for "

// named gives the error of a missing value the name Redis has for it, none
// when a later step took the name over.
func (s *stepSearch) named(err error) error {
	if name, ok := strings.CutPrefix(err.Error(), missingValuePrefix); ok && s.renamed[name] {
		return search.CodedError("SEARCH_VALUE_NOT_FOUND ", missingValuePrefix+"(null)")
	}
	return err
}
