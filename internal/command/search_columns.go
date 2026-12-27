package command

import (
	"math"
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// An FT.AGGREGATE runs up to its first GROUPBY or SORTBY over columns when the
// index can keep the fields in them, and makes rows only of what that step
// leaves: the groups, or the page. The rest of the flow is the same.

// columnPlan is such a first step, with those before it.
type columnPlan struct {
	*requestStep
	before []search.ColumnStep
	// reducers are a GROUPBY's, settled.
	reducers []search.Reducer
}

// columnSource is a schema field as the index keeps it.
func columnSource(f *search.Field) search.Source { return search.Source{Field: f, Fold: folded(f)} }

// columnPlan returns the step to run over columns. A step that is wrong is
// left for the flow to refuse.
func (r *searchRequest) columnPlan(idx *search.Index) (*columnPlan, bool) {
	if idx.JSON {
		return nil, false
	}
	p := &columnPlan{}
	reads := &rowReads{keys: newRowKeys(idx)}
	named := make(map[string]bool)
	name := func(as string, s search.Source) {
		named[as] = true
		p.before = append(p.before, search.ColumnStep{Name: as, Source: s})
	}
	read := func(names ...string) {
		for _, n := range names {
			if n = strings.TrimPrefix(n, "@"); !named[n] {
				if f := idx.NamedField(n); f != nil {
					name(n, columnSource(f))
				}
			}
		}
	}
	for i := range r.steps {
		s := &r.steps[i]
		switch s.kind {
		case loadStep:
			if s.all || s.checkLoads(false) != nil {
				return nil, false
			}
			reads.keys.loads(s.loads)
			for _, l := range s.loads {
				if named[l[1]] {
					return nil, false
				}
				name(l[1], search.Source{Field: idx.NamedField(l[0])})
			}
		case applyStep, filterStep:
			expr, err := search.ParseExpr(s.expr)
			if err != nil || reads.readBy(expr) != nil {
				return nil, false
			}
			read(expr.Properties()...)
			p.before = append(p.before, search.ColumnStep{Name: s.name, Expr: expr, Filter: s.kind == filterStep})
			if s.kind == applyStep {
				reads.keys.apply(s.name, expr)
				named[s.name] = true
			}
		case groupStep:
			p.requestStep, p.reducers = s, slices.Clone(s.reducers)
			if _, err := reads.groupBy(s.props, p.reducers); err != nil {
				return nil, false
			}
			read(s.props...)
			for _, red := range p.reducers {
				read(red.Args...)
			}
			return p, true
		case arrangeStep:
			if !s.arrange.sorted() || s.countsOnly() || reads.sortBy(s.arrange.keys) != nil {
				return nil, false
			}
			p.requestStep = s
			for _, k := range s.arrange.keys {
				read(k.Field)
			}
			return p, true
		}
	}
	return nil, false
}

// run runs the step for a query. With ok false the flow is to do it.
func (p *columnPlan) run(st *store.Store, idx *search.Index, req *searchRequest, query search.Node) (found foundDocuments, ok bool, err error) {
	if p.kind == groupStep {
		found.groups = search.NewGrouping(p.props, p.reducers)
		ok, err = idx.GroupAll(st, query, req.opts, p.before, found.groups)
		return found, ok, err
	}
	docs, total, ok, err := idx.First(st, query, req.opts, p.before, p.arrange.keys, p.arrange.kept(), true)
	return foundDocuments{docs: docs, beyond: total - len(docs)}, ok, err
}

// kept is how many rows a sort keeps.
func (a *arrangement) kept() int {
	if keep := a.offset + a.limit; keep != 0 {
		return keep
	}
	return 10
}

// findFirst returns the page of an FT.SEARCH sorted by a field the index can
// keep in a column, and how many documents the query matches, when the reply
// needs no more of those than what they are. FT.PROFILE has them all found.
func (r *searchRequest) findFirst(ctx *Context, idx *search.Index, query search.Node) (hits []search.Hit, total int, ok bool, err error) {
	if r.sortBy == "" || r.hasSteps() || r.inKeys != nil || idx.JSON || r.readsMatches(query) || ctx.profiled != nil {
		return nil, 0, false, nil
	}
	keep := math.MaxInt
	if r.limit < keep-r.offset {
		keep = r.offset + r.limit
	}
	by := []search.ColumnStep{{Name: r.sortBy, Source: columnSource(idx.Field(r.sortBy))}}
	docs, total, ok, err := idx.First(ctx.Store, query, r.opts, by, []search.SortKey{{Field: r.sortBy, Desc: r.sortDesc}}, keep, false)
	hits = make([]search.Hit, len(docs))
	for i, d := range docs {
		hits[i].Doc = d
	}
	return hits, total, ok, err
}
