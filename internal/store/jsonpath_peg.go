package store

import (
	"sort"
	"strings"
)

// This file parses a JSONPath with RedisJSON 8.10's pest grammar
// (json_path/src/grammar.pest), rule for rule, so that what parses, the
// tree it parses into and the text of a parse error are RedisJSON's. The
// parser keeps pest's semantics: ordered choice without backtracking into
// a choice that matched, implicit WHITESPACE (" ") between the parts of a
// sequence in non-atomic rules, atomic rules (@{...}) that skip nothing and
// produce no inner nodes, and silent rules (_{...}) that produce none
// themselves. A parse error reports the furthest position any rule was
// tried at and the rules tried there, as pest's ParserState::track keeps
// them.

// pegRule is a grammar rule, in the order grammar.pest declares the rules
// (pest's Rule enum, which sorts the rules of an error message), EOI first.
type pegRule uint8

const (
	rEOI pegRule = iota
	rLiteral
	rStringValue
	rStringValueEscape1
	rStringValueEscape2
	rStringList
	rPosNumber
	rNumber
	rDecimal
	rNumbersList
	rNumbersRange
	rRightRange
	rAllRange
	rLeftRange
	rFullRange
	rFromCurrent
	rFromRoot
	rGe
	rGt
	rLe
	rLt
	rEq
	rNe
	rRe
	rInOp
	rNinOp
	rSubsetofOp
	rAnyofOp
	rNoneofOp
	rSizeOp
	rEmptyOp
	rBooleanTrue
	rBooleanFalse
	rNull
	rArrayLiteral
	rObjectLiteral
	rObjectMember
	rFunctionName
	rFunctionCall
	rAdd
	rSub
	rMul
	rDiv
	rRem
	rNeg
	rPos
	rPostfixMethod
	rGetKeysOp
	rMethodChain
	rArithFactor
	rArithTerm
	rArithExpr
	rSingleFilter
	rAnd
	rOr
	rNegation
	rFilter
	rAll
	rFullScan
	rOpKeyword
	rRoot
)

// pegRuleNames is how RedisJSON prints each rule in an error message: a
// few have a Display text, the others their Debug name.
var pegRuleNames = [...]string{
	rEOI:                "EOI",
	rLiteral:            "<string>",
	rStringValue:        "string_value",
	rStringValueEscape1: "string_value_escape_1",
	rStringValueEscape2: "string_value_escape_2",
	rStringList:         "'<string>[,<string>,...]'",
	rPosNumber:          "pos_number",
	rNumber:             "'<number>'",
	rDecimal:            "decimal",
	rNumbersList:        "'<number>[,<number>,...]'",
	rNumbersRange:       "['start:end:steps']",
	rRightRange:         "right_range",
	rAllRange:           "all_range",
	rLeftRange:          "left_range",
	rFullRange:          "full_range",
	rFromCurrent:        "from_current",
	rFromRoot:           "from_root",
	rGe:                 "ge",
	rGt:                 "gt",
	rLe:                 "le",
	rLt:                 "lt",
	rEq:                 "eq",
	rNe:                 "ne",
	rRe:                 "re",
	rInOp:               "in_op",
	rNinOp:              "nin_op",
	rSubsetofOp:         "subsetof_op",
	rAnyofOp:            "anyof_op",
	rNoneofOp:           "noneof_op",
	rSizeOp:             "size_op",
	rEmptyOp:            "empty_op",
	rBooleanTrue:        "boolean_true",
	rBooleanFalse:       "boolean_false",
	rNull:               "null",
	rArrayLiteral:       "array_literal",
	rObjectLiteral:      "object_literal",
	rObjectMember:       "object_member",
	rFunctionName:       "function_name",
	rFunctionCall:       "function_call",
	rAdd:                "add",
	rSub:                "sub",
	rMul:                "mul",
	rDiv:                "div",
	rRem:                "rem",
	rNeg:                "neg",
	rPos:                "pos",
	rPostfixMethod:      "postfix_method",
	rGetKeysOp:          "get_keys_op",
	rMethodChain:        "method_chain",
	rArithFactor:        "arith_factor",
	rArithTerm:          "arith_term",
	rArithExpr:          "arith_expr",
	rSingleFilter:       "single_filter",
	rAnd:                "and",
	rOr:                 "or",
	rNegation:           "negation",
	rFilter:             "'[?(filter_expression)]'",
	rAll:                "'*'",
	rFullScan:           "'..'",
	rOpKeyword:          "op_keyword",
	rRoot:               "root",
}

// pnode is a parsed rule: pest's Pair.
type pnode struct {
	rule       pegRule
	start, end int
	kids       []*pnode
	text       string
	// steps are a root's path steps, lit an array or object literal's
	// value (set by jpCompile).
	steps []jpStep
	lit   *JNode
}

type pegLook int8

const (
	lookNone pegLook = iota
	lookPositive
	lookNegative
)

type peg struct {
	s      string
	pos    int
	atomic bool
	look   pegLook
	out    []*pnode

	attemptPos int
	posAtt     []pegRule
	negAtt     []pegRule
}

func (p *peg) attemptsAt(pos int) int {
	if p.attemptPos == pos {
		return len(p.posAtt) + len(p.negAtt)
	}
	return 0
}

// track is pest's ParserState::track.
func (p *peg) track(r pegRule, pos, posIdx, negIdx, prev int) {
	if p.atomic {
		return
	}
	// A rule whose children made exactly one attempt reports that child.
	if cur := p.attemptsAt(pos); cur > prev && cur-prev == 1 {
		return
	}
	if pos == p.attemptPos {
		p.posAtt = p.posAtt[:posIdx]
		p.negAtt = p.negAtt[:negIdx]
	}
	if pos > p.attemptPos {
		p.posAtt = p.posAtt[:0]
		p.negAtt = p.negAtt[:0]
		p.attemptPos = pos
	}
	if pos == p.attemptPos {
		if p.look == lookNegative {
			p.negAtt = append(p.negAtt, r)
		} else {
			p.posAtt = append(p.posAtt, r)
		}
	}
}

// rule is pest's ParserState::rule: f under rule r, which makes a node of
// what f matched (outside lookaheads and atomic rules) and tracks r for an
// error message.
func (p *peg) rule(r pegRule, f pfn) bool {
	start := p.pos
	posIdx, negIdx := 0, 0
	if start == p.attemptPos {
		posIdx, negIdx = len(p.posAtt), len(p.negAtt)
	}
	prev := p.attemptsAt(start)
	emit := p.look == lookNone && !p.atomic
	var saved []*pnode
	if emit {
		saved, p.out = p.out, nil
	}
	ok := f(p)
	if !ok {
		p.pos = start
	}
	if ok == (p.look == lookNegative) {
		p.track(r, start, posIdx, negIdx, prev)
	}
	if emit {
		kids := p.out
		p.out = saved
		if ok {
			p.out = append(p.out, &pnode{rule: r, start: start, end: p.pos, kids: kids, text: p.s[start:p.pos]})
		}
	}
	return ok
}

func (p *peg) skip() {
	if p.atomic {
		return
	}
	for p.pos < len(p.s) && p.s[p.pos] == ' ' {
		p.pos++
	}
}

// pfn is a parsing expression: it matches at p.pos and moves past what it
// matched, or fails and consumes nothing. The grammar is built of them
// once, in init.
type pfn func(p *peg) bool

func rule(r pegRule, f pfn) pfn { return func(p *peg) bool { return p.rule(r, f) } }

// atomicRule is a @{...} rule: it skips no whitespace and tracks nothing
// inside.
func atomicRule(r pegRule, f pfn) pfn {
	return rule(r, func(p *peg) bool {
		saved := p.atomic
		p.atomic = true
		ok := f(p)
		p.atomic = saved
		return ok
	})
}

// seq is a ~ b ~ c, skipping whitespace between the parts in a non-atomic
// rule; it consumes nothing when a part fails.
func seq(fs ...pfn) pfn {
	return func(p *peg) bool {
		pos, n := p.pos, len(p.out)
		for i, f := range fs {
			if i > 0 {
				p.skip()
			}
			if !f(p) {
				p.pos, p.out = pos, p.out[:n]
				return false
			}
		}
		return true
	}
}

func choice(fs ...pfn) pfn {
	return func(p *peg) bool {
		for _, f := range fs {
			if f(p) {
				return true
			}
		}
		return false
	}
}

func opt(f pfn) pfn {
	return func(p *peg) bool {
		f(p)
		return true
	}
}

// plus is f+: in a non-atomic rule, f ~ (skip ~ f)*.
func plus(f pfn) pfn {
	return func(p *peg) bool {
		if !f(p) {
			return false
		}
		for {
			pos, n := p.pos, len(p.out)
			p.skip()
			if !f(p) {
				p.pos, p.out = pos, p.out[:n]
				return true
			}
		}
	}
}

// and is &f: a positive lookahead, which consumes nothing.
func and(f pfn) pfn {
	return func(p *peg) bool {
		saved := p.look
		if p.look == lookNone {
			p.look = lookPositive
		}
		pos, n := p.pos, len(p.out)
		ok := f(p)
		p.pos, p.out, p.look = pos, p.out[:n], saved
		return ok
	}
}

// group runs a silent rule (_{...}), which tracks nothing, and puts what it
// matched under one node r when it made more than one, so the evaluator
// sees the tree the rule had when it was not silent.
func group(r pegRule, f pfn) pfn {
	return func(p *peg) bool {
		start, n := p.pos, len(p.out)
		if !f(p) {
			return false
		}
		if kids := p.out[n:]; len(kids) > 1 && p.look == lookNone && !p.atomic {
			node := &pnode{rule: r, start: start, end: p.pos, kids: append([]*pnode(nil), kids...), text: p.s[start:p.pos]}
			p.out = append(p.out[:n], node)
		}
		return true
	}
}

// star is f*: in a non-atomic rule, (f ~ (skip ~ f)*)?.
func star(f pfn) pfn { return opt(plus(f)) }

// not is !f: a negative lookahead, which consumes nothing.
func not(f pfn) pfn {
	return func(p *peg) bool {
		saved := p.look
		if p.look == lookNegative {
			p.look = lookPositive
		} else {
			p.look = lookNegative
		}
		pos, n := p.pos, len(p.out)
		ok := f(p)
		p.pos, p.out, p.look = pos, p.out[:n], saved
		return !ok
	}
}

func lit(s string) pfn {
	return func(p *peg) bool {
		if strings.HasPrefix(p.s[p.pos:], s) {
			p.pos += len(s)
			return true
		}
		return false
	}
}

// ref is a rule defined later, for the grammar's recursion.
func ref(f *pfn) pfn { return func(p *peg) bool { return (*f)(p) } }

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func isASCIIAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isASCIIAlnum(c byte) bool { return isASCIIDigit(c) || isASCIIAlpha(c) }

// isJSONPathLiteralByte is grammar.pest's literal charset.
func isJSONPathLiteralByte(c byte) bool {
	return isASCIIAlnum(c) || strings.IndexByte("-_`+#%$^/:", c) >= 0
}

func (p *peg) peekByte() (byte, bool) {
	if p.pos < len(p.s) {
		return p.s[p.pos], true
	}
	return 0, false
}

func (p *peg) digits() {
	for p.pos < len(p.s) && isASCIIDigit(p.s[p.pos]) {
		p.pos++
	}
}

// stringValue is string_value and its escaping variants: a run of
// anything but the quotes (and a backslash), or with an escape, a
// backslash before the quote or a backslash.
func stringValue(r pegRule, quote byte) pfn {
	return atomicRule(r, func(p *peg) bool {
		for p.pos < len(p.s) {
			switch c := p.s[p.pos]; c {
			case '\\':
				if quote == 0 || p.pos+1 >= len(p.s) || (p.s[p.pos+1] != quote && p.s[p.pos+1] != '\\') {
					return true
				}
				p.pos += 2
			case '"', '\'':
				if quote == 0 || c == quote {
					return true
				}
				p.pos++
			default:
				p.pos++
			}
		}
		return true
	})
}

// matchNumber is number's body: "-"? ~ ASCII_NONZERO_DIGIT ~ ASCII_DIGIT* | "-"? ~ ASCII_DIGIT.
func matchNumber(p *peg) bool {
	i := p.pos
	if i < len(p.s) && p.s[i] == '-' {
		i++
	}
	if i < len(p.s) && p.s[i] >= '1' && p.s[i] <= '9' {
		p.pos = i + 1
		p.digits()
		return true
	}
	if i < len(p.s) && isASCIIDigit(p.s[i]) {
		p.pos = i + 1
		return true
	}
	return false
}

// wordEnd is !(ASCII_ALPHANUMERIC | "_").
func (p *peg) wordEnd() bool {
	c, ok := p.peekByte()
	return !ok || !isASCIIAlnum(c) && c != '_'
}

// wordOp is an atomic word operator: one of the words, not followed by
// (ASCII_ALPHANUMERIC | "_"); the first word that matches decides.
func wordOp(r pegRule, words ...string) pfn {
	return atomicRule(r, func(p *peg) bool {
		for _, w := range words {
			if strings.HasPrefix(p.s[p.pos:], w) {
				p.pos += len(w)
				return p.wordEnd()
			}
		}
		return false
	})
}

func symbol(r pegRule, s string) pfn { return atomicRule(r, lit(s)) }

// The rules of grammar.pest; the comments are its text.
var (
	gLiteral, gStr, gStringList, gPosNumber, gNumber, gDecimal, gNumbersList pfn
	gNumbersRange, gFromCurrent, gFromRoot, gOp, gBoolean, gNull             pfn
	gArrayLiteral, gObjectLiteral, gJSONValue, gFunctionName, gFunctionCall  pfn
	gTerm, gPostfixMethod, gMethodChain, gArithExpr, gSingleFilter           pfn
	gInnerFilter, gFilter, gAll, gElement, gRoot, gQuery                     pfn
)

// The comments quote grammar.pest, and a sequence repeats its parts.
//
//nolint:gocritic // see above: neither is commented-out code nor a duplicated option
func init() {
	// literal = @{('a' .. 'z' | 'A' .. 'Z' | '0' .. '9' | "-" | "_" | "`" | "+" | "#" | "%" | "$" | "^" | "/" | ":")+}
	gLiteral = atomicRule(rLiteral, func(p *peg) bool {
		start := p.pos
		for p.pos < len(p.s) && isJSONPathLiteralByte(p.s[p.pos]) {
			p.pos++
		}
		return p.pos > start
	})
	// string = _{("'" ~ (string_value) ~ "'") | ("\"" ~ (string_value) ~ "\"") | ("\"" ~ (string_value_escape_1) ~ "\"") | ("'" ~ (string_value_escape_2) ~ "'")}
	sv := stringValue(rStringValue, 0)
	gStr = choice(
		seq(lit("'"), sv, lit("'")),
		seq(lit(`"`), sv, lit(`"`)),
		seq(lit(`"`), stringValue(rStringValueEscape1, '"'), lit(`"`)),
		seq(lit("'"), stringValue(rStringValueEscape2, '\''), lit("'")),
	)
	// string_list = {string ~ ("," ~ string)*}
	gStringList = rule(rStringList, seq(gStr, star(seq(lit(","), gStr))))
	// pos_number = @{ASCII_NONZERO_DIGIT ~ ASCII_DIGIT*}
	gPosNumber = atomicRule(rPosNumber, func(p *peg) bool {
		if c, ok := p.peekByte(); !ok || c < '1' || c > '9' {
			return false
		}
		p.pos++
		p.digits()
		return true
	})
	// number = @{"-"? ~ ASCII_NONZERO_DIGIT ~ ASCII_DIGIT* | "-"? ~ ASCII_DIGIT}
	gNumber = atomicRule(rNumber, matchNumber)
	// decimal = @{number ~ ("." ~ ASCII_DIGIT+)?}
	gDecimal = atomicRule(rDecimal, func(p *peg) bool {
		if !matchNumber(p) {
			return false
		}
		if p.pos+1 < len(p.s) && p.s[p.pos] == '.' && isASCIIDigit(p.s[p.pos+1]) {
			p.pos++
			p.digits()
		}
		return true
	})
	// numbers_list = {number ~ ("," ~ number)*}
	gNumbersList = rule(rNumbersList, seq(gNumber, star(seq(lit(","), gNumber))))
	// numbers_range = {(full_range | right_range | all_range | left_range)}
	//     right_range = {":" ~ number ~ ((":" ~ pos_number) | ":")?}
	//     all_range = {":" ~ ((":" ~ pos_number) | ":")?}
	//     left_range = {number ~ ":"  ~ ((":" ~ pos_number) | ":")?}
	//     full_range = {number ~ ":" ~ number  ~ ((":" ~ pos_number) | ":")?}
	step := opt(choice(seq(lit(":"), gPosNumber), lit(":")))
	gNumbersRange = rule(rNumbersRange, choice(
		rule(rFullRange, seq(gNumber, lit(":"), gNumber, step)),
		rule(rRightRange, seq(lit(":"), gNumber, step)),
		rule(rAllRange, seq(lit(":"), step)),
		rule(rLeftRange, seq(gNumber, lit(":"), step)),
	))
	// from_current = {"@" ~ root?}
	// from_root    = {"$" ~ root?}
	gFromCurrent = rule(rFromCurrent, seq(lit("@"), opt(ref(&gRoot))))
	gFromRoot = rule(rFromRoot, seq(lit("$"), opt(ref(&gRoot))))
	// op = _{ge | gt | le | lt | eq | ne | re | in_op | nin_op | subsetof_op | anyof_op | noneof_op | size_op | empty_op}
	gOp = choice(
		symbol(rGe, ">="), symbol(rGt, ">"), symbol(rLe, "<="), symbol(rLt, "<"),
		symbol(rEq, "=="), symbol(rNe, "!="), symbol(rRe, "=~"),
		wordOp(rInOp, "in"), wordOp(rNinOp, "nin"), wordOp(rSubsetofOp, "subsetof"),
		wordOp(rAnyofOp, "anyof"), wordOp(rNoneofOp, "noneof"), wordOp(rSizeOp, "sizeof", "size"),
		wordOp(rEmptyOp, "empty"),
	)
	// boolean = _{boolean_true | boolean_false}
	// null = @{"null"}
	gBoolean = choice(symbol(rBooleanTrue, "true"), symbol(rBooleanFalse, "false"))
	gNull = symbol(rNull, "null")
	// array_literal = {"[" ~ (json_value ~ ("," ~ json_value)*)? ~ "]"}
	// object_literal = {"{" ~ (object_member ~ ("," ~ object_member)*)? ~ "}"}
	// object_member = {string ~ ":" ~ json_value}
	// json_value = _{decimal | string | boolean | null | array_literal | object_literal}
	jsonValue := ref(&gJSONValue)
	gArrayLiteral = rule(rArrayLiteral, seq(lit("["), opt(seq(jsonValue, star(seq(lit(","), jsonValue)))), lit("]")))
	member := rule(rObjectMember, seq(gStr, lit(":"), jsonValue))
	gObjectLiteral = rule(rObjectLiteral, seq(lit("{"), opt(seq(member, star(seq(lit(","), member)))), lit("}")))
	gJSONValue = choice(gDecimal, gStr, gBoolean, gNull, gArrayLiteral, gObjectLiteral)
	// function_name = @{ASCII_ALPHA ~ (ASCII_ALPHANUMERIC | "_")*}
	gFunctionName = atomicRule(rFunctionName, func(p *peg) bool {
		if c, ok := p.peekByte(); !ok || !isASCIIAlpha(c) {
			return false
		}
		p.pos++
		for p.pos < len(p.s) && (isASCIIAlnum(p.s[p.pos]) || p.s[p.pos] == '_') {
			p.pos++
		}
		return true
	})
	// function_call = {function_name ~ "(" ~ (term ~ ("," ~ term)*)? ~ ")"}
	term := ref(&gTerm)
	gFunctionCall = rule(rFunctionCall, seq(gFunctionName, lit("("), opt(seq(term, star(seq(lit(","), term)))), lit(")")))
	// term = _{select_term | decimal | string | boolean | null | array_literal | object_literal | function_call}
	gTerm = choice(gFromCurrent, gFromRoot, gDecimal, gStr, gBoolean, gNull, gArrayLiteral, gObjectLiteral, gFunctionCall)
	// postfix_method = {"." ~ function_name ~ "(" ~ (arith_expr ~ ("," ~ arith_expr)*)? ~ ")"}
	expr := ref(&gArithExpr)
	gPostfixMethod = rule(rPostfixMethod, seq(lit("."), gFunctionName, lit("("), opt(seq(expr, star(seq(lit(","), expr)))), lit(")")))
	// method_chain = _{term ~ (get_keys_op | postfix_method+)?}
	gMethodChain = group(rMethodChain, seq(gTerm, opt(choice(rule(rGetKeysOp, lit("~")), plus(gPostfixMethod)))))
	// arith_primary = _{"(" ~ arith_expr ~ ")" | method_chain}
	// arith_factor = {unary_op? ~ arith_primary}
	// arith_term = {arith_factor ~ (mul_op ~ arith_factor)*}
	// arith_expr = {arith_term ~ (add_op ~ arith_term)*}
	primary := choice(seq(lit("("), expr, lit(")")), gMethodChain)
	factor := rule(rArithFactor, seq(opt(choice(symbol(rNeg, "-"), symbol(rPos, "+"))), primary))
	arithTerm := rule(rArithTerm, seq(factor, star(seq(choice(symbol(rMul, "*"), symbol(rDiv, "/"), symbol(rRem, "%")), factor))))
	gArithExpr = rule(rArithExpr, seq(arithTerm, star(seq(choice(symbol(rAdd, "+"), symbol(rSub, "-")), arithTerm))))
	// single_filter = {arith_expr ~ (op ~ arith_expr)?}
	gSingleFilter = rule(rSingleFilter, seq(gArithExpr, opt(seq(gOp, gArithExpr))))
	// filter_parentheses = _{"(" ~ (string | filter_parentheses | !("(" | ")" | "'" | "\"") ~ ANY)* ~ ")"}
	// grouped_filter = _{&(filter_parentheses ~ !(op | add_op | mul_op)) ~ "(" ~ filter ~ ")"}
	// negation = {"!" ~ inner_filter}
	// inner_filter = _{negation | grouped_filter | single_filter}
	// filter = {inner_filter ~ (filter_relation ~ inner_filter)*}
	var filterParens pfn
	anyByte := func(p *peg) bool {
		if p.pos < len(p.s) {
			p.pos++
			return true
		}
		return false
	}
	filterParens = seq(lit("("), star(choice(gStr, ref(&filterParens), seq(not(choice(lit("("), lit(")"), lit("'"), lit(`"`))), anyByte))), lit(")"))
	arithOp := choice(symbol(rAdd, "+"), symbol(rSub, "-"), symbol(rMul, "*"), symbol(rDiv, "/"), symbol(rRem, "%"))
	grouped := seq(and(seq(filterParens, not(choice(gOp, arithOp)))), lit("("), ref(&gFilter), lit(")"))
	inner := ref(&gInnerFilter)
	gInnerFilter = choice(rule(rNegation, seq(lit("!"), inner)), grouped, gSingleFilter)
	relation := choice(rule(rAnd, lit("&&")), rule(rOr, lit("||")))
	gFilter = rule(rFilter, seq(gInnerFilter, star(seq(relation, gInnerFilter))))
	// all = {"*"}
	// full_scan = {".."}
	// bracket = _{numbers_range | numbers_list | string_list | all | "?" ~ filter}
	gAll = rule(rAll, lit("*"))
	fullScan := rule(rFullScan, lit(".."))
	bracket := choice(gNumbersRange, gNumbersList, gStringList, gAll, seq(lit("?"), gFilter))
	// element = _{"." ~ !(function_name ~ "(") ~ literal | full_scan ~ (literal | all | "[" ~ bracket ~ "]") | "." ~ all | ("."? ~ "[" ~ bracket ~ "]")}
	gElement = choice(
		seq(lit("."), not(seq(gFunctionName, lit("("))), gLiteral),
		seq(fullScan, choice(gLiteral, gAll, seq(lit("["), bracket, lit("]")))),
		seq(lit("."), gAll),
		seq(opt(lit(".")), lit("["), bracket, lit("]")),
	)
	// op_keyword = @{("in" | "nin" | "subsetof" | "anyof" | "noneof" | "sizeof" | "size" | "empty") ~ !(ASCII_ALPHANUMERIC | "_")}
	// first_element = _{(!op_keyword ~ literal) | all}
	// root = {(element|first_element) ~ (element)*}
	opKeyword := wordOp(rOpKeyword, "in", "nin", "subsetof", "anyof", "noneof", "sizeof", "size", "empty")
	firstElement := choice(seq(not(opKeyword), gLiteral), gAll)
	gRoot = rule(rRoot, seq(choice(gElement, firstElement), star(gElement)))
	// query = _{SOI ~ arith_expr ~ EOI}
	soi := func(p *peg) bool { return p.pos == 0 }
	gQuery = seq(soi, gArithExpr, rule(rEOI, func(p *peg) bool { return p.pos == len(p.s) }))
}

// maxJSONPathDepth is RedisJSON's MAX_NESTING_DEPTH: a path nesting more
// brackets and parentheses (outside quotes) is refused before parsing.
const maxJSONPathDepth = 128

func jsonPathBracketDepth(path string) int {
	depth, most := 0, 0
	var quote byte
	escaped := false
	for i := 0; i < len(path); i++ {
		b := path[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == quote:
				quote = 0
			}
			continue
		}
		switch b {
		case '\'', '"':
			quote = b
		case '(', '[':
			depth++
			most = max(most, depth)
		case ')', ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return most
}

// pegParse parses s as grammar.pest's query; it returns the arith_expr.
func pegParse(s string) (*pnode, error) {
	if jsonPathBracketDepth(s) > maxJSONPathDepth {
		return nil, &JSONPathError{Msg: "JSONPath nesting too deep (max depth 128)", Bare: true}
	}
	p := &peg{s: s}
	if gQuery(p) {
		return p.out[0], nil
	}
	return nil, &JSONPathError{Pos: p.attemptPos, Msg: pegExpected(p.posAtt, p.negAtt)}
}

func pegRuleList(rules []pegRule) string {
	sort.Slice(rules, func(i, j int) bool { return rules[i] < rules[j] })
	var b strings.Builder
	for i, r := range rules {
		if i > 0 && rules[i-1] == r {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pegRuleNames[r])
	}
	return b.String()
}

func pegExpected(pos, neg []pegRule) string {
	ps, ns := pegRuleList(pos), pegRuleList(neg)
	switch {
	case ps == "" && ns == "":
		return "parsing error"
	case ns == "":
		return "expected one of the following: " + ps
	case ps == "":
		return "unexpected tokens found: " + ns
	}
	return "expected one of the following: " + ps + ", unexpected tokens found: " + ns
}
