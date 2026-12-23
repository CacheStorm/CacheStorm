package store

import (
	"fmt"
	"math"
	"math/bits"
	"regexp"
	"regexp/syntax"
	"strings"
	"sync"
	"unicode/utf8"
)

// Expressions are compiled while they are parsed: an operand becomes a
// termFunc, a condition a testFunc.
type (
	termFunc func(*scope) operand
	testFunc func(*scope) bool
)

// scope is what "$" and "@" stand for.
type scope struct {
	root, cur *JNode
}

// operand is what an expression evaluates to: nothing, one computed value,
// a computed list (keys(), append()), or the values a path selects. A
// comparison holds when it does for any of the values.
type operand struct {
	kind  operandKind
	items []*JNode
}

type operandKind uint8

const (
	noValue operandKind = iota
	oneValue
	valueList
	selection
)

func value(n *JNode) operand { return operand{kind: oneValue, items: []*JNode{n}} }

func boolValue(b bool) operand { return value(&JNode{Kind: JBool, Bool: b}) }

func floatValue(f float64) operand { return value(&JNode{Kind: JFloat, Float: f}) }

func intValue(i int64) operand { return value(&JNode{Kind: JInt, Int: i}) }

// single is the operand's one value; a computed list is not one.
func (o operand) single() *JNode {
	if len(o.items) == 1 && o.kind != valueList {
		return o.items[0]
	}
	return nil
}

// elements reads the operand as an array: a list, the elements of one
// array, or several selected values.
func (o operand) elements() ([]*JNode, bool) {
	if n := o.single(); n != nil {
		return n.Arr, n.Kind == JArray
	}
	return o.items, len(o.items) > 0 || o.kind == valueList
}

func pathTerm(current bool, steps []pathStep) term {
	t := term{steps: steps, isPath: !current}
	t.eval = func(sc *scope) operand {
		from := sc.root
		if current {
			from = sc.cur
		}
		return operand{kind: selection, items: selectNodes(sc.root, from, steps, nil)}
	}
	return t
}

func literalTerm(n *JNode) term {
	o := value(n)
	return term{eval: func(*scope) operand { return o }}
}

// truth is an operand used as a condition: whether it has a value, except
// that a computed false is false.
func truth(eval termFunc) testFunc {
	return func(sc *scope) bool {
		o := eval(sc)
		if o.kind == oneValue && o.items[0].Kind == JBool {
			return o.items[0].Bool
		}
		return len(o.items) > 0
	}
}

// number is an operand of arithmetic: an int64 or a float64. Unsigned
// integers past the int64 range count as floats.
type number struct {
	isInt bool
	i     int64
	f     float64
}

func numberOf(n *JNode) (number, bool) {
	switch {
	case n == nil || !n.IsNumber():
		return number{}, false
	case n.Kind == JInt:
		return number{isInt: true, i: n.Int, f: float64(n.Int)}, true
	}
	return number{f: n.Number()}, true
}

// arithmetic applies + - * / % to two numbers. Integers stay integers while
// the result fits, except in a division.
func arithmetic(op byte, left, right termFunc) termFunc {
	return func(sc *scope) operand {
		a, okA := numberOf(left(sc).single())
		b, okB := numberOf(right(sc).single())
		if !okA || !okB {
			return operand{}
		}
		if (op == '/' || op == '%') && b.f == 0 {
			return operand{}
		}
		if a.isInt && b.isInt && op != '/' {
			if v, ok := intArithmetic(op, a.i, b.i); ok {
				return intValue(v)
			}
		}
		var f float64
		switch op {
		case '+':
			f = a.f + b.f
		case '-':
			f = a.f - b.f
		case '*':
			f = a.f * b.f
		case '/':
			f = a.f / b.f
		default:
			f = math.Mod(a.f, b.f)
		}
		return floatValue(f)
	}
}

func intArithmetic(op byte, a, b int64) (int64, bool) {
	switch op {
	case '+':
		v := a + b
		return v, (v > a) == (b > 0)
	case '-':
		v := a - b
		return v, (v < a) == (b > 0)
	case '*':
		hi, lo := bits.Mul64(magnitude(a), magnitude(b))
		if hi != 0 {
			return 0, false
		}
		if (a < 0) != (b < 0) {
			return -int64(lo), lo <= 1<<63 //nolint:gosec // wraps to the negative
		}
		return int64(lo), lo < 1<<63 //nolint:gosec // checked
	}
	if b == -1 {
		return 0, a != math.MinInt64
	}
	return a % b, true
}

func magnitude(v int64) uint64 {
	if v < 0 {
		return -uint64(v) //nolint:gosec // two's complement
	}
	return uint64(v)
}

func signedTerm(eval termFunc, minus bool) termFunc {
	return func(sc *scope) operand {
		n, ok := numberOf(eval(sc).single())
		switch {
		case !ok:
			return operand{}
		case !minus && n.isInt:
			return intValue(n.i)
		case !minus:
			return floatValue(n.f)
		case n.isInt && n.i != math.MinInt64:
			return intValue(-n.i)
		}
		return floatValue(-n.f)
	}
}

type comparisonBuilder func(a, b termFunc) testFunc

// comparisonSymbols lists a symbol before the ones it starts with.
var comparisonSymbols = []struct {
	text  string
	build comparisonBuilder
}{
	{"==", equality(true)},
	{"!=", equality(false)},
	{"=~", compare(patternTest)},
	{"<=", ordering(func(c int) bool { return c <= 0 })},
	{">=", ordering(func(c int) bool { return c >= 0 })},
	{"<", ordering(func(c int) bool { return c < 0 })},
	{">", ordering(func(c int) bool { return c > 0 })},
}

var comparisonWords map[string]comparisonBuilder

func init() {
	not := func(build comparisonBuilder) comparisonBuilder {
		return func(a, b termFunc) testFunc {
			test := build(a, b)
			return func(sc *scope) bool { return !test(sc) }
		}
	}
	in := compare(membership)
	anyOf := compare(func(a, b operand) bool { return overlap(a, b, false) })
	size := compare(sameSize)
	comparisonWords = map[string]comparisonBuilder{
		"in": in, "nin": not(in),
		"anyof": anyOf, "noneof": not(anyOf),
		"subsetof": compare(func(a, b operand) bool { return overlap(a, b, true) }),
		"size":     size, "sizeof": size,
		"empty": compare(emptiness),
	}
}

func compare(holds func(a, b operand) bool) comparisonBuilder {
	return func(a, b termFunc) testFunc {
		return func(sc *scope) bool { return holds(a(sc), b(sc)) }
	}
}

// anyPair reports whether holds does for a value of a and one of b.
func anyPair(a, b operand, holds func(x, y *JNode) bool) bool {
	for _, x := range a.items {
		for _, y := range b.items {
			if holds(x, y) {
				return true
			}
		}
	}
	return false
}

func equality(want bool) comparisonBuilder {
	return compare(func(a, b operand) bool { return anyPair(a, b, sameValue) == want })
}

func ordering(holds func(int) bool) comparisonBuilder {
	return compare(func(a, b operand) bool {
		return anyPair(a, b, func(x, y *JNode) bool {
			c, ok := order(x, y)
			return ok && holds(c)
		})
	})
}

// sameValue compares two values; numbers compare by value, except inside
// arrays and objects.
func sameValue(x, y *JNode) bool {
	if c, ok := order(x, y); ok {
		return c == 0
	}
	return identical(x, y)
}

// identical compares elements and members, where 1 and 1.0 differ.
func identical(x, y *JNode) bool {
	if x.Kind != y.Kind || len(x.Arr) != len(y.Arr) || len(x.Keys) != len(y.Keys) {
		return false
	}
	for i, v := range x.Arr {
		if !identical(v, y.Arr[i]) {
			return false
		}
	}
	for i, k := range x.Keys {
		if v := y.Get(k); v == nil || !identical(x.Vals[i], v) {
			return false
		}
	}
	return x.Kind == JArray || x.Kind == JObject || x.Equal(y)
}

// order compares two numbers, strings, booleans or nulls.
func order(x, y *JNode) (int, bool) {
	a, okA := numberOf(x)
	b, okB := numberOf(y)
	if okA && okB {
		if a.isInt && b.isInt {
			return threeWay(a.i, b.i), true
		}
		return threeWay(a.f, b.f), true
	}
	if x.Kind != y.Kind {
		return 0, false
	}
	switch x.Kind {
	case JString:
		return strings.Compare(x.Str, y.Str), true
	case JBool:
		if x.Bool == y.Bool {
			return 0, true
		}
		if y.Bool {
			return -1, true
		}
		return 1, true
	case JNull:
		return 0, true
	}
	return 0, false
}

func threeWay[T int64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func hasValue(list []*JNode, x *JNode, same func(x, y *JNode) bool) bool {
	for _, y := range list {
		if same(x, y) {
			return true
		}
	}
	return false
}

// membership is "in". A computed list is in nothing. One value on the left
// equals a number of the other type; among several values, as in Redis, 1 is
// not 1.0.
func membership(a, b operand) bool {
	if a.kind == valueList {
		return false
	}
	list, _ := b.elements()
	same := sameValue
	if len(a.items) > 1 {
		same = identical
	}
	for _, x := range a.items {
		if hasValue(list, x, same) {
			return true
		}
	}
	return false
}

// overlap reports whether an array of a shares an element with b or, with
// all, holds nothing b does not.
func overlap(a, b operand, all bool) bool {
	list, _ := b.elements()
	holds := func(elems []*JNode) bool {
		for _, x := range elems {
			if hasValue(list, x, sameValue) != all {
				return !all
			}
		}
		return all
	}
	if a.kind == valueList {
		return holds(a.items)
	}
	for _, x := range a.items {
		if x.Kind == JArray && holds(x.Arr) {
			return true
		}
	}
	return false
}

// sizeOf is the number of characters, elements or members of a value.
func sizeOf(n *JNode) (int, bool) {
	switch n.Kind {
	case JString:
		return utf8.RuneCountInString(n.Str), true
	case JArray:
		return len(n.Arr), true
	case JObject:
		return len(n.Keys), true
	}
	return 0, false
}

// anySize reports whether the size of a value of a satisfies holds.
func anySize(a operand, holds func(int) bool) bool {
	if a.kind == valueList {
		return holds(len(a.items))
	}
	for _, x := range a.items {
		if n, ok := sizeOf(x); ok && holds(n) {
			return true
		}
	}
	return false
}

func sameSize(a, b operand) bool {
	return anySize(a, func(size int) bool {
		for _, y := range b.items {
			if n, ok := numberOf(y); ok && math.Trunc(n.f) == float64(size) {
				return true
			}
		}
		return false
	})
}

func emptiness(a, b operand) bool {
	return anySize(a, func(size int) bool {
		for _, y := range b.items {
			if y.Kind == JBool && y.Bool == (size == 0) {
				return true
			}
		}
		return false
	})
}

// function computes a call of the functions a path can use.
type function func(args []operand) operand

var functions = map[string]function{
	"length": unary(func(o operand) operand {
		if o.kind == valueList {
			return intValue(int64(len(o.items)))
		}
		if n := o.single(); n != nil {
			if size, ok := sizeOf(n); ok {
				return intValue(int64(size))
			}
		}
		return operand{}
	}),
	"count": unary(func(o operand) operand { return intValue(int64(len(o.items))) }),
	"value": unary(func(o operand) operand {
		if o.kind == oneValue || len(o.items) != 1 {
			return operand{}
		}
		if o.kind == valueList {
			return value(o.items[0])
		}
		return o
	}),
	"abs": unary(func(o operand) operand {
		n, ok := numberOf(o.single())
		switch {
		case !ok || n.isInt && n.i == math.MinInt64:
			return operand{}
		case n.isInt:
			return intValue(max(n.i, -n.i))
		}
		return floatValue(math.Abs(n.f))
	}),
	"ceiling": rounding(math.Ceil),
	"floor":   rounding(math.Floor),
	"concat":  concat,
	"sum":     statistic(total),
	"min": statistic(func(v []float64) float64 {
		least := v[0]
		for _, f := range v {
			least = min(least, f)
		}
		return least
	}),
	"max": statistic(func(v []float64) float64 {
		most := v[0]
		for _, f := range v {
			most = max(most, f)
		}
		return most
	}),
	"avg": statistic(mean),
	"stddev": statistic(func(v []float64) float64 {
		m := mean(v)
		var squares float64
		for _, f := range v {
			squares += (f - m) * (f - m)
		}
		return math.Sqrt(squares / float64(len(v)))
	}),
	"keys": unary(func(o operand) operand {
		if n := o.single(); o.kind == valueList || len(o.items) == 0 || n != nil && n.Kind != JObject {
			return operand{}
		}
		out := operand{kind: valueList}
		for _, n := range o.items {
			for _, k := range n.Keys {
				out.items = append(out.items, &JNode{Kind: JString, Str: k})
			}
		}
		return out
	}),
	"append": appendTo,
	"first":  unary(func(o operand) operand { return elementAt(o, 0) }),
	"last":   unary(func(o operand) operand { return elementAt(o, -1) }),
	"index": func(args []operand) operand {
		if len(args) == 2 {
			if n, ok := numberOf(args[1].single()); ok {
				return elementAt(args[0], math.Trunc(n.f))
			}
		}
		return operand{}
	},
	"match":  func(args []operand) operand { return matchCall(args, true) },
	"search": func(args []operand) operand { return matchCall(args, false) },
}

func unary(f func(operand) operand) function {
	return func(args []operand) operand {
		if len(args) != 1 {
			return operand{}
		}
		return f(args[0])
	}
}

// callFunction compiles a call. A function that does not exist computes
// nothing.
func callFunction(name string, args []termFunc) termFunc {
	f := functions[name]
	if f == nil {
		return func(*scope) operand { return operand{} }
	}
	return func(sc *scope) operand {
		values := make([]operand, len(args))
		for i, arg := range args {
			values[i] = arg(sc)
		}
		return f(values)
	}
}

func rounding(round func(float64) float64) function {
	return unary(func(o operand) operand {
		n, ok := numberOf(o.single())
		if !ok || n.isInt {
			if !ok {
				return operand{}
			}
			return intValue(n.i)
		}
		if f := round(n.f); f >= math.MinInt64 && f < math.MaxInt64 {
			return intValue(int64(f))
		}
		return operand{}
	})
}

// total starts from the first number, so that a sum of -0.0 keeps its sign.
func total(v []float64) float64 {
	sum := v[0]
	for _, f := range v[1:] {
		sum += f
	}
	return sum
}

func mean(v []float64) float64 { return total(v) / float64(len(v)) }

// statistic computes a float from the elements of an array, all numbers.
func statistic(f func([]float64) float64) function {
	return unary(func(o operand) operand {
		elems, ok := o.elements()
		if !ok || len(elems) == 0 {
			return operand{}
		}
		values := make([]float64, len(elems))
		for i, e := range elems {
			n, ok := numberOf(e)
			if !ok {
				return operand{}
			}
			values[i] = n.f
		}
		return floatValue(f(values))
	})
}

func elementAt(o operand, at float64) operand {
	elems, ok := o.elements()
	if at < 0 {
		at += float64(len(elems))
	}
	if !ok || at < 0 || at >= float64(len(elems)) {
		return operand{}
	}
	kind := selection
	if o.kind == oneValue {
		kind = oneValue
	}
	return operand{kind: kind, items: elems[int(at) : int(at)+1]}
}

func concat(args []operand) operand {
	if len(args) == 0 {
		return operand{}
	}
	var b strings.Builder
	for _, arg := range args {
		n := arg.single()
		if n == nil || n.Kind != JString {
			return operand{}
		}
		b.WriteString(n.Str)
	}
	return value(&JNode{Kind: JString, Str: b.String()})
}

// appendTo adds one element to an array, or to the list of whatever else
// the first argument holds. Several values are added as one array.
func appendTo(args []operand) operand {
	if len(args) != 2 {
		return operand{}
	}
	added := args[1].single()
	if added == nil {
		if args[1].kind != valueList && len(args[1].items) == 0 {
			return operand{}
		}
		added = &JNode{Kind: JArray, Arr: args[1].items}
	}
	base, ok := args[0].elements()
	if !ok {
		base = args[0].items
	}
	return operand{kind: valueList, items: append(base[:len(base):len(base)], added)}
}

func matchCall(args []operand, whole bool) operand {
	if len(args) != 2 {
		return boolValue(false)
	}
	return boolValue(matches(args[0].single(), args[1].single(), whole))
}

func matches(text, pattern *JNode, whole bool) bool {
	if text == nil || pattern == nil || text.Kind != JString || pattern.Kind != JString {
		return false
	}
	re := compilePattern(pattern.Str, whole)
	return re != nil && re.MatchString(text.Str)
}

// patternTest is =~.
func patternTest(a, b operand) bool {
	return a.kind != valueList && b.kind != valueList &&
		anyPair(a, b, func(x, y *JNode) bool { return matches(x, y, false) })
}

type patternKey struct {
	text  string
	whole bool
}

var patternCache = struct {
	sync.RWMutex
	m map[patternKey]*regexp.Regexp
}{m: make(map[patternKey]*regexp.Regexp)}

// compilePattern compiles a regular expression, nil when it is not one.
func compilePattern(text string, whole bool) *regexp.Regexp {
	key := patternKey{text, whole}
	patternCache.RLock()
	re, ok := patternCache.m[key]
	patternCache.RUnlock()
	if ok {
		return re
	}
	source := unicodeClasses(text)
	if _, err := regexp.Compile(source); err == nil {
		if whole {
			source = `\A(?:` + source + `)\z`
		}
		re, _ = regexp.Compile(source) //nolint:errcheck // nil then
	}
	if len(text) <= 1024 {
		patternCache.Lock()
		if len(patternCache.m) >= 256 {
			clear(patternCache.m)
		}
		patternCache.m[patternKey{strings.Clone(text), whole}] = re
		patternCache.Unlock()
	}
	return re
}

// The Unicode readings of \d, \s and \w (Unicode Technical Standard 18,
// annex C) as the inside of a character class.
const (
	digitClass = `\p{Nd}`
	spaceClass = `\t-\r \x{85}\p{Z}`
	wordClass  = `\p{L}\p{M}\p{Nd}\p{Nl}\p{Pc}\x{200c}\x{200d}` +
		`\x{24b6}-\x{24e9}\x{1f130}-\x{1f149}\x{1f150}-\x{1f169}\x{1f170}-\x{1f189}`
)

var perlClasses = sync.OnceValue(func() map[byte]string {
	return map[byte]string{
		'd': digitClass, 'D': complementClass(digitClass),
		's': spaceClass, 'S': complementClass(spaceClass),
		'w': wordClass, 'W': complementClass(wordClass),
	}
})

// complementClass is the inside of a class of the characters class lacks.
func complementClass(class string) string {
	re, err := syntax.Parse(`[^`+class+`]`, syntax.Perl)
	if err != nil {
		panic(err)
	}
	var b strings.Builder
	for i := 0; i < len(re.Rune); i += 2 {
		fmt.Fprintf(&b, `\x{%x}-\x{%x}`, re.Rune[i], re.Rune[i+1])
	}
	return b.String()
}

// unicodeClasses rewrites the Perl classes, which Go reads as ASCII ones.
func unicodeClasses(p string) string {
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
			class, ok := perlClasses()[p[i]]
			switch {
			case !ok:
				b.WriteString(p[i-1 : i+1])
			case inClass:
				b.WriteString(class)
			default:
				b.WriteString("[" + class + "]")
			}
			continue
		case c == '[' && !inClass:
			inClass = true
			if strings.HasPrefix(p[i+1:], "^") {
				b.WriteByte(c)
				i++
				c = '^'
			}
			if strings.HasPrefix(p[i+1:], "]") {
				b.WriteByte(c)
				i++
				c = ']'
			}
		case c == '[' && strings.HasPrefix(p[i+1:], ":"):
			if end := strings.Index(p[i:], ":]"); end > 0 {
				b.WriteString(p[i : i+end+1])
				i += end + 1
				c = ']'
			}
		case c == ']':
			inClass = false
		}
		b.WriteByte(c)
	}
	return b.String()
}
