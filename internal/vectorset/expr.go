package vectorset

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/cmath"
)

// Expr is a compiled VSIM FILTER expression: a program for a stack machine,
// and the attributes it reads. It does not change once compiled, so Match may
// run concurrently.
type Expr struct {
	code   []instr
	fields []string
}

type instr struct {
	op  opcode
	arg int
	val value
}

type opcode uint8

const (
	opPush opcode = iota
	opField
	opNot
	opOr
	opAnd
	opEq
	opNe
	opGt
	opLt
	opGe
	opLe
	opIn
	opAdd
	opSub
	opMul
	opDiv
	opMod
	opPow

	opOpen
	opClose
	opEnd
)

// precedence of the binary operators; all are left-associative but opPow.
var precedence = [opEnd + 1]int{
	opOr: 1, opAnd: 2,
	opEq: 3, opNe: 3, opGt: 3, opLt: 3, opGe: 3, opLe: 3, opIn: 3,
	opAdd: 4, opSub: 4,
	opMul: 5, opDiv: 5, opMod: 5,
	opPow: 6,
}

var operators = map[string]opcode{
	"or": opOr, "||": opOr, "and": opAnd, "&&": opAnd, "not": opNot, "!": opNot, "in": opIn,
	"==": opEq, "!=": opNe, ">": opGt, "<": opLt, ">=": opGe, "<=": opLe,
	"+": opAdd, "-": opSub, "*": opMul, "/": opDiv, "%": opMod, "**": opPow,
	"(": opOpen, ")": opClose,
}

type kind uint8

const (
	kindNull kind = iota
	kindNumber
	kindString
	kindList
)

type value struct {
	kind kind
	num  float64
	str  []byte
	list []value
}

func number(f float64) value { return value{kind: kindNumber, num: f} }

func boolean(b bool) value {
	if b {
		return number(1)
	}
	return number(0)
}

func (v *value) truthy() bool {
	switch v.kind {
	case kindNumber:
		return v.num != 0
	case kindString:
		return len(v.str) > 0
	}
	return v.kind == kindList
}

// number is the value in arithmetic: a string counts as the number it spells,
// and anything that is not a number as 0.
func (v *value) number() float64 {
	switch v.kind {
	case kindNumber:
		return v.num
	case kindString:
		return parseNumber(strings.TrimLeft(string(v.str), " \t\n\v\f\r"))
	}
	return 0
}

// parseNumber reads the forms C programs accept: decimal, hexadecimal with or
// without an exponent, inf and nan. Anything else is 0.
func parseNumber(s string) float64 {
	body := strings.ToLower(strings.TrimLeft(s, "+-"))
	switch {
	case len(s)-len(body) > 1 || strings.Contains(body, "_"):
		return 0
	case strings.HasPrefix(body, "nan(") && strings.HasSuffix(body, ")"):
		return math.NaN()
	case strings.HasPrefix(body, "0x") && !strings.Contains(body, "p"):
		s += "p0"
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0
	}
	return f
}

// equal compares two strings as bytes and anything else as numbers, except
// that null equals only null.
func (v *value) equal(o *value) bool {
	switch {
	case v.kind == kindNull || o.kind == kindNull:
		return v.kind == o.kind
	case v.kind == kindString && o.kind == kindString:
		return bytes.Equal(v.str, o.str)
	}
	return v.number() == o.number()
}

func (v *value) in(o *value) bool {
	switch o.kind {
	case kindString:
		return v.kind == kindString && bytes.Contains(o.str, v.str)
	case kindList:
		for i := range o.list {
			if v.equal(&o.list[i]) {
				return true
			}
		}
	}
	return false
}

func operate(op opcode, a, b *value) value {
	switch op {
	case opOr:
		return boolean(a.truthy() || b.truthy())
	case opAnd:
		return boolean(a.truthy() && b.truthy())
	case opEq:
		return boolean(a.equal(b))
	case opNe:
		return boolean(!a.equal(b))
	case opIn:
		return boolean(a.in(b))
	}
	x, y := a.number(), b.number()
	switch op {
	case opGt:
		return boolean(x > y)
	case opLt:
		return boolean(x < y)
	case opGe:
		return boolean(x >= y)
	case opLe:
		return boolean(x <= y)
	case opAdd:
		return number(x + y)
	case opSub:
		return number(x - y)
	case opMul:
		return number(x * y)
	case opDiv:
		return number(x / y)
	case opMod:
		return number(math.Mod(x, y))
	}
	return number(cmath.Pow(x, y))
}

// Match runs the expression on an element's JSON attributes. It is false when
// an attribute it names is missing or an object, wherever it stands in the
// expression, or cannot be reached because the JSON is malformed before it.
func (e *Expr) Match(attrs []byte) bool {
	var fieldBuf [8]value
	fields := fieldBuf[:0]
	if len(e.fields) > 0 {
		var ok bool
		if fields, ok = readFields(attrs, e.fields, fields); !ok {
			return false
		}
	}
	var stackBuf [16]value
	stack := stackBuf[:0]
	for i := range e.code {
		switch in := &e.code[i]; in.op {
		case opPush:
			stack = append(stack, in.val)
		case opField:
			stack = append(stack, fields[in.arg])
		case opNot:
			top := &stack[len(stack)-1]
			*top = boolean(!top.truthy())
		default:
			n := len(stack) - 2
			stack[n] = operate(in.op, &stack[n], &stack[n+1])
			stack = stack[:n+1]
		}
	}
	return stack[0].truthy()
}

// maxNesting bounds the parentheses and ** chains the parser recurses into.
const maxNesting = 1000

type token struct {
	op    opcode
	val   value
	field string
}

// Compile compiles a FILTER expression. When it cannot, it returns nil and the
// offset to report: where a token could not be read, or 0 when the tokens do
// not form an expression.
func Compile(src string) (e *Expr, errpos int) {
	tokens, errpos := scan(src)
	if errpos >= 0 {
		return nil, errpos
	}
	p := parser{tokens: append(tokens, token{op: opEnd}), e: &Expr{}}
	if !p.binary(1, 0) || p.tokens[0].op != opEnd {
		return nil, 0
	}
	return p.e, 0
}

type parser struct {
	tokens []token
	e      *Expr
}

// binary parses operands joined by operators of at least the given
// precedence.
func (p *parser) binary(least, depth int) bool {
	if depth > maxNesting || !p.unary(depth) {
		return false
	}
	for {
		op := p.tokens[0].op
		prec := precedence[op]
		if prec < least || prec == 0 {
			return true
		}
		p.tokens = p.tokens[1:]
		next := prec + 1
		if op == opPow {
			next = prec
		}
		if !p.binary(next, depth+1) {
			return false
		}
		p.e.code = append(p.e.code, instr{op: op})
	}
}

func (p *parser) unary(depth int) bool {
	negations := 0
	for p.tokens[0].op == opNot {
		p.tokens = p.tokens[1:]
		negations++
	}
	t := p.tokens[0]
	switch t.op {
	case opPush:
		p.e.code = append(p.e.code, instr{op: opPush, val: t.val})
	case opField:
		p.e.code = append(p.e.code, instr{op: opField, arg: p.field(t.field)})
	case opOpen:
		p.tokens = p.tokens[1:]
		if !p.binary(1, depth+1) || p.tokens[0].op != opClose {
			return false
		}
	default:
		return false
	}
	p.tokens = p.tokens[1:]
	for range negations {
		p.e.code = append(p.e.code, instr{op: opNot})
	}
	return true
}

func (p *parser) field(name string) int {
	for i, f := range p.e.fields {
		if f == name {
			return i
		}
	}
	p.e.fields = append(p.e.fields, name)
	return len(p.e.fields) - 1
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isSpace(c byte) bool  { return c == ' ' || c >= '\t' && c <= '\r' }

func isNumberChar(c byte) bool { return isDigit(c) || c == '.' || c == 'e' || c == 'E' }
func isFieldChar(c byte) bool  { return isDigit(c) || isLetter(c) || c == '_' || c == '-' }

func runEnd(s string, i int, in func(byte) bool) int {
	for i < len(s) && in(s[i]) {
		i++
	}
	return i
}

// scan splits an expression into tokens. errpos is -1 when it could.
func scan(s string) (tokens []token, errpos int) {
	operand := false // whether the last token ends an operand
	for i := runEnd(s, 0, isSpace); i < len(s); i = runEnd(s, i, isSpace) {
		c := s[i]
		t := token{op: opPush}
		var ok bool
		switch {
		case isDigit(c), c == '-' && !operand && i+1 < len(s) && isDigit(s[i+1]), c == '"', c == '\'':
			if t.val, i, ok = scanLiteral(s, i); !ok {
				return nil, i
			}
		case c == '[':
			if t.val, i, ok = scanList(s, i+1); !ok {
				return nil, i
			}
		case c == '.':
			end := runEnd(s, i+1, isFieldChar)
			if end == i+1 {
				return nil, i
			}
			t.op, t.field = opField, s[i+1:end]
			i = end
		case isLetter(c):
			end := runEnd(s, i, isLetter)
			word := s[i:end]
			i = end
			if word != "null" {
				if t.op, ok = operators[word]; !ok {
					return nil, i
				}
			}
		default:
			n := 1
			if i+1 < len(s) && operators[s[i:i+2]] != 0 {
				n = 2
			}
			if t.op, ok = operators[s[i:i+n]]; !ok {
				if strings.IndexByte("=&|", c) >= 0 {
					i++
				}
				return nil, i
			}
			i += n
		}
		operand = t.op == opPush || t.op == opField || t.op == opClose
		tokens = append(tokens, t)
	}
	return tokens, -1
}

// scanLiteral reads the number or quoted string at s[i] and returns the index
// after it, or, if there is none, the index to report.
func scanLiteral(s string, i int) (value, int, bool) {
	if c := s[i]; c == '"' || c == '\'' {
		for end := i + 1; end < len(s); end++ {
			switch s[end] {
			case '\\':
				end++
			case c:
				return value{kind: kindString, str: unescape([]byte(s[i+1 : end]))}, end + 1, true
			}
		}
		return value{}, len(s), false
	}
	end := i
	if s[i] == '-' {
		end++
	}
	end = runEnd(s, end, isNumberChar)
	f, err := strconv.ParseFloat(s[i:end], 64)
	if err != nil && !math.IsInf(f, 0) {
		return value{}, end, false
	}
	return number(f), end, true
}

// scanList reads the literals up to the ] of a list opened before s[i].
func scanList(s string, i int) (value, int, bool) {
	v := value{kind: kindList}
	for {
		i = runEnd(s, i, isSpace)
		if i == len(s) {
			return v, i, false
		}
		if s[i] == ']' {
			return v, i + 1, true
		}
		if c := s[i]; !isDigit(c) && c != '-' && c != '"' && c != '\'' {
			return v, i, false
		}
		item, next, ok := scanLiteral(s, i)
		if !ok {
			return v, next, false
		}
		v.list = append(v.list, item)
		i = runEnd(s, next, isSpace)
		if i < len(s) && s[i] == ',' {
			i++
		} else if i < len(s) && s[i] != ']' {
			return v, i, false
		}
	}
}
