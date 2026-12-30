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
	"sync"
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
		return a.equalArr(b)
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
		if n.form != jsonNodes {
			return list + word*int64(n.Len())
		}
		size := int64(list)
		for _, v := range n.nodes() {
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
	p := jsonParsers.Get().(*jsonParser)
	p.s, p.at, p.depth, p.tooDeep = s, 0, 0, tooDeep
	if err := p.value(); err != nil {
		return nil, err
	}
	if p.space() {
		return nil, p.fail("trailing characters", p.at+1)
	}
	n := p.pop()
	p.release()
	return n, nil
}

// jsonParsers has parsers that read a text to its end, for the room in their
// stacks and the shapes of the objects they met.
var jsonParsers = sync.Pool{New: func() any { return new(jsonParser) }}

// Of a parser in jsonParsers, the most nodes its stacks have room for and the
// most levels it knows shapes of.
const (
	jsonParserKept  = 1 << 10
	jsonShapeLevels = 16
)

// release puts the parser in jsonParsers. Its stacks are empty, and what was
// taken off them is cleared, so that it holds on to nothing of the document.
func (p *jsonParser) release() {
	if cap(p.nodes) > jsonParserKept || cap(p.names) > jsonParserKept || cap(p.leaves) > jsonParserKept {
		return
	}
	p.s, p.keys = "", nil
	p.numbers.reset()
	if len(p.shapes) > jsonShapeLevels {
		clear(p.shapes[jsonShapeLevels:])
		p.shapes = p.shapes[:jsonShapeLevels]
	}
	for i := range p.shapes {
		if !p.shapes[i].small {
			p.shapes[i] = jsonShape{}
		}
	}
	jsonParsers.Put(p)
}

// jsonParser reads the JSON text s from at on.
type jsonParser struct {
	s       string
	at      int
	depth   int
	tooDeep int
	keys    map[string]string // the object keys read, to keep each once
	// nodes and names are the elements and keys of the arrays and objects
	// that are being read, the innermost last. A node is nil for a value that
	// is no array or object: those are in leaves, their text still in s.
	nodes   []*JNode
	names   []string
	leaves  []JNode
	numbers jsonNumbers
	// shapes has, for each depth, the keys of the last object read there. The
	// objects of an array mostly have the same ones, and share the list.
	shapes []jsonShape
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
	return p.at < len(p.s) && p.s[p.at] > ' ' || p.skip()
}

func (p *jsonParser) skip() bool {
	for ; p.at < len(p.s); p.at++ {
		switch p.s[p.at] {
		case ' ', '\t', '\n', '\r':
		default:
			return true
		}
	}
	return false
}

func (p *jsonParser) push(leaf JNode) {
	p.nodes, p.leaves = append(p.nodes, nil), append(p.leaves, leaf)
}

// pop takes back the value read last.
func (p *jsonParser) pop() *JNode {
	last := len(p.nodes) - 1
	n := p.nodes[last]
	p.nodes[last], p.nodes = nil, p.nodes[:last]
	if n == nil {
		last = len(p.leaves) - 1
		n = p.leaves[last].keep()
		p.leaves[last], p.leaves = JNode{}, p.leaves[:last]
	}
	return n
}

// keep returns a node of its own for a leaf.
func (n JNode) keep() *JNode {
	if n.Kind == JString {
		return newJText(n.Str())
	}
	return &n
}

// replace puts n in the place of a value read before.
func (p *jsonParser) replace(place int, n *JNode) {
	if p.nodes[place] == nil {
		leaf := len(p.leaves)
		for _, v := range p.nodes[place:] {
			if v == nil {
				leaf--
			}
		}
		p.leaves = slices.Delete(p.leaves, leaf, leaf+1)
	}
	p.nodes[place] = n
}

// value reads a value and puts it at the end of nodes.
func (p *jsonParser) value() error {
	if !p.space() {
		return p.ended("a value")
	}
	switch c := p.s[p.at]; {
	case c == '"':
		s, err := p.text()
		if err != nil {
			return err
		}
		p.push(jsonTextOf(s))
		return nil
	case c == '[' || c == '{':
		p.depth++
		if p.depth >= p.tooDeep {
			return p.fail("recursion limit exceeded", p.at+1)
		}
		p.at++
		read := p.array
		if c == '{' {
			read = p.object
		}
		n, err := read()
		p.depth--
		p.nodes = append(p.nodes, n)
		return err
	case jsonNumberStart(c):
		n, err := p.number()
		p.push(n)
		return err
	case c == 'n':
		return p.word("null", JNode{Kind: JNull})
	case c == 't':
		return p.word("true", JNode{Kind: JBool, yes: true})
	case c == 'f':
		return p.word("false", JNode{Kind: JBool})
	}
	return p.fail("expected value", p.at+1)
}

func jsonNumberStart(c byte) bool { return c-'0' <= 9 || c == '-' }

func (p *jsonParser) word(word string, leaf JNode) error {
	for i := range len(word) {
		if p.at == len(p.s) {
			return p.ended("a value")
		}
		if p.s[p.at] != word[i] {
			return p.fail("expected ident", p.at+1)
		}
		p.at++
	}
	p.push(leaf)
	return nil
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

const insideJSONArray = "a list"

func (p *jsonParser) array() (*JNode, error) {
	from := len(p.nodes)
	more, err := p.next(true, ']', insideJSONArray)
	if more && jsonNumberStart(p.s[p.at]) {
		var n *JNode
		if n, more, err = p.numberArray(); n != nil {
			return n, nil
		}
	}
	for more && err == nil {
		if err = p.value(); err == nil {
			more, err = p.next(false, ']', insideJSONArray)
		}
	}
	if err != nil {
		return nil, err
	}
	return NewJArray(p.takeNodes(from)), nil
}

// numberArray reads an array from its first element, a number, on. When not
// all are numbers of one kind it returns no array: those it read are in nodes
// then, and more is whether others follow.
func (p *jsonParser) numberArray() (n *JNode, more bool, err error) {
	l := &p.numbers
	l.reset()
	for {
		v, err := p.number()
		if err != nil {
			return nil, false, err
		}
		alike := l.add(v.Kind, v.bits, p.commas)
		if more, err = p.next(false, ']', insideJSONArray); err != nil {
			return nil, false, err
		}
		if alike && !more {
			return l.array(), false, nil
		}
		if !alike || !jsonNumberStart(p.s[p.at]) {
			l.each(func(kind JKind, bits uint64) { p.push(JNode{Kind: kind, bits: bits}) })
			if !alike {
				p.push(v)
			}
			return nil, more, nil
		}
	}
}

// commas is how many more elements an array of numbers has.
func (p *jsonParser) commas() int {
	rest := p.s[p.at:]
	if end := strings.IndexByte(rest, ']'); end >= 0 {
		rest = rest[:end]
	}
	return strings.Count(rest, ",")
}

const (
	// jsonLeavesTogether leaves of one array or object are allocated together
	// at most, which bounds what one that stays keeps of others that were
	// taken out. So does jsonShortText, the longest text of theirs that is.
	jsonLeavesTogether = 16
	jsonShortText      = 40
)

// takeNodes returns the nodes read since there were from of them.
func (p *jsonParser) takeNodes(from int) []*JNode {
	nodes := append(make([]*JNode, 0, len(p.nodes)-from), p.nodes[from:]...)
	clear(p.nodes[from:])
	p.nodes = p.nodes[:from]
	count := 0
	for _, n := range nodes {
		if n == nil {
			count++
		}
	}
	if count == 0 {
		return nodes
	}
	rest := len(p.leaves) - count
	leaves := p.leaves[rest:]
	p.leaves = p.leaves[:rest]
	at := 0
	for len(leaves) > 1 {
		together := min(len(leaves), jsonLeavesTogether)
		at = keepTogether(nodes, at, leaves[:together])
		leaves = leaves[together:]
	}
	if len(leaves) == 1 {
		nodes[at+slices.Index(nodes[at:], nil)] = leaves[0].keep()
	}
	clear(p.leaves[rest : rest+count])
	return nodes
}

// keepTogether puts nodes for leaves in the first places from at on that have
// none, and returns the place after them.
func keepTogether(nodes []*JNode, at int, leaves []JNode) int {
	short, length := 0, 0
	for i := range leaves {
		if l := &leaves[i]; l.Kind != JString {
			short++
		} else if l.bits <= jsonShortText {
			short++
			length += int(l.bits)
		}
	}
	kept, text := make([]JNode, short), make([]byte, length)
	for _, l := range leaves {
		for nodes[at] != nil {
			at++
		}
		if l.Kind == JString && l.bits > jsonShortText {
			nodes[at] = l.keep()
			continue
		}
		if l.Kind == JString {
			size := copy(text, l.Str())
			if l.at = nil; size > 0 {
				l.at = unsafe.Pointer(unsafe.SliceData(text))
			}
			text = text[size:]
		}
		kept[0] = l
		nodes[at] = &kept[0]
		kept = kept[1:]
	}
	return at
}

func (p *jsonParser) object() (*JNode, error) {
	const inside = "an object"
	for len(p.shapes) <= p.depth {
		p.shapes = append(p.shapes, jsonShape{})
	}
	shape, plain, same := p.shapes[p.depth].keys, p.shapes[p.depth].plain, true // same as the shape so far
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
		n := len(p.nodes) - firstNode
		var key string
		if same && plain && n < len(shape) && p.follows(shape[n]) {
			key = shape[n]
			p.at += len(key) + 2
		} else if key, err = p.text(); err != nil {
			return nil, err
		}
		if !p.space() {
			return nil, p.ended(inside)
		}
		if p.s[p.at] != ':' {
			return nil, p.fail("expected `:`", p.at+1)
		}
		p.at++
		if err := p.value(); err != nil {
			return nil, err
		}
		if same && n < len(shape) && shape[n] == key {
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
			p.replace(firstNode+place, p.pop())
			continue
		}
		if at != nil {
			at[key] = n
		}
		p.names = append(p.names, key)
	}
	vals := p.takeNodes(firstNode)
	if same {
		n := NewJObject(shape[:len(vals):len(vals)], vals)
		n.sharedKeys = len(vals) > 0
		return n, nil
	}
	kept, shared := p.shape(p.names[firstName:])
	clear(p.names[firstName:])
	p.names = p.names[:firstName]
	p.shapes[p.depth] = kept
	n := NewJObject(kept.keys, vals)
	n.sharedKeys = shared
	return n, nil
}

// follows reports whether key, a plain one, comes next in quotes.
func (p *jsonParser) follows(key string) bool {
	end := p.at + 1 + len(key)
	return end < len(p.s) && p.s[end] == '"' && p.s[p.at+1:end] == key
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
	b := unsafe.Slice(unsafe.StringData(s), len(s))
	// Most strings are short.
	for range 2 {
		if at+8 > len(b) {
			break
		}
		if found := jsonMarks(binary.LittleEndian.Uint64(b[at:])); found != 0 {
			return at + bits.TrailingZeros64(found)>>3
		}
		at += 8
	}
	for ; at+32 <= len(b); at += 32 {
		p := b[at : at+32]
		if jsonMarks(binary.LittleEndian.Uint64(p))|jsonMarks(binary.LittleEndian.Uint64(p[8:]))|
			jsonMarks(binary.LittleEndian.Uint64(p[16:]))|jsonMarks(binary.LittleEndian.Uint64(p[24:])) != 0 {
			break
		}
	}
	for ; at+8 <= len(b); at += 8 {
		if found := jsonMarks(binary.LittleEndian.Uint64(b[at:])); found != 0 {
			return at + bits.TrailingZeros64(found)>>3
		}
	}
	if at < len(b) && len(b) >= 8 && jsonMarks(binary.LittleEndian.Uint64(b[len(b)-8:])) == 0 {
		return len(b)
	}
	for ; at < len(s); at++ {
		if c := s[at]; c < ' ' || c == '"' || c == '\\' {
			break
		}
	}
	return at
}

// jsonMarks has the high bit of each byte of w that means something set, and
// maybe of some above one.
func jsonMarks(w uint64) uint64 {
	quote, slash := w^('"'*everyByte), w^('\\'*everyByte)
	return ((w-' '*everyByte)&^w | (quote-everyByte)&^quote | (slash-everyByte)&^slash) & highBits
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

// digits goes past one digit or more, which it puts behind those of value, and
// returns how many there were.
func (p *jsonParser) digits(value uint64) (uint64, int, error) {
	at := p.at
	b := unsafe.Slice(unsafe.StringData(p.s), len(p.s))
	for ; at+8 <= len(b); at += 8 {
		w := binary.LittleEndian.Uint64(b[at:])
		if !eightDigits(w) {
			break
		}
		value = value*1e8 + eightDigitsValue(w)
	}
	for ; at < len(b) && b[at]-'0' <= 9; at++ {
		value = value*10 + uint64(b[at]-'0')
	}
	count := at - p.at
	if count == 0 {
		if at == len(p.s) {
			return 0, 0, p.ended("a value")
		}
		return 0, 0, p.fail("invalid number", at+1)
	}
	p.at = at
	return value, count, nil
}

// eightDigits reports whether the bytes of w all are digits: their upper half
// is 3, and still is when 6 is added.
func eightDigits(w uint64) bool {
	const upper = 0xF0 * everyByte
	return w&upper == '0'*everyByte && (w+6*everyByte)&upper == '0'*everyByte
}

// eightDigitsValue is the number that eight digits make, the first in the
// lowest byte. Neighbours are joined to pairs, those to fours and those to
// eight.
func eightDigitsValue(w uint64) uint64 {
	w -= '0' * everyByte
	w = (w*10 + w>>8) & 0x00FF00FF00FF00FF
	w = (w*100 + w>>16) & 0x0000FFFF0000FFFF
	return (w*10000 + w>>32) & 0xFFFFFFFF
}

// peek is the next byte, or 0 at the end.
func (p *jsonParser) peek() byte {
	if p.at < len(p.s) {
		return p.s[p.at]
	}
	return 0
}

// jsonExactDigits is how many digits always fit in 64 bits.
const jsonExactDigits = 19

// number reads a number. One with a fraction or an exponent, or too large for
// 64 bits, is the double nearest to it, so what FormatJSONFloat prints reads
// back as the same double.
func (p *jsonParser) number() (JNode, error) {
	const outOfRange = "number out of range"
	start := p.at
	negative := p.s[start] == '-'
	if negative {
		p.at++
	}
	whole := p.at
	value, count, err := p.digits(0)
	if err != nil {
		return JNode{}, err
	}
	if count > 1 && p.s[whole] == '0' {
		return JNode{}, p.fail("invalid number", whole+2)
	}
	next := p.peek()
	if next != '.' && next|0x20 != 'e' {
		switch {
		case value == 0 && negative && count == 1:
			return JNode{Kind: JFloat, bits: math.Float64bits(math.Copysign(0, -1))}, nil
		case count < jsonExactDigits:
			if negative {
				value = -value
			}
			return JNode{Kind: JInt, bits: value}, nil
		}
		n := jsonLongInteger(p.s[start:p.at])
		if n.Kind == JNull {
			return JNode{}, p.fail(outOfRange, p.at)
		}
		return n, nil
	}
	exponent := 0
	if next == '.' {
		p.at++
		var places int
		if value, places, err = p.digits(value); err != nil {
			return JNode{}, err
		}
		count += places
		exponent = -places
		next = p.peek()
	}
	if next|0x20 == 'e' {
		mantissa := p.at
		p.at++
		sign := p.peek()
		if sign == '+' || sign == '-' {
			p.at++
		}
		from := p.at
		if _, _, err := p.digits(0); err != nil {
			return JNode{}, err
		}
		power := int64(0)
		for i := from; i < p.at && power <= math.MaxInt32; i++ {
			power = power*10 + int64(p.s[i]-'0')
			// It fails at the digit that is too much for 32 bits.
			if power > math.MaxInt32 && sign != '-' && strings.ContainsAny(p.s[whole:mantissa], "123456789") {
				return JNode{}, p.fail(outOfRange, i+1)
			}
		}
		if sign == '-' {
			power = -power
		}
		exponent = int(min(max(int64(exponent)+power, -1<<20), 1<<20))
	}
	if count <= jsonExactDigits {
		if f, ok := nearestDouble(value, exponent); ok {
			if negative {
				f = -f
			}
			return JNode{Kind: JFloat, bits: math.Float64bits(f)}, nil
		}
	}
	f, err := strconv.ParseFloat(p.s[start:p.at], 64)
	if err != nil {
		return JNode{}, p.fail(outOfRange, p.at)
	}
	return JNode{Kind: JFloat, bits: math.Float64bits(f)}, nil
}

// nearestDouble returns the double nearest to value times ten to the power of
// exponent, or false when that takes more than one division.
func nearestDouble(value uint64, exponent int) (float64, bool) {
	switch {
	case exponent < -22 || exponent > 22:
		return 0, false
	case value <= 1<<53:
		// Both are doubles, so that one operation rounds once.
		if exponent < 0 {
			return float64(value) / doublePowers[-exponent], true
		}
		return float64(value) * doublePowers[exponent], true
	case exponent >= 0:
		return 0, false
	}
	// The quotient of value and five to the power, both moved up to the top
	// of a word, has 63 bits at least. With what is left over noted in the
	// lowest, making it a double rounds it as the exact quotient would be, and
	// a power of two does not round.
	divisor := fivePowers[-exponent]
	up, upDivisor := bits.LeadingZeros64(value), bits.LeadingZeros64(divisor)
	value <<= up
	quotient, left := bits.Div64(value>>1, value<<63, divisor<<upDivisor)
	if left != 0 {
		quotient |= 1
	}
	return float64(quotient) * math.Float64frombits(uint64(1023-63-up+upDivisor+exponent)<<52), true
}

var fivePowers = func() (p [23]uint64) {
	p[0] = 1
	for i := 1; i < len(p); i++ {
		p[i] = p[i-1] * 5
	}
	return p
}()

var doublePowers = [...]float64{
	1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11,
	1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19, 1e20, 1e21, 1e22,
}

// jsonLongInteger is the number of digits that may be too many for 64 bits,
// null when not even a double holds it.
func jsonLongInteger(text string) JNode {
	if text[0] != '-' {
		if u, err := strconv.ParseUint(text, 10, 64); err == nil {
			if u > math.MaxInt64 {
				return JNode{Kind: JUint, bits: u}
			}
			return JNode{Kind: JInt, bits: u}
		}
	} else if i, err := strconv.ParseInt(text, 10, 64); err == nil {
		return JNode{Kind: JInt, bits: uint64(i)}
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return JNode{}
	}
	return JNode{Kind: JFloat, bits: math.Float64bits(f)}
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
func AppendJSON(dst []byte, n *JNode) []byte {
	switch n.Kind {
	case JInt:
		return appendInt(dst, n.Int())
	case JString:
		return AppendJSONString(dst, n.Str())
	case JArray:
		if n.form != jsonNodes {
			return n.appendNumbers(dst)
		}
		dst = append(dst, '[')
		for i, v := range n.nodes() {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = AppendJSON(dst, v)
		}
		return append(dst, ']')
	case JObject:
		dst = append(dst, '{')
		vals := n.Vals()
		for i, k := range n.Keys() {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(AppendJSONString(dst, k), ':')
			dst = AppendJSON(dst, vals[i])
		}
		return append(dst, '}')
	}
	return appendJSONScalar(dst, n)
}

// appendNumbers is AppendJSON for an array of numbers.
func (n *JNode) appendNumbers(dst []byte) []byte {
	dst = append(dst, '[')
	for i := range n.Len() {
		if i > 0 {
			dst = append(dst, ',')
		}
		if v := n.form.load(n.at, i); n.form == jsonFloat64 {
			dst = appendJSONFloat(dst, math.Float64frombits(v))
		} else {
			dst = appendInt(dst, int64(v))
		}
	}
	return append(dst, ']')
}

func appendJSONScalar(dst []byte, n *JNode) []byte {
	switch n.Kind {
	case JBool:
		return strconv.AppendBool(dst, n.Bool())
	case JInt:
		return appendInt(dst, n.Int())
	case JUint:
		return strconv.AppendUint(dst, n.Uint(), 10)
	case JFloat:
		return appendJSONFloat(dst, n.Float())
	case JString:
		return AppendJSONString(dst, n.Str())
	}
	return append(dst, "null"...)
}

const digitPairs = "00010203040506070809101112131415161718192021222324" +
	"25262728293031323334353637383940414243444546474849" +
	"50515253545556575859606162636465666768697071727374" +
	"75767778798081828384858687888990919293949596979899"

// appendInt appends the decimal text of i. It writes the digits where they
// belong, which strconv.AppendInt copies there.
func appendInt(dst []byte, i int64) []byte {
	u := uint64(i)
	if i < 0 {
		dst = append(dst, '-')
		u = -u
	}
	if u < 10 {
		return append(dst, byte('0'+u))
	}
	// 1233/4096 is a little more than the decimal logarithm of 2.
	count := bits.Len64(u) * 1233 >> 12
	if u >= tenPowers[count] {
		count++
	}
	at := len(dst) + count
	dst = slices.Grow(dst, count)[:at]
	for u >= 100 {
		pair := u % 100 * 2
		u /= 100
		at -= 2
		dst[at], dst[at+1] = digitPairs[pair], digitPairs[pair+1]
	}
	if u >= 10 {
		dst[at-2], dst[at-1] = digitPairs[u*2], digitPairs[u*2+1]
	} else {
		dst[at-1] = byte('0' + u)
	}
	return dst
}

var tenPowers = func() (p [20]uint64) {
	p[0] = 1
	for i := 1; i < len(p); i++ {
		p[i] = p[i-1] * 10
	}
	return p
}()

// AppendJSONFormatted appends the text of n to dst laid out as f says.
func AppendJSONFormatted(dst []byte, n *JNode, f *JSONFormat) []byte {
	if f == nil || *f == (JSONFormat{}) {
		return AppendJSON(dst, n)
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
	case JArray:
		dst = append(dst, '[')
		var tmp JNode
		for i := range n.Len() {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = f.append(f.line(dst, level+1), n.elem(i, &tmp), level+1)
		}
		if n.Len() > 0 {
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
	return appendJSONScalar(dst, n)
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
func JSONIntArray(arr *JNode) bool {
	if arr.form != jsonNodes {
		return arr.form != jsonFloat64
	}
	var t jsonIntType
	for i, n := range arr.nodes() {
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
	return arr.Len() > 0
}
