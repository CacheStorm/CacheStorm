package store

import (
	"errors"
	"math"
	"math/big"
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

// JNode is one JSON value. An object's members are Keys and Vals, in the
// order they were added.
type JNode struct {
	Kind  JKind
	Bool  bool
	Int   int64
	Uint  uint64
	Float float64
	Str   string
	Arr   []*JNode
	Keys  []string
	Vals  []*JNode
}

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
		return float64(n.Int)
	case JUint:
		return float64(n.Uint)
	}
	return n.Float
}

// Index returns the position of key in an object, or -1.
func (n *JNode) Index(key string) int {
	for i, k := range n.Keys {
		if k == key {
			return i
		}
	}
	return -1
}

// Get returns the value of key in an object, or nil.
func (n *JNode) Get(key string) *JNode {
	if i := n.Index(key); i >= 0 {
		return n.Vals[i]
	}
	return nil
}

// Put sets key in an object. A new key goes to the end.
func (n *JNode) Put(key string, v *JNode) {
	if i := n.Index(key); i >= 0 {
		n.Vals[i] = v
		return
	}
	n.Keys = append(n.Keys, key)
	n.Vals = append(n.Vals, v)
}

// Remove takes key out of an object and reports whether it was there. The
// last key takes its place.
func (n *JNode) Remove(key string) bool {
	i := n.Index(key)
	if i < 0 {
		return false
	}
	last := len(n.Keys) - 1
	n.Keys[i], n.Vals[i] = n.Keys[last], n.Vals[last]
	n.Keys[last], n.Vals[last] = "", nil
	n.Keys, n.Vals = n.Keys[:last], n.Vals[:last]
	return true
}

// JObjectBuilder collects the members of an object. A repeated key replaces
// the value and keeps its place.
type JObjectBuilder struct {
	n  *JNode
	at map[string]int // where each key is, once there are many
}

const jsonBuilderScan = 16

func NewJObjectBuilder(size int) *JObjectBuilder {
	return &JObjectBuilder{n: &JNode{Kind: JObject, Keys: make([]string, 0, size), Vals: make([]*JNode, 0, size)}}
}

func (b *JObjectBuilder) Put(key string, v *JNode) {
	if b.at == nil {
		if len(b.n.Keys) < jsonBuilderScan {
			b.n.Put(key, v)
			return
		}
		b.at = make(map[string]int, 2*len(b.n.Keys))
		for i, k := range b.n.Keys {
			b.at[k] = i
		}
	}
	if i, ok := b.at[key]; ok {
		b.n.Vals[i] = v
		return
	}
	b.at[key] = len(b.n.Keys)
	b.n.Keys = append(b.n.Keys, key)
	b.n.Vals = append(b.n.Vals, v)
}

func (b *JObjectBuilder) Node() *JNode { return b.n }

// Clone returns a copy that shares nothing that can change.
func (n *JNode) Clone() *JNode {
	c := *n
	c.Arr, c.Vals = cloneJNodes(n.Arr), cloneJNodes(n.Vals)
	c.Keys = append([]string(nil), n.Keys...)
	return &c
}

func cloneJNodes(nodes []*JNode) []*JNode {
	if nodes == nil {
		return nil
	}
	out := make([]*JNode, len(nodes))
	for i, n := range nodes {
		out[i] = n.Clone()
	}
	return out
}

// Equal reports whether a and b are the same value. Numbers are the same when
// their values are, and the order of an object's members does not matter.
func (a *JNode) Equal(b *JNode) bool {
	if a.IsNumber() && b.IsNumber() {
		if a.Kind != JFloat && b.Kind != JFloat {
			return a.Kind == b.Kind && a.Int == b.Int && a.Uint == b.Uint
		}
		return a.Number() == b.Number()
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case JBool:
		return a.Bool == b.Bool
	case JString:
		return a.Str == b.Str
	case JArray:
		if len(a.Arr) != len(b.Arr) {
			return false
		}
		for i, v := range a.Arr {
			if !v.Equal(b.Arr[i]) {
				return false
			}
		}
	case JObject:
		if len(a.Keys) != len(b.Keys) {
			return false
		}
		for i, k := range a.Keys {
			// Mostly both have their members in the same order.
			var other *JNode
			if b.Keys[i] == k {
				other = b.Vals[i]
			} else if other = b.Get(k); other == nil {
				return false
			}
			if !a.Vals[i].Equal(other) {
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
		return text + int64(len(n.Str))
	case JArray:
		size := int64(list)
		for _, v := range n.Arr {
			size += v.MemorySize()
		}
		return size
	case JObject:
		size := int64(object)
		for i, k := range n.Keys {
			size += member + int64(len(k)) + n.Vals[i].MemorySize()
		}
		return size
	}
	return word
}

// heapSize is about what n takes here.
func (n *JNode) heapSize() int64 {
	const pointer, header = int64(unsafe.Sizeof(n)), int64(unsafe.Sizeof(""))
	size := int64(unsafe.Sizeof(*n)) + int64(len(n.Str)) + pointer*int64(cap(n.Arr)+cap(n.Vals)) + header*int64(cap(n.Keys))
	for _, v := range n.Arr {
		size += v.heapSize()
	}
	for i, k := range n.Keys {
		size += int64(len(k)) + n.Vals[i].heapSize()
	}
	return size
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
		return &JNode{Kind: JString, Str: strings.Clone(s)}, nil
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
		return p.word("null", JNode{Kind: JNull})
	case c == 't':
		return p.word("true", JNode{Kind: JBool, Bool: true})
	case c == 'f':
		return p.word("false", JNode{Kind: JBool})
	}
	return nil, p.fail("expected value", p.at+1)
}

func (p *jsonParser) word(word string, n JNode) (*JNode, error) {
	for i := range len(word) {
		if p.at == len(p.s) {
			return nil, p.ended("a value")
		}
		if p.s[p.at] != word[i] {
			return nil, p.fail("expected ident", p.at+1)
		}
		p.at++
	}
	return &n, nil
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
	n := &JNode{Kind: JArray, Arr: []*JNode{}}
	for {
		more, err := p.next(len(n.Arr) == 0, ']', "a list")
		if err != nil {
			return nil, err
		}
		if !more {
			return n, nil
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		n.Arr = append(n.Arr, v)
	}
}

func (p *jsonParser) object() (*JNode, error) {
	const inside = "an object"
	members := NewJObjectBuilder(0)
	for first := true; ; first = false {
		more, err := p.next(first, '}', inside)
		if err != nil {
			return nil, err
		}
		if !more {
			return members.Node(), nil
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
		members.Put(p.key(key), v)
	}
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
	whole := p.at
	nonzero, err := p.digits()
	if err != nil {
		return nil, err
	}
	if p.s[whole] == '0' && p.at > whole+1 {
		return nil, p.fail("invalid number", whole+2)
	}
	if peek() == '.' {
		p.at++
		more, err := p.digits()
		if err != nil {
			return nil, err
		}
		nonzero = nonzero || more
	}
	if peek()|0x20 == 'e' {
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
	n, ok := jsonNumber(p.s[start:p.at])
	if !ok {
		return nil, p.fail(outOfRange, p.at)
	}
	return n, nil
}

// jsonPow10 holds 1e0 to 1e308.
var jsonPow10 = func() (t [309]float64) {
	for i := range t {
		f, err := strconv.ParseFloat("1e"+strconv.Itoa(i), 64)
		if err != nil {
			panic(err)
		}
		t[i] = f
	}
	return t
}()

// jsonNumber reads a well-formed JSON number and reports whether it is in
// range. It gives the double that Redis gives, which is not always the
// nearest one: the leading digits that fit a uint64 are kept, the others
// only count for the scale, and the result is multiplied or divided by a
// power of ten.
func jsonNumber(text string) (*JNode, bool) {
	digits, neg := strings.CutPrefix(text, "-")
	var sig uint64
	scale := int64(0)
	full, frac, exponent := false, false, ""
scan:
	for i := 0; i < len(digits); i++ {
		switch c := digits[i]; c {
		case '.':
			frac, full = true, false
		case 'e', 'E':
			exponent = digits[i+1:]
			break scan
		default:
			const last = math.MaxUint64 / 10
			full = full || sig > last || sig == last && c-'0' > math.MaxUint64%10
			if !full {
				sig = sig*10 + uint64(c-'0')
			}
			if frac && !full {
				scale--
			} else if full && !frac {
				scale++
			}
		}
	}
	if !frac && exponent == "" && scale == 0 {
		switch {
		case !neg && sig > math.MaxInt64:
			return &JNode{Kind: JUint, Uint: sig}, true
		case !neg:
			return &JNode{Kind: JInt, Int: int64(sig)}, true
		case sig > 0 && sig <= 1<<63:
			return &JNode{Kind: JInt, Int: -int64(sig)}, true
		}
	}
	f := float64(sig)
	if exponent != "" && sig != 0 {
		// ParseInt stops at the nearest bound when the exponent is too
		// long, and either bound is far past what a double can hold.
		e, err := strconv.ParseInt(exponent, 10, 32)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, false
		}
		scale += e
	}
	for ; scale < -308 && f != 0; scale += 308 {
		f /= 1e308
	}
	switch {
	case f == 0:
	case scale > 308:
		return nil, false
	case scale >= 0:
		f *= jsonPow10[scale]
	default:
		f /= jsonPow10[-scale]
	}
	if math.IsInf(f, 0) {
		return nil, false
	}
	if neg {
		f = -f
	}
	return &JNode{Kind: JFloat, Float: f}, true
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
		return strconv.AppendBool(dst, n.Bool)
	case JInt:
		return strconv.AppendInt(dst, n.Int, 10)
	case JUint:
		return strconv.AppendUint(dst, n.Uint, 10)
	case JFloat:
		return appendJSONFloat(dst, n.Float)
	case JString:
		return AppendJSONString(dst, n.Str)
	case JArray:
		dst = append(dst, '[')
		for i, v := range n.Arr {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = f.append(f.line(dst, level+1), v, level+1)
		}
		if len(n.Arr) > 0 {
			dst = f.line(dst, level)
		}
		return append(dst, ']')
	case JObject:
		dst = append(dst, '{')
		for i, k := range n.Keys {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = AppendJSONString(f.line(dst, level+1), k)
			dst = append(dst, ':')
			dst = append(dst, f.Space...)
			dst = f.append(dst, n.Vals[i], level+1)
		}
		if len(n.Keys) > 0 {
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
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= ' ' && c != '"' && c != '\\' {
			continue
		}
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
	return &JNode{Kind: JFloat, Float: a}, nil
}

func (n *JNode) bigInt() *big.Int {
	if n.Kind == JUint {
		return new(big.Int).SetUint64(n.Uint)
	}
	return big.NewInt(n.Int)
}

func jsonIntOp(n, by *JNode, op JSONNumOpKind, unsigned bool) (*JNode, error) {
	r := n.bigInt()
	switch op {
	case JSONIncr:
		r.Add(r, by.bigInt())
	case JSONMult:
		r.Mul(r, by.bigInt())
	case JSONPowOp:
		if by.Kind != JInt || by.Int < 0 || by.Int > math.MaxUint32 {
			return nil, ErrJSONIntOverflow
		}
		exponent := by.Int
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
		return &JNode{Kind: JInt, Int: r.Int64()}, nil
	case unsigned && r.IsUint64():
		return &JNode{Kind: JUint, Uint: r.Uint64()}, nil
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
		return n.Int>>(t.bits-1) == n.Int>>63
	}
	return n.Int >= 0 && (t.bits == 64 || n.Int>>t.bits == 0)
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
