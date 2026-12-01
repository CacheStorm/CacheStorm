package command

import (
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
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

func hybridError(code, msg string) error { return search.CodedError(code+" ", msg) }

// hcur is an argument cursor over args[pos:end]; a double read past its
// end reads on into args, as rmutil's AC_GetDouble does.
type hcur struct {
	args     []string
	pos, end int
	// rstr reads numbers as a cursor over RedisModuleStrings does, with
	// Redis' strict string2ll and string2d (FT.CREATE, FT.ALTER), not C's
	// strtoll and strtod.
	rstr bool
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
	s := &hcur{args: c.args, pos: c.pos, end: c.pos + int(n), rstr: c.rstr}
	c.pos += int(n)
	return s, acOK
}

// longLong is AC_GetLongLong: strtoll, or a whole-valued strtod.
func (c *hcur) longLong(ge0, ge1, noAdvance bool) (int64, int) {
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
		}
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

// coalescedUnsigned is AC_GetUnsigned with AC_F_COALESCE over a Redis
// string: a number that reads only as a double (2.5, 0x3, 1e1) is cut to
// an integer.
func (c *hcur) coalescedUnsigned(ge1 bool) (int64, int) {
	if c.atEnd() {
		return 0, acNoArg
	}
	v, ok := parseRedisInt([]byte(c.args[c.pos]))
	if !ok {
		// AC_GetDouble checks the bounds itself, and a failure there is a
		// parse error to AC_GetLongLong.
		d, ok := redisString2d(c.args[c.pos])
		if !ok || d < 0 || ge1 && d < 1 {
			return 0, acParse
		}
		if d >= 9223372036854775808.0 {
			// x86's conversion of a double out of range: LLONG_MIN.
			return 0, acELimit
		}
		v = int64(d)
	}
	if v < 0 || ge1 && v < 1 || v > math.MaxUint32 {
		return 0, acELimit
	}
	c.pos++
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
	if c.rstr {
		// RedisModule_StringToDouble takes infinities.
		d, ok = redisString2d(c.args[c.pos])
	} else if math.IsInf(d, 0) {
		ok = false
	}
	if !ok {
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

// The C readers live in the search package, which loads index
// definitions with them too.
func cString(s string) string                { return search.CString(s) }
func cStrtoll(s string) (int64, bool)        { return search.CStrtoll(s) }
func cStrtod(s string) (float64, bool)       { return search.CStrtod(s) }
func redisString2d(s string) (float64, bool) { return search.RedisString2d(s) }
