package search

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/cmath"
)

// Expr is a parsed APPLY or FILTER expression.
type Expr struct {
	root formula
	// gap is the side of an operator that failed to parse at the very end of
	// the text. Redis reports it only once the properties are known.
	gap error
}

// formula is a part of an expression that has a value of its own.
type formula interface {
	value(ev *evaluation) (cell, answer)
	// parts are the formulas it is made of, in the order they are written.
	parts() []formula
	// title names it in FT.PROFILE.
	title() string
}

type (
	literal  struct{ held cell }
	property struct{ name string }
	// operation is l op r, with an arithmetic or a comparison operator.
	operation struct {
		op   lexeme
		l, r formula
	}
	// logical is l && r or l || r, which looks at r only if it must. A
	// property the row lacks counts as false on the left.
	logical struct {
		or   bool
		l, r formula
	}
	negation struct{ of formula }
	call     struct {
		name string
		fn   *function
		args []formula
	}
)

func (literal) parts() []formula      { return nil }
func (property) parts() []formula     { return nil }
func (b *operation) parts() []formula { return []formula{b.l, b.r} }
func (g *logical) parts() []formula   { return []formula{g.l, g.r} }
func (n negation) parts() []formula   { return []formula{n.of} }
func (c *call) parts() []formula      { return c.args }

func (l literal) title() string {
	if l.held.null {
		return "Literal NULL"
	}
	return "Literal " + l.held.v
}
func (p property) title() string { return "Property " + p.name }
func (b *operation) title() string {
	if b.op.binds() == bindsCompare {
		return "Predicate " + b.op.String()
	}
	return "Operator " + b.op.String()
}
func (g *logical) title() string {
	if g.or {
		return "Predicate ||"
	}
	return "Predicate &&"
}
func (negation) title() string { return "Inverted" }
func (c *call) title() string  { return "Function " + c.name }

// ProfileExprType is how FT.PROFILE names an APPLY or FILTER step.
func ProfileExprType(e *Expr) string { return e.root.title() }

// Copies reports whether the expression is a property or a literal alone,
// whose value an APPLY copies.
func (e *Expr) Copies() bool {
	switch e.root.(type) {
	case property, literal:
		return true
	}
	return false
}

// CopiedProperty returns the property the expression is, if it is one alone.
func (e *Expr) CopiedProperty() (string, bool) {
	p, ok := e.root.(property)
	return p.name, ok
}

// Properties returns the names of the properties the expression reads, in the
// order they are written.
func (e *Expr) Properties() []string { return propertiesOf(e.root, nil) }

func propertiesOf(f formula, names []string) []string {
	if p, ok := f.(property); ok {
		return append(names, p.name)
	}
	for _, part := range f.parts() {
		names = propertiesOf(part, names)
	}
	return names
}

// Lookup calls check with every property in the order they are written, and
// returns the first error.
func (e *Expr) Lookup(check func(name string) error) error {
	for _, name := range e.Properties() {
		if err := check(name); err != nil {
			return err
		}
	}
	return e.gap
}

// lexeme is a kind of token.
type lexeme uint8

const (
	lexEnd lexeme = iota
	lexNumber
	lexProperty
	lexName
	lexString
	lexOpen
	lexClose
	lexComma
	lexNot
	lexOr
	lexAnd
	lexEqual
	lexUnequal
	lexLess
	lexAtMost
	lexGreater
	lexAtLeast
	lexPlus
	lexMinus
	lexTimes
	lexDivide
	lexModulo
	lexPower
)

var lexemeText = [...]string{
	lexOpen: "(", lexClose: ")", lexComma: ",", lexNot: "!", lexOr: "||", lexAnd: "&&", lexEqual: "==",
	lexUnequal: "!=", lexLess: "<", lexAtMost: "<=", lexGreater: ">", lexAtLeast: ">=", lexPlus: "+", lexMinus: "-",
	lexTimes: "*", lexDivide: "/", lexModulo: "%", lexPower: "^",
}

func (l lexeme) String() string { return lexemeText[l] }

// How tightly the operators bind, the loosest first.
const (
	bindsNothing = iota
	bindsOr
	bindsAnd
	bindsNot
	bindsCompare
	bindsSum
	bindsProduct
	bindsPower
)

// binds is how tightly an operator between two formulas binds, bindsNothing
// for any other token.
func (l lexeme) binds() int {
	switch {
	case l == lexOr:
		return bindsOr
	case l == lexAnd:
		return bindsAnd
	case l >= lexEqual && l <= lexAtLeast:
		return bindsCompare
	case l == lexPlus || l == lexMinus:
		return bindsSum
	case l == lexTimes || l == lexDivide || l == lexModulo:
		return bindsProduct
	case l == lexPower:
		return bindsPower
	}
	return bindsNothing
}

type token struct {
	kind lexeme
	at   int
	text string
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func asciiPunct(c byte) bool {
	return c > ' ' && c < 0x7f && !isDigit(c) && !isLetter(c)
}

// digits returns the end of the digits that start at i.
func digits(s string, i int) int {
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return i
}

// signedNumberEnd returns the end of the number that starts at i, i if none does: a
// sign, digits, a point with digits after it and an exponent with digits. A
// sign may also have inf after it.
func signedNumberEnd(s string, i int) int {
	from := i
	if s[i] == '+' || s[i] == '-' {
		if i++; strings.HasPrefix(s[i:], "inf") {
			return i + len("inf")
		}
	}
	end := digits(s, i)
	if end == i {
		return from
	}
	if end < len(s) && s[end] == '.' {
		if e := digits(s, end+1); e > end+1 {
			end = e
		}
	}
	if end < len(s) && s[end]|0x20 == 'e' {
		e := end + 1
		if e < len(s) && (s[e] == '+' || s[e] == '-') {
			e++
		}
		if d := digits(s, e); d > e {
			end = d
		}
	}
	return end
}

func nameEnd(s string, i int) int {
	for i < len(s) && (isLetter(s[i]) || isDigit(s[i]) || s[i] == '_') {
		i++
	}
	return i
}

// propertyEnd returns the end of the property name that starts at i. Besides
// letters, digits and _ it takes any byte past ASCII, and punctuation, spaces
// and backslashes with a backslash before them.
func propertyEnd(s string, i int) int {
	for i < len(s) {
		switch c := s[i]; {
		case isLetter(c) || isDigit(c) || c == '_' || c >= 0x80:
			i++
		case c == '\\' && i+1 < len(s) && escapable(s[i+1]):
			i += 2
		default:
			return i
		}
	}
	return i
}

func escapable(c byte) bool { return asciiPunct(c) || IsCSpaceByte(c) }

// stringEnd returns the end of the string whose quote is at i, i if it never
// ends. A quote after a backslash ends it only if no later one does, and a
// line break needs a backslash before it.
func stringEnd(s string, i int) int {
	end := i
	for j := i + 1; j < len(s); j++ {
		c := s[j]
		escaped := s[j-1] == '\\' && j-1 > i
		switch {
		case c == s[i]:
			if end = j + 1; !escaped {
				return end
			}
		case c == '\n' && !escaped:
			return end
		}
	}
	return end
}

// scan cuts an expression into tokens. ASCII that starts no token is skipped,
// a byte past ASCII ends the text.
func scan(s string) []token {
	var out []token
	add := func(kind lexeme, at, end int, text string) int {
		out = append(out, token{kind: kind, at: at, text: text})
		return end
	}
	for i := 0; i < len(s) && s[i] < 0x80; {
		c := s[i]
		if end := signedNumberEnd(s, i); end > i {
			i = add(lexNumber, i, end, s[i:end])
			continue
		}
		if isLetter(c) {
			end := nameEnd(s, i)
			i = add(lexName, i, end, s[i:end])
			continue
		}
		if c == '@' {
			if end := propertyEnd(s, i+1); end > i+1 {
				i = add(lexProperty, i, end, s[i+1:end])
				continue
			}
		}
		if c == '\'' || c == '"' {
			if end := stringEnd(s, i); end > i {
				i = add(lexString, i, end, s[i:end])
				continue
			}
		}
		best := lexEnd
		for k, text := range lexemeText {
			if text != "" && strings.HasPrefix(s[i:], text) && len(text) > len(lexemeText[best]) {
				best = lexeme(k)
			}
		}
		if best == lexEnd {
			i++
			continue
		}
		i = add(best, i, i+len(lexemeText[best]), "")
	}
	return out
}

func exprError(msg string) error { return CodedError("SEARCH_EXPR ", msg) }

// exprParser reads an expression by the binding powers of its operators.
type exprParser struct {
	toks []token
	next int
	// flaw is why the formula just read has no value: a name that is no
	// function, or a wrong number of arguments. Redis notices with the token
	// that follows, so a syntax error there comes first, and an operator's
	// right side at the end of the text is found missing only later.
	flaw string
}

// place is where a formula stands, which decides the tokens that may follow.
type place struct {
	parens, args bool
	// compared is set right of a comparison, which another cannot follow.
	compared bool
}

func (p *exprParser) peek() token {
	if p.next < len(p.toks) {
		return p.toks[p.next]
	}
	end := token{}
	if len(p.toks) > 0 {
		end.at = p.toks[len(p.toks)-1].at
	}
	return end
}

// unexpected is the syntax error of the next token. It quotes the last text
// that was read.
func (p *exprParser) unexpected() error {
	near := ""
	for _, t := range p.toks[:min(p.next+1, len(p.toks))] {
		if t.text != "" {
			near = t.text
		}
	}
	msg := "Syntax error at offset " + strconv.Itoa(p.peek().at) + " near '" + near + "'"
	if p.flaw != "" {
		msg += ": " + p.flaw
	}
	return exprError(msg)
}

// follows fails unless the next token may come after a formula. After one with
// a flaw it fails with that, except at the end of the text.
func (p *exprParser) follows(at place) error {
	kind := p.peek().kind
	fits := false
	switch {
	case kind == lexEnd:
		fits = !at.parens && !at.args
	case kind == lexClose:
		fits = at.parens || at.args
	case kind == lexComma:
		fits = at.args
	case kind.binds() == bindsCompare:
		fits = !at.compared
	default:
		fits = kind.binds() != bindsNothing
	}
	if !fits {
		return p.unexpected()
	}
	if p.flaw != "" && kind != lexEnd {
		return exprError(p.flaw)
	}
	return nil
}

// ParseExpr parses an APPLY or FILTER expression.
func ParseExpr(s string) (*Expr, error) {
	p := &exprParser{toks: scan(s)}
	e := &Expr{}
	var err error
	if e.root, err = p.formula(bindsNothing, place{}); err != nil {
		return nil, err
	}
	if p.flaw != "" {
		side := missingSide(e.root)
		if side == "" {
			return nil, exprError(p.flaw)
		}
		e.gap = errors.New("Missing (or badly formatted) value for expr->" + side) //nolint:staticcheck // RediSearch's reply text
	}
	return e, nil
}

// missingSide names the operator whose right side has a flaw, "" if the flaw
// is the whole formula's.
func missingSide(f formula) string {
	switch f := f.(type) {
	case negation:
		return missingSide(f.of)
	case *operation:
		if side := missingSide(f.r); side != "" {
			return side
		}
		if f.op.binds() != bindsCompare {
			return "op.right"
		}
		return "pred.right"
	case *logical:
		if side := missingSide(f.r); side != "" {
			return side
		}
		return "pred.right"
	}
	return ""
}

// formula reads a formula up to the first operator that binds no tighter than
// least.
func (p *exprParser) formula(least int, at place) (formula, error) {
	l, err := p.operand(at)
	if err != nil {
		return nil, err
	}
	for {
		if err := p.follows(at); err != nil {
			return nil, err
		}
		op := p.peek().kind
		binds := op.binds()
		if binds <= least {
			return l, nil
		}
		p.next++
		right := at
		switch {
		case binds == bindsCompare:
			right.compared = true
		case binds < bindsCompare:
			right.compared = false
		}
		bound := binds
		if op == lexPower {
			bound--
		}
		r, err := p.formula(bound, right)
		if err != nil {
			return nil, err
		}
		if op == lexAnd || op == lexOr {
			l = &logical{or: op == lexOr, l: l, r: r}
		} else {
			l = &operation{op: op, l: l, r: r}
		}
	}
}

// operand reads what an operator stands next to.
func (p *exprParser) operand(at place) (formula, error) {
	t := p.peek()
	switch t.kind {
	case lexNumber:
		p.next++
		f, _ := strconv.ParseFloat(t.text, 64) //nolint:errcheck // out of range is infinite
		return literal{numberCell(f)}, nil
	case lexString:
		p.next++
		return literal{textCell(unquote(t.text))}, nil
	case lexProperty:
		p.next++
		return property{t.text}, nil
	case lexNot:
		p.next++
		at.compared = false
		of, err := p.formula(bindsNot, at)
		if err != nil {
			return nil, err
		}
		if twice, ok := of.(negation); ok {
			return twice.of, nil
		}
		return negation{of}, nil
	case lexOpen:
		p.next++
		of, err := p.formula(bindsNothing, place{parens: true})
		if err != nil {
			return nil, err
		}
		p.next++
		return of, nil
	case lexName:
		p.next++
		if p.peek().kind == lexOpen {
			return p.call(t.text)
		}
		if t.text != "NULL" {
			p.flaw = "Unknown symbol '" + t.text + "'"
		}
		return literal{nullCell}, nil
	}
	return nil, p.unexpected()
}

// call reads a function's arguments, from the parenthesis on. Redis lets a
// comma stand before the first.
func (p *exprParser) call(name string) (formula, error) {
	p.next++
	c := &call{name: strings.ToLower(name)}
	if p.peek().kind != lexClose {
		if p.peek().kind == lexComma {
			p.next++
		}
		for {
			arg, err := p.formula(bindsNothing, place{args: true})
			if err != nil {
				return nil, err
			}
			c.args = append(c.args, arg)
			if p.peek().kind == lexClose {
				break
			}
			p.next++
		}
	}
	p.next++
	c.fn = functions[c.name]
	n := len(c.args)
	switch {
	case c.fn == nil:
		p.flaw = "Unknown function name '" + name + "'"
	case n >= c.fn.least && n <= c.fn.most:
	case c.fn.least == c.fn.most:
		p.flaw = "Function '" + name + "' expects " + strconv.Itoa(c.fn.least) + " arguments, but got " + strconv.Itoa(n)
	default:
		p.flaw = "Function '" + name + "' expects between " + strconv.Itoa(c.fn.least) + " and " + strconv.Itoa(c.fn.most) +
			" arguments, but got " + strconv.Itoa(n)
	}
	if p.flaw != "" {
		return literal{nullCell}, nil
	}
	return c, nil
}

// unquote returns the text of a string token. Any escapable character loses
// the backslash before it.
func unquote(s string) string {
	s = s[1 : len(s)-1]
	if !strings.Contains(s, "\\") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && escapable(s[i+1]) {
			i++
		}
		out = append(out, s[i])
	}
	return string(out)
}

// EvalState holds the errors that evaluating the steps of an aggregation has
// raised. The first one stays until exists() clears it.
type EvalState struct {
	first, last                error
	raised, cleared, atCleared int
}

func (s *EvalState) raise(err error) {
	s.raised++
	s.last = err
	if s.first == nil {
		s.first = err
	}
}

func (s *EvalState) clear() {
	s.cleared++
	s.atCleared = s.raised
	s.first = nil
}

// Err is the error that stands, or nil.
func (s *EvalState) Err() error { return s.first }

// Set reports whether an error stands.
func (s *EvalState) Set() bool { return s.first != nil }

// Hits counts the errors raised so far.
func (s *EvalState) Hits() int { return s.raised }

// Clears counts the times exists() cleared the error, and tells how many had
// been raised when it last did.
func (s *EvalState) Clears() (n, hitsAtClear int) { return s.cleared, s.atCleared }

// LastErr is the latest error raised, or nil.
func (s *EvalState) LastErr() error { return s.last }

// answer is how looking for a value ended.
type answer uint8

const (
	found answer = iota
	// absent is the answer of a property the row lacks, and broken that of
	// whatever has no value for an error. Either has raised its error.
	absent
	broken
)

type evaluation struct {
	row   *Row
	state *EvalState
}

func (ev *evaluation) fail(code, msg string) (cell, answer) {
	ev.state.raise(CodedError(code, msg))
	return cell{}, broken
}

func numberCell(f float64) cell {
	return cell{v: FormatNumber(f), f: f, num: true, present: true}
}

func boolCell(b bool) cell {
	if b {
		return numberCell(1)
	}
	return numberCell(0)
}

func textCell(s string) cell { return cell{v: s, lit: true, present: true} }

func listCell(items []cell) cell { return cell{isArr: true, arr: items, present: true} }

// nullCell is a null. The distinct counts of a GROUPBY count one that an
// expression made, as they do one it copied.
var nullCell = cell{present: true, null: true, ref: true}

// plain is c with a JSON value's pair read as its first value.
func (c cell) plain() cell {
	if c.pair() {
		return c.first()
	}
	return c
}

// isText reports whether c is a string, and no JSON value's pair.
func (c cell) isText() bool { return !c.num && !c.null && !c.isArr && !c.pair() }

// isNumber reports whether c is a number, and no JSON value's pair.
func (c cell) isNumber() bool { return c.num && !c.pair() }

// holds reports whether c counts as true.
func (c cell) holds() bool {
	switch {
	case c.null || c.pair():
		return false
	case c.isArr:
		return len(c.arr) > 0
	case c.num:
		return c.f != 0
	}
	return c.v != ""
}

// asNumber is the number c is, or its text reads as.
func (c cell) asNumber() (float64, bool) {
	c = c.plain()
	switch {
	case c.num:
		return c.f, true
	case c.isText():
		f, err := rustParseFloat(c.v)
		return f, err == ""
	}
	return 0, false
}

func (l literal) value(*evaluation) (cell, answer) { return l.held, found }

func (p property) value(ev *evaluation) (cell, answer) {
	c := ev.row.cell(p.name)
	if !c.present {
		ev.state.raise(CodedError("SEARCH_VALUE_NOT_FOUND ",
			"Could not find the value for a parameter name, consider using EXISTS if applicable for "+p.name))
		return cell{}, absent
	}
	c.ref = c.null || c.isArr
	return c, found
}

func (n negation) value(ev *evaluation) (cell, answer) {
	c, a := n.of.value(ev)
	if a != found {
		return cell{}, broken
	}
	return boolCell(!c.holds()), found
}

func (g *logical) value(ev *evaluation) (cell, answer) {
	c, a := g.l.value(ev)
	if a != broken && (a == found && c.holds()) != g.or {
		c, a = g.r.value(ev)
	}
	if a != found {
		return cell{}, broken
	}
	return boolCell(c.holds()), found
}

func (b *operation) value(ev *evaluation) (cell, answer) {
	l, a := b.l.value(ev)
	if a != found {
		return cell{}, broken
	}
	r, a := b.r.value(ev)
	if a != found {
		return cell{}, broken
	}
	if b.op.binds() == bindsCompare && ev.state.Set() {
		return cell{}, broken
	}
	switch b.op {
	case lexEqual, lexUnequal:
		c, ok := relate(l, r)
		return boolCell((ok && c == 0) == (b.op == lexEqual)), found
	case lexLess, lexAtMost, lexGreater, lexAtLeast:
		c, ok := relate(l, r)
		if !ok {
			return ev.fail("", "Error converting string")
		}
		less, equal := b.op == lexLess || b.op == lexAtMost, b.op == lexAtMost || b.op == lexAtLeast
		return boolCell(c == 0 && equal || c < 0 && less || c > 0 && !less), found
	}
	x, okX := l.asNumber()
	y, okY := r.asNumber()
	if !okX || !okY {
		return ev.fail("SEARCH_NUMERIC_VALUE_INVALID ", "Invalid numeric value")
	}
	return numberCell(calculate(b.op, x, y)), found
}

// relate orders two values: below zero if a comes first. A null comes before
// anything else, lists go by their first items, and a string takes a list or a
// JSON value's pair for an empty one. A pair goes by its first value. It reports false for a number and what is
// no number.
func relate(a, b cell) (int, bool) {
	switch {
	case a.null || b.null:
		return truth(!a.null) - truth(!b.null), true
	case a.isText() && !b.isNumber():
		return strings.Compare(a.v, b.ownText()), true
	case b.isText() && !a.isNumber():
		return strings.Compare(a.ownText(), b.v), true
	case a.pair() && a.plain().null && b.isNumber(), b.pair() && b.plain().null && a.isNumber():
		return 0, false
	case a.pair() || b.pair():
		return relate(a.plain(), b.plain())
	case a.isArr && b.isArr:
		if len(a.arr) == 0 || len(b.arr) == 0 {
			return truth(len(a.arr) > 0) - truth(len(b.arr) > 0), true
		}
		return relate(a.arr[0], b.arr[0])
	}
	x, okX := a.asNumber()
	y, okY := b.asNumber()
	return orderNumbers(x, y), okX && okY
}

// ownText is the text of a string, and none for anything else.
func (c cell) ownText() string {
	if c.isText() {
		return c.v
	}
	return ""
}

// orderNumbers compares two numbers. A NaN equals any.
func orderNumbers(x, y float64) int { return truth(x > y) - truth(x < y) }

func truth(b bool) int {
	if b {
		return 1
	}
	return 0
}

// wrongNaN is the NaN of an operation that has no result, as amd64 processors
// make it. It prints as -nan.
var wrongNaN = math.Float64frombits(0xfff8000000000000)

// settle returns f, the result of an operation on the given numbers, with the
// NaN a C program on amd64 would have: a number's own, or wrongNaN.
func settle(f float64, from ...float64) float64 {
	if !math.IsNaN(f) {
		return f
	}
	for _, x := range from {
		if math.IsNaN(x) {
			return x
		}
	}
	return wrongNaN
}

func calculate(op lexeme, x, y float64) float64 {
	var f float64
	switch op {
	case lexPlus:
		f = x + y
	case lexMinus:
		f = x - y
	case lexTimes:
		f = x * y
	case lexDivide:
		f = x / y
	case lexModulo:
		f = math.Mod(x, y)
	case lexPower:
		return cmath.Pow(x, y)
	}
	return settle(f, x, y)
}

// Apply sets name on the row to the expression's value. It reports false when
// there is none, with the error in s.
func (e *Expr) Apply(r *Row, name string, s *EvalState) bool {
	c, a := e.root.value(&evaluation{row: r, state: s})
	if a != found {
		return false
	}
	if text := c.middle(); text != "" {
		// Before dialect 3 a row replies a JSON value as its first one, but a
		// copy as all of them.
		c.v = text
		c.js = &cellJSON{exp: c.js.exp}
	}
	if c.null {
		r.Set(name, "")
		r.markNull(name)
	} else {
		r.setCell(name, c)
	}
	if c.ref {
		r.markRef(name)
	}
	return true
}

// Keep reports whether a FILTER keeps the row, and false for ok when the
// expression has no value, with the error in s.
func (e *Expr) Keep(r *Row, s *EvalState) (keep, ok bool) {
	c, a := e.root.value(&evaluation{row: r, state: s})
	return a == found && c.holds(), a == found
}
