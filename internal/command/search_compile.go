package command

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// FT.SEARCH's and FT.AGGREGATE's arguments are checked as RediSearch's
// AREQ_Compile reads them, once the index is known and before the query
// is parsed: the query's options (parseQueryArgs), the options any place
// takes (handleCommonArgs), then the steps. The first malformed argument,
// in argument order, is the reply.

// compiledArgs is what the checks after AREQ_Compile need from it.
type compiledArgs struct {
	// language is LANGUAGE's argument, when given.
	language    string
	languageSet bool
	scorer      string
	// expand is FORMAT EXPAND.
	expand bool
	// dialect is the last DIALECT, 0 when none is given.
	dialect int
	// highlight is set by a HIGHLIGHT or SUMMARIZE clause, and summaries
	// holds what they ask for; returned are RETURN's fields.
	highlight  bool
	summaries  fieldList
	returned   [][2]string
	withScores bool
	addScores  bool
	// optimize is RediSearch's QEXEC_OPTIMIZE: WITHOUTCOUNT, or dialect 4
	// without WITHCOUNT.
	optimize, optimizeSet bool
	// spans maps the index of each option's or step's first argument to
	// that of its last.
	spans map[int]int
	// steps are the spans that are steps: GROUPBY, APPLY, FILTER and LOAD
	// after the query's options.
	steps map[int]bool
	// required are the names the last _REQUIRED_FIELDS gave: each reply
	// row sends their values before its fields, as RediSearch's shards
	// send them to a coordinator.
	required []string
}

// rsLanguages are the languages RSLanguage_Find knows.
var rsLanguages = map[string]bool{
	"arabic": true, "armenian": true, "basque": true, "catalan": true, "danish": true, "dutch": true,
	"english": true, "finnish": true, "french": true, "german": true, "greek": true, "hindi": true,
	"hungarian": true, "indonesian": true, "irish": true, "italian": true, "lithuanian": true,
	"nepali": true, "norwegian": true, "portuguese": true, "romanian": true, "russian": true,
	"serbian": true, "spanish": true, "swedish": true, "tamil": true, "turkish": true, "yiddish": true,
	"chinese": true,
}

func badArgs(name string, rc int) error {
	return search.CodedError("SEARCH_PARSE_ARGS ", "Bad arguments for "+cString(name)+": "+acStrerror(rc))
}

// searchArgCursor is a cursor over the arguments after the index name,
// the query first, as RediSearch's request reads them.
func searchArgCursor(ctx *Context) *hcur {
	args := make([]string, ctx.ArgCount()-1)
	for i := range args {
		args[i] = ctx.ArgString(i + 1)
	}
	// RediSearch 8.12 reads the request through RedisModuleStrings.
	return &hcur{args: args, pos: 1, end: len(args), rstr: true}
}

// advanceIfC is AC_AdvanceIfMatch: strcasecmp, which stops at a NUL.
func (c *hcur) advanceIfC(word string) bool {
	if c.atEnd() || !strings.EqualFold(cString(c.args[c.pos]), word) {
		return false
	}
	c.pos++
	return true
}

// coalescedInt is AC_GetInt with AC_F_COALESCE: a number that reads only
// as a double is cut to an integer, saturating out of range as RediSearch
// 8.12 does; a NaN is no number.
func (c *hcur) coalescedInt() (int64, int) {
	if c.atEnd() {
		return 0, acNoArg
	}
	v, ok := cStrtoll(c.args[c.pos])
	if c.rstr {
		v, ok = parseRedisInt([]byte(c.args[c.pos]))
	}
	if !ok {
		d, ok := cStrtod(c.args[c.pos])
		if c.rstr {
			d, ok = redisString2d(c.args[c.pos])
		} else if math.IsInf(d, 0) {
			ok = false
		}
		if !ok || d != d {
			return 0, acParse
		}
		switch {
		case d >= 9223372036854775808.0:
			v = math.MaxInt64
		case d < -9223372036854775808.0:
			v = math.MinInt64
		default:
			v = int64(d)
		}
	}
	if v > math.MaxInt32 || v < math.MinInt32 {
		return 0, acELimit
	}
	c.pos++
	return v, acOK
}

// varArgs is AC_GetVarArgs: an unsigned count and that many arguments.
func (c *hcur) varArgs() ([]string, int) {
	n, rc := c.unsigned(false)
	if rc != acOK {
		return nil, rc
	}
	s, rc := c.slice(uint64(n))
	if rc != acOK {
		return nil, rc
	}
	return c.args[s.pos:s.end], acOK
}

// arrangeState is what RediSearch's plan knows of the arrange step a
// SORTBY or LIMIT would reuse: the one after the last GROUPBY.
type arrangeState struct {
	exists, sorted bool
}

// The commands whose arguments compileSearchArgs reads: RediSearch marks
// FT.SEARCH's request a search and FT.AGGREGATE's an aggregation, and
// FT.EXPLAIN's neither until an option of one kind makes it that kind.
const (
	modeSearch = iota
	modeAggregate
	modeExplain
)

// compileSearchArgs checks FT.SEARCH's, FT.AGGREGATE's or FT.EXPLAIN's
// arguments.
func compileSearchArgs(ctx *Context, mode int) (*compiledArgs, error) {
	// isSearch and isAggregate are RediSearch's QEXEC_F_IS_SEARCH and
	// QEXEC_F_IS_AGGREGATE, which options set as they come.
	isSearch, isAggregate := mode == modeSearch, mode == modeAggregate
	c := searchArgCursor(ctx)
	out := &compiledArgs{spans: make(map[int]int), steps: make(map[int]bool)}
	// The cursor's index i is the command's argument i+1.
	prev := -1
	mark := func() {
		if prev >= 0 && c.pos > prev {
			out.spans[prev+1] = c.pos
		}
		prev = c.pos
	}
	var arrange arrangeState
	paramsSet := false
	withScores, explainScore, addScores := false, false, false
	var returns []string
	returnSet := false
	emptyFilterValue := false

	common := func() (bool, error) {
		switch {
		case c.advanceIfC("LIMIT"):
			arrange.exists = true
			if c.remaining() < 2 {
				return true, errLimitArity
			}
			off, rc := c.ulonglong()
			if rc != acOK {
				return true, errLimitNumber
			}
			num, rc := c.ulonglong()
			if rc != acOK {
				return true, errLimitNumber
			}
			return true, checkLimit(uint64(off), uint64(num), isSearch)
		case c.advanceIfC("SORTBY"):
			if arrange.sorted {
				if isSearch {
					return true, errors.New("Multiple SORTBY steps are not allowed") //nolint:staticcheck // RediSearch's reply text
				}
				return true, errors.New("Multiple SORTBY steps are not allowed. Sort multiple fields in a single step") //nolint:staticcheck // RediSearch's reply text
			}
			keys, hasMax, err := parseSortbyArgs(c, isSearch)
			if err != nil {
				return true, err
			}
			if keys > 0 || arrange.exists || hasMax {
				arrange.exists, arrange.sorted = true, true
			}
		case c.advanceIfC("TIMEOUT"):
			if c.remaining() < 1 {
				return true, errors.New("Need argument for TIMEOUT") //nolint:staticcheck // RediSearch's reply text
			}
			if _, rc := c.longLong(true, false, false); rc != acOK {
				return true, errors.New("TIMEOUT requires a non negative integer") //nolint:staticcheck // RediSearch's reply text
			}
		case c.advanceIfC("WITHCURSOR"):
			if err := checkCursorSettings(c); err != nil {
				return true, err
			}
		case c.advanceIfC("_NUM_SSTRING"), c.advanceIfC("WITHRAWIDS"):
		case c.advanceIfC("PARAMS"):
			params, rc := c.varArgs()
			if rc != acOK {
				return true, badArgs("PARAMS", rc)
			}
			if paramsSet {
				return true, errors.New("Multiple PARAMS are not allowed. Parameters can be defined only once") //nolint:staticcheck // RediSearch's reply text
			}
			if len(params) == 0 || len(params)%2 != 0 {
				return true, errors.New("Parameters must be specified in PARAM VALUE pairs") //nolint:staticcheck // RediSearch's reply text
			}
			seen := make(map[string]bool, len(params)/2)
			for j := 0; j < len(params); j += 2 {
				name := cString(params[j])
				if seen[name] {
					return true, errors.New("Duplicate parameter `" + name + "`") //nolint:staticcheck // RediSearch's reply text
				}
				seen[name] = true
			}
			paramsSet = true
		case c.advanceIfC("_REQUIRED_FIELDS"):
			names, rc := c.varArgs()
			if rc != acOK {
				return true, badArgs("_REQUIRED_FIELDS", rc)
			}
			out.required = make([]string, len(names))
			for j, name := range names {
				out.required[j] = cString(name)
			}
		case c.advanceIfC("DIALECT"):
			if c.remaining() < 1 {
				return true, errors.New("Need an argument for DIALECT") //nolint:staticcheck // RediSearch's reply text
			}
			d, rc := c.unsigned(true)
			if rc != acOK || d > 4 {
				return true, errors.New("DIALECT requires a non negative integer >=1 and <= 4") //nolint:staticcheck // RediSearch's reply text
			}
			out.dialect = int(d)
			// RediSearch checks this only when DIALECT comes after FORMAT.
			if out.expand && d < 3 {
				return true, errors.New("EXPAND format requires dialect 3 or greater") //nolint:staticcheck // RediSearch's reply text
			}
		case c.advanceIfC("FORMAT"):
			format, rc := c.str()
			if rc != acOK {
				return true, errors.New("Need an argument for FORMAT") //nolint:staticcheck // RediSearch's reply text
			}
			switch strings.ToUpper(cString(format)) {
			case "EXPAND":
				out.expand = true
			case "STRING":
				out.expand = false
			default:
				return true, errors.New("FORMAT " + cString(format) + " is not supported") //nolint:staticcheck // RediSearch's reply text
			}
		case c.advanceIfC("_INDEX_PREFIXES"):
			c.varArgs()
		case c.advanceIfC("BM25STD_TANH_FACTOR"):
			if c.remaining() < 1 {
				return true, errors.New("Need an argument for BM25STD_TANH_FACTOR") //nolint:staticcheck // RediSearch's reply text
			}
			if _, rc := c.bounded(0, math.MaxInt64, true, true); rc != acOK {
				return true, search.CodedError("SEARCH_PARSE_ARGS ", "BM25STD_TANH_FACTOR must be between 1 and 10000 inclusive")
			}
		default:
			return false, nil
		}
		return true, nil
	}

	// The query's options (parseQueryArgs).
query:
	for !c.atEnd() {
		mark()
		word := strings.ToUpper(c.peek())
		if len(word) == len(c.peek()) {
			// AC_ParseArgSpec matches a whole argument.
			switch word {
			case "INFIELDS", "INKEYS", "RETURN":
				c.pos++
				list, rc := c.varArgs()
				if rc != acOK {
					return nil, badArgs(word, rc)
				}
				if word == "RETURN" {
					returns, returnSet = list, true
				}
				continue
			case "SLOP":
				c.pos++
				if _, rc := c.coalescedInt(); rc != acOK {
					return nil, badArgs(word, rc)
				}
				continue
			case "LANGUAGE", "EXPANDER", "SCORER", "PAYLOAD":
				c.pos++
				s, rc := c.str()
				if rc != acOK {
					return nil, badArgs(word, rc)
				}
				switch word {
				case "LANGUAGE":
					out.language, out.languageSet = cString(s), true
				case "SCORER":
					out.scorer = cString(s)
				}
				continue
			case "INORDER", "VERBATIM", "WITHSORTKEYS", "WITHPAYLOADS", "NOCONTENT", "NOSTOPWORDS":
				c.pos++
				continue
			case "WITHSCORES":
				c.pos++
				withScores = true
				continue
			case "ADDSCORES":
				c.pos++
				addScores = true
				continue
			case "EXPLAINSCORE":
				c.pos++
				explainScore = true
				continue
			}
		}
		switch {
		case c.advanceIfC("SUMMARIZE"), c.advanceIfC("HIGHLIGHT"):
			word := strings.ToUpper(cString(c.args[c.pos-1]))
			if isAggregate {
				return nil, errors.New(word + " is not supported on FT.AGGREGATE") //nolint:staticcheck // RediSearch's reply text
			}
			isSearch = true
			last, err := out.summaries.parseSummarize(ctx, c.pos, word == "HIGHLIGHT")
			if err != nil {
				return nil, err
			}
			c.pos = last
			out.highlight = true
		case isSearch && c.advanceIfC("FILTER"):
			if c.remaining() < 3 {
				return nil, errors.New("FILTER requires 3 arguments") //nolint:staticcheck // RediSearch's reply text
			}
			c.pos++
			for k, bound := range []string{"Bad lower range", "Bad upper range"} {
				s := cString(c.args[c.pos])
				c.pos++
				if s == "" {
					emptyFilterValue = true
				}
				if _, _, ok := parseLegacyRange(s, k == 0); !ok {
					return nil, search.CodedError("SEARCH_PARSE_ARGS ", bound+": "+strings.TrimPrefix(s, "("))
				}
			}
		case isSearch && c.advanceIfC("GEOFILTER"):
			if c.remaining() < 5 {
				return nil, errors.New("GEOFILTER requires 5 arguments") //nolint:staticcheck // RediSearch's reply text
			}
			c.pos++
			for _, name := range []string{"<lon>", "<lat>", "<radius>"} {
				v, rc := c.double(false, false, true)
				if rc != acOK {
					return nil, badArgs(name, rc)
				}
				if v == 0 && cString(c.args[c.pos]) == "" {
					emptyFilterValue = true
				}
				c.pos++
			}
			unit, _ := c.str()
			switch strings.ToLower(cString(unit)) {
			case "m", "km", "mi", "ft":
			default:
				return nil, errors.New("Unknown distance unit " + cString(unit)) //nolint:staticcheck // RediSearch's reply text
			}
		case c.advanceIfC("WITHCOUNT"):
			out.optimize, out.optimizeSet = false, true
		case c.advanceIfC("WITHOUTCOUNT"):
			out.optimize, out.optimizeSet = true, true
		default:
			handled, err := common()
			if err != nil {
				return nil, err
			}
			if !handled {
				break query
			}
		}
	}
	mark()
	dialect := out.dialect
	if dialect == 0 {
		dialect = search.DefaultDialect()
	}
	if dialect >= 2 && emptyFilterValue {
		return nil, errors.New("Numeric/Geo filter value/s cannot be empty") //nolint:staticcheck // RediSearch's reply text
	}
	out.withScores, out.addScores = withScores, addScores
	if !out.optimizeSet && dialect >= 4 {
		out.optimize = true
	}
	if explainScore && !withScores {
		return nil, errors.New("EXPLAINSCORE must be accompanied with WITHSCORES") //nolint:staticcheck // RediSearch's reply text
	}
	if isSearch && addScores {
		return nil, errors.New("ADDSCORES is not supported on FT.SEARCH") //nolint:staticcheck // RediSearch's reply text
	}
	if returnSet {
		if isAggregate {
			return nil, errors.New("RETURN is not supported on FT.AGGREGATE") //nolint:staticcheck // RediSearch's reply text
		}
		isSearch = true
		for j := 0; j < len(returns); j++ {
			field := [2]string{returns[j], returns[j]}
			if j+1 < len(returns) && strings.EqualFold(cString(returns[j+1]), "AS") {
				if j+2 >= len(returns) {
					return nil, errors.New("RETURN path AS name - must be accompanied with NAME") //nolint:staticcheck // RediSearch's reply text
				}
				if field[1] = returns[j+2]; strings.EqualFold(cString(field[1]), "AS") {
					return nil, errors.New("Alias for RETURN cannot be `AS`") //nolint:staticcheck // RediSearch's reply text
				}
				j += 2
			}
			out.returned = append(out.returned, field)
		}
	}

	// The steps (AREQ_Compile).
	for !c.atEnd() {
		mark()
		handled, err := common()
		if err != nil {
			return nil, err
		}
		if handled {
			continue
		}
		out.steps[c.pos+1] = true
		switch {
		case c.advanceIfC("GROUPBY"):
			if isSearch {
				return nil, errors.New("option `GROUPBY` is mutually exclusive with simple (i.e. search) options") //nolint:staticcheck // RediSearch's reply text
			}
			props, rc := c.varArgs()
			if rc != acOK {
				return nil, badArgs("GROUPBY", rc)
			}
			for _, p := range props {
				if !strings.HasPrefix(p, "@") {
					p = cString(p)
					return nil, errors.New("Bad arguments for GROUPBY: Unknown property `" + p + "`. Did you mean `@" + p + "`?") //nolint:staticcheck // RediSearch's reply text
				}
			}
			arrange = arrangeState{}
			for c.advanceIfC("REDUCE") {
				name, rc := c.str()
				if rc != acOK {
					// RediSearch formats the GROUPBY count's result here.
					return nil, badArgs("REDUCE", acOK)
				}
				if _, rc := c.varArgs(); rc != acOK {
					return nil, badArgs(name, rc)
				}
				if c.advanceIfC("AS") {
					if _, rc := c.str(); rc != acOK {
						return nil, badArgs("AS", rc)
					}
				}
			}
		case c.advanceIfC("APPLY"), c.advanceIfC("FILTER"):
			apply := strings.EqualFold(cString(c.args[c.pos-1]), "APPLY")
			if _, rc := c.str(); rc != acOK {
				return nil, badArgs("APPLY/FILTER", rc)
			}
			if apply && c.advanceIfC("AS") {
				if _, rc := c.str(); rc != acOK {
					return nil, errors.New("AS needs argument") //nolint:staticcheck // RediSearch's reply text
				}
			}
		case c.advanceIfC("LOAD"):
			_, rc := c.varArgs()
			if rc == acParse {
				s, rc := c.str()
				if rc != acOK {
					return nil, badArgs("LOAD", rc)
				}
				if cString(s) != "*" {
					return nil, errors.New("Bad arguments for LOAD: Expected number of fields or `*`") //nolint:staticcheck // RediSearch's reply text
				}
			} else if rc != acOK {
				return nil, badArgs("LOAD", rc)
			}
		default:
			return nil, fmt.Errorf("Unknown argument `%s` at position %d for <main>", cString(c.peek()), c.pos+2) //nolint:staticcheck // RediSearch's reply text
		}
	}
	mark()
	return out, nil
}

// checkLimit is handleCommonArgs' check of a LIMIT's offset and count.
func checkLimit(off, num uint64, isSearch bool) error {
	// An unlimited maximum is RediSearch's config ceiling, 2^31.
	bound := func(v int64) uint64 {
		if v < 0 {
			return 1 << 31
		}
		return uint64(v)
	}
	maxSearch, maxAggregate := bound(search.MaxSearchResults()), bound(search.MaxAggregateResults())
	switch {
	case num == 0 && off != 0:
		return errLimitOffset
	case num == 0:
	case isSearch && num > maxSearch:
		return fmt.Errorf("LIMIT exceeds maximum of %d", maxSearch)
	case !isSearch && num > maxAggregate:
		return fmt.Errorf("LIMIT exceeds maximum of %d", maxAggregate)
	case off > maxSearch:
		return fmt.Errorf("OFFSET exceeds maximum of %d", maxSearch)
	}
	return nil
}

// parseSortbyArgs is parseSortby: FT.SEARCH's one field and an optional
// ASC or DESC, or FT.AGGREGATE's counted keys and an optional MAX. It
// returns how many keys it read and whether MAX came.
func parseSortbyArgs(c *hcur, legacy bool) (int, bool, error) {
	errBad := errors.New("Bad SORTBY arguments") //nolint:staticcheck // RediSearch's reply text
	if legacy {
		if c.atEnd() {
			return 0, false, errBad
		}
		c.pos++
		if !c.advanceIfC("DESC") {
			c.advanceIfC("ASC")
		}
		if c.advanceIfC("MAX") {
			return 0, false, errors.New("SORTBY MAX is not supported by FT.SEARCH") //nolint:staticcheck // RediSearch's reply text
		}
		return 1, false, nil
	}
	keys, rc := c.varArgs()
	if rc != acOK {
		return 0, false, badArgs("SORTBY", rc)
	}
	n := 0
	for _, s := range keys {
		s = cString(s)
		if strings.HasPrefix(s, "@") {
			if n >= 8 {
				return 0, false, errors.New("Cannot sort by more than 8 fields") //nolint:staticcheck // RediSearch's reply text
			}
			n++
			continue
		}
		if !strings.EqualFold(s, "ASC") && !strings.EqualFold(s, "DESC") {
			return 0, false, errors.New("MISSING ASC or DESC after sort field (" + s + ")") //nolint:staticcheck // RediSearch's reply text
		}
	}
	if c.advanceIfC("MAX") {
		// RediSearch formats the comparison's result, not the code.
		if _, rc := c.unsigned(false); rc != acOK {
			return 0, false, badArgs("MAX", acParse)
		}
		return n, true, nil
	}
	return n, false, nil
}

// checkCursorSettings is parseCursorSettings' AC_ParseArgSpec over
// MAXIDLE and COUNT.
func checkCursorSettings(c *hcur) error {
	for !c.atEnd() {
		word := strings.ToUpper(c.peek())
		if len(word) != len(c.peek()) || (word != "MAXIDLE" && word != "COUNT") {
			return nil
		}
		c.pos++
		if _, rc := c.unsigned(true); rc != acOK {
			return badArgs(word, rc)
		}
	}
	return nil
}

// parseLegacyRange is parseDoubleRange on a FILTER bound: an optional
// '(' for an exclusive bound, then -inf (the lower bound), inf or +inf
// (the upper one) or a number fast_float reads whole. It returns the
// value, whether the bound is inclusive, and false for an error.
func parseLegacyRange(s string, isMin bool) (float64, bool, bool) {
	incl := true
	if strings.HasPrefix(s, "(") {
		incl, s = false, s[1:]
	}
	if isMin && strings.EqualFold(s, "-inf") {
		return math.Inf(-1), incl, true
	}
	if !isMin && strings.EqualFold(strings.TrimPrefix(s, "+"), "inf") {
		return math.Inf(1), incl, true
	}
	v, ok := search.FastFloatWhole(s)
	if !ok || math.IsInf(v, 0) {
		return 0, incl, false
	}
	return v, incl, true
}

// applyContext is AREQ_ApplyContext's checks before the query is parsed.
func (c *compiledArgs) applyContext(idx *search.Index, resp3 bool) error {
	if c.highlight && idx.JSON {
		if err := c.summaries.checkJSON(idx, c.returned); err != nil {
			return err
		}
	}
	if c.highlight && (idx.NoOffsets || idx.NoHighlight) {
		return errors.New("Cannot use HIGHLIGHT/SUMMARIZE because NOOFSETS was specified at index level") //nolint:staticcheck // RediSearch's reply text, typo included
	}
	if c.languageSet && !rsLanguages[strings.ToLower(c.language)] {
		return errors.New("No such language") //nolint:staticcheck // RediSearch's reply text
	}
	if c.scorer != "" {
		if _, err := search.ParseScorer(c.scorer); err != nil {
			return err
		}
	}
	if c.expand {
		if !resp3 {
			return errors.New("EXPAND format is only supported with RESP3") //nolint:staticcheck // RediSearch's reply text
		}
		if !idx.JSON {
			return errors.New("EXPAND format is only supported with JSON") //nolint:staticcheck // RediSearch's reply text
		}
	}
	return nil
}

// legacyFilterField is the field a FILTER or GEOFILTER names.
type legacyFilterField struct {
	name string
	geo  bool
}

// checkLegacyFilters is applyGlobalFilters: from dialect 2 on, a FILTER
// or GEOFILTER on a field the schema lacks, or of another type, is an
// error (dialect 1 matches nothing). FILTERs are checked first.
func (r *searchRequest) checkLegacyFilters(idx *search.Index) error {
	dialect := r.compiled.dialect
	if dialect == 0 {
		dialect = search.DefaultDialect()
	}
	if dialect == 1 {
		return nil
	}
	lookup := func(name string) *search.Field {
		for i := range idx.Fields {
			if idx.Fields[i].Name == name {
				return &idx.Fields[i]
			}
		}
		return nil
	}
	for _, geo := range []bool{false, true} {
		for _, f := range r.filterFields {
			if f.geo != geo {
				continue
			}
			fs := lookup(f.name)
			switch {
			case !geo && fs == nil:
				return errors.New("Unknown Field '" + f.name + "'") //nolint:staticcheck // RediSearch's reply text
			case !geo && fs.Type != search.FieldNumeric:
				return errors.New("Field is not a numeric field, field: " + f.name) //nolint:staticcheck // RediSearch's reply text
			case geo && fs == nil:
				return errors.New("Unknown Field, field: " + f.name) //nolint:staticcheck // RediSearch's reply text
			case geo && fs.Type != search.FieldGeo:
				return search.CodedError("SEARCH_QUERY_BAD ", "Field is not a geo field, field: "+f.name)
			}
		}
	}
	return nil
}

// spanArgs are the counted arguments of the option at args[i], whose last
// argument is args[last].
func spanArgs(ctx *Context, i, last int) []string {
	out := make([]string, 0, last-i-1)
	for j := i + 2; j <= last; j++ {
		out = append(out, ctx.ArgString(j))
	}
	return out
}

// checkSortKey refuses, as RediSearch's sorter does when it is built, a
// SORTBY property that is neither in the schema nor the query's yields
// nor written by a LOAD or APPLY before it. A LIMIT 0 0 builds no sorter.
func (r *searchRequest) checkSortKey(ctx *Context, idx *search.Index, query search.Node) error {
	if r.sortAt == 0 || r.limit == 0 {
		// No SORTBY (an empty property is one, which nothing names).
		return nil
	}
	for i := range idx.Fields {
		if idx.Fields[i].Name == r.sortBy {
			return nil
		}
	}
	for _, y := range search.Yields(query) {
		if y == r.sortBy {
			return nil
		}
	}
	for i := 2; i < r.sortAt; i++ {
		last, ok := r.compiled.spans[i]
		if !ok {
			continue
		}
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "APPLY":
			name := ctx.ArgString(i + 1)
			if last >= i+3 {
				name = ctx.ArgString(i + 3)
			}
			if name == r.sortBy {
				return nil
			}
		case "LOAD":
			fields := spanArgs(ctx, i, last)
			for j := 0; j < len(fields); j++ {
				name := strings.TrimPrefix(fields[j], "@")
				if j+2 < len(fields) && strings.EqualFold(fields[j+1], "AS") {
					name = fields[j+2]
					j += 2
				}
				if name == r.sortBy {
					return nil
				}
			}
		}
	}
	return errors.New("Property `" + r.sortBy + "` not loaded nor in schema") //nolint:staticcheck // RediSearch's reply text
}

// checkLoadStep is the checks RediSearch makes building the LOAD at
// args[i]: none after a GROUPBY, and each AS with a name other than AS.
func checkLoadStep(ctx *Context, i int, grouped bool) error {
	if grouped {
		return errors.New("LOAD cannot be applied after projectors or reducers") //nolint:staticcheck // RediSearch's reply text
	}
	if i+1 < ctx.ArgCount() && cString(ctx.ArgString(i+1)) == "*" {
		return nil
	}
	fields, _, err := countedArgs(ctx, i)
	if err != nil {
		return nil
	}
	c := &hcur{args: fields, end: len(fields), rstr: true}
	for !c.atEnd() {
		c.pos++
		if c.advanceIfC("AS") {
			name, rc := c.str()
			if rc != acOK {
				return errors.New("LOAD path AS name - must be accompanied with NAME") //nolint:staticcheck // RediSearch's reply text
			}
			if strings.EqualFold(cString(name), "AS") {
				return errors.New("Alias for LOAD cannot be `AS`") //nolint:staticcheck // RediSearch's reply text
			}
		}
	}
	return nil
}

// withLanguage has a query expand its terms with LANGUAGE's stemmer.
func (c *compiledArgs) withLanguage(opts *search.QueryOptions) {
	if c == nil || !c.languageSet {
		return
	}
	extra := search.QueryExtras{}
	if opts.Extra != nil {
		extra = *opts.Extra
	}
	extra.Language = strings.ToLower(cString(c.language))
	opts.Extra = &extra
}

// multiValues reports whether JSON values are read as RediSearch's API
// version 3 reads them: from dialect 3 on, or with FORMAT EXPAND.
func (c *compiledArgs) multiValues() bool {
	d := c.dialect
	if d == 0 {
		d = search.DefaultDialect()
	}
	return d >= 3 || c.expand
}

// expandJSONMatches is FORMAT EXPAND's value of a path's matches: an array
// of them as RESP3 values.
func expandJSONMatches(ms []*store.JNode) *resp.Value {
	out := make([]*resp.Value, len(ms))
	for i, m := range ms {
		out[i] = expandJSON(m)
	}
	return resp.ArrayValue(out)
}

// expandNumber is a number as RediSearch's expanded reply sends it
// (replyRSValue): an integer when it is whole and fits one, else a double.
func expandNumber(f float64) *resp.Value {
	if f >= -0x1p63 && f < 0x1p63 && f == math.Trunc(f) {
		return resp.IntegerValue(int64(f))
	}
	return resp.DoubleValue(fpconvDtoa(f))
}

// expandJSON is a JSON value as RediSearch's expanded reply sends it:
// objects as maps, arrays as arrays, booleans and whole numbers as
// integers, other numbers as doubles.
func expandJSON(n *store.JNode) *resp.Value {
	switch n.Kind {
	case store.JNull:
		return resp.NullBulkString()
	case store.JBool:
		if n.Bool {
			return resp.IntegerValue(1)
		}
		return resp.IntegerValue(0)
	case store.JInt:
		return resp.IntegerValue(n.Int)
	case store.JUint:
		if n.Uint <= math.MaxInt64 {
			return resp.IntegerValue(int64(n.Uint))
		}
		return resp.DoubleValue(fpconvDtoa(float64(n.Uint)))
	case store.JFloat:
		return resp.DoubleValue(fpconvDtoa(n.Float))
	case store.JString:
		return resp.BulkString(n.Str)
	case store.JArray:
		return expandJSONMatches(n.Arr)
	}
	pairs := make([]*resp.Value, 0, 2*len(n.Keys))
	for i, k := range n.Keys {
		pairs = append(pairs, resp.BulkString(k), expandJSON(n.Vals[i]))
	}
	return resp.PairsValue(pairs)
}

// expandFormat marks a RESP3 reply's format EXPAND.
func expandFormat(v *resp.Value, expand bool) *resp.Value {
	if !expand || v.Type != resp.TypeMap {
		return v
	}
	for i := 0; i+1 < len(v.Array); i += 2 {
		if v.Array[i].Str == "format" {
			v.Array[i+1] = resp.SimpleString("EXPAND")
		}
	}
	return v
}

// optimizedTotal is the total an optimized FT.SEARCH (RediSearch's query
// optimizer) replies, and whether its results keep the index's order (a
// query that needs neither scores nor a sort stops reading once its page
// is full). RediSearch 8.12 buffers the page before it replies, so the
// total counts the documents read up to the end of the page, which
// QOptimizer_UpdateTotalResults then cuts to the page: the page's length.
func optimizedTotal(req *searchRequest, query search.Node, matched int) (total int, indexOrder bool) {
	limit, offset := req.limit, req.offset
	if !req.limitSet {
		limit = 10
	}
	indexOrder = req.sortBy == "" && !search.QueryNeedsScore(query) && !search.NearestFirst(query)
	return min(max(matched-offset, 0), limit), indexOrder
}
