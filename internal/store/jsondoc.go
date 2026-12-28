package store

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/cachestorm/cachestorm/internal/cmath"
)

// The JSON documents of JSON.*: the tree, its text form and arithmetic on its
// numbers. What the text looks like, down to the wording and place of errors,
// is what RedisJSON answers.

// JKind is what a JSON value is.
type JKind uint8

const (
	JNull JKind = iota
	JBool
	JInt  // Int
	JUint // Uint, which is past the range of Int
	JFloat
	JString
	JArray
	JObject
)

var jsonTypeNames = [...]string{
	JNull: "null", JBool: "boolean", JInt: "integer", JUint: "integer",
	JFloat: "number", JString: "string", JArray: "array", JObject: "object",
}

// TypeName is the name JSON.TYPE reports.
func (n *JNode) TypeName() string { return jsonTypeNames[n.Kind] }

// IsNumber reports whether n is a number of any kind.
func (n *JNode) IsNumber() bool { return n.Kind == JInt || n.Kind == JUint || n.Kind == JFloat }

// Number returns the value of a number as a float.
func (n *JNode) Number() float64 {
	switch n.Kind {
	case JInt:
		return float64(n.Int())
	case JUint:
		return float64(n.Uint())
	}
	return n.Float()
}

// Equal reports whether a and b are the same value. Numbers are the same when
// their values are, and the order of an object's members does not matter.
func (a *JNode) Equal(b *JNode) bool {
	if a.IsNumber() && b.IsNumber() {
		if a.Kind != JFloat && b.Kind != JFloat {
			return a.Kind == b.Kind && a.Int() == b.Int() && a.Uint() == b.Uint()
		}
		return a.Number() == b.Number()
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case JBool:
		return a.Bool() == b.Bool()
	case JString:
		return a.Str() == b.Str()
	case JArray:
		if len(a.Arr()) != len(b.Arr()) {
			return false
		}
		for i, v := range a.Arr() {
			if !v.Equal(b.Arr()[i]) {
				return false
			}
		}
	case JObject:
		if len(a.Keys()) != len(b.Keys()) {
			return false
		}
		for i, k := range a.Keys() {
			// Mostly both have their members in the same order.
			var other *JNode
			if b.Keys()[i] == k {
				other = b.Vals()[i]
			} else if other = b.Get(k); other == nil {
				return false
			}
			if !a.Vals()[i].Equal(other) {
				return false
			}
		}
	}
	return true
}

// MemorySize is what JSON.DEBUG MEMORY reports for n, an estimate of what it
// takes in RedisJSON.
func (n *JNode) MemorySize() int64 {
	const word, text, list, object, member = 8, 24, 24, 48, 32
	switch n.Kind {
	case JString:
		return text + int64(len(n.Str()))
	case JArray:
		size := int64(list)
		for _, v := range n.Arr() {
			size += v.MemorySize()
		}
		return size
	case JObject:
		size := int64(object)
		for i, k := range n.Keys() {
			size += member + int64(len(k)) + n.Vals()[i].MemorySize()
		}
		return size
	}
	return word
}

// JSONMaxDepth is the number of nested arrays and objects that is too many
// for a command.
const JSONMaxDepth = 128

// jsonStoredDepth is the same for a stored document. Some versions of Redis
// let writes nest a document deeper than JSONMaxDepth, so there is only the
// bound that keeps a broken or hostile payload from using up the stack.
const jsonStoredDepth = 1 << 16

// JSONSyntaxError says what is wrong with a JSON text, and where: Column is
// how many bytes of the line had been read.
type JSONSyntaxError struct {
	Msg          string
	Line, Column int
}

func (e *JSONSyntaxError) Error() string {
	return e.Msg + " at line " + strconv.Itoa(e.Line) + " column " + strconv.Itoa(e.Column)
}

// ParseJSON parses the one JSON value of a command's argument.
func ParseJSON(s string) (*JNode, error) { return parseJSON(s, JSONMaxDepth) }

// ParseJSONUnlimited parses a stored document, which may nest deeper than
// JSONMaxDepth.
func ParseJSONUnlimited(s string) (*JNode, error) { return parseJSON(s, jsonStoredDepth) }

// ParseJSONBytes is ParseJSON for bytes, which it does not keep.
func ParseJSONBytes(b []byte) (*JNode, error) { return ParseJSON(viewOf(b)) }

func parseJSON(s string, tooDeep int) (*JNode, error) {
	p := jsonParser{s: s, tooDeep: tooDeep}
	n, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.space() {
		return nil, p.fail("trailing characters", p.at+1)
	}
	return n, nil
}

// jsonParser reads the JSON text s from at on.
type jsonParser struct {
	s       string
	at      int
	depth   int
	tooDeep int
	keys    map[string]string // the object keys read, to keep each once
	// nodes and names are the elements and keys of the arrays and objects
	// that are being read, the innermost last.
	nodes []*JNode
	names []string
	spare []JNode // see scalar
	// shapes has, for each depth, the keys of the last object read there. The
	// objects of an array mostly have the same ones, and share the list.
	shapes [][]string
}

// fail makes the error msg for when read bytes of the text have been read.
func (p *jsonParser) fail(msg string, read int) error {
	before := p.s[:read]
	return &JSONSyntaxError{
		Msg:    msg,
		Line:   strings.Count(before, "\n") + 1,
		Column: read - strings.LastIndexByte(before, '\n') - 1,
	}
}

func (p *jsonParser) ended(inside string) error {
	return p.fail("EOF while parsing "+inside, len(p.s))
}

// space skips white space and reports whether anything follows.
func (p *jsonParser) space() bool {
	for ; p.at < len(p.s); p.at++ {
		switch p.s[p.at] {
		case ' ', '\t', '\n', '\r':
		default:
			return true
		}
	}
	return false
}

func (p *jsonParser) value() (*JNode, error) {
	if !p.space() {
		return nil, p.ended("a value")
	}
	switch c := p.s[p.at]; {
	case c == '"':
		s, err := p.text()
		if err != nil {
			return nil, err
		}
		return newJText(s), nil
	case c == '[' || c == '{':
		p.depth++
		if p.depth >= p.tooDeep {
			return nil, p.fail("recursion limit exceeded", p.at+1)
		}
		p.at++
		read := p.array
		if c == '{' {
			read = p.object
		}
		n, err := read()
		p.depth--
		return n, err
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	case c == 'n':
		return p.word("null", &JNode{Kind: JNull})
	case c == 't':
		return p.word("true", NewJBool(true))
	case c == 'f':
		return p.word("false", NewJBool(false))
	}
	return nil, p.fail("expected value", p.at+1)
}

func (p *jsonParser) word(word string, n *JNode) (*JNode, error) {
	for i := range len(word) {
		if p.at == len(p.s) {
			return nil, p.ended("a value")
		}
		if p.s[p.at] != word[i] {
			return nil, p.fail("expected ident", p.at+1)
		}
		p.at++
	}
	return n, nil
}

// next goes past the comma that has another element or member follow, and
// reports whether there is one or the list ended with close.
func (p *jsonParser) next(first bool, closing byte, inside string) (bool, error) {
	if !p.space() {
		return false, p.ended(inside)
	}
	if p.s[p.at] == closing {
		p.at++
		return false, nil
	}
	if first {
		return true, nil
	}
	if p.s[p.at] != ',' {
		return false, p.fail("expected `,` or `"+string(closing)+"`", p.at+1)
	}
	p.at++
	if !p.space() {
		return false, p.ended("a value")
	}
	if p.s[p.at] == closing {
		return false, p.fail("trailing comma", p.at+1)
	}
	return true, nil
}

func (p *jsonParser) array() (*JNode, error) {
	from := len(p.nodes)
	for {
		more, err := p.next(len(p.nodes) == from, ']', "a list")
		if err != nil {
			return nil, err
		}
		if !more {
			return NewJArray(p.takeNodes(from)), nil
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		p.nodes = append(p.nodes, v)
	}
}

// takeNodes returns the nodes read since there were from of them.
func (p *jsonParser) takeNodes(from int) []*JNode {
	nodes := append(make([]*JNode, 0, len(p.nodes)-from), p.nodes[from:]...)
	p.nodes = p.nodes[:from]
	return nodes
}

func (p *jsonParser) object() (*JNode, error) {
	const inside = "an object"
	for len(p.shapes) <= p.depth {
		p.shapes = append(p.shapes, nil)
	}
	shape, same := p.shapes[p.depth], true // same as the shape so far
	firstNode, firstName := len(p.nodes), len(p.names)
	var at map[string]int // where each key is, once there are many
	for first := true; ; first = false {
		more, err := p.next(first, '}', inside)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
		if p.s[p.at] != '"' {
			return nil, p.fail("key must be a string", p.at+1)
		}
		key, err := p.text()
		if err != nil {
			return nil, err
		}
		if !p.space() {
			return nil, p.ended(inside)
		}
		if p.s[p.at] != ':' {
			return nil, p.fail("expected `:`", p.at+1)
		}
		p.at++
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		n := len(p.nodes) - firstNode
		if same && n < len(shape) && shape[n] == key {
			p.nodes = append(p.nodes, v)
			continue
		}
		if same {
			same = false
			p.names = append(p.names, shape[:n]...)
		}
		names := p.names[firstName:]
		place, known := 0, false
		if n < jsonBuilderScan {
			place = slices.Index(names, key)
			known = place >= 0
		} else {
			if at == nil {
				at = make(map[string]int, 2*n)
				for i, k := range names {
					at[k] = i
				}
			}
			place, known = at[key]
		}
		if known {
			p.nodes[firstNode+place] = v
			continue
		}
		key = p.key(key)
		if at != nil {
			at[key] = n
		}
		p.names, p.nodes = append(p.names, key), append(p.nodes, v)
	}
	vals := p.takeNodes(firstNode)
	if same {
		n := NewJObject(shape[:len(vals):len(vals)], vals)
		n.sharedKeys = len(vals) > 0
		return n, nil
	}
	keys := append(make([]string, 0, len(vals)), p.names[firstName:]...)
	p.names = p.names[:firstName]
	p.shapes[p.depth] = keys
	return NewJObject(keys, vals), nil
}

// key returns a copy of key, the same one for each time it comes, since the
// objects of an array mostly have the same keys.
func (p *jsonParser) key(key string) string {
	if kept, ok := p.keys[key]; ok {
		return kept
	}
	if p.keys == nil {
		p.keys = map[string]string{}
	}
	key = strings.Clone(key)
	p.keys[key] = key
	return key
}

// text reads a string from its opening quote on. What it returns may be a
// part of s.
func (p *jsonParser) text() (string, error) {
	p.at++
	start := p.at
	var out []byte // what was read before start, once there was an escape
	for ; p.at < len(p.s); p.at++ {
		if p.at = jsonPlain(p.s, p.at); p.at == len(p.s) {
			break
		}
		switch c := p.s[p.at]; {
		case c == '"':
			part := p.s[start:p.at]
			p.at++
			if out == nil {
				return part, nil
			}
			return string(append(out, part...)), nil
		case c < ' ':
			return "", p.fail(`control character (\u0000-\u001F) found while parsing a string`, p.at+1)
		case c == '\\':
			out = append(out, p.s[start:p.at]...)
			p.at++
			var err error
			if out, err = p.escape(out); err != nil {
				return "", err
			}
			start = p.at
			p.at-- // the loop steps over it
		}
	}
	return "", p.ended("a string")
}

// jsonPlain is the place of the first byte of s from at on that means
// something in a string: a quote, a backslash or a control character. It looks
// at eight bytes at a time; one above such a byte in the same eight may look
// like one, so the first is what counts.
func jsonPlain(s string, at int) int {
	for ; at+8 <= len(s); at += 8 {
		w := binary.LittleEndian.Uint64(unsafe.Slice(unsafe.StringData(s[at:]), 8))
		quote, slash := w^('"'*everyByte), w^('\\'*everyByte)
		found := (w-' '*everyByte)&^w | (quote-everyByte)&^quote | (slash-everyByte)&^slash
		if found &= highBits; found != 0 {
			return at + bits.TrailingZeros64(found)>>3
		}
	}
	for ; at < len(s); at++ {
		if c := s[at]; c < ' ' || c == '"' || c == '\\' {
			break
		}
	}
	return at
}

// escape appends the character that the escape after a backslash stands for.
func (p *jsonParser) escape(out []byte) ([]byte, error) {
	if p.at == len(p.s) {
		return nil, p.ended("a string")
	}
	c := p.s[p.at]
	p.at++
	switch c {
	case '"', '\\', '/':
		return append(out, c), nil
	case 'b':
		return append(out, '\b'), nil
	case 'f':
		return append(out, '\f'), nil
	case 'n':
		return append(out, '\n'), nil
	case 'r':
		return append(out, '\r'), nil
	case 't':
		return append(out, '\t'), nil
	case 'u':
		return p.unicode(out)
	}
	return nil, p.fail("invalid escape", p.at)
}

// unicode appends the character of the four digits after \u or, when they
// are the first half of a surrogate pair, of those and the escape that has
// the second half.
func (p *jsonParser) unicode(out []byte) ([]byte, error) {
	const lone = "lone leading surrogate in hex escape"
	r, err := p.hex()
	if err != nil {
		return nil, err
	}
	switch {
	case r >= 0xDC00 && r < 0xE000:
		return nil, p.fail(lone, p.at)
	case r < 0xD800 || r >= 0xE000:
		return utf8.AppendRune(out, r), nil
	}
	for _, want := range []byte(`\u`) {
		if p.at == len(p.s) {
			return nil, p.ended("a string")
		}
		p.at++
		if p.s[p.at-1] != want {
			return nil, p.fail("unexpected end of hex escape", p.at)
		}
	}
	low, err := p.hex()
	if err != nil {
		return nil, err
	}
	if low < 0xDC00 || low >= 0xE000 {
		return nil, p.fail(lone, p.at)
	}
	return utf8.AppendRune(out, 0x10000+(r-0xD800)<<10+(low-0xDC00)), nil
}

func (p *jsonParser) hex() (rune, error) {
	if len(p.s)-p.at < 4 {
		return 0, p.ended("a string")
	}
	r := rune(0)
	bad := false
	for _, c := range []byte(p.s[p.at : p.at+4]) {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c|0x20 >= 'a' && c|0x20 <= 'f':
			r = r<<4 | rune(c|0x20-'a'+10)
		default:
			bad = true
		}
	}
	p.at += 4
	if bad {
		return 0, p.fail("invalid escape", p.at)
	}
	return r, nil
}

// digits goes past one digit or more and reports whether any is not 0.
func (p *jsonParser) digits() (nonzero bool, err error) {
	if p.at == len(p.s) {
		return false, p.ended("a value")
	}
	start := p.at
	for ; p.at < len(p.s) && p.s[p.at] >= '0' && p.s[p.at] <= '9'; p.at++ {
		nonzero = nonzero || p.s[p.at] != '0'
	}
	if p.at == start {
		return false, p.fail("invalid number", p.at+1)
	}
	return nonzero, nil
}

func (p *jsonParser) number() (*JNode, error) {
	const outOfRange = "number out of range"
	peek := func() byte {
		if p.at < len(p.s) {
			return p.s[p.at]
		}
		return 0
	}
	start := p.at
	if peek() == '-' {
		p.at++
	}
	whole, plain := p.at, true
	nonzero, err := p.digits()
	if err != nil {
		return nil, err
	}
	if p.s[whole] == '0' && p.at > whole+1 {
		return nil, p.fail("invalid number", whole+2)
	}
	if peek() == '.' {
		plain = false
		p.at++
		more, err := p.digits()
		if err != nil {
			return nil, err
		}
		nonzero = nonzero || more
	}
	if peek()|0x20 == 'e' {
		plain = false
		p.at++
		sign := peek()
		if sign == '+' || sign == '-' {
			p.at++
		}
		from := p.at
		if _, err := p.digits(); err != nil {
			return nil, err
		}
		if nonzero && sign != '-' {
			// It fails at the digit that is too much for 32 bits.
			exponent := int64(0)
			for i := from; i < p.at; i++ {
				if exponent = exponent*10 + int64(p.s[i]-'0'); exponent > math.MaxInt32 {
					return nil, p.fail(outOfRange, i+1)
				}
			}
		}
	}
	if plain && nonzero && p.at-whole <= 18 {
		i := int64(0)
		for _, c := range []byte(p.s[whole:p.at]) {
			i = i*10 + int64(c-'0')
		}
		if whole > start {
			i = -i
		}
		n := p.scalar()
		n.Kind, n.bits = JInt, uint64(i)
		return n, nil
	}
	n := p.scalar()
	if ok := n.setNumber(p.s[start:p.at]); !ok {
		return nil, p.fail(outOfRange, p.at)
	}
	return n, nil
}

// scalar returns an empty node for a number. They come eight at a time: one
// that stays keeps only the other seven, as numbers point to nothing.
func (p *jsonParser) scalar() *JNode {
	if len(p.spare) == 0 {
		p.spare = make([]JNode, 8)
	}
	n := &p.spare[0]
	p.spare = p.spare[1:]
	return n
}

// setNumber makes n the well-formed JSON number of text and reports whether
// it is in range. A number with a fraction or an exponent, or too large for 64
// bits, is the double nearest to it, so what FormatJSONFloat prints reads back
// as the same double.
func (n *JNode) setNumber(text string) bool {
	if !strings.ContainsAny(text, ".eE") {
		if text[0] != '-' {
			if u, err := strconv.ParseUint(text, 10, 64); err == nil {
				n.Kind, n.bits = JInt, u
				if u > math.MaxInt64 {
					n.Kind = JUint
				}
				return true
			}
		} else if i, err := strconv.ParseInt(text, 10, 64); err == nil && i != 0 {
			n.Kind, n.bits = JInt, uint64(i)
			return true
		}
	}
	f, err := strconv.ParseFloat(text, 64)
	n.Kind, n.bits = JFloat, math.Float64bits(f)
	return err == nil
}

// FormatJSONFloat prints f with the fewest digits that read back as it: in
// full, with at least one decimal place, when it is 0 or from 1e-5 up to but
// not including 1e16, and with an exponent otherwise.
func FormatJSONFloat(f float64) string { return string(appendJSONFloat(nil, f)) }

func appendJSONFloat(dst []byte, f float64) []byte {
	abs := math.Abs(f)
	switch {
	case math.IsNaN(f) || math.IsInf(f, 0):
		return append(dst, "null"...)
	case abs != 0 && abs < 1e-5 || abs >= 1e16:
		// Go writes the exponent with a sign and two digits at least.
		text := strconv.FormatFloat(f, 'e', -1, 64)
		digits, exponent, _ := strings.Cut(text, "e")
		dst = append(append(dst, digits...), 'e')
		if exponent[0] == '-' {
			dst = append(dst, '-')
		}
		return append(dst, strings.TrimLeft(exponent, "+-0")...)
	}
	dst = strconv.AppendFloat(dst, f, 'f', -1, 64)
	if f == math.Trunc(f) {
		dst = append(dst, ".0"...)
	}
	return dst
}

// JSONFormat is what JSON.GET puts between the parts of its reply: Indent
// before a line for each level, Newline at the end of one, and Space after
// the colon of a member.
type JSONFormat struct {
	Indent, Newline, Space string
}

// AppendJSON appends the text of n to dst with nothing between its parts.
func AppendJSON(dst []byte, n *JNode) []byte { return AppendJSONFormatted(dst, n, &JSONFormat{}) }

// AppendJSONFormatted appends the text of n to dst laid out as f says.
func AppendJSONFormatted(dst []byte, n *JNode, f *JSONFormat) []byte {
	if f == nil {
		f = &JSONFormat{}
	}
	return f.append(dst, n, 0)
}

// line begins a line at a level.
func (f *JSONFormat) line(dst []byte, level int) []byte {
	dst = append(dst, f.Newline...)
	if f.Indent != "" {
		for range level {
			dst = append(dst, f.Indent...)
		}
	}
	return dst
}

func (f *JSONFormat) append(dst []byte, n *JNode, level int) []byte {
	switch n.Kind {
	case JBool:
		return strconv.AppendBool(dst, n.Bool())
	case JInt:
		return strconv.AppendInt(dst, n.Int(), 10)
	case JUint:
		return strconv.AppendUint(dst, n.Uint(), 10)
	case JFloat:
		return appendJSONFloat(dst, n.Float())
	case JString:
		return AppendJSONString(dst, n.Str())
	case JArray:
		dst = append(dst, '[')
		for i, v := range n.Arr() {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = f.append(f.line(dst, level+1), v, level+1)
		}
		if len(n.Arr()) > 0 {
			dst = f.line(dst, level)
		}
		return append(dst, ']')
	case JObject:
		dst = append(dst, '{')
		for i, k := range n.Keys() {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = AppendJSONString(f.line(dst, level+1), k)
			dst = append(dst, ':')
			dst = append(dst, f.Space...)
			dst = f.append(dst, n.Vals()[i], level+1)
		}
		if len(n.Keys()) > 0 {
			dst = f.line(dst, level)
		}
		return append(dst, '}')
	}
	return append(dst, "null"...)
}

// AppendJSONString appends s in quotes. Only quotes, backslashes and control
// characters are escaped.
func AppendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := jsonPlain(s, 0); i < len(s); i = jsonPlain(s, i+1) {
		c := s[i]
		dst = append(dst, s[start:i]...)
		start = i + 1
		dst = append(dst, '\\')
		switch c {
		case '"', '\\':
			dst = append(dst, c)
		case '\b':
			dst = append(dst, 'b')
		case '\f':
			dst = append(dst, 'f')
		case '\n':
			dst = append(dst, 'n')
		case '\r':
			dst = append(dst, 'r')
		case '\t':
			dst = append(dst, 't')
		default:
			dst = append(dst, 'u', '0', '0', hex[c>>4], hex[c&15])
		}
	}
	return append(append(dst, s[start:]...), '"')
}

// JSONNumOpKind is the arithmetic of one of JSON.NUMINCRBY, JSON.NUMMULTBY
// and JSON.NUMPOWBY.
type JSONNumOpKind uint8

const (
	JSONIncr JSONNumOpKind = iota
	JSONMult
	JSONPowOp
)

var (
	// ErrJSONIntOverflow is the result of integer arithmetic that no
	// integer holds.
	ErrJSONIntOverflow = errors.New("ERR numeric overflow")

	errJSONNumberOverflow = errors.New("result is not a finite number")
)

// JSONNumOp returns n+by, n*by or n to the power of by. For two integers the
// result is an integer: a signed one of 64 bits or, for an element of an
// array of integers (inIntArray), one that is not negative and past those.
// Without a place for it, and for a negative power, it is
// ErrJSONIntOverflow. All else is done in floats, an integer past the signed
// ones that is in no such array included, and has to be finite.
func JSONNumOp(n, by *JNode, op JSONNumOpKind, inIntArray bool) (*JNode, error) {
	exact := func(x *JNode) bool { return x.Kind == JInt || x.Kind == JUint && inIntArray }
	if exact(n) && exact(by) {
		return jsonIntOp(n, by, op, inIntArray)
	}
	a, b := n.Number(), by.Number()
	switch op {
	case JSONIncr:
		a += b
	case JSONMult:
		a *= b
	case JSONPowOp:
		a = cmath.Pow(a, b)
	}
	if math.IsNaN(a) || math.IsInf(a, 0) {
		return nil, errJSONNumberOverflow
	}
	return NewJFloat(a), nil
}

func (n *JNode) bigInt() *big.Int {
	if n.Kind == JUint {
		return new(big.Int).SetUint64(n.Uint())
	}
	return big.NewInt(n.Int())
}

func jsonIntOp(n, by *JNode, op JSONNumOpKind, unsigned bool) (*JNode, error) {
	r := n.bigInt()
	switch op {
	case JSONIncr:
		r.Add(r, by.bigInt())
	case JSONMult:
		r.Mul(r, by.bigInt())
	case JSONPowOp:
		if by.Kind != JInt || by.Int() < 0 || by.Int() > math.MaxUint32 {
			return nil, ErrJSONIntOverflow
		}
		exponent := by.Int()
		if r.CmpAbs(big.NewInt(1)) <= 0 {
			// Powers of 0, 1 and -1 repeat; the others soon pass 64 bits.
			exponent = min(exponent, 2+exponent%2)
		} else if exponent > 64 {
			return nil, ErrJSONIntOverflow
		}
		r.Exp(r, big.NewInt(exponent), nil)
	}
	switch {
	case r.IsInt64():
		return NewJInt(r.Int64()), nil
	case unsigned && r.IsUint64():
		return NewJUint(r.Uint64()), nil
	}
	return nil, ErrJSONIntOverflow
}

// jsonIntType is a type for the integers of an array.
type jsonIntType struct {
	bits   int
	signed bool
}

func (t jsonIntType) holds(n *JNode) bool {
	if n.Kind == JUint {
		return t.bits == 64 && !t.signed
	}
	if t.signed {
		return n.Int()>>(t.bits-1) == n.Int()>>63
	}
	return n.Int() >= 0 && (t.bits == 64 || n.Int()>>t.bits == 0)
}

// jsonIntTypeOf is the smallest type for n, the signed one of two.
func jsonIntTypeOf(n *JNode) jsonIntType {
	for bits := 8; bits < 64; bits *= 2 {
		for _, t := range []jsonIntType{{bits, true}, {bits, false}} {
			if t.holds(n) {
				return t
			}
		}
	}
	return jsonIntType{64, n.Kind == JInt}
}

// with is the type for what is in t and in u: a signed one with room for the
// unsigned values when only one is signed, which there may not be.
func (t jsonIntType) with(u jsonIntType) (jsonIntType, bool) {
	if t.signed != u.signed {
		if u.signed {
			t, u = u, t
		}
		u.bits *= 2
	}
	t.bits = max(t.bits, u.bits)
	return t, t.bits <= 64
}

// JSONIntArray reports whether RedisJSON keeps arr as an array of one integer
// type. It finds the type as the elements come, so that their order counts:
// [255,18446744073709551615] is one and [127,18446744073709551615] is not,
// since 127 alone makes the type a signed one.
func JSONIntArray(arr []*JNode) bool {
	var t jsonIntType
	for i, n := range arr {
		if n.Kind != JInt && n.Kind != JUint {
			return false
		}
		switch {
		case i == 0:
			t = jsonIntTypeOf(n)
		case !t.holds(n):
			var ok bool
			if t, ok = t.with(jsonIntTypeOf(n)); !ok {
				return false
			}
		}
	}
	return len(arr) > 0
}
