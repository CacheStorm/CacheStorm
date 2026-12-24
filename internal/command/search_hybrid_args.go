package command

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// The codes of FT.HYBRID's errors.
const (
	hcParse      = "SEARCH_PARSE_ARGS"
	hcSyntax     = "SEARCH_SYNTAX"
	hcUnknownArg = "SEARCH_ARG_UNRECOGNIZED"
	hcParamDup   = "SEARCH_PARAM_DUP"
	hcAddArgs    = "SEARCH_ADD_ARGS"
	hcLimit      = "SEARCH_LIMIT_OVER"
	hcQueryBad   = "SEARCH_QUERY_BAD"
	hcBadVal     = "SEARCH_VALUE_BAD"
	hcFieldDup   = "SEARCH_FIELD_DUP"
	hcPropNF     = "SEARCH_PROP_NOT_FOUND"
	hcExpr       = "SEARCH_EXPR"
	hcParamNF    = "SEARCH_PARAM_NOT_FOUND"
	hcNoIndex    = "SEARCH_INDEX_NOT_FOUND"
	hcExists     = "SEARCH_INDEX_EXISTS"
	hcOption     = "SEARCH_OPTION_INVALID"
	hcReducerNF  = "SEARCH_REDUCER_NOT_FOUND"
	hcValueNF    = "SEARCH_VALUE_NOT_FOUND"
	hcGeneric    = "SEARCH_GENERIC"
)

func hybridError(code, msg string) error { return search.CodedError(code+" ", msg) }

func hybridArgsError(msg ...any) error { return hybridError(hcParse, fmt.Sprint(msg...)) }

// parseHybrid reads the arguments after the index name.
func parseHybrid(list []string) (*hybridRequest, error) {
	args := search.NewArguments(list)
	h := &hybridRequest{k: hybridDefaultK, window: hybridDefaultWindow, constant: hybridDefaultConstant}
	// The count of the subqueries may be left out.
	n, wrong := args.Integer(1, math.MaxUint32)
	switch {
	case wrong == "" && n != 2:
		return nil, hybridArgsError("FT.HYBRID currently supports only two subqueries")
	case args.Accept("SEARCH"):
	case wrong == "":
		return nil, hybridError(hcSyntax, "SEARCH keyword is required")
	default:
		return nil, hybridError(hcSyntax, "Invalid subqueries count: expected an unsigned integer")
	}
	for _, read := range []func(*search.Arguments) error{h.parseSearch, h.parseVector, h.parseOptions} {
		if err := read(args); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// parseSearch reads the text subquery, up to VSIM.
func (h *hybridRequest) parseSearch(args *search.Arguments) error {
	var wrong search.ArgError
	if h.query, wrong = args.Text(); wrong != "" {
		return hybridArgsError("No query string provided for SEARCH")
	}
	for args.Left() > 0 && !strings.EqualFold(cString(args.Peek()), "VSIM") {
		name := ""
		switch {
		case args.Accept("SCORER"):
			name = "SCORER"
			h.scorer, wrong = args.Text()
		case args.Accept("YIELD_SCORE_AS"):
			name = "YIELD_SCORE_AS"
			h.textAlias, wrong = args.Text()
			h.hasTAlias = true
		case args.Accept("DIALECT"):
			return hybridArgsError(hybridDialectError)
		default:
			return hybridError(hcUnknownArg, "Unknown argument `"+cString(args.Peek())+"` in SEARCH")
		}
		if wrong != "" {
			return hybridArgsError("Bad arguments for ", name, ": ", wrong)
		}
	}
	return nil
}

// parseVector reads the vector subquery.
func (h *hybridRequest) parseVector(args *search.Arguments) error {
	if !args.Accept("VSIM") {
		return hybridError(hcSyntax, "VSIM argument is required")
	}
	field, wrong := args.Text()
	if wrong != "" {
		return hybridError(hcSyntax, "Missing vector field name")
	}
	if !strings.HasPrefix(field, "@") {
		return hybridError(hcSyntax, "Missing @ prefix for vector field name")
	}
	vector, wrong := args.Text()
	if wrong != "" {
		return hybridError(hcSyntax, "Missing vector argument")
	}
	if !strings.HasPrefix(vector, "$") {
		return hybridError(hcSyntax, "Invalid vector argument, expected a parameter name starting with $")
	}
	h.field, h.vecParam = cString(field[1:]), vector[1:]

	var err error
	switch {
	case args.Accept("KNN"):
		err = parsePairs(args, "KNN", "K", map[string]func() error{
			"K": func() error {
				h.k, wrong = args.Integer(1, math.MaxInt64)
				return wrongValue("K", wrong)
			},
			"EF_RUNTIME": func() error {
				text := args.Peek()
				_, wrong := args.Integer(1, math.MaxInt64)
				h.vecParams = append(h.vecParams, [2]string{"EF_RUNTIME", text})
				return wrongValue("EF_RUNTIME", wrong)
			},
			"SHARD_K_RATIO": func() error {
				text, _ := args.Text()
				return checkShardRatio(cString(text))
			},
		})
	case args.Accept("RANGE"):
		h.isRange = true
		err = parsePairs(args, "RANGE", "RADIUS", map[string]func() error{
			"RADIUS": func() error {
				if h.radius, wrong = args.Number(); h.radius < 0 {
					wrong = search.ArgBounds
				}
				return wrongValue("RADIUS", wrong)
			},
			"EPSILON": func() error {
				text := args.Peek()
				n, wrong := args.Number()
				if n <= 0 {
					wrong = search.ArgBounds
				}
				h.vecParams = append(h.vecParams, [2]string{"EPSILON", text})
				return wrongValue("EPSILON", wrong)
			},
		})
	}
	if err == nil && args.Accept("FILTER") {
		h.hasFilter = true
		err = h.parseVectorFilter(args)
	}
	for err == nil && args.Accept("YIELD_SCORE_AS") {
		if h.hasVAlias {
			return hybridError(hcParamDup, "Duplicate YIELD_SCORE_AS argument")
		}
		h.hasVAlias = true
		if h.vecAlias, wrong = args.Text(); wrong != "" {
			return hybridArgsError("Missing argument value for YIELD_SCORE_AS")
		}
	}
	if err == nil && args.Accept("DIALECT") {
		return hybridArgsError(hybridDialectError)
	}
	return err
}

func wrongValue(name string, wrong search.ArgError) error {
	if wrong == "" {
		return nil
	}
	return hybridError(hcSyntax, "Invalid "+name+" value")
}

// parsePairs reads a clause's count and as many names and values, each name
// once and the required one among them.
func parsePairs(args *search.Arguments, clause, required string, values map[string]func() error) error {
	if args.Left() == 0 {
		return hybridArgsError("Missing argument count")
	}
	n, wrong := args.Count()
	if wrong != "" {
		return hybridArgsError("Invalid argument count: expected an unsigned integer")
	}
	if n == 0 || n%2 != 0 {
		return hybridError(hcSyntax, fmt.Sprintf("Invalid argument count: %d (must be a positive even number for key/value pairs)", n))
	}
	given := map[string]bool{}
	for i := int64(0); i < n; i += 2 {
		if args.Left() == 0 {
			// i is even, so never one.
			return hybridError(hcSyntax, fmt.Sprintf("Expected arguments %d, but %d were provided", n, i))
		}
		word, _ := args.Text()
		name := strings.ToUpper(cString(word))
		value := values[name]
		switch {
		case value == nil:
			return hybridError(hcUnknownArg, "Unknown argument `"+cString(word)+"` in "+clause)
		case given[name]:
			return hybridError(hcParamDup, "Duplicate "+name+" argument")
		case args.Left() == 0:
			return hybridArgsError("Missing argument value for ", name)
		}
		given[name] = true
		if err := value(); err != nil {
			return err
		}
	}
	if !given[required] {
		return hybridArgsError("Missing required argument ", required)
	}
	return nil
}

func checkShardRatio(text string) error {
	ratio, ok := search.FastFloatWhole(text)
	if text != "" && !ok {
		return hybridError(hcQueryBad, "Invalid shard k ratio value '"+text+"'")
	}
	if ratio <= 0 || ratio > 1 {
		return hybridError(hcQueryBad, "Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got "+formatCG(ratio)+")")
	}
	return nil
}

// parseVectorFilter reads FILTER expression, or FILTER count expression and
// the options of the count's block.
func (h *hybridRequest) parseVectorFilter(args *search.Arguments) error {
	if args.Left() == 0 {
		return hybridArgsError("Missing argument count for FILTER")
	}
	n, wrong := args.Integer(0, math.MaxInt64)
	if wrong != "" {
		h.filter, _ = args.Text()
		return nil
	}
	list, wrong := args.Take(n)
	if wrong != "" {
		return notEnough("FILTER", n, args)
	}
	block := search.NewArguments(list)
	if h.filter, wrong = block.Text(); wrong != "" {
		return hybridArgsError("Missing filter-expression for FILTER")
	}
	param := func(option, name string, allowed ...string) func() error {
		return func() error {
			value, err := optionText(block, option, allowed...)
			h.vecParams = append(h.vecParams, [2]string{name, value})
			return err
		}
	}
	return parseNamed(block, map[string]func() error{
		"POLICY":     param("POLICY", "HYBRID_POLICY", "ADHOC", "BATCHES"),
		"BATCH_SIZE": param("BATCH_SIZE", "BATCH_SIZE"),
	})
}

func notEnough(clause string, n int64, args *search.Arguments) error {
	return hybridError(hcSyntax, fmt.Sprintf("Not enough arguments in %s, specified %d but provided only %d", clause, n, args.Left()))
}

// parseNamed reads options up to the end, each once but for the repeatable.
func parseNamed(args *search.Arguments, options map[string]func() error, repeatable ...string) error {
	given := map[string]bool{}
	for args.Left() > 0 {
		word, _ := args.Text()
		name := strings.ToUpper(cString(word))
		read := options[name]
		if read == nil {
			return hybridArgsError(cString(word), ": ", search.ArgUnknown)
		}
		if given[name] {
			return hybridArgsError(name, ": Argument specified multiple times")
		}
		given[name] = true
		for _, r := range repeatable {
			if r == name {
				given[name] = false
			}
		}
		if err := read(); err != nil {
			return err
		}
	}
	return nil
}

// optionText reads an option's value, one of those allowed if any are named.
func optionText(args *search.Arguments, name string, allowed ...string) (string, error) {
	value, wrong := args.Text()
	if wrong != "" {
		return "", hybridArgsError(name, ": ", wrong)
	}
	for _, a := range allowed {
		if strings.EqualFold(cString(value), a) {
			return a, nil
		}
	}
	if len(allowed) > 0 {
		return "", hybridArgsError(name, ": Invalid value for argument")
	}
	return value, nil
}

// optionInteger reads an option's value, a whole number from low to high.
func optionInteger(args *search.Arguments, name string, low, high int64) (int64, error) {
	n, wrong := args.Integer(math.MinInt32, math.MaxInt32)
	switch {
	case wrong != "":
		return 0, hybridArgsError(name, ": ", wrong)
	case n < low:
		return 0, hybridArgsError(name, ": Value below minimum")
	case n > high:
		return 0, hybridArgsError(name, ": Value above maximum")
	}
	return n, nil
}

// optionList reads an option's count, of at least so many, and as many
// arguments.
func optionList(args *search.Arguments, name string, least int64) ([]string, error) {
	n, wrong := args.Count()
	if wrong != "" {
		return nil, hybridArgsError(name, ": Failed to parse the argument count")
	}
	if n < least {
		return nil, hybridArgsError(name, ": Invalid argument count")
	}
	list, wrong := args.Take(n)
	if wrong != "" {
		return nil, hybridArgsError(name, ": Not enough arguments were provided based on argument count")
	}
	return list, nil
}

// parseOptions reads what follows the subqueries.
func (h *hybridRequest) parseOptions(args *search.Arguments) error {
	combined := false
	err := parseNamed(args, map[string]func() error{
		"LIMIT":  func() error { return h.parseLimit(args) },
		"PARAMS": func() error { return h.parseParams(args) },
		"COMBINE": func() error {
			if combined {
				// Redis passes over the word.
				return nil
			}
			combined = true
			return h.parseCombine(args)
		},
		"SORTBY": func() error {
			keys, err := optionList(args, "SORTBY", 1)
			if err != nil {
				return err
			}
			if h.nosort {
				return hybridArgsError("NOSORT is not allowed with SORTBY")
			}
			return h.parseSortKeys(keys)
		},
		"NOSORT": func() error {
			h.nosort = true
			for _, st := range h.plan {
				if st.kind == hsArrange {
					if len(st.keys) > 0 {
						return hybridArgsError("NOSORT is not allowed with SORTBY")
					}
					break
				}
			}
			return nil
		},
		"TIMEOUT": func() error {
			if _, wrong := args.Integer(math.MinInt64, math.MaxInt64); wrong != "" {
				return hybridArgsError("TIMEOUT: ", wrong)
			}
			return nil
		},
		"DIALECT": func() error {
			if _, err := optionInteger(args, "DIALECT", 1, 4); err != nil {
				return err
			}
			return hybridArgsError(hybridDialectError)
		},
		"FORMAT": func() error {
			format, err := optionText(args, "FORMAT", "STRING", "EXPAND")
			h.expand = format == "EXPAND"
			return err
		},
		"EXPLAINSCORE": func() error {
			h.explain = true
			return nil
		},
		"GROUPBY": func() error { return h.parseGroup(args) },
		"APPLY":   func() error { return h.parseApply(args) },
		"LOAD":    func() error { return h.parseLoad(args) },
		"FILTER": func() error {
			expr, err := optionText(args, "FILTER")
			h.plan = append(h.plan, &hybridStep{kind: hsFilter, expr: expr})
			return err
		},
	}, "APPLY", "LOAD", "COMBINE")
	if err == nil && h.explain && h.grouped {
		return hybridArgsError("EXPLAINSCORE is not supported with GROUPBY")
	}
	return err
}

func (h *hybridRequest) parseLimit(args *search.Arguments) error {
	if args.Left() < 2 {
		return hybridArgsError("LIMIT: Not enough arguments were provided")
	}
	offset, wrong := args.Integer(0, math.MaxInt64)
	if wrong != "" {
		return hybridArgsError("LIMIT offset must be a non-negative integer")
	}
	count, wrong := args.Integer(0, math.MaxInt64)
	if wrong != "" {
		return hybridArgsError("LIMIT count must be a non-negative integer")
	}
	most := search.MaxSearchResults()
	if most < 0 {
		most = 1000000
	}
	switch {
	case count == 0 && offset != 0:
		return hybridError(hcLimit, "The `offset` of the LIMIT must be 0 when `num` is 0")
	case count > most:
		return hybridError(hcLimit, fmt.Sprintf("LIMIT exceeds maximum of %d", most))
	case offset > math.MaxInt64-count:
		return hybridArgsError("LIMIT offset + count overflow")
	}
	h.noRows = h.noRows || count == 0
	a := h.arrange()
	a.limited, a.offset, a.limit = true, offset, count
	return nil
}

func (h *hybridRequest) parseParams(args *search.Arguments) error {
	list, err := optionList(args, "PARAMS", 1)
	if err != nil {
		return err
	}
	if len(list)%2 != 0 {
		return hybridError(hcAddArgs, "Parameters must be specified in PARAM VALUE pairs")
	}
	h.params, h.hasParams = make(map[string]string, len(list)/2), true
	for i := 0; i < len(list); i += 2 {
		name := cString(list[i])
		if _, again := h.params[name]; again {
			return hybridError(hcAddArgs, "Duplicate parameter `"+name+"`")
		}
		h.params[name] = list[i+1]
	}
	return nil
}

// parseSortKeys reads SORTBY's names, each with a direction or none.
func (h *hybridRequest) parseSortKeys(list []string) error {
	a := h.arrange()
	for keys := search.NewArguments(list); keys.Left() > 0; {
		text, _ := keys.Text()
		name, err := extractKeyName(text, "SORTBY")
		if err != nil {
			return err
		}
		desc := keys.Accept("DESC")
		if !desc {
			keys.Accept("ASC")
		}
		a.keys = append(a.keys, search.SortKey{Field: cString(name), Desc: desc})
	}
	return nil
}

// extractKeyName strips a property's @; a JSON path is its own name.
func extractKeyName(s, where string) (string, error) {
	if strings.HasPrefix(s, "$") {
		return s, nil
	}
	if name, ok := strings.CutPrefix(s, "@"); ok {
		return name, nil
	}
	return "", hybridArgsError("Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: ", cString(s), " in ", where)
}

// parseCombine reads how the scores of the subqueries are combined: the
// method, a count, and as many arguments.
func (h *hybridRequest) parseCombine(args *search.Arguments) error {
	method, err := optionText(args, "COMBINE", "RRF", "LINEAR")
	if err != nil {
		return err
	}
	h.linear = method == "LINEAR"
	n, wrong := args.Count()
	switch {
	case wrong == search.ArgMissing:
		return hybridArgsError("Missing ", method, " argument count")
	case wrong != "":
		return hybridArgsError("Invalid ", method, " argument count, error: ", wrong)
	case n%2 != 0:
		return hybridArgsError(method, " expects pairs of key value arguments, argument count must be an even number")
	}
	list, wrong := args.Take(n)
	if wrong != "" {
		return notEnough(method, n, args)
	}
	block := search.NewArguments(list)
	number := func(name string, to *float64) func() error {
		return func() error {
			if *to, wrong = block.Number(); wrong != "" {
				return hybridArgsError(name, ": ", wrong)
			}
			return nil
		}
	}
	options := map[string]func() error{
		"WINDOW": func() (err error) {
			h.window, err = optionInteger(block, "WINDOW", 1, math.MaxInt32)
			return err
		},
		"YIELD_SCORE_AS": func() (err error) {
			h.scoreAlias, err = optionText(block, "YIELD_SCORE_AS")
			h.hasSAlias = true
			return err
		},
	}
	alpha, beta := math.NaN(), math.NaN()
	if h.linear {
		options["ALPHA"], options["BETA"] = number("ALPHA", &alpha), number("BETA", &beta)
	} else {
		options["CONSTANT"] = number("CONSTANT", &h.constant)
	}
	if err := parseNamed(block, options); err != nil {
		return err
	}
	if h.linear {
		// A NaN is not given: no argument reads as one.
		switch noAlpha, noBeta := math.IsNaN(alpha), math.IsNaN(beta); {
		case noAlpha && noBeta:
			alpha, beta = hybridDefaultAlpha, hybridDefaultBeta
		case noAlpha:
			return hybridError(hcSyntax, "Missing value for ALPHA")
		case noBeta:
			return hybridError(hcSyntax, "Missing value for BETA")
		}
		h.alpha, h.beta = alpha, beta
	}
	if args.Accept("YIELD_SCORE_AS") {
		if h.hasSAlias {
			return hybridArgsError("YIELD_SCORE_AS specified more than once")
		}
		if h.scoreAlias, wrong = args.Text(); wrong != "" {
			return hybridArgsError("Missing argument value for YIELD_SCORE_AS")
		}
		h.hasSAlias = true
	}
	return nil
}

// parseGroup reads GROUPBY's properties and the REDUCE clauses after them.
func (h *hybridRequest) parseGroup(args *search.Arguments) error {
	h.grouped = true
	props, err := optionList(args, "GROUPBY", 0)
	if err != nil {
		return err
	}
	bad := func(what string, wrong any) error {
		return hybridArgsError("Bad arguments for ", cString(what), ": ", wrong)
	}
	if len(props) == 0 {
		return bad("GROUPBY", "Expected at least one property")
	}
	for _, prop := range props {
		if !strings.HasPrefix(prop, "@") {
			prop = cString(prop)
			return bad("GROUPBY", "Unknown property `"+prop+"`. Did you mean `@"+prop+"`?")
		}
	}
	st := &hybridStep{kind: hsGroup, props: props}
	h.plan = append(h.plan, st)
	for args.Accept("REDUCE") {
		name, wrong := args.Text()
		if wrong != "" {
			return bad("REDUCE", wrong)
		}
		red := search.Reducer{Fn: name}
		if red.Args, wrong = args.List(); wrong != "" {
			return bad(name, wrong)
		}
		if red.AsSet = args.Accept("AS"); red.AsSet {
			if red.As, wrong = args.Text(); wrong != "" {
				return bad("AS", wrong)
			}
		}
		st.reducers = append(st.reducers, red)
	}
	return nil
}

func (h *hybridRequest) parseApply(args *search.Arguments) error {
	expr, err := optionText(args, "APPLY")
	if err != nil {
		return err
	}
	alias, wrong := expr, search.ArgError("")
	if args.Accept("AS") {
		if alias, wrong = args.Text(); wrong != "" {
			return hybridArgsError("AS needs argument")
		}
	}
	h.plan = append(h.plan, &hybridStep{kind: hsApply, expr: expr, alias: alias})
	return nil
}

// parseLoad reads LOAD * or LOAD count field [AS name] ...
func (h *hybridRequest) parseLoad(args *search.Arguments) error {
	count, err := optionText(args, "LOAD")
	if err != nil {
		return err
	}
	st := &hybridStep{kind: hsLoad}
	if count == "*" {
		h.loadAll = true
	} else {
		n, err := strconv.ParseInt(strings.TrimLeft(cString(count), " \t\n\v\f\r"), 10, 64)
		if n <= 0 || err != nil && n != math.MaxInt64 {
			return hybridArgsError("Bad arguments for LOAD: Expected number of fields or `*`")
		}
		var wrong search.ArgError
		if st.load, wrong = args.Take(n); wrong != "" {
			return hybridArgsError("Not enough arguments for LOAD")
		}
		for fields := search.NewArguments(st.load); fields.Left() > 0; {
			fields.Text()
			if fields.Accept("AS") {
				if _, wrong := fields.Text(); wrong != "" {
					return errLoadName
				}
			}
		}
	}
	st.loadAll = h.loadAll
	h.plan = append(h.plan, st)
	return nil
}

var errLoadName = hybridArgsError("LOAD path AS name - must be accompanied with NAME")

func cString(s string) string { return search.CString(s) }
