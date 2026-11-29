package store

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file evaluates filters and computed expressions as RedisJSON 8.10's
// json_path.rs does (TermEvaluationResult and its comparisons, the
// arithmetic, and eval_function's functions), on the tree jsonpath_peg.go
// parses.

// jpEval evaluates one path or expression against a document.
type jpEval struct {
	root  *JNode
	regex map[string]*regexp.Regexp
}

func newJPEval(root *JNode) *jpEval { return &jpEval{root: root} }

// jpTermKind is a TermEvaluationResult variant.
type jpTermKind uint8

const (
	jtInvalid  jpTermKind = iota // Nothing
	jtInt                        // Integer
	jtFloat                      // Float
	jtStr                        // Str / String
	jtValue                      // a document value
	jtLiteral                    // a value built by the expression
	jtBool                       // Bool
	jtNull                       // Null
	jtNodeList                   // several document values
	jtResults                    // a list built by keys(), ~ or append()
)

type jpTerm struct {
	kind jpTermKind
	i    int64
	f    float64
	s    string
	b    bool
	n    *JNode
	list []*JNode
}

var jpNothing = jpTerm{}

// jpNum is a number: an integer, or a double.
type jpNum struct {
	isInt bool
	i     int64
	f     float64
}

func (x jpNum) float() float64 {
	if x.isInt {
		return float64(x.i)
	}
	return x.f
}

// jpValueType is RedisJSON's SelectValueType of a value.
type jpValueType uint8

const (
	jvNull jpValueType = iota
	jvBool
	jvLong
	jvDouble
	jvString
	jvArray
	jvObject
)

func jpType(n *JNode) jpValueType {
	switch n.Kind {
	case JBool:
		return jvBool
	case JInt:
		return jvLong
	case JUint:
		if n.Uint <= math.MaxInt64 {
			return jvLong
		}
		return jvDouble
	case JFloat:
		return jvDouble
	case JString:
		return jvString
	case JArray:
		return jvArray
	case JObject:
		return jvObject
	}
	return jvNull
}

// jpNodeNum is RedisJSON's value_as_number.
func jpNodeNum(n *JNode) (jpNum, bool) {
	switch jpType(n) {
	case jvLong:
		if n.Kind == JUint {
			return jpNum{isInt: true, i: int64(n.Uint)}, true
		}
		return jpNum{isInt: true, i: n.Int}, true
	case jvDouble:
		return jpNum{f: n.Number()}, true
	}
	return jpNum{}, false
}

// jpIsEqual is RedisJSON's is_equal: values of the same type that are
// equal, numbers not converted (1 is not 1.0).
func jpIsEqual(a, b *JNode) bool {
	ta := jpType(a)
	if ta != jpType(b) {
		return false
	}
	switch ta {
	case jvNull:
		return true
	case jvBool:
		return a.Bool == b.Bool
	case jvLong, jvDouble:
		x, _ := jpNodeNum(a)
		y, _ := jpNodeNum(b)
		if ta == jvLong {
			return x.i == y.i
		}
		return x.f == y.f
	case jvString:
		return a.Str == b.Str
	case jvArray:
		if len(a.Arr) != len(b.Arr) {
			return false
		}
		for i := range a.Arr {
			if !jpIsEqual(a.Arr[i], b.Arr[i]) {
				return false
			}
		}
		return true
	}
	if len(a.Keys) != len(b.Keys) {
		return false
	}
	for i, k := range a.Keys {
		v := b.Get(k)
		if v == nil || !jpIsEqual(a.Vals[i], v) {
			return false
		}
	}
	return true
}

func jpNumbersEqual(a, b jpNum) bool {
	if a.isInt && b.isInt {
		return a.i == b.i
	}
	return a.float() == b.float()
}

// jpValuesEqual is values_equal: numbers by value, the rest by is_equal.
func jpValuesEqual(a, b *JNode) bool {
	x, ok1 := jpNodeNum(a)
	y, ok2 := jpNodeNum(b)
	if ok1 && ok2 {
		return jpNumbersEqual(x, y)
	}
	return jpIsEqual(a, b)
}

func jpValueTerm(n *JNode) jpTerm { return jpTerm{kind: jtValue, n: n} }

// jpLiteralTerm is literal_value_term: a built value as the term it reads as.
func jpLiteralTerm(n *JNode) jpTerm {
	switch n.Kind {
	case JInt:
		return jpTerm{kind: jtInt, i: n.Int}
	case JUint:
		if n.Uint <= math.MaxInt64 {
			return jpTerm{kind: jtInt, i: int64(n.Uint)}
		}
		return jpTerm{kind: jtFloat, f: float64(n.Uint)}
	case JFloat:
		return jpTerm{kind: jtFloat, f: n.Float}
	case JString:
		return jpTerm{kind: jtStr, s: n.Str}
	case JBool:
		return jpTerm{kind: jtBool, b: n.Bool}
	case JNull:
		return jpTerm{kind: jtNull}
	}
	return jpTerm{kind: jtLiteral, n: n}
}

func (t jpTerm) number() (jpNum, bool) {
	switch t.kind {
	case jtInt:
		return jpNum{isInt: true, i: t.i}, true
	case jtFloat:
		return jpNum{f: t.f}, true
	case jtValue, jtLiteral:
		return jpNodeNum(t.n)
	}
	return jpNum{}, false
}

// cmp is TermEvaluationResult::cmp; false when the terms do not compare.
func (t jpTerm) cmp(s jpTerm) (int, bool) {
	switch {
	case t.kind == jtInt && s.kind == jtInt:
		return cmpOrdered(t.i, s.i), true
	case t.kind == jtFloat && s.kind == jtInt:
		return t.cmp(jpTerm{kind: jtFloat, f: float64(s.i)})
	case t.kind == jtInt && s.kind == jtFloat:
		return jpTerm{kind: jtFloat, f: float64(t.i)}.cmp(s)
	case t.kind == jtFloat && s.kind == jtFloat:
		switch {
		case t.f > s.f:
			return 1, true
		case t.f < s.f:
			return -1, true
		}
		return 0, true
	case t.kind == jtStr && s.kind == jtStr:
		return cmpOrdered(t.s, s.s), true
	case t.kind == jtBool && s.kind == jtBool:
		return cmpOrdered(boolInt(t.b), boolInt(s.b)), true
	case t.kind == jtNull && s.kind == jtNull:
		return 0, true
	case t.kind == jtValue:
		if v, ok := jpScalarTerm(t.n); ok {
			return v.cmp(s)
		}
		return 0, false
	case s.kind == jtValue:
		if v, ok := jpScalarTerm(s.n); ok {
			return t.cmp(v)
		}
		return 0, false
	}
	return 0, false
}

func cmpOrdered[T int64 | string | int](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// jpScalarTerm is a document scalar as the term cmp compares it.
func jpScalarTerm(n *JNode) (jpTerm, bool) {
	switch jpType(n) {
	case jvLong:
		x, _ := jpNodeNum(n)
		return jpTerm{kind: jtInt, i: x.i}, true
	case jvDouble:
		return jpTerm{kind: jtFloat, f: n.Number()}, true
	case jvString:
		return jpTerm{kind: jtStr, s: n.Str}, true
	case jvBool:
		return jpTerm{kind: jtBool, b: n.Bool}, true
	case jvNull:
		return jpTerm{kind: jtNull}, true
	}
	return jpTerm{}, false
}

// ordMatches is ord_cmp_matches: a node list or built list compares any
// of its values.
func (t jpTerm) ordMatches(s jpTerm, pred func(int) bool) bool {
	switch {
	case t.kind == jtNodeList:
		for _, v := range t.list {
			if jpValueTerm(v).ordMatches(s, pred) {
				return true
			}
		}
		return false
	case s.kind == jtNodeList:
		for _, v := range s.list {
			if t.ordMatches(jpValueTerm(v), pred) {
				return true
			}
		}
		return false
	case t.kind == jtResults:
		for _, v := range t.list {
			if jpLiteralTerm(v).ordMatches(s, pred) {
				return true
			}
		}
		return false
	case s.kind == jtResults:
		for _, v := range s.list {
			if t.ordMatches(jpLiteralTerm(v), pred) {
				return true
			}
		}
		return false
	}
	c, ok := t.cmp(s)
	return ok && pred(c)
}

func (t jpTerm) eq(s jpTerm) bool {
	switch {
	case t.kind == jtNodeList:
		for _, v := range t.list {
			if jpValueTerm(v).eq(s) {
				return true
			}
		}
		return false
	case s.kind == jtNodeList:
		for _, v := range s.list {
			if t.eq(jpValueTerm(v)) {
				return true
			}
		}
		return false
	case t.kind == jtResults:
		for _, v := range t.list {
			if jpLiteralTerm(v).eq(s) {
				return true
			}
		}
		return false
	case s.kind == jtResults:
		for _, v := range s.list {
			if t.eq(jpLiteralTerm(v)) {
				return true
			}
		}
		return false
	case t.kind == jtValue && s.kind == jtValue:
		// RedisJSON compares two document values as stored, numbers by
		// value at any depth.
		return t.n.Equal(s.n)
	case (t.kind == jtValue || t.kind == jtLiteral) && (s.kind == jtValue || s.kind == jtLiteral):
		return jpIsEqual(t.n, s.n)
	}
	c, ok := t.cmp(s)
	return ok && c == 0
}

// equalsValue is equals_value, membership's equality.
func (t jpTerm) equalsValue(other *JNode) bool {
	if a, ok := t.number(); ok {
		if b, ok := jpNodeNum(other); ok {
			return jpNumbersEqual(a, b)
		}
	}
	switch t.kind {
	case jtValue, jtLiteral:
		return jpIsEqual(t.n, other)
	case jtNodeList:
		for _, v := range t.list {
			if jpIsEqual(v, other) {
				return true
			}
		}
	case jtStr:
		return other.Kind == JString && other.Str == t.s
	case jtBool:
		return other.Kind == JBool && other.Bool == t.b
	case jtNull:
		return other.Kind == JNull
	}
	return false
}

// arrayValues is the elements of an array-shaped term, as membership and
// the set operators read them; false for anything else.
func (t jpTerm) arrayValues() ([]*JNode, bool) {
	switch t.kind {
	case jtValue:
		if t.n.Kind == JArray {
			return t.n.Arr, true
		}
	case jtLiteral:
		if t.n.Kind == JArray {
			return t.n.Arr, true
		}
	case jtNodeList, jtResults:
		return t.list, true
	}
	return nil, false
}

func (t jpTerm) memberOf(arr jpTerm) bool {
	vals, _ := arr.arrayValues()
	for _, v := range vals {
		if t.equalsValue(v) {
			return true
		}
	}
	return false
}

func jpValueInArray(needle *JNode, haystack jpTerm) bool {
	vals, _ := haystack.arrayValues()
	for _, v := range vals {
		if jpValuesEqual(needle, v) {
			return true
		}
	}
	return false
}

// setRelate is set_relate (subsetof when all, anyof otherwise).
func (t jpTerm) setRelate(rhs jpTerm, all bool) bool {
	if t.kind == jtNodeList {
		for _, v := range t.list {
			if jpValueTerm(v).setRelate(rhs, all) {
				return true
			}
		}
		return false
	}
	var elems []*JNode
	switch t.kind {
	case jtValue, jtLiteral:
		if t.n.Kind != JArray {
			return false
		}
		elems = t.n.Arr
	case jtResults:
		elems = t.list
	default:
		return false
	}
	for _, e := range elems {
		if jpValueInArray(e, rhs) != all {
			return !all
		}
	}
	return all
}

func jpRuneCount(s string) int { return utf8.RuneCountInString(s) }

// seqLength is seq_length: a string's characters, an array's or object's
// members.
func (t jpTerm) seqLength() (int, bool) {
	switch t.kind {
	case jtStr:
		return jpRuneCount(t.s), true
	case jtValue, jtLiteral:
		return jpValueLength(t.n)
	case jtResults:
		return len(t.list), true
	}
	return 0, false
}

func jpValueLength(n *JNode) (int, bool) {
	switch n.Kind {
	case JString:
		return jpRuneCount(n.Str), true
	case JArray:
		return len(n.Arr), true
	case JObject:
		return len(n.Keys), true
	}
	return 0, false
}

func (t jpTerm) boolean() (bool, bool) {
	switch t.kind {
	case jtBool:
		return t.b, true
	case jtValue, jtLiteral:
		if t.n.Kind == JBool {
			return t.n.Bool, true
		}
	}
	return false, false
}

// f64ToI64 is RedisJSON's f64_to_i64: nothing outside the int64 range.
func f64ToI64(v float64) (int64, bool) {
	if math.IsInf(v, 0) || math.IsNaN(v) || v < -9223372036854775808.0 || v >= 9223372036854775808.0 {
		return 0, false
	}
	return int64(v), true
}

func (t jpTerm) sizeOf(rhs jpTerm) bool {
	if t.kind == jtNodeList {
		for _, v := range t.list {
			if jpValueTerm(v).sizeOf(rhs) {
				return true
			}
		}
		return false
	}
	if rhs.kind == jtNodeList {
		for _, v := range rhs.list {
			if t.sizeOf(jpValueTerm(v)) {
				return true
			}
		}
		return false
	}
	x, ok := rhs.number()
	if !ok {
		return false
	}
	target := x.i
	if !x.isInt {
		if target, ok = f64ToI64(math.Trunc(x.f)); !ok {
			return false
		}
	}
	n, ok := t.seqLength()
	return target >= 0 && ok && int64(n) == target
}

func (t jpTerm) emptyCheck(rhs jpTerm) bool {
	if t.kind == jtNodeList {
		for _, v := range t.list {
			if jpValueTerm(v).emptyCheck(rhs) {
				return true
			}
		}
		return false
	}
	if rhs.kind == jtNodeList {
		for _, v := range rhs.list {
			if t.emptyCheck(jpValueTerm(v)) {
				return true
			}
		}
		return false
	}
	n, ok1 := t.seqLength()
	want, ok2 := rhs.boolean()
	return ok1 && ok2 && (n == 0) == want
}

// str is term_as_str.
func (t jpTerm) str() (string, bool) {
	switch t.kind {
	case jtStr:
		return t.s, true
	case jtValue, jtLiteral:
		if t.n.Kind == JString {
			return t.n.Str, true
		}
	}
	return "", false
}

func (ev *jpEval) regexMatch(pattern string, full bool, s string) bool {
	if full {
		pattern = "^(?:" + pattern + ")$"
	}
	re, ok := ev.regex[pattern]
	if !ok {
		// A pattern that does not compile matches nothing.
		var err error
		if re, err = regexp.Compile(jpRustRegex(pattern)); err != nil {
			re = nil
		}
		if ev.regex == nil {
			ev.regex = make(map[string]*regexp.Regexp)
		}
		ev.regex[pattern] = re
	}
	return re != nil && re.MatchString(s)
}

// Rust's regex crate, which RedisJSON uses, reads \d, \w and \s as
// Unicode classes, where Go's regexp reads them as ASCII ones.
const (
	jpUnicodeDigit = `\p{Nd}`
	jpUnicodeWord  = `\p{L}\p{M}\p{Nd}\p{Pc}`
	jpUnicodeSpace = `\t-\r \x{85}\p{Z}`
)

// jpRustRegex rewrites a Rust regex's \d, \D, \w and \s (and, outside a
// bracketed class, \W and \S) into Go's Unicode classes.
func jpRustRegex(p string) string {
	if !strings.Contains(p, `\`) {
		return p
	}
	var b strings.Builder
	inClass := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\\' && i+1 < len(p):
			i++
			var set string
			switch p[i] {
			case 'd', 'D':
				set = jpUnicodeDigit
			case 'w', 'W':
				set = jpUnicodeWord
			case 's', 'S':
				set = jpUnicodeSpace
			}
			negated := p[i] == 'D' || p[i] == 'W' || p[i] == 'S'
			switch {
			case p[i] == 'D' && inClass:
				b.WriteString(`\P{Nd}`)
			case set == "" || negated && inClass:
				b.WriteByte('\\')
				b.WriteByte(p[i])
			case inClass:
				b.WriteString(set)
			case negated:
				b.WriteString("[^" + set + "]")
			default:
				b.WriteString("[" + set + "]")
			}
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
			// A ] first in a class (after ^) is a literal.
			if i+1 < len(p) && p[i+1] == '^' {
				i++
				b.WriteByte('^')
			}
			if i+1 < len(p) && p[i+1] == ']' {
				i++
				b.WriteByte(']')
			}
		case c == ']' && inClass:
			inClass = false
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (ev *jpEval) re(t, s jpTerm) bool {
	switch {
	case t.kind == jtNodeList:
		for _, v := range t.list {
			if ev.re(jpValueTerm(v), s) {
				return true
			}
		}
		return false
	case s.kind == jtNodeList:
		for _, v := range s.list {
			if ev.re(t, jpValueTerm(v)) {
				return true
			}
		}
		return false
	}
	subject, ok1 := t.str()
	pattern, ok2 := s.str()
	return ok1 && ok2 && ev.regexMatch(pattern, false, subject)
}

// jpBuildLiteral is build_literal: an array or object literal's value.
func jpBuildLiteral(n *pnode) *JNode {
	switch n.rule {
	case rArrayLiteral:
		out := &JNode{Kind: JArray, Arr: []*JNode{}}
		for _, k := range n.kids {
			out.Arr = append(out.Arr, jpBuildLiteral(k))
		}
		return out
	case rObjectLiteral:
		out := &JNode{Kind: JObject, Keys: []string{}, Vals: []*JNode{}}
		for _, m := range n.kids {
			out.Put(jpUnescape(m.kids[0]), jpBuildLiteral(m.kids[1]))
		}
		return out
	case rDecimal:
		if i, err := strconv.ParseInt(n.text, 10, 64); err == nil {
			return &JNode{Kind: JInt, Int: i}
		}
		if f, err := strconv.ParseFloat(n.text, 64); err == nil {
			return &JNode{Kind: JFloat, Float: f}
		}
		return &JNode{Kind: JNull}
	case rStringValue, rStringValueEscape1, rStringValueEscape2:
		return &JNode{Kind: JString, Str: jpUnescape(n)}
	case rBooleanTrue, rBooleanFalse:
		return &JNode{Kind: JBool, Bool: n.rule == rBooleanTrue}
	}
	return &JNode{Kind: JNull}
}

func jpDecimal(s string) jpTerm {
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return jpTerm{kind: jtInt, i: i}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return jpNothing
	}
	return jpTerm{kind: jtFloat, f: f}
}

func (ev *jpEval) nodes(start *JNode, root *pnode) jpTerm {
	ms := ev.from(JSONMatch{Node: start}, root.steps)
	switch len(ms) {
	case 0:
		return jpNothing
	case 1:
		return jpValueTerm(ms[0].Node)
	}
	list := make([]*JNode, len(ms))
	for i, m := range ms {
		list[i] = m.Node
	}
	return jpTerm{kind: jtNodeList, list: list}
}

// term is evaluate_single_term.
func (ev *jpEval) term(n *pnode, cur *JNode) jpTerm {
	switch n.rule {
	case rDecimal:
		return jpDecimal(n.text)
	case rBooleanTrue, rBooleanFalse:
		return jpTerm{kind: jtBool, b: n.rule == rBooleanTrue}
	case rNull:
		return jpTerm{kind: jtNull}
	case rArrayLiteral, rObjectLiteral:
		return jpTerm{kind: jtLiteral, n: n.lit}
	case rFunctionCall:
		args := make([]jpTerm, 0, len(n.kids)-1)
		for _, a := range n.kids[1:] {
			args = append(args, ev.term(a, cur))
		}
		return ev.function(n.kids[0].text, args)
	case rStringValue, rStringValueEscape1, rStringValueEscape2:
		return jpTerm{kind: jtStr, s: jpUnescape(n)}
	case rFromCurrent:
		if len(n.kids) == 0 {
			return jpValueTerm(cur)
		}
		return ev.nodes(cur, n.kids[0])
	case rFromRoot:
		if len(n.kids) == 0 {
			return jpValueTerm(ev.root)
		}
		return ev.nodes(ev.root, n.kids[0])
	}
	return jpNothing
}

func (ev *jpEval) arithExpr(n *pnode, cur *JNode) jpTerm {
	eval := ev.arithTerm
	if n.rule == rArithTerm {
		eval = ev.arithFactor
	}
	acc := eval(n.kids[0], cur)
	for i := 1; i+1 < len(n.kids); i += 2 {
		acc = jpBinop(n.kids[i].rule, acc, eval(n.kids[i+1], cur))
	}
	return acc
}

func (ev *jpEval) arithTerm(n *pnode, cur *JNode) jpTerm { return ev.arithExpr(n, cur) }

func (ev *jpEval) arithFactor(n *pnode, cur *JNode) jpTerm {
	first := n.kids[0]
	if first.rule == rNeg || first.rule == rPos {
		return jpUnary(first.rule, ev.operand(n.kids[1], cur))
	}
	return ev.operand(first, cur)
}

func (ev *jpEval) operand(n *pnode, cur *JNode) jpTerm {
	switch n.rule {
	case rArithExpr:
		return ev.arithExpr(n, cur)
	case rMethodChain:
		acc := ev.term(n.kids[0], cur)
		for _, m := range n.kids[1:] {
			if m.rule == rGetKeysOp {
				acc = ev.function("keys", []jpTerm{acc})
				continue
			}
			args := []jpTerm{acc}
			for _, a := range m.kids[1:] {
				args = append(args, ev.operand(a, cur))
			}
			acc = ev.function(m.kids[0].text, args)
		}
		return acc
	}
	return ev.term(n, cur)
}

func jpBinop(op pegRule, a, b jpTerm) jpTerm {
	x, ok1 := a.number()
	y, ok2 := b.number()
	if !ok1 || !ok2 {
		return jpNothing
	}
	switch op {
	case rAdd, rSub, rMul:
		if x.isInt && y.isInt {
			var r int64
			var ok bool
			switch op {
			case rAdd:
				r, ok = jpCheckedAdd(x.i, y.i)
			case rSub:
				r, ok = jpCheckedSub(x.i, y.i)
			default:
				r, ok = jpCheckedMul(x.i, y.i)
			}
			if ok {
				return jpTerm{kind: jtInt, i: r}
			}
		}
		fx, fy := x.float(), y.float()
		switch op {
		case rAdd:
			return jpTerm{kind: jtFloat, f: fx + fy}
		case rSub:
			return jpTerm{kind: jtFloat, f: fx - fy}
		}
		return jpTerm{kind: jtFloat, f: fx * fy}
	case rDiv:
		if y.float() == 0 {
			return jpNothing
		}
		return jpTerm{kind: jtFloat, f: x.float() / y.float()}
	case rRem:
		if x.isInt && y.isInt {
			if y.i == 0 || (x.i == math.MinInt64 && y.i == -1) {
				return jpNothing
			}
			return jpTerm{kind: jtInt, i: x.i % y.i}
		}
		if y.float() == 0 {
			return jpNothing
		}
		return jpTerm{kind: jtFloat, f: math.Mod(x.float(), y.float())}
	}
	return jpNothing
}

func jpCheckedAdd(a, b int64) (int64, bool) {
	r := a + b
	return r, (r > a) == (b > 0)
}

func jpCheckedSub(a, b int64) (int64, bool) {
	r := a - b
	return r, (r < a) == (b > 0)
}

func jpCheckedMul(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	r := a * b
	if r/b != a || (a == -1 && b == math.MinInt64) || (b == -1 && a == math.MinInt64) {
		return 0, false
	}
	return r, true
}

func jpUnary(op pegRule, v jpTerm) jpTerm {
	x, ok := v.number()
	if !ok {
		return jpNothing
	}
	if x.isInt {
		if op == rNeg {
			if x.i == math.MinInt64 {
				return jpTerm{kind: jtFloat, f: -float64(x.i)}
			}
			return jpTerm{kind: jtInt, i: -x.i}
		}
		return jpTerm{kind: jtInt, i: x.i}
	}
	if op == rNeg {
		return jpTerm{kind: jtFloat, f: -x.f}
	}
	return jpTerm{kind: jtFloat, f: x.f}
}

// filter is evaluate_filter: && binds tighter than ||.
func (ev *jpEval) filter(kids []*pnode, cur *JNode) bool {
	result := ev.filterOperand(kids[0], cur)
	for i := 1; i < len(kids); {
		switch kids[i].rule {
		case rAnd:
			second := kids[i+1]
			i += 2
			if result {
				result = ev.filterOperand(second, cur)
			}
		case rOr:
			if result {
				return true
			}
			return ev.filter(kids[i+1:], cur)
		default:
			return false
		}
	}
	return result
}

func (ev *jpEval) filterOperand(n *pnode, cur *JNode) bool {
	switch n.rule {
	case rSingleFilter:
		return ev.singleFilter(n, cur)
	case rFilter:
		return ev.filter(n.kids, cur)
	case rNegation:
		return !ev.filterOperand(n.kids[0], cur)
	}
	return false
}

func (ev *jpEval) singleFilter(n *pnode, cur *JNode) bool {
	a := ev.arithExpr(n.kids[0], cur)
	if len(n.kids) < 3 {
		switch a.kind {
		case jtBool:
			return a.b
		case jtResults:
			return len(a.list) > 0
		}
		return a.kind != jtInvalid
	}
	b := ev.arithExpr(n.kids[2], cur)
	switch n.kids[1].rule {
	case rGt:
		return a.ordMatches(b, func(c int) bool { return c > 0 })
	case rGe:
		return a.ordMatches(b, func(c int) bool { return c >= 0 })
	case rLt:
		return a.ordMatches(b, func(c int) bool { return c < 0 })
	case rLe:
		return a.ordMatches(b, func(c int) bool { return c <= 0 })
	case rEq:
		return a.eq(b)
	case rNe:
		return !a.eq(b)
	case rRe:
		return ev.re(a, b)
	case rInOp:
		return a.memberOf(b)
	case rNinOp:
		return !a.memberOf(b)
	case rSubsetofOp:
		return a.setRelate(b, true)
	case rAnyofOp:
		return a.setRelate(b, false)
	case rNoneofOp:
		return !a.setRelate(b, false)
	case rSizeOp:
		return a.sizeOf(b)
	case rEmptyOp:
		return a.emptyCheck(b)
	}
	return false
}

// jpFunctionArity is eval_function's argument count check.
func jpFunctionArity(name string, n int) bool {
	switch name {
	case "concat":
		return n > 0
	case "index", "append":
		return n == 2
	case "length", "count", "ceiling", "floor", "abs", "sum", "min", "max", "avg", "stddev", "first", "last", "keys":
		return n == 1
	}
	return true
}

// function is eval_function.
func (ev *jpEval) function(name string, args []jpTerm) jpTerm {
	if !jpFunctionArity(name, len(args)) {
		return jpNothing
	}
	switch name {
	case "length":
		return jpLength(args[0])
	case "count":
		return jpTerm{kind: jtInt, i: jpCount(args[0])}
	case "value":
		if len(args) == 1 {
			return jpValueFn(args[0])
		}
	case "ceiling":
		return jpRound(args[0], math.Ceil)
	case "floor":
		return jpRound(args[0], math.Floor)
	case "abs":
		return jpAbs(args[0])
	case "concat":
		out := ""
		for _, a := range args {
			s, ok := a.str()
			if !ok {
				return jpNothing
			}
			out += s
		}
		return jpTerm{kind: jtStr, s: out}
	case "sum", "min", "max", "avg", "stddev":
		return jpAggregate(name, args[0])
	case "keys":
		return jpKeysFn(args[0])
	case "append":
		return jpAppend(args[0], args[1])
	case "first":
		return jpIndexFn(args[0], 0)
	case "last":
		return jpIndexFn(args[0], -1)
	case "index":
		x, ok := args[1].number()
		if !ok {
			return jpNothing
		}
		i := x.i
		if !x.isInt {
			if i, ok = f64ToI64(math.Trunc(x.f)); !ok {
				return jpNothing
			}
		}
		return jpIndexFn(args[0], i)
	case "match", "search":
		if len(args) >= 2 {
			s, ok1 := args[0].str()
			re, ok2 := args[1].str()
			if ok1 && ok2 {
				return jpTerm{kind: jtBool, b: ev.regexMatch(re, name == "match", s)}
			}
		}
		return jpTerm{kind: jtBool}
	}
	return jpNothing
}

func jpLength(t jpTerm) jpTerm {
	n, ok := 0, false
	switch t.kind {
	case jtStr:
		n, ok = jpRuneCount(t.s), true
	case jtValue, jtLiteral:
		n, ok = jpValueLength(t.n)
	case jtNodeList:
		if len(t.list) == 1 {
			n, ok = jpValueLength(t.list[0])
		}
	case jtResults:
		n, ok = len(t.list), true
	}
	if !ok {
		return jpNothing
	}
	return jpTerm{kind: jtInt, i: int64(n)}
}

func jpCount(t jpTerm) int64 {
	switch t.kind {
	case jtInvalid:
		return 0
	case jtNodeList, jtResults:
		return int64(len(t.list))
	}
	return 1
}

func jpValueFn(t jpTerm) jpTerm {
	switch t.kind {
	case jtNodeList:
		if len(t.list) == 1 {
			return jpValueTerm(t.list[0])
		}
	case jtValue:
		return t
	case jtResults:
		if len(t.list) == 1 {
			return jpTerm{kind: jtLiteral, n: t.list[0]}
		}
	}
	return jpNothing
}

func jpRound(t jpTerm, round func(float64) float64) jpTerm {
	x, ok := t.number()
	switch {
	case !ok:
		return jpNothing
	case x.isInt:
		return jpTerm{kind: jtInt, i: x.i}
	}
	i, ok := f64ToI64(round(x.f))
	if !ok {
		return jpNothing
	}
	return jpTerm{kind: jtInt, i: i}
}

func jpAbs(t jpTerm) jpTerm {
	x, ok := t.number()
	switch {
	case !ok:
		return jpNothing
	case x.isInt:
		if x.i == math.MinInt64 {
			return jpNothing
		}
		if x.i < 0 {
			return jpTerm{kind: jtInt, i: -x.i}
		}
		return jpTerm{kind: jtInt, i: x.i}
	}
	return jpTerm{kind: jtFloat, f: math.Abs(x.f)}
}

// jpNumberSeq is term_number_seq: the numbers of an array-shaped term,
// false when it is not one, is empty or holds anything but numbers.
func jpNumberSeq(t jpTerm) ([]float64, bool) {
	var vals []*JNode
	switch t.kind {
	case jtValue:
		if t.n.Kind != JArray {
			return nil, false
		}
		vals = t.n.Arr
	case jtLiteral:
		if t.n.Kind != JArray {
			return nil, false
		}
		vals = t.n.Arr
	case jtNodeList, jtResults:
		vals = t.list
	default:
		return nil, false
	}
	out := make([]float64, 0, len(vals))
	for _, v := range vals {
		x, ok := jpNodeNum(v)
		if !ok {
			return nil, false
		}
		out = append(out, x.float())
	}
	return out, len(out) > 0
}

func jpAggregate(name string, t jpTerm) jpTerm {
	s, ok := jpNumberSeq(t)
	if !ok {
		return jpNothing
	}
	sum := 0.0
	for _, x := range s {
		sum += x
	}
	var r float64
	switch name {
	case "sum":
		r = sum
	case "min":
		r = math.Inf(1)
		for _, x := range s {
			if x < r {
				r = x
			}
		}
	case "max":
		r = math.Inf(-1)
		for _, x := range s {
			if x > r {
				r = x
			}
		}
	case "avg":
		r = sum / float64(len(s))
	case "stddev":
		mean := sum / float64(len(s))
		v := 0.0
		for _, x := range s {
			v += (x - mean) * (x - mean)
		}
		r = math.Sqrt(v / float64(len(s)))
	}
	return jpTerm{kind: jtFloat, f: r}
}

func jpResolveIndex(i int64, n int) (int, bool) {
	if i < 0 {
		i += int64(n)
	}
	if i < 0 || i >= int64(n) {
		return 0, false
	}
	return int(i), true
}

func jpIndexFn(t jpTerm, idx int64) jpTerm {
	switch t.kind {
	case jtValue:
		if t.n.Kind == JArray {
			if i, ok := jpResolveIndex(idx, len(t.n.Arr)); ok {
				return jpValueTerm(t.n.Arr[i])
			}
		}
	case jtLiteral:
		if t.n.Kind == JArray {
			if i, ok := jpResolveIndex(idx, len(t.n.Arr)); ok {
				return jpTerm{kind: jtLiteral, n: t.n.Arr[i]}
			}
		}
	case jtNodeList:
		if i, ok := jpResolveIndex(idx, len(t.list)); ok {
			return jpValueTerm(t.list[i])
		}
	case jtResults:
		if i, ok := jpResolveIndex(idx, len(t.list)); ok {
			return jpTerm{kind: jtLiteral, n: t.list[i]}
		}
	}
	return jpNothing
}

func jpKeyNodes(n *JNode, out []*JNode) []*JNode {
	if n.Kind == JObject {
		for _, k := range n.Keys {
			out = append(out, &JNode{Kind: JString, Str: k})
		}
	}
	return out
}

func jpKeysFn(t jpTerm) jpTerm {
	switch t.kind {
	case jtValue, jtLiteral:
		if t.n.Kind == JObject {
			return jpTerm{kind: jtResults, list: jpKeyNodes(t.n, []*JNode{})}
		}
	case jtNodeList:
		out := []*JNode{}
		for _, n := range t.list {
			out = jpKeyNodes(n, out)
		}
		return jpTerm{kind: jtResults, list: out}
	}
	return jpNothing
}

func jpAppend(recv, x jpTerm) jpTerm {
	var add *JNode
	switch x.kind {
	case jtInvalid:
		return jpNothing
	case jtNodeList, jtResults:
		add = &JNode{Kind: JArray, Arr: append([]*JNode{}, x.list...)}
	default:
		outs := jpOutputs(x)
		if len(outs) == 0 {
			return jpNothing
		}
		add = outs[0]
	}
	var out []*JNode
	switch recv.kind {
	case jtNodeList, jtResults:
		out = append(out, recv.list...)
	case jtValue:
		if recv.n.Kind == JArray {
			out = append(out, recv.n.Arr...)
		} else {
			out = append(out, recv.n)
		}
	case jtLiteral:
		if recv.n.Kind == JArray {
			out = append(out, recv.n.Arr...)
		} else {
			out = append(out, recv.n)
		}
	case jtInvalid:
	default:
		out = jpOutputs(recv)
	}
	return jpTerm{kind: jtResults, list: append(out, add)}
}

// jpOutputs is term_to_outputs: the values a computed expression answers
// with. The values may be the document's own; callers do not change them.
func jpOutputs(t jpTerm) []*JNode {
	switch t.kind {
	case jtInt:
		return []*JNode{{Kind: JInt, Int: t.i}}
	case jtFloat:
		if math.IsInf(t.f, 0) || math.IsNaN(t.f) {
			return nil
		}
		return []*JNode{{Kind: JFloat, Float: t.f}}
	case jtStr:
		return []*JNode{{Kind: JString, Str: t.s}}
	case jtBool:
		return []*JNode{{Kind: JBool, Bool: t.b}}
	case jtNull:
		return []*JNode{{Kind: JNull}}
	case jtValue, jtLiteral:
		return []*JNode{t.n}
	case jtNodeList:
		return []*JNode{{Kind: JArray, Arr: append([]*JNode{}, t.list...)}}
	case jtResults:
		return t.list
	}
	return nil
}

// Compute evaluates a computed expression against root: the values it
// answers with (none when it is Nothing). They may share the document's
// values, so a caller copies them before root changes.
func (path *JSONPath) Compute(root *JNode) []*JNode {
	if !path.Projection {
		return nil
	}
	return jpOutputs(newJPEval(root).arithExpr(path.expr, root))
}
