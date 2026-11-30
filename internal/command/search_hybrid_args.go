package command

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// FT.HYBRID's arguments are read as RediSearch reads them: with its
// argument cursor (C's strtoll and strtod on each argument) and, for the
// options after the VSIM clause, its generic argument parser, whose
// errors name the argument ("LIMIT: Argument specified multiple times").

// Argument cursor results, as rmutil's AC_* codes.
const (
	acOK = iota
	acParse
	acNoArg
	acELimit
	acENoEnt
)

func acStrerror(rc int) string {
	switch rc {
	case acOK:
		return "SUCCESS"
	case acELimit:
		return "Value is outside acceptable bounds"
	case acNoArg:
		return "Expected an argument, but none provided"
	case acParse:
		return "Could not convert argument to expected type"
	case acENoEnt:
		return "Unknown argument"
	}
	return "(AC: You should not be seeing this message. This is a bug)"
}

// RediSearch 8.10's error codes prefix every FT.HYBRID error.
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

func hybridError(code, msg string) error { return errors.New(code + " " + msg) }

// hcur is an argument cursor over args[pos:end]; a double read past its
// end reads on into args, as rmutil's AC_GetDouble does.
type hcur struct {
	args     []string
	pos, end int
}

func (c *hcur) atEnd() bool    { return c.pos >= c.end }
func (c *hcur) remaining() int { return max(c.end-c.pos, 0) }
func (c *hcur) peek() string   { return c.args[c.pos] }

func (c *hcur) advanceIf(word string) bool {
	if c.atEnd() || !strings.EqualFold(c.args[c.pos], word) {
		return false
	}
	c.pos++
	return true
}

func (c *hcur) str() (string, int) {
	if c.atEnd() {
		return "", acNoArg
	}
	c.pos++
	return c.args[c.pos-1], acOK
}

func (c *hcur) slice(n uint64) (*hcur, int) {
	if n > uint64(c.remaining()) {
		return nil, acNoArg
	}
	s := &hcur{args: c.args, pos: c.pos, end: c.pos + int(n)}
	c.pos += int(n)
	return s, acOK
}

// longLong is AC_GetLongLong: strtoll, or a whole-valued strtod.
func (c *hcur) longLong(ge0, ge1, noAdvance bool) (int64, int) {
	if c.atEnd() {
		return 0, acNoArg
	}
	v, ok := cStrtoll(c.args[c.pos])
	if !ok {
		d, ok := cStrtod(c.args[c.pos])
		if !ok || math.IsInf(d, 0) || d != d || d >= 9223372036854775808.0 || d < -9223372036854775808.0 || float64(int64(d)) != d {
			return 0, acParse
		}
		v = int64(d)
	}
	if (ge0 && v < 0) || (ge1 && v < 1) {
		return 0, acELimit
	}
	if !noAdvance {
		c.pos++
	}
	return v, acOK
}

// bounded is rmutil's GEN_AC_FUNC: a long long within [lo, hi].
func (c *hcur) bounded(lo, hi int64, unsigned, ge1 bool) (int64, int) {
	v, rc := c.longLong(unsigned, ge1, true)
	if rc != acOK {
		return 0, rc
	}
	if v > hi || v < lo {
		return 0, acELimit
	}
	c.pos++
	return v, acOK
}

func (c *hcur) unsigned(ge1 bool) (int64, int) { return c.bounded(0, math.MaxUint32, true, ge1) }
func (c *hcur) intArg() (int64, int)           { return c.bounded(math.MinInt32, math.MaxInt32, false, false) }
func (c *hcur) ulonglong() (int64, int)        { return c.bounded(0, math.MaxInt64, true, false) }

// double is AC_GetDouble, which does not check for the end.
func (c *hcur) double(ge0, ge1, noAdvance bool) (float64, int) {
	if c.pos >= len(c.args) {
		return 0, acParse
	}
	d, ok := cStrtod(c.args[c.pos])
	if !ok || math.IsInf(d, 0) {
		return 0, acParse
	}
	if (ge0 && d < 0) || (ge1 && d < 1) {
		return 0, acELimit
	}
	if !noAdvance {
		c.pos++
	}
	return d, acOK
}

// cString is an argument as C reads it, up to its first NUL.
func cString(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

func isCSpaceByte(b byte) bool { return b == ' ' || (b >= '\t' && b <= '\r') }

// cStrtoll reads a whole argument as C's strtoll does, failing on the
// clamped LLONG_MIN and LLONG_MAX too, as rmutil does.
func cStrtoll(s string) (int64, bool) {
	s = cString(s)
	i := 0
	for i < len(s) && isCSpaceByte(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	var v uint64
	over := false
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		d := uint64(s[i] - '0')
		if v > (math.MaxUint64-d)/10 {
			over = true
		} else {
			v = v*10 + d
		}
		i++
	}
	if i == start {
		return 0, s == ""
	}
	if i != len(s) {
		return 0, false
	}
	if over || (!neg && v >= math.MaxInt64) || (neg && v >= 1<<63) {
		return 0, false
	}
	if neg {
		return -int64(v), true
	}
	return int64(v), true
}

// cStrtod reads a whole argument as C's strtod does: an empty one is 0;
// an overflow is infinite.
func cStrtod(s string) (float64, bool) {
	s = cString(s)
	if s == "" {
		return 0, true
	}
	i := 0
	for i < len(s) && isCSpaceByte(s[i]) {
		i++
	}
	t := s[i:]
	if t == "" || strings.ContainsAny(t, "_ \t\n\v\f\r") {
		return 0, false
	}
	body := strings.TrimLeft(t, "+-")
	if len(t)-len(body) > 1 {
		return 0, false
	}
	low := strings.ToLower(body)
	if strings.HasPrefix(low, "0x") {
		if !strings.ContainsAny(low, "p") {
			t += "p0"
		}
	} else if strings.ContainsAny(low, "p") {
		return 0, false
	}
	if strings.HasPrefix(low, "nan(") && strings.HasSuffix(low, ")") {
		return math.NaN(), true
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		var ne *strconv.NumError
		if errors.As(err, &ne) && ne.Err == strconv.ErrRange {
			return f, true
		}
		return 0, false
	}
	return f, true
}

// Argument parser definitions (RediSearch's util/arg_parser.c).
const (
	apFlag = iota
	apString
	apInt
	apLongLong
	apDouble
	apSubArgs
)

type apDef struct {
	name       string
	typ        int
	position   int
	repeatable bool
	allowed    []string
	hasRange   bool
	lo, hi     int64
	minArgs    int
	maxArgs    int // -1 for no maximum
	parsed     bool
	// callback receives what the argument parsed: its string, number,
	// double or sub-arguments.
	callback func(p *argParser, v apValue)
}

type apValue struct {
	s   string
	n   int64
	d   float64
	sub *hcur
}

type argParser struct {
	c    *hcur
	defs []*apDef
	err  string // the parser's own error, "NAME: message"
}

func newArgParser(c *hcur, name string) *argParser {
	if !c.atEnd() {
		c.advanceIf(name)
	}
	return &argParser{c: c}
}

func (p *argParser) add(d *apDef) *apDef {
	if d.maxArgs == 0 && d.typ == apSubArgs {
		d.maxArgs = -1
	}
	p.defs = append(p.defs, d)
	return d
}

func (p *argParser) find(name string) *apDef {
	for _, d := range p.defs {
		if strings.EqualFold(d.name, name) {
			return d
		}
	}
	return nil
}

func (p *argParser) fail(msg, arg string) {
	if arg != "" {
		p.err = arg + ": " + msg
	} else {
		p.err = msg
	}
}

func (p *argParser) wasParsed(name string) bool {
	d := p.find(name)
	return d != nil && d.parsed
}

// parseOne reads a definition's value and runs its callback; it reports
// false once the parser failed.
func (p *argParser) parseOne(d *apDef) bool {
	var v apValue
	rc := acOK
	switch d.typ {
	case apString:
		v.s, rc = p.c.str()
		if rc == acOK && d.allowed != nil {
			found := false
			for _, a := range d.allowed {
				if strings.EqualFold(a, v.s) {
					found = true
				}
			}
			if !found {
				p.fail("Invalid value for argument", d.name)
				return false
			}
		}
	case apInt, apLongLong:
		if d.typ == apInt {
			v.n, rc = p.c.intArg()
		} else {
			v.n, rc = p.c.longLong(false, false, false)
		}
		if rc == acOK && d.hasRange {
			if v.n < d.lo {
				p.fail("Value below minimum", d.name)
				return false
			}
			if v.n > d.hi {
				p.fail("Value above maximum", d.name)
				return false
			}
		}
	case apDouble:
		v.d, rc = p.c.double(false, false, false)
	case apSubArgs:
		var count int64
		notEnough := "Not enough arguments were provided"
		if d.maxArgs > 0 && d.minArgs == d.maxArgs {
			count = int64(d.maxArgs)
		} else {
			count, rc = p.c.unsigned(false)
			notEnough = "Not enough arguments were provided based on argument count"
		}
		switch {
		case rc != acOK:
			p.fail("Failed to parse the argument count", d.name)
			return false
		case count < int64(d.minArgs) || (d.maxArgs != -1 && count > int64(d.maxArgs)):
			p.fail("Invalid argument count", d.name)
			return false
		}
		v.sub, rc = p.c.slice(uint64(count))
		if rc != acOK {
			p.fail(notEnough, d.name)
			return false
		}
	}
	if rc != acOK {
		p.fail(acStrerror(rc), d.name)
		return false
	}
	if d.callback != nil {
		d.callback(p, v)
	}
	return true
}

// parse runs the parser over the cursor: positional definitions first,
// then named ones in any order.
func (p *argParser) parse() bool {
	pos := 1
	for !p.c.atEnd() {
		name := p.c.peek()
		var pd *apDef
		for _, d := range p.defs {
			if d.position == pos && strings.EqualFold(d.name, name) {
				pd = d
			}
		}
		if pd == nil {
			break
		}
		if pd.parsed && !pd.repeatable {
			p.fail("Argument specified multiple times", pd.name)
			return false
		}
		p.c.pos++
		if !p.parseOne(pd) {
			return false
		}
		pd.parsed = true
		pos++
	}
	for !p.c.atEnd() {
		name := p.c.peek()
		d := p.find(name)
		if d == nil {
			p.fail("Unknown argument", name)
			return false
		}
		if d.position > 0 && d.parsed {
			p.c.pos++
			continue
		}
		if d.parsed && !d.repeatable {
			p.fail("Argument specified multiple times", d.name)
			return false
		}
		p.c.pos++
		if !p.parseOne(d) {
			return false
		}
		d.parsed = true
	}
	return true
}
