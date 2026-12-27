package command

import (
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// searchRequestFor reads a command's request and checks it against the
// index, before the query is parsed.
func searchRequestFor(ctx *Context, idx *search.Index, kind requestKind) (*searchRequest, error) {
	req, err := readSearchRequest(ctx, kind)
	if err != nil {
		return nil, err
	}
	if err := req.settle(idx, ctx.Writer.IsRESP3()); err != nil {
		return nil, err
	}
	return req, nil
}

// settle refuses what the index cannot answer and fills in what depends on
// it.
func (r *searchRequest) settle(idx *search.Index, resp3 bool) error {
	bad := func(text string) error { return search.CodedError("SEARCH_QUERY_BAD ", text) }
	if r.highlighted {
		if idx.JSON {
			if err := r.hl.checkJSON(idx, r.returns); err != nil {
				return err
			}
		}
		if idx.NoOffsets || idx.NoHighlight {
			return bad("Cannot use HIGHLIGHT/SUMMARIZE because NOOFSETS was specified at index level")
		}
	}
	if r.language != nil {
		if !search.KnownLanguage(*r.language) {
			return bad("No such language")
		}
		r.extra().Language = strings.ToLower(*r.language)
	}
	if r.scorer != nil {
		scorer, err := search.ParseScorer(*r.scorer)
		if err != nil {
			return err
		}
		r.opts.Scorer = scorer
	}
	if r.expand && !resp3 {
		return search.CodedError("SEARCH_VALUE_BAD ", "EXPAND format is only supported with RESP3")
	}
	if r.expand && !idx.JSON {
		return search.CodedError("SEARCH_VALUE_BAD ", "EXPAND format is only supported with JSON")
	}
	if r.returnSet {
		// RETURN's fields come after those HIGHLIGHT and SUMMARIZE named,
		// which it keeps only if it returns them too.
		r.noContent = r.noContent || len(r.returns) == 0
		r.hl.restrictReturn(r.returns)
		r.returns = nil
		for _, f := range r.hl.fields {
			r.returns = append(r.returns, [2]string{f.path, f.name})
		}
	}
	// The filters stand before the query, the numeric ones first. In
	// dialect 1 one on a field that is not of its type matches nothing.
	for _, f := range r.filtersInOrder() {
		node := f.node
		if r.dialect() == 1 && !f.fits(idx.NamedField(f.field)) {
			node = search.EmptyNode()
		}
		extra := r.extra()
		extra.Filters = append(extra.Filters, node)
	}
	return nil
}

// extra returns the request's QueryExtras, made on first use.
func (r *searchRequest) extra() *search.QueryExtras {
	if r.opts.Extra == nil {
		r.opts.Extra = &search.QueryExtras{}
	}
	return r.opts.Extra
}

func (r *searchRequest) filtersInOrder() []fieldFilter {
	var numeric, geo []fieldFilter
	for _, f := range r.filters {
		if f.geo {
			geo = append(geo, f)
		} else {
			numeric = append(numeric, f)
		}
	}
	return append(numeric, geo...)
}

// fits reports whether the filter is one for the field.
func (f *fieldFilter) fits(field *search.Field) bool {
	want := search.FieldNumeric
	if f.geo {
		want = search.FieldGeo
	}
	return field != nil && field.Type == want
}

// checkFilters refuses, once the query is parsed, a FILTER or GEOFILTER on a
// field that is not of its type, and a circle that is none.
func (r *searchRequest) checkFilters(idx *search.Index) error {
	bad := func(text string) error { return search.CodedError("SEARCH_QUERY_BAD ", text) }
	for _, f := range r.filtersInOrder() {
		field := idx.NamedField(f.field)
		switch fits := f.fits(field); {
		case !fits && r.dialect() == 1:
		case field == nil && f.geo:
			return bad("Unknown Field, field: " + f.field)
		case field == nil:
			return bad("Unknown Field '" + f.field + "'")
		case !fits && f.geo:
			return bad("Field is not a geo field, field: " + f.field)
		case !fits:
			return bad("Field is not a numeric field, field: " + f.field)
		case !f.geo:
		case f.lon < -180 || f.lon > 180 || f.lat < -90 || f.lat > 90:
			return search.CodedError("SEARCH_SYNTAX ", "Invalid GeoFilter lat/lon")
		case f.radius <= 0:
			return search.CodedError("SEARCH_SYNTAX ", "Invalid GeoFilter radius")
		}
	}
	return nil
}

// checkSortKey refuses a SORTBY property that is neither in the schema nor
// yielded by the query, for a search without steps that could make it. A
// search that only counts does not sort.
func (r *searchRequest) checkSortKey(idx *search.Index, query search.Node) error {
	if !r.sortSet || r.limit == 0 || idx.NamedField(r.sortBy) != nil {
		return nil
	}
	for _, y := range search.Yields(query) {
		if y == r.sortBy {
			return nil
		}
	}
	return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property `"+r.sortBy+"` not loaded nor in schema")
}

// checkReply checks the fields HIGHLIGHT and SUMMARIZE name, if the reply
// sends any.
func (r *searchRequest) checkReply(idx *search.Index) error {
	if r.noContent || r.limit == 0 || !r.hl.active() {
		return nil
	}
	return r.hl.checkSummarized(idx, r, r.sortBy)
}

// hasSteps reports whether a search has an APPLY, LOAD or FILTER step.
func (r *searchRequest) hasSteps() bool {
	for k := range r.steps {
		s := &r.steps[k]
		if s.kind != arrangeStep {
			return true
		}
	}
	return false
}

// checkSteps checks what the steps read and write, without rows.
func (r *searchRequest) checkSteps(st *store.Store, idx *search.Index, query search.Node) error {
	if !r.searching {
		_, err := newAggregation(st, idx, r, query, foundDocuments{})
		return err
	}
	var err error
	if r.hasSteps() {
		_, err = newStepSearch(idx, r, query, nil)
	} else {
		err = r.checkSortKey(idx, query)
	}
	if err != nil {
		return err
	}
	return r.checkReply(idx)
}

// stepNames are the names the steps from i on write with APPLY, up to the
// next GROUPBY.
func (r *searchRequest) stepNames(i int) []string {
	var names []string
	for ; i < len(r.steps) && r.steps[i].kind != groupStep; i++ {
		if r.steps[i].kind == applyStep {
			names = append(names, r.steps[i].name)
		}
	}
	return names
}

// stepProperties are the properties the steps read of the documents, false when
// they load whole ones: neither a value a step made nor, after a GROUPBY,
// anything.
func (r *searchRequest) stepProperties() ([]string, bool) {
	var names, made []string
	add := func(name string) {
		if name = strings.TrimPrefix(name, "@"); !slices.Contains(names, name) && !slices.Contains(made, name) {
			names = append(names, name)
		}
	}
	for k := range r.steps {
		s := &r.steps[k]
		if s.all {
			return nil, false
		}
		for _, l := range s.loads {
			add(l[0])
			if l[1] != l[0] {
				made = append(made, l[1])
			}
		}
		if s.kind == applyStep || s.kind == filterStep {
			if expr, err := search.ParseExpr(s.expr); err == nil {
				for _, name := range expr.Properties() {
					add(name)
				}
			}
		}
		if s.kind == applyStep {
			made = append(made, s.name)
		}
		for _, k := range s.arrange.keys {
			add(k.Field)
		}
		for _, name := range s.props {
			add(name)
		}
		for _, red := range s.reducers {
			// A reducer takes a property with or without '@'.
			for _, arg := range red.Args {
				add(cString(arg))
			}
		}
		if s.kind == groupStep {
			break
		}
	}
	return names, true
}
