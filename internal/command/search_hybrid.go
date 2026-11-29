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
// It follows RediSearch 8.10's src/hybrid: the text subquery keeps the
// WINDOW best by score, the vector one yields as RediSearch's vector
// iterators do, the merger yields documents in its hash table's order,
// and the tail's lookup table decides which fields a row has and in which
// order they are sent.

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
	load    *hcur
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
	cursor    cursorSettings
	grouped   bool

	err error // the first error a callback set
}

func (h *hybridRequest) setErr(code, msg string) {
	if h.err == nil {
		h.err = hybridError(code, msg)
	}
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
	start := time.Now()
	name := ctx.ArgString(0)
	idx, ok := searchIndexesFor(ctx).Get(name)
	if !ok {
		return ctx.WriteError(hybridError(hcNoIndex, "Index not found: "+name))
	}
	args := make([]string, ctx.ArgCount()-1)
	for i := range args {
		args[i] = ctx.ArgString(i + 1)
	}
	h, err := parseHybrid(args)
	if err != nil {
		return ctx.WriteError(err)
	}
	run, err := h.prepare(ctx, idx)
	if err != nil {
		return ctx.WriteError(err)
	}
	return run.execute(ctx, start)
}

// parseHybrid reads the arguments after the index name.
func parseHybrid(args []string) (*hybridRequest, error) {
	c := &hcur{args: args, end: len(args)}
	h := &hybridRequest{k: hybridDefaultK, window: hybridDefaultWindow, constant: hybridDefaultConstant}
	// The subqueries count, which may be left out.
	if n, rc := c.unsigned(true); rc == acOK {
		if n != 2 {
			return nil, hybridError(hcParse, "FT.HYBRID currently supports only two subqueries")
		}
		if !c.advanceIf("SEARCH") {
			return nil, hybridError(hcSyntax, "SEARCH keyword is required")
		}
	} else if !c.advanceIf("SEARCH") {
		return nil, hybridError(hcSyntax, "Invalid subqueries count: expected an unsigned integer")
	}
	if err := h.parseSearch(c); err != nil {
		return nil, err
	}
	if err := h.parseVector(c); err != nil {
		return nil, err
	}
	if err := h.parseOptions(c); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *hybridRequest) parseSearch(c *hcur) error {
	q, rc := c.str()
	if rc != acOK {
		return hybridError(hcParse, "No query string provided for SEARCH")
	}
	h.query = q
	for !c.atEnd() {
		w := c.peek()
		switch {
		case strings.EqualFold(w, "SCORER"), strings.EqualFold(w, "YIELD_SCORE_AS"):
			c.pos++
			v, rc := c.str()
			if rc != acOK {
				return hybridError(hcParse, "Bad arguments for "+strings.ToUpper(w)+": "+acStrerror(rc))
			}
			if strings.EqualFold(w, "SCORER") {
				h.scorer = v
			} else {
				h.textAlias, h.hasTAlias = v, true
			}
		case strings.EqualFold(w, "VSIM"):
			return nil
		case strings.EqualFold(w, "DIALECT"):
			return hybridError(hcParse, hybridDialectError)
		default:
			return hybridError(hcUnknownArg, "Unknown argument `"+cString(w)+"` in SEARCH")
		}
	}
	return nil
}

func expectedArgsError(expected int64, provided int) error {
	verb := "were"
	if provided == 1 {
		verb = "was"
	}
	return hybridError(hcSyntax, fmt.Sprintf("Expected arguments %d, but %d %s provided", expected, provided, verb))
}

// clauseCount reads KNN's or RANGE's argument count.
func clauseCount(c *hcur) (int64, error) {
	if c.atEnd() {
		return 0, hybridError(hcParse, "Missing argument count")
	}
	n, rc := c.unsigned(false)
	if rc != acOK {
		return 0, hybridError(hcParse, "Invalid argument count: expected an unsigned integer")
	}
	if n == 0 || n%2 != 0 {
		return 0, hybridError(hcSyntax, fmt.Sprintf("Invalid argument count: %d (must be a positive even number for key/value pairs)", n))
	}
	return n, nil
}

func (h *hybridRequest) parseVector(c *hcur) error {
	if !c.advanceIf("VSIM") {
		return hybridError(hcSyntax, "VSIM argument is required")
	}
	f, rc := c.str()
	if rc != acOK {
		return hybridError(hcSyntax, "Missing vector field name")
	}
	if f == "" || f[0] != '@' {
		return hybridError(hcSyntax, "Missing @ prefix for vector field name")
	}
	h.field = cString(f[1:])
	v, rc := c.str()
	if rc != acOK {
		return hybridError(hcSyntax, "Missing vector argument")
	}
	if v == "" || v[0] != '$' {
		return hybridError(hcSyntax, "Invalid vector argument, expected a parameter name starting with $")
	}
	h.vecParam = v[1:]
	if c.atEnd() {
		return nil
	}
	switch {
	case c.advanceIf("KNN"):
		n, err := clauseCount(c)
		if err != nil {
			return err
		}
		hasK, hasEF, hasRatio := false, false, false
		for i := int64(0); i < n; i += 2 {
			if c.atEnd() {
				return expectedArgsError(n, int(i))
			}
			switch {
			case c.advanceIf("K"):
				if hasK {
					return hybridError(hcParamDup, "Duplicate K argument")
				}
				if c.atEnd() {
					return hybridError(hcParse, "Missing argument value for K")
				}
				k, rc := c.longLong(false, true, false)
				if rc != acOK {
					return hybridError(hcSyntax, "Invalid K value")
				}
				h.k, hasK = k, true
			case c.advanceIf("EF_RUNTIME"):
				if hasEF {
					return hybridError(hcParamDup, "Duplicate EF_RUNTIME argument")
				}
				if c.atEnd() {
					return hybridError(hcParse, "Missing argument value for EF_RUNTIME")
				}
				if _, rc := c.longLong(false, true, true); rc != acOK {
					return hybridError(hcSyntax, "Invalid EF_RUNTIME value")
				}
				s, _ := c.str()
				h.vecParams = append(h.vecParams, [2]string{"EF_RUNTIME", s})
				hasEF = true
			case c.advanceIf("SHARD_K_RATIO"):
				if hasRatio {
					return hybridError(hcParamDup, "Duplicate SHARD_K_RATIO argument")
				}
				if c.atEnd() {
					return hybridError(hcParse, "Missing argument value for SHARD_K_RATIO")
				}
				s, _ := c.str()
				r, ok := cStrtod(s)
				if !ok || s == "" || math.IsInf(r, 0) {
					return hybridError(hcQueryBad, "Invalid shard k ratio value '"+cString(s)+"'")
				}
				if r <= 0 || r > 1 {
					return hybridError(hcQueryBad, "Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got "+formatCG(r)+")")
				}
				hasRatio = true
			default:
				return hybridError(hcUnknownArg, "Unknown argument `"+cString(c.peek())+"` in KNN")
			}
		}
		if !hasK {
			return hybridError(hcParse, "Missing required argument K")
		}
	case c.advanceIf("RANGE"):
		h.isRange = true
		n, err := clauseCount(c)
		if err != nil {
			return err
		}
		hasRadius, hasEps := false, false
		for i := int64(0); i < n; i += 2 {
			if c.atEnd() {
				return expectedArgsError(n, int(i))
			}
			switch {
			case c.advanceIf("RADIUS"):
				if hasRadius {
					return hybridError(hcParamDup, "Duplicate RADIUS argument")
				}
				if c.atEnd() {
					return hybridError(hcParse, "Missing argument value for RADIUS")
				}
				r, rc := c.double(true, false, false)
				if rc != acOK {
					return hybridError(hcSyntax, "Invalid RADIUS value")
				}
				h.radius, hasRadius = r, true
			case c.advanceIf("EPSILON"):
				if hasEps {
					return hybridError(hcParamDup, "Duplicate EPSILON argument")
				}
				if c.atEnd() {
					return hybridError(hcParse, "Missing argument value for EPSILON")
				}
				e, rc := c.double(true, false, true)
				if rc != acOK || e == 0 {
					return hybridError(hcSyntax, "Invalid EPSILON value")
				}
				s, _ := c.str()
				h.vecParams = append(h.vecParams, [2]string{"EPSILON", s})
				hasEps = true
			default:
				return hybridError(hcUnknownArg, "Unknown argument `"+cString(c.peek())+"` in RANGE")
			}
		}
		if !hasRadius {
			return hybridError(hcParse, "Missing required argument RADIUS")
		}
	}
	if c.advanceIf("FILTER") {
		if c.atEnd() {
			return hybridError(hcParse, "Missing argument count for FILTER")
		}
		count, rc := c.ulonglong()
		if rc != acOK {
			h.filter, _ = c.str()
		} else {
			fc, rc := c.slice(uint64(count))
			if rc != acOK {
				return hybridError(hcSyntax, fmt.Sprintf("Not enough arguments in FILTER, specified %d but provided only %d", count, c.remaining()))
			}
			q, rc := fc.str()
			if rc != acOK {
				return hybridError(hcParse, "Missing filter-expression for FILTER")
			}
			h.filter = q
			p := newArgParser(fc, "FILTER")
			p.add(&apDef{name: "POLICY", typ: apString, allowed: []string{"ADHOC", "BATCHES"}, callback: func(_ *argParser, v apValue) {
				h.vecParams = append(h.vecParams, [2]string{"HYBRID_POLICY", v.s})
			}})
			p.add(&apDef{name: "BATCH_SIZE", typ: apString, callback: func(_ *argParser, v apValue) {
				h.vecParams = append(h.vecParams, [2]string{"BATCH_SIZE", v.s})
			}})
			if !p.parse() {
				return hybridError(hcParse, p.err)
			}
		}
		h.hasFilter = true
	}
	for !c.atEnd() && c.advanceIf("YIELD_SCORE_AS") {
		if h.hasVAlias {
			return hybridError(hcParamDup, "Duplicate YIELD_SCORE_AS argument")
		}
		if c.atEnd() {
			return hybridError(hcParse, "Missing argument value for YIELD_SCORE_AS")
		}
		h.vecAlias, _ = c.str()
		h.hasVAlias = true
	}
	if c.advanceIf("DIALECT") {
		return hybridError(hcParse, hybridDialectError)
	}
	return nil
}

// formatCG is C's %g.
func formatCG(f float64) string {
	s := strconv.FormatFloat(f, 'g', 6, 64)
	if strings.Contains(s, "e") {
		mant, exp, _ := strings.Cut(s, "e")
		if strings.Contains(mant, ".") {
			mant = strings.TrimRight(strings.TrimRight(mant, "0"), ".")
		}
		sign := exp[0]
		digits := exp[1:]
		if len(digits) < 2 {
			digits = "0" + digits
		}
		return mant + "e" + string(sign) + digits
	}
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// varArgsClause reads the counted block of COMBINE's method.
func varArgsClause(c *hcur, clause string) (*hcur, error) {
	n, rc := c.unsigned(false)
	switch {
	case rc == acNoArg:
		return nil, hybridError(hcParse, "Missing "+clause+" argument count")
	case rc != acOK:
		return nil, hybridError(hcParse, "Invalid "+clause+" argument count, error: "+acStrerror(rc))
	case n%2 != 0:
		return nil, hybridError(hcParse, clause+" expects pairs of key value arguments, argument count must be an even number")
	}
	s, rc := c.slice(uint64(n))
	if rc != acOK {
		return nil, hybridError(hcSyntax, fmt.Sprintf("Not enough arguments in %s, specified %d but provided only %d", clause, n, c.remaining()))
	}
	return s, nil
}

func (h *hybridRequest) combine(p *argParser, method string) {
	h.linear = strings.EqualFold(method, "LINEAR")
	c := p.c
	block, err := varArgsClause(c, strings.ToUpper(method))
	if err != nil {
		if h.err == nil {
			h.err = err
		}
		return
	}
	bp := newArgParser(block, strings.ToUpper(method))
	var alias string
	hasAlias := false
	window := int64(hybridDefaultWindow)
	var alpha, beta float64
	constant := float64(hybridDefaultConstant)
	if h.linear {
		bp.add(&apDef{name: "ALPHA", typ: apDouble, callback: func(_ *argParser, v apValue) { alpha = v.d }})
		bp.add(&apDef{name: "BETA", typ: apDouble, callback: func(_ *argParser, v apValue) { beta = v.d }})
		bp.add(&apDef{name: "YIELD_SCORE_AS", typ: apString, callback: func(_ *argParser, v apValue) { alias, hasAlias = v.s, true }})
		bp.add(&apDef{name: "WINDOW", typ: apInt, hasRange: true, lo: 1, hi: math.MaxInt64, callback: func(_ *argParser, v apValue) { window = v.n }})
	} else {
		bp.add(&apDef{name: "CONSTANT", typ: apDouble, callback: func(_ *argParser, v apValue) { constant = v.d }})
		bp.add(&apDef{name: "WINDOW", typ: apInt, hasRange: true, lo: 1, hi: math.MaxInt64, callback: func(_ *argParser, v apValue) { window = v.n }})
		bp.add(&apDef{name: "YIELD_SCORE_AS", typ: apString, callback: func(_ *argParser, v apValue) { alias, hasAlias = v.s, true }})
	}
	if !bp.parse() {
		h.setErr(hcParse, bp.err)
		return
	}
	if h.linear {
		hasA, hasB := bp.wasParsed("ALPHA"), bp.wasParsed("BETA")
		if hasA != hasB {
			if hasA {
				h.setErr(hcSyntax, "Missing value for BETA")
			} else {
				h.setErr(hcSyntax, "Missing value for ALPHA")
			}
			return
		}
		if !hasA {
			alpha, beta = hybridDefaultAlpha, hybridDefaultBeta
		}
		h.alpha, h.beta = alpha, beta
	} else {
		h.constant = constant
	}
	h.window = window
	if hasAlias {
		h.scoreAlias, h.hasSAlias = alias, true
	}
	if c.advanceIf("YIELD_SCORE_AS") {
		if hasAlias {
			h.setErr(hcParse, "YIELD_SCORE_AS specified more than once")
			return
		}
		if c.atEnd() {
			h.setErr(hcParse, "Missing argument value for YIELD_SCORE_AS")
			return
		}
		h.scoreAlias, _ = c.str()
		h.hasSAlias = true
	}
}

// extractKeyName strips a property's @, as RediSearch's ExtractKeyName
// does with a strict prefix.
func extractKeyName(s, where string) (string, error) {
	switch {
	case strings.HasPrefix(s, "@"):
		return s[1:], nil
	case strings.HasPrefix(s, "$"):
		return s, nil
	}
	return "", hybridError(hcParse, "Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: "+cString(s)+" in "+where)
}

func (h *hybridRequest) parseOptions(c *hcur) error {
	p := newArgParser(c, "HybridOptionalArgs")
	maxResults := search.MaxSearchResults()
	if maxResults < 0 {
		maxResults = 1000000
	}
	explain, grouped := false, false
	p.add(&apDef{name: "LIMIT", typ: apSubArgs, minArgs: 2, maxArgs: 2, callback: func(_ *argParser, v apValue) {
		off, rc := v.sub.bounded(0, math.MaxInt64, true, false)
		if rc != acOK {
			h.setErr(hcParse, "LIMIT offset must be a non-negative integer")
			return
		}
		num, rc := v.sub.bounded(0, math.MaxInt64, true, false)
		if rc != acOK {
			h.setErr(hcParse, "LIMIT count must be a non-negative integer")
			return
		}
		switch {
		case num == 0 && off != 0:
			h.setErr(hcLimit, "The `offset` of the LIMIT must be 0 when `num` is 0")
			return
		case num == 0:
			h.noRows = true
		case num > maxResults:
			h.setErr(hcLimit, fmt.Sprintf("LIMIT exceeds maximum of %d", maxResults))
			return
		case off > math.MaxInt64-num:
			h.setErr(hcParse, "LIMIT offset + count overflow")
			return
		}
		a := h.arrange()
		a.limited, a.offset, a.limit = true, off, num
	}})
	p.add(&apDef{name: "SORTBY", typ: apSubArgs, minArgs: 1, maxArgs: -1, callback: func(_ *argParser, v apValue) {
		if h.nosort {
			h.setErr(hcParse, "NOSORT is not allowed with SORTBY")
			return
		}
		a := h.arrange()
		for !v.sub.atEnd() {
			f, _ := v.sub.str()
			name, err := extractKeyName(f, "SORTBY")
			if err != nil {
				if h.err == nil {
					h.err = err
				}
				return
			}
			k := search.SortKey{Field: cString(name)}
			if !v.sub.atEnd() {
				switch {
				case strings.EqualFold(v.sub.peek(), "ASC"):
					v.sub.pos++
				case strings.EqualFold(v.sub.peek(), "DESC"):
					v.sub.pos++
					k.Desc = true
				}
			}
			a.keys = append(a.keys, k)
		}
	}})
	p.add(&apDef{name: "NOSORT", typ: apFlag, callback: func(_ *argParser, _ apValue) {
		h.nosort = true
		for _, st := range h.plan {
			if st.kind == hsArrange {
				if len(st.keys) > 0 {
					h.setErr(hcParse, "NOSORT is not allowed with SORTBY")
				}
				break
			}
		}
	}})
	p.add(&apDef{name: "WITHCURSOR", typ: apFlag, callback: func(p *argParser, _ apValue) {
		h.cursor.on = true
		for !p.c.atEnd() {
			w := strings.ToUpper(p.c.peek())
			if w != "MAXIDLE" && w != "COUNT" {
				break
			}
			p.c.pos++
			n, rc := p.c.unsigned(true)
			if rc != acOK {
				h.setErr(hcParse, "Bad arguments for "+w+": "+acStrerror(rc))
				return
			}
			if w == "COUNT" {
				h.cursor.count = int(n)
			} else {
				h.cursor.maxIdle = time.Duration(n) * time.Millisecond
			}
		}
		if h.cursor.maxIdle == 0 || h.cursor.maxIdle > search.CursorMaxIdle() {
			h.cursor.maxIdle = search.CursorMaxIdle()
		}
	}})
	p.add(&apDef{name: "PARAMS", typ: apSubArgs, minArgs: 1, maxArgs: -1, callback: func(_ *argParser, v apValue) {
		if v.sub.remaining()%2 != 0 {
			h.setErr(hcAddArgs, "Parameters must be specified in PARAM VALUE pairs")
			return
		}
		params := make(map[string]string)
		for !v.sub.atEnd() {
			k, _ := v.sub.str()
			val, _ := v.sub.str()
			k = cString(k)
			if _, dup := params[k]; dup {
				h.setErr(hcAddArgs, "Duplicate parameter `"+k+"`")
				return
			}
			params[k] = val
		}
		h.params, h.hasParams = params, true
	}})
	p.add(&apDef{name: "TIMEOUT", typ: apLongLong})
	p.add(&apDef{name: "DIALECT", typ: apInt, hasRange: true, lo: 1, hi: 4, callback: func(_ *argParser, _ apValue) {
		h.setErr(hcParse, hybridDialectError)
	}})
	p.add(&apDef{name: "FORMAT", typ: apString, allowed: []string{"STRING", "EXPAND"}, callback: func(_ *argParser, v apValue) {
		h.expand = strings.EqualFold(v.s, "EXPAND")
	}})
	p.add(&apDef{name: "EXPLAINSCORE", typ: apFlag, callback: func(_ *argParser, _ apValue) { explain = true }})
	p.add(&apDef{name: "COMBINE", typ: apString, position: 1, allowed: []string{"RRF", "LINEAR"}, callback: func(p *argParser, v apValue) {
		h.combine(p, v.s)
	}})
	p.add(&apDef{name: "GROUPBY", typ: apSubArgs, minArgs: 0, maxArgs: 1024, callback: func(p *argParser, v apValue) {
		grouped = true
		if v.sub.remaining() == 0 {
			h.setErr(hcParse, "Bad arguments for GROUPBY: Expected at least one property")
			return
		}
		st := &hybridStep{kind: hsGroup}
		for !v.sub.atEnd() {
			prop, _ := v.sub.str()
			if !strings.HasPrefix(prop, "@") {
				h.setErr(hcParse, "Bad arguments for GROUPBY: Unknown property `"+cString(prop)+"`. Did you mean `@"+cString(prop)+"`?")
				return
			}
			st.props = append(st.props, prop)
		}
		h.plan = append(h.plan, st)
		for p.c.advanceIf("REDUCE") {
			fn, rc := p.c.str()
			if rc != acOK {
				h.setErr(hcParse, "Bad arguments for REDUCE: "+acStrerror(rc))
				return
			}
			n, rc := p.c.unsigned(false)
			if rc != acOK {
				h.setErr(hcParse, "Bad arguments for "+cString(fn)+": "+acStrerror(rc))
				return
			}
			sub, rc := p.c.slice(uint64(n))
			if rc != acOK {
				h.setErr(hcParse, "Bad arguments for "+cString(fn)+": "+acStrerror(rc))
				return
			}
			red := search.Reducer{Fn: fn, Args: append([]string{}, sub.args[sub.pos:sub.end]...)}
			if p.c.advanceIf("AS") {
				as, rc := p.c.str()
				if rc != acOK {
					h.setErr(hcParse, "Bad arguments for AS: "+acStrerror(rc))
					return
				}
				red.As = as
			}
			st.reducers = append(st.reducers, red)
		}
	}})
	p.add(&apDef{name: "APPLY", typ: apString, repeatable: true, callback: func(p *argParser, v apValue) {
		st := &hybridStep{kind: hsApply, expr: v.s, alias: v.s}
		if p.c.advanceIf("AS") {
			as, rc := p.c.str()
			if rc != acOK {
				h.setErr(hcParse, "AS needs argument")
				return
			}
			st.alias = as
		}
		h.plan = append(h.plan, st)
	}})
	p.add(&apDef{name: "LOAD", typ: apString, repeatable: true, callback: func(p *argParser, v apValue) {
		st := &hybridStep{kind: hsLoad}
		if v.s == "*" {
			h.loadAll = true
		} else {
			n, ok := cStrtoll(v.s)
			if !ok || n <= 0 || v.s == "" {
				h.setErr(hcParse, "Bad arguments for LOAD: Expected number of fields or `*`")
				return
			}
			sub, rc := p.c.slice(uint64(n))
			if rc != acOK {
				h.setErr(hcParse, "Not enough arguments for LOAD")
				return
			}
			st.load = sub
		}
		st.loadAll = h.loadAll
		h.plan = append(h.plan, st)
	}})
	p.add(&apDef{name: "FILTER", typ: apString, callback: func(_ *argParser, v apValue) {
		h.plan = append(h.plan, &hybridStep{kind: hsFilter, expr: v.s})
	}})
	ok := p.parse()
	if h.err != nil {
		return h.err
	}
	if !ok {
		return hybridError(hcParse, p.err)
	}
	if explain && grouped {
		return hybridError(hcParse, "EXPLAINSCORE is not supported with GROUPBY")
	}
	h.explain, h.grouped = explain, grouped
	return nil
}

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

// hybridQueryError gives a query error RediSearch 8.10's code and words.
func hybridQueryError(err error) error {
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "No such parameter "):
		return hybridError(hcParamNF, "Parameter not found "+strings.TrimPrefix(msg, "No such parameter "))
	case strings.HasPrefix(msg, "Syntax error"), strings.HasPrefix(msg, "Unknown field"):
		return hybridError(hcSyntax, msg)
	case strings.HasPrefix(msg, "Error parsing vector similarity"):
		return hybridError(hcQueryBad, msg)
	case strings.HasPrefix(msg, "Invalid numeric value"):
		return hybridError("SEARCH_NUMERIC_VALUE_INVALID", msg)
	}
	return hybridError(hcSyntax, msg)
}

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
		return nil, hybridQueryError(err)
	}
	if v, _ := search.HybridCheck(text); v {
		return nil, hybridError("SEARCH_VECTOR_NOT_ALLOWED", "Vector expressions are not allowed in FT.HYBRID SEARCH")
	}
	if err := idx.CheckEmptyTags(text); err != nil {
		return nil, hybridQueryError(err)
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
		if err != nil && !strings.HasPrefix(err.Error(), "No such parameter") {
			return nil, hybridQueryError(err)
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
		return nil, hybridQueryError(filterErr)
	}
	blob, ok := params[cString(h.vecParam)]
	if !ok {
		return nil, hybridError(hcParamNF, "Parameter not found `"+cString(h.vecParam)+"`")
	}
	if filterErr != nil {
		return nil, hybridQueryError(filterErr)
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
			return nil, hybridQueryError(err)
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
		run.loads = []*hybridStep{{kind: hsLoad, load: &hcur{args: []string{"@__key", "@__score"}, end: 2}}}
	}
	run.textKeys = &hlookup{idx: idx}
	if h.hasTAlias {
		run.textKeys.write(cString(h.textAlias), false)
	}
	if err := run.addLoads(run.textKeys); err != nil {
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
		if err := h.vectorOptions(f, &vq); err != nil {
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
	if err := run.addLoads(run.vecKeys); err != nil {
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
		return nil, hybridQueryError(err)
	}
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
		return nil, hybridQueryError(err)
	}
	run.vecHits = vhits
	return run, nil
}

// addLoads adds the LOAD steps' keys to a subquery's lookup.
func (run *hybridRun) addLoads(l *hlookup) error {
	for _, st := range run.loads {
		if st.load == nil {
			continue
		}
		c := &hcur{args: st.load.args, pos: st.load.pos, end: st.load.end}
		for !c.atEnd() {
			raw, _ := c.str()
			path, err := extractKeyName(raw, "LOAD")
			if err != nil {
				return err
			}
			name := path
			if c.advanceIf("AS") {
				as, rc := c.str()
				if rc != acOK {
					return hybridError(hcParse, "LOAD path AS name - must be accompanied with NAME")
				}
				if strings.EqualFold(as, "AS") {
					return hybridError(hcParse, "Alias for LOAD cannot be `AS`")
				}
				name = as
			}
			l.load(cString(name), cString(path))
		}
	}
	return nil
}

// vectorOptions checks the vector iterator's options as the vector
// library resolves them, in order.
func (h *hybridRequest) vectorOptions(f *search.Field, vq *search.HybridVectorQuery) error {
	suffix := " (Error parsing vector similarity parameters)"
	hnsw := f.Vector.Algorithm == "HNSW"
	adhoc, batch := false, false
	for _, p := range h.vecParams {
		switch p[0] {
		case "EF_RUNTIME", "EPSILON":
			if !hnsw {
				return hybridError(hcOption, "Invalid option"+suffix)
			}
		case "BATCH_SIZE":
			if h.isRange {
				return hybridError("SEARCH_HYBRID_ATTR_NON_HYBRID", "hybrid query attributes were sent for a non-hybrid query"+suffix)
			}
			n, ok := cStrtoll(p[1])
			if !ok || n <= 0 || p[1] == "" {
				return hybridError(hcBadVal, "Invalid value was given"+suffix)
			}
			if adhoc {
				return hybridError("SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT", "'batch size' is irrelevant for the selected policy"+suffix)
			}
			batch = true
			vq.BatchSize = int(min(n, math.MaxInt32))
		case "HYBRID_POLICY":
			if h.isRange {
				return hybridError("SEARCH_HYBRID_ATTR_NON_HYBRID", "hybrid query attributes were sent for a non-hybrid query"+suffix)
			}
			if strings.EqualFold(p[1], "ADHOC") {
				if batch {
					return hybridError("SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT", "'batch size' is irrelevant for the selected policy"+suffix)
				}
				adhoc = true
				vq.Batches = false
			} else {
				vq.Batches = true
			}
		}
	}
	if batch && !adhoc {
		vq.Batches = true
	}
	return nil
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
				if strings.HasPrefix(err.Error(), "SEARCH_") {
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
	for i, name := range src.Names {
		if l.find(name) == nil {
			l.keys = append(l.keys, &hkey{name: name})
		}
		if _, ok := r.Value(name); !ok {
			r.Set(name, src.Values[i])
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
	var subRows [2][]*search.Row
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
			subRows[s] = append(subRows[s], r)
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
	if h.cursor.on {
		return run.replyCursors(ctx, subRows)
	}
	order = search.HybridOrder(order, 2*window)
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
			for _, name := range src.Names {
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
	var lastID int64
	if len(rows) > 0 {
		lastID = rows[len(rows)-1].id
	}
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
			// The reply's total is taken when its first row comes out:
			// rows a last run of steps drops after that still count.
			final := end == len(run.steps)-1
			emitted := false
			kept := rows[:0]
		rowLoop:
			for _, hr := range rows {
				for _, st := range run.steps[si : end+1] {
					if st.kind == hsFilter {
						lastID = hr.id
						keep, ok := st.expr.Keep(hr.r, state)
						if !ok {
							if err := fail(run.evalErr(state)); err != nil {
								return nil, total, "", err
							}
							break rowLoop
						}
						if !keep {
							if !final || !emitted {
								total--
							}
							continue rowLoop
						}
						continue
					}
					if !st.expr.Apply(hr.r, st.out.name, state) {
						if err := fail(run.evalErr(state)); err != nil {
							return nil, total, "", err
						}
						break rowLoop
					}
				}
				kept = append(kept, hr)
				emitted = true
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
			out, err := search.GroupExact(in, props, reducers)
			if err != nil {
				return nil, total, "", hybridError(hcReducerNF, err.Error())
			}
			rows = make([]*hrow, len(out))
			for i, r := range out {
				r.Detach()
				if i == 0 {
					r.SetDocID(lastID)
				}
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
			if len(rows) > 0 {
				lastID = rows[len(rows)-1].id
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
					return errors.New(missingValueMsg + "(null)") //nolint:staticcheck // RediSearch's reply text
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
		list := []*resp.Value{}
		for _, item := range r.ListItems(name) {
			if item.Null {
				list = append(list, resp.NullBulkString())
			} else {
				list = append(list, resp.BulkString(item.Value))
			}
		}
		return resp.ArrayValue(list)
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
	if resp3 {
		return ctx.WriteValue(resp.PairsValue(kv))
	}
	return ctx.WriteValue(resp.ArrayValue(kv))
}

// replyCursors answers WITHCURSOR with a cursor on each subquery's rows,
// which FT.CURSOR READ sends as FT.AGGREGATE rows.
func (run *hybridRun) replyCursors(ctx *Context, subRows [2][]*search.Row) error {
	resp3 := ctx.Writer.IsRESP3()
	manager := searchIndexesFor(ctx)
	var kv []*resp.Value
	for s, name := range []string{"SEARCH", "VSIM"} {
		l := run.textKeys
		if s == 1 {
			l = run.vecKeys
		}
		var order []string
		for _, k := range l.keys {
			if !k.hidden {
				order = append(order, k.name)
			}
		}
		entries := make([][]*resp.Value, 0, len(subRows[s]))
		for _, r := range subRows[s] {
			for _, k := range l.keys {
				if k.hidden {
					r.Remove(k.name)
				}
			}
			entries = append(entries, []*resp.Value{aggregateRowReply(r, resp3, order)})
		}
		c, err := manager.ReserveCursor(run.idx, run.h.cursor.maxIdle, &searchResults{entries: entries, total: len(entries)})
		if err != nil {
			return ctx.WriteError(err)
		}
		c.Chunk = run.h.cursor.count
		if c.Chunk == 0 {
			c.Chunk = search.CursorReadSize
		}
		manager.PauseCursor(c)
		kv = append(kv, resp.SimpleString(name), resp.IntegerValue(int64(c.ID)))
	}
	kv = append(kv, resp.SimpleString("warnings"), resp.ArrayValue([]*resp.Value{}))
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
