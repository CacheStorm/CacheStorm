package store

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The syntax, with spaces allowed between tokens:
//
//	top      = sum
//	sum      = product { ("+" | "-") product }
//	product  = signed { ("*" | "/" | "%") signed }
//	signed   = [ "+" | "-" ] operand
//	operand  = "(" sum ")" | (literal | path | call) ( "~" | { method } )
//	path     = ("$" | "@") [ key | "*" ] { segment }
//	segment  = "." (key | "*") | [ "." ] bracket | ".." (key | "*" | bracket)
//	bracket  = "[" ( "*" | string {"," string} | int {"," int} | slice | "?" filter ) "]"
//	call     = name "(" [ argument { "," argument } ] ")"
//	argument = literal | path | call
//	method   = "." name "(" [ sum { "," sum } ] ")"
//	filter   = both { "||" both }
//	both     = test { "&&" test }
//	test     = { "!" } ( sum [ comparison sum ] )
//
// In a filter a parenthesized operand may hold a filter. The parser reads
// it once and looks at what it got, instead of trying both readings, so
// nested parentheses take linear time.

// JSONPathError is a path syntax error. Pos counts bytes in the path, a
// legacy one with the "$" or "$." it is read with in front.
type JSONPathError struct {
	Pos int
	Msg string
}

func (e *JSONPathError) Error() string {
	return fmt.Sprintf("Error occurred at position %d: %s", e.Pos, e.Msg)
}

// jsonPathMaxDepth bounds how deeply a path nests brackets.
const jsonPathMaxDepth = 128

// expected is a set of things the parser could have taken.
type expected uint32

const (
	wantEnd expected = 1 << iota
	wantOperator
	wantComparison
	wantLogic
	wantMethod
	wantSegment
	wantKey
	wantIndex
	wantSlice
	wantStar
	wantFilter
	wantStep
	wantOperand
	wantArgument
	wantLiteral
	wantMember
	wantKeyList
)

var expectedNames = []string{
	"the end of the path", "an arithmetic operator", "a comparison", "'&&' or '||'", "a method", "a path segment",
	"a key", "an index", "a slice", "'*'", "a filter", "a positive step", "an operand",
	"a literal, a path or a function", "a literal", "an object member", "'~'",
}

func (w expected) String() string {
	var names []string
	for i, name := range expectedNames {
		if w&(1<<i) != 0 {
			names = append(names, name)
		}
	}
	if n := len(names); n > 1 {
		names = append(names[:n-2], names[n-2]+" or "+names[n-1])
	}
	return "expected " + strings.Join(names, ", ")
}

type pathParser struct {
	s     string
	pos   int
	depth int
	// far is the furthest position something else was expected at.
	far     int
	want    expected
	tooDeep bool
}

// term is a parsed operand or, in a filter, a condition.
type term struct {
	eval termFunc
	// test is set for a condition, which is no operand.
	test testFunc
	// steps is the path of an operand that is just a path of the document.
	steps  []pathStep
	isPath bool
}

func (t term) condition() testFunc {
	if t.test != nil {
		return t.test
	}
	return truth(t.eval)
}

// JSONPathLegacy reports whether s is read as a legacy path: it is not when
// it starts like a path from "$", a group, or a function call.
func JSONPathLegacy(s string) bool {
	if s != "" && (s[0] == '-' || s[0] == '+') {
		rest := strings.TrimLeft(s[1:], " ")
		return !rootedPath(rest) && !strings.HasPrefix(rest, "(")
	}
	if rootedPath(s) || strings.HasPrefix(s, "(") {
		return false
	}
	i := 0
	for i < len(s) && (isNameByte(s[i]) && (i > 0 || s[i] < '0' || s[i] > '9')) {
		i++
	}
	return i == 0 || !strings.HasPrefix(strings.TrimLeft(s[i:], " "), "(")
}

func rootedPath(s string) bool {
	return s == "$" || len(s) > 1 && s[0] == '$' && (s[1] == '.' || s[1] == '[' || s[1] == '~')
}

func parseJSONPath(s string) (*JSONPath, error) {
	path := &JSONPath{Text: strings.Clone(s), Legacy: JSONPathLegacy(s)}
	text := path.Text
	if path.Legacy {
		switch {
		case text == ".":
			text = "$"
		case strings.HasPrefix(text, "."):
			text = "$" + text
		default:
			text = "$." + text
		}
	}
	p := &pathParser{s: text}
	t, ok := p.sum(false)
	if ok && p.pos == len(p.s) {
		if path.Projection = !t.isPath; path.Projection {
			path.expr = t.eval
		} else {
			path.steps = t.steps
		}
		return path, nil
	}
	if ok {
		p.expect(wantEnd)
	}
	if p.tooDeep {
		return nil, &JSONPathError{Pos: p.far, Msg: "the path nests more than 128 levels deep"}
	}
	return nil, &JSONPathError{Pos: p.far, Msg: p.want.String()}
}

// expect notes what could have come at the current position.
func (p *pathParser) expect(w expected) {
	if p.tooDeep {
		return
	}
	if p.pos > p.far {
		p.far, p.want = p.pos, 0
	}
	if p.pos == p.far {
		p.want |= w
	}
}

// nest enters a bracket.
func (p *pathParser) nest() bool {
	if p.depth++; p.depth > jsonPathMaxDepth {
		if !p.tooDeep {
			p.far, p.tooDeep = p.pos, true
		}
		return false
	}
	return true
}

func (p *pathParser) spaces() {
	for p.pos < len(p.s) && p.s[p.pos] == ' ' {
		p.pos++
	}
}

// peek skips spaces and returns the next byte, 0 at the end.
func (p *pathParser) peek() byte {
	p.spaces()
	if p.pos < len(p.s) {
		return p.s[p.pos]
	}
	return 0
}

// take skips spaces and then tok, if it comes next.
func (p *pathParser) take(tok string) bool {
	p.spaces()
	if strings.HasPrefix(p.s[p.pos:], tok) {
		p.pos += len(tok)
		return true
	}
	return false
}

// filter parses a condition. Every level returns with the position at the
// first byte it did not take, spaces skipped.
func (p *pathParser) filter() (term, bool) {
	left, ok := p.both()
	if !ok {
		return left, false
	}
	for p.take("||") {
		right, ok := p.both()
		if !ok {
			return right, false
		}
		a, b := left.condition(), right.condition()
		left = term{test: func(sc *scope) bool { return a(sc) || b(sc) }}
	}
	return left, true
}

func (p *pathParser) both() (term, bool) {
	left, ok := p.test()
	if !ok {
		return left, false
	}
	for p.take("&&") {
		right, ok := p.test()
		if !ok {
			return right, false
		}
		a, b := left.condition(), right.condition()
		left = term{test: func(sc *scope) bool { return a(sc) && b(sc) }}
	}
	return left, true
}

func (p *pathParser) test() (term, bool) {
	negated, inverted := false, false
	for p.peek() == '!' {
		p.pos++
		negated, inverted = true, !inverted
	}
	t, ok := p.sum(true)
	if !ok {
		return t, false
	}
	if t.test == nil {
		p.expect(wantComparison)
		if op := p.comparison(); op != nil {
			right, ok := p.sum(true)
			if !ok {
				return right, false
			}
			if right.test != nil {
				return right, false
			}
			t = term{test: op(t.eval, right.eval)}
		}
	}
	p.expect(wantLogic)
	if negated {
		inner := t.condition()
		t = term{test: func(sc *scope) bool { return inner(sc) != inverted }}
	}
	return t, true
}

// comparison takes a comparison operator and returns what builds its test.
func (p *pathParser) comparison() func(a, b termFunc) testFunc {
	p.spaces()
	rest := p.s[p.pos:]
	for _, op := range comparisonSymbols {
		if strings.HasPrefix(rest, op.text) {
			p.pos += len(op.text)
			return op.build
		}
	}
	if word := wordOperator(rest); word != "" {
		p.pos += len(word)
		return comparisonWords[word]
	}
	return nil
}

// wordOperator is the word operator s starts with. A longer word that only
// begins like one is a key.
func wordOperator(s string) string {
	n := 0
	for n < len(s) && isNameByte(s[n]) {
		n++
	}
	if _, ok := comparisonWords[s[:n]]; ok {
		return s[:n]
	}
	return ""
}

func (p *pathParser) sum(inFilter bool) (term, bool) {
	return p.operators(inFilter, "+-", func() (term, bool) {
		return p.operators(inFilter, "*/%", func() (term, bool) { return p.signed(inFilter) })
	})
}

// operators parses operands joined by any of ops, grouping to the left.
func (p *pathParser) operators(inFilter bool, ops string, operand func() (term, bool)) (term, bool) {
	left, ok := operand()
	if !ok || left.test != nil {
		return left, ok
	}
	for {
		p.expect(wantOperator)
		c := p.peek()
		if c == 0 || strings.IndexByte(ops, c) < 0 {
			return left, true
		}
		p.pos++
		right, ok := operand()
		if !ok || right.test != nil {
			return right, false
		}
		left = term{eval: arithmetic(c, left.eval, right.eval)}
	}
}

func (p *pathParser) signed(inFilter bool) (term, bool) {
	c := p.peek()
	p.expect(wantOperand)
	if c != '-' && c != '+' {
		return p.operand(inFilter)
	}
	p.pos++
	p.peek()
	p.expect(wantOperand)
	t, ok := p.operand(inFilter)
	if !ok || t.test != nil {
		return t, false
	}
	return term{eval: signedTerm(t.eval, c == '-')}, true
}

func (p *pathParser) operand(inFilter bool) (term, bool) {
	if p.take("(") {
		if !p.nest() {
			return term{}, false
		}
		defer func() { p.depth-- }()
		inner := p.filter
		if !inFilter {
			inner = func() (term, bool) { return p.sum(false) }
		}
		t, ok := inner()
		if !ok || !p.take(")") {
			return t, false
		}
		p.spaces()
		return t, true
	}
	t, ok := p.simple()
	if !ok {
		return t, false
	}
	c := p.peek()
	p.expect(wantKeyList)
	if c == '~' {
		p.pos++
		p.spaces()
		return term{eval: callFunction("keys", []termFunc{t.eval})}, true
	}
	for {
		p.expect(wantMethod)
		name, ok := p.methodName()
		if !ok {
			return t, true
		}
		args, ok := p.arguments(func() (term, bool) { return p.sum(false) })
		if !ok {
			return t, false
		}
		t = term{eval: callFunction(name, append([]termFunc{t.eval}, args...))}
	}
}

// simple parses a literal, a path or a function call.
func (p *pathParser) simple() (term, bool) {
	switch c := p.peek(); {
	case c == '$' || c == '@':
		p.pos++
		steps, ok := p.segments()
		if !ok {
			return term{}, false
		}
		return pathTerm(c == '@', steps), true
	case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		start := p.pos
		if name := p.name(); constants[name] == nil && p.take("(") {
			p.pos--
			args, ok := p.arguments(p.argument)
			if !ok {
				return term{}, false
			}
			return term{eval: callFunction(name, args)}, true
		}
		p.pos = start
	}
	v, ok := p.literal()
	if !ok {
		return term{}, false
	}
	return literalTerm(v), true
}

func (p *pathParser) argument() (term, bool) {
	p.peek()
	p.expect(wantArgument)
	return p.simple()
}

// arguments parses a parenthesized argument list.
func (p *pathParser) arguments(one func() (term, bool)) ([]termFunc, bool) {
	if !p.take("(") || !p.nest() {
		return nil, false
	}
	defer func() { p.depth-- }()
	var args []termFunc
	if p.take(")") {
		p.spaces()
		return nil, true
	}
	for {
		t, ok := one()
		if !ok {
			return nil, false
		}
		args = append(args, t.eval)
		if p.take(")") {
			p.spaces()
			return args, true
		}
		if !p.take(",") {
			return nil, false
		}
	}
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func (p *pathParser) name() string {
	start := p.pos
	for p.pos < len(p.s) && isNameByte(p.s[p.pos]) {
		p.pos++
	}
	return p.s[start:p.pos]
}

// methodName takes ".name" when a call follows, and nothing otherwise.
func (p *pathParser) methodName() (string, bool) {
	start := p.pos
	if !p.take(".") {
		return "", false
	}
	c := p.peek()
	p.expect(wantMethod)
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
		if name := p.name(); p.peek() == '(' {
			return name, true
		}
	}
	p.pos = start
	return "", false
}

// isKeyByte reports whether an unquoted key may hold c.
func isKeyByte(c byte) bool {
	return isNameByte(c) || strings.IndexByte("-`+#%$^/:", c) >= 0
}

func (p *pathParser) key() string {
	start := p.pos
	for p.pos < len(p.s) && isKeyByte(p.s[p.pos]) {
		p.pos++
	}
	return p.s[start:p.pos]
}

// segments parses what follows "$" or "@". It stops before a method.
func (p *pathParser) segments() ([]pathStep, bool) {
	var steps []pathStep
	if c := p.peek(); isKeyByte(c) && wordOperator(p.s[p.pos:]) == "" {
		steps = append(steps, pathStep{kind: stepKeys, keys: []string{p.key()}})
	} else if c == '*' {
		p.pos++
		steps = append(steps, pathStep{kind: stepAll})
	}
	for {
		p.spaces()
		start := p.pos
		step := pathStep{}
		dotted := false
		switch {
		case p.take(".."):
			step.deep, dotted = true, true
		case p.take("."):
			dotted = true
		}
		c := p.peek()
		if dotted {
			w := wantKey | wantStar
			if !step.deep {
				w |= wantMethod
			}
			p.expect(w)
		} else {
			p.expect(wantSegment)
		}
		switch {
		case c == '[':
			p.pos++
			if !p.bracket(&step) {
				return nil, false
			}
		case dotted && c == '*':
			p.pos++
			step.kind = stepAll
		case dotted && isKeyByte(c):
			if !step.deep {
				at := p.pos
				p.pos = start
				if _, ok := p.methodName(); ok {
					p.pos = start
					return steps, true
				}
				p.pos = at
			}
			step.kind, step.keys = stepKeys, []string{p.key()}
		case dotted:
			return nil, false
		default:
			return steps, true
		}
		steps = append(steps, step)
	}
}

func (p *pathParser) bracket(step *pathStep) bool {
	if !p.nest() {
		return false
	}
	defer func() { p.depth-- }()
	c := p.peek()
	p.expect(wantKey | wantIndex | wantSlice | wantStar | wantFilter)
	switch c {
	case '*':
		p.pos++
		step.kind = stepAll
	case '?':
		p.pos++
		p.peek()
		p.expect(wantFilter)
		t, ok := p.filter()
		if !ok {
			return false
		}
		step.kind, step.test = stepFilter, t.condition()
	case '\'', '"':
		step.kind = stepKeys
		for {
			p.spaces()
			key, ok := p.quoted()
			if !ok {
				return false
			}
			step.keys = append(step.keys, key)
			if !p.take(",") {
				break
			}
		}
	default:
		if !p.positions(step) {
			return false
		}
	}
	return p.take("]")
}

// positions parses a list of indexes or a slice.
func (p *pathParser) positions(step *pathStep) bool {
	first, given := p.integer()
	if !given && p.peek() != ':' {
		return false
	}
	if p.take(":") {
		step.kind, step.slice = stepSlice, sliceStep{from: first, by: 1}
		p.spaces()
		step.slice.to, step.slice.hasTo = p.integer()
		if p.take(":") {
			p.spaces()
			if c := p.peek(); c != ']' {
				start := p.pos
				if step.slice.by, _ = p.integer(); step.slice.by <= 0 {
					p.pos = start
					p.expect(wantStep)
					return false
				}
			}
		}
		return true
	}
	step.kind, step.indexes = stepIndexes, []int{first}
	for p.take(",") {
		p.spaces()
		p.expect(wantIndex)
		i, ok := p.integer()
		if !ok {
			return false
		}
		step.indexes = append(step.indexes, i)
	}
	return true
}

// digits takes a decimal integer without leading zeros.
func (p *pathParser) digits() string {
	start := p.pos
	for p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
		p.pos++
		if p.s[start] == '0' {
			break
		}
	}
	return p.s[start:p.pos]
}

// integer takes a signed integer, clamped to what an array can hold.
func (p *pathParser) integer() (int, bool) {
	start := p.pos
	if p.pos < len(p.s) && p.s[p.pos] == '-' {
		p.pos++
	}
	if p.digits() == "" {
		p.pos = start
		return 0, false
	}
	v, _ := strconv.ParseInt(p.s[start:p.pos], 10, 64) //nolint:errcheck // out of range clamps
	return int(min(max(v, math.MinInt32), math.MaxInt32)), true
}

// quoted takes a quoted string, whose only escapes are the backslash and
// the quotes.
func (p *pathParser) quoted() (string, bool) {
	if p.pos >= len(p.s) || p.s[p.pos] != '\'' && p.s[p.pos] != '"' {
		return "", false
	}
	start, quote := p.pos, p.s[p.pos]
	var b strings.Builder
	for i := start + 1; i < len(p.s); i++ {
		switch c := p.s[i]; c {
		case quote:
			p.pos = i + 1
			return b.String(), true
		case '\\':
			if i++; i >= len(p.s) || p.s[i] != '\\' && p.s[i] != quote {
				return "", false
			}
			b.WriteByte(p.s[i])
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

var constants = map[string]*JNode{
	"true":  {Kind: JBool, Bool: true},
	"false": {Kind: JBool},
	"null":  {Kind: JNull},
}

// literal parses a JSON-like value.
func (p *pathParser) literal() (*JNode, bool) {
	c := p.peek()
	switch {
	case c == '\'' || c == '"':
		s, ok := p.quoted()
		return &JNode{Kind: JString, Str: s}, ok
	case c == '[':
		return p.list()
	case c == '{':
		return p.object()
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	}
	for word, v := range constants {
		if strings.HasPrefix(p.s[p.pos:], word) {
			p.pos += len(word)
			return v, true
		}
	}
	return nil, false
}

func (p *pathParser) list() (*JNode, bool) {
	if !p.nest() {
		return nil, false
	}
	defer func() { p.depth-- }()
	p.pos++
	n := &JNode{Kind: JArray, Arr: []*JNode{}}
	if p.take("]") {
		return n, true
	}
	for {
		p.spaces()
		p.expect(wantLiteral)
		v, ok := p.literal()
		if !ok {
			return nil, false
		}
		n.Arr = append(n.Arr, v)
		if p.take("]") {
			return n, true
		}
		if !p.take(",") {
			return nil, false
		}
	}
}

func (p *pathParser) object() (*JNode, bool) {
	if !p.nest() {
		return nil, false
	}
	defer func() { p.depth-- }()
	p.pos++
	n := &JNode{Kind: JObject}
	if p.take("}") {
		return n, true
	}
	for {
		p.spaces()
		p.expect(wantMember)
		key, ok := p.quoted()
		if !ok || !p.take(":") {
			return nil, false
		}
		p.spaces()
		p.expect(wantLiteral)
		v, ok := p.literal()
		if !ok {
			return nil, false
		}
		n.Put(key, v)
		if p.take("}") {
			return n, true
		}
		if !p.take(",") {
			return nil, false
		}
	}
}

// number parses an integer or a decimal fraction. An integer past the
// 64-bit range is a float.
func (p *pathParser) number() (*JNode, bool) {
	start := p.pos
	if p.s[p.pos] == '-' {
		p.pos++
	}
	if p.digits() == "" {
		p.pos = start
		return nil, false
	}
	whole := p.pos
	if p.pos+1 < len(p.s) && p.s[p.pos] == '.' && p.s[p.pos+1] >= '0' && p.s[p.pos+1] <= '9' {
		for p.pos++; p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9'; p.pos++ {
		}
	}
	text := p.s[start:p.pos]
	if p.pos == whole {
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
			return &JNode{Kind: JInt, Int: i}, true
		}
	}
	f, err := strconv.ParseFloat(text, 64)
	return &JNode{Kind: JFloat, Float: f}, err == nil
}
