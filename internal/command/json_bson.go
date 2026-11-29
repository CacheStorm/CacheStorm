package command

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// This file reads JSON.SET ... FORMAT BSON input the way RedisJSON does:
// the bson crate (2.15) deserializes the whole document into a bson
// Document, the first element's value becomes relaxed extended JSON, and
// that JSON is stored. bson's deserializer reads a (sub)document holding
// one of the extended JSON keys ($oid, $date, $numberLong, ...) as the
// value it describes, so those are handled here too, with bson's errors.

// bsonFirstValueJSON returns the first value of BSON document b as JSON
// text (null for an empty document).
func bsonFirstValueJSON(b []byte) ([]byte, error) {
	out, err := bsonFirstValue(b)
	if err != nil {
		return nil, errors.New(moduleErrorText(err.Error()))
	}
	return out, nil
}

// moduleErrorText is an error as redis-module-rs replies it: each
// character cut down to its low byte, and NUL, CR and LF as spaces.
func moduleErrorText(s string) string {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch c := byte(r); c {
		case 0, '\r', '\n':
			out = append(out, ' ')
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

func bsonFirstValue(b []byte) ([]byte, error) {
	if len(b) < 4 {
		return nil, errors.New("failed to fill whole buffer")
	}
	length := int32(binary.LittleEndian.Uint32(b))
	if length < 5 {
		return nil, errors.New("document size too small")
	}
	// bson reads at most length bytes and ignores what follows.
	if int64(len(b)) > int64(length) {
		b = b[:length]
	}
	if len(b) < 5 {
		return nil, bsonMalformed("document too short")
	}
	if len(b) != int(length) {
		return nil, bsonMalformed("document length incorrect")
	}
	if b[len(b)-1] != 0 {
		return nil, bsonMalformed("document not null-terminated")
	}
	d := bsonDecoder{}
	top, err := d.visitMap(&bsonIter{b: b, off: 4})
	if err != nil {
		return nil, err
	}
	if top.kind != bsonDocument {
		return nil, bsonNotDocument(top)
	}
	if len(top.vals) == 0 {
		return []byte("null"), nil
	}
	return top.vals[0].appendJSON(nil), nil
}

// ---- errors ----

type bsonError struct{ msg string }

func (e *bsonError) Error() string { return e.msg }

func bsonErr(format string, args ...any) error {
	return &bsonError{fmt.Sprintf(format, args...)}
}

// bsonMalformed is bson's raw::Error for a malformed value that has no key.
func bsonMalformed(msg string) error {
	return &bsonError{"malformed value: " + rustDebugString(msg)}
}

// bsonMalformedAt is that error found at a key.
func bsonMalformedAt(key, msg string) error {
	return &bsonError{"error at key \"" + key + "\": malformed value: " + rustDebugString(msg)}
}

// bsonKeyed is a raw error that still needs the element's key (or none).
type bsonKeyed struct {
	msg  string
	utf8 bool // a UTF-8 error rather than a malformed value
}

func (e *bsonKeyed) Error() string { return e.msg }

func withBSONKey(err error, key string) error {
	var k *bsonKeyed
	if errors.As(err, &k) {
		if k.utf8 {
			return bsonErr("error at key \"%s\": utf-8 encoding error: %s", key, k.msg)
		}
		return bsonMalformedAt(key, k.msg)
	}
	return err
}

func unkeyed(err error) error {
	var k *bsonKeyed
	if errors.As(err, &k) {
		if k.utf8 {
			return bsonErr("utf-8 encoding error: %s", k.msg)
		}
		return bsonMalformed(k.msg)
	}
	return err
}

// rustDebugString quotes s as Rust's {:?} does for a str.
func rustDebugString(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case 0:
			sb.WriteString(`\0`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&sb, `\u{%x}`, r)
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// rustUTF8Error is the text of Rust's Utf8Error for invalid s.
func rustUTF8Error(s []byte) string {
	i := 0
	for i < len(s) {
		r, n := utf8.DecodeRune(s[i:])
		if r == utf8.RuneError && n <= 1 {
			if !utf8.FullRune(s[i:]) {
				return fmt.Sprintf("incomplete utf-8 byte sequence from index %d", i)
			}
			return fmt.Sprintf("invalid utf-8 sequence of 1 bytes from index %d", i)
		}
		i += n
	}
	return "invalid utf-8"
}

// ---- raw iteration (bson's RawIter) ----

type bsonIter struct {
	b    []byte
	off  int
	done bool
}

// bsonElem is one raw element: its key, type tag and value bytes (b is the
// whole enclosing document, v starts at offset start).
type bsonElem struct {
	key   string
	tag   byte
	b     []byte
	start int
	v     []byte
}

func (it *bsonIter) next() (*bsonElem, error) {
	b := it.b
	if it.done {
		return nil, nil
	}
	if it.off == len(b)-1 {
		if b[it.off] == 0 {
			it.done = true
			return nil, nil
		}
		it.done = true
		return nil, bsonMalformed("document not null terminated")
	}
	if it.off >= len(b) {
		it.done = true
		return nil, bsonMalformed("iteration overflowed document")
	}
	key, err := bsonCString(b, it.off+1)
	if err != nil {
		it.done = true
		return nil, unkeyed(err)
	}
	tag := b[it.off]
	start := it.off + 1 + len(key) + 1
	size, err := bsonElementSize(b, tag, start)
	if err != nil {
		it.done = true
		return nil, withBSONKey(err, key)
	}
	it.off = start + size
	return &bsonElem{key: key, tag: tag, b: b, start: start, v: b[start : start+size]}, nil
}

// bsonCheckedCString reads a null-terminated string already checked.
func bsonCheckedCString(b []byte, at int) string {
	for i := at; i < len(b); i++ {
		if b[i] == 0 {
			return string(b[at:i])
		}
	}
	return string(b[at:])
}

func bsonCString(b []byte, at int) (string, error) {
	if at > len(b) {
		at = len(b)
	}
	i := -1
	for j, c := range b[at:] {
		if c == 0 {
			i = j
			break
		}
	}
	if i < 0 {
		return "", &bsonKeyed{msg: "expected null terminator"}
	}
	s := b[at : at+i]
	if !utf8.Valid(s) {
		return "", &bsonKeyed{msg: rustUTF8Error(s), utf8: true}
	}
	return string(s), nil
}

// bsonElementSize is the byte length of the value of an element of type tag
// starting at start, checked against what is left of the document.
func bsonElementSize(b []byte, tag byte, start int) (int, error) {
	var size uint64
	switch tag {
	case 0x08:
		size = 1
	case 0x10:
		size = 4
	case 0x01, 0x09, 0x11, 0x12:
		size = 8
	case 0x07:
		size = 12
	case 0x13:
		size = 16
	case 0x06, 0x0A, 0x7F, 0xFF:
		size = 0
	case 0x02, 0x0D, 0x0E, 0x0C:
		n, err := bsonStringLen(b[start:])
		if err != nil {
			return 0, err
		}
		size = n
		if tag == 0x0C {
			size += 12
		}
	case 0x03, 0x04:
		if err := bsonEnough(b, start, 5); err != nil {
			return 0, err
		}
		// bson reads the length as a usize: a negative one wraps around.
		n := uint64(int64(int32(binary.LittleEndian.Uint32(b[start:]))))
		if n < 5 {
			return 0, &bsonKeyed{msg: fmt.Sprintf("document too small: %d bytes", n)}
		}
		if err := bsonEnough(b, start, n); err != nil {
			return 0, err
		}
		if b[start+int(n)-1] != 0 {
			return 0, &bsonKeyed{msg: "not null terminated"}
		}
		size = n
	case 0x05, 0x0F:
		if len(b)-start < 4 {
			return 0, &bsonKeyed{msg: fmt.Sprintf("expected 4 bytes to read i32, instead got %d", len(b)-start)}
		}
		n := int32(binary.LittleEndian.Uint32(b[start:]))
		if n < 0 {
			return 0, &bsonKeyed{msg: "lengths can't be negative"}
		}
		size = uint64(n)
		if tag == 0x05 {
			size += 5
		}
	case 0x0B:
		p, err := bsonCString(b, start)
		if err != nil {
			return 0, err
		}
		o, err := bsonCString(b, start+len(p)+1)
		if err != nil {
			return 0, err
		}
		size = uint64(len(p) + 1 + len(o) + 1)
	default:
		return 0, &bsonKeyed{msg: fmt.Sprintf("invalid tag: %d", tag)}
	}
	if err := bsonEnough(b, start, size); err != nil {
		return 0, err
	}
	return int(size), nil
}

func bsonEnough(b []byte, start int, n uint64) error {
	if n > math.MaxUint64-uint64(start) {
		return &bsonKeyed{msg: "attempted to add with overflow"}
	}
	if uint64(start)+n > uint64(len(b)) {
		return &bsonKeyed{msg: fmt.Sprintf("length exceeds remaining length of buffer: %d vs %d", n, len(b)-start)}
	}
	return nil
}

// bsonStringLen checks a length-prefixed, null-terminated string at the
// start of buf and returns its full length.
func bsonStringLen(buf []byte) (uint64, error) {
	if len(buf) < 4 {
		return 0, &bsonKeyed{msg: fmt.Sprintf("expected buffer with string to contain at least 4 bytes, but it only has %d", len(buf))}
	}
	n := int32(binary.LittleEndian.Uint32(buf))
	if n < 0 {
		return 0, &bsonKeyed{msg: "out of range integral type conversion attempted"}
	}
	end := uint64(n) + 4
	if end < 5 {
		return 0, &bsonKeyed{msg: fmt.Sprintf("BSON length encoded string needs to be at least 5 bytes, instead got %d", end)}
	}
	if uint64(len(buf)) < end {
		return 0, &bsonKeyed{msg: fmt.Sprintf("expected buffer to contain at least %d bytes, but it only has %d", end, len(buf))}
	}
	if buf[end-1] != 0 {
		return 0, &bsonKeyed{msg: "expected string to be null-terminated"}
	}
	return end, nil
}

// bsonStr reads a checked length-prefixed string's text.
func bsonStr(v []byte) (string, error) {
	s := v[4 : len(v)-1]
	if !utf8.Valid(s) {
		return "", bsonErr("utf-8 encoding error: %s", rustUTF8Error(s))
	}
	return string(s), nil
}

// ---- values ----

type bsonKind uint8

const (
	bsonDouble bsonKind = iota
	bsonString
	bsonDocument
	bsonArrayKind
	bsonBinary
	bsonUndefined
	bsonObjectID
	bsonBool
	bsonDateTime
	bsonNull
	bsonRegex
	bsonDBPointer
	bsonCode
	bsonSymbol
	bsonCodeWithScope
	bsonInt32
	bsonTimestamp
	bsonInt64
	bsonDecimal
	bsonMinKey
	bsonMaxKey
)

// bsonVal is a decoded bson::Bson.
type bsonVal struct {
	kind   bsonKind
	f      float64
	i      int64
	s      string // string, symbol, code, regex pattern, namespace, decimal text
	s2     string // regex options
	raw    []byte // binary data, object id
	sub    byte   // binary subtype
	t, inc uint32
	keys   []string
	vals   []*bsonVal
}

type bsonDecoder struct{ depth int }

// bsonMaxDepth stops a hostile document from recursing without bound.
const bsonMaxDepth = 512

// value decodes one element the way bson's Bson deserializer does.
func (d *bsonDecoder) value(e *bsonElem) (*bsonVal, error) {
	v := e.v
	switch e.tag {
	case 0x01:
		return &bsonVal{kind: bsonDouble, f: math.Float64frombits(binary.LittleEndian.Uint64(v))}, nil
	case 0x02, 0x0D, 0x0E:
		s, err := bsonStr(v)
		if err != nil {
			return nil, err
		}
		kind := bsonString
		switch e.tag {
		case 0x0D:
			kind = bsonCode
		case 0x0E:
			kind = bsonSymbol
		}
		return &bsonVal{kind: kind, s: s}, nil
	case 0x03:
		return d.visitMap(&bsonIter{b: v, off: 4})
	case 0x04:
		return d.array(v)
	case 0x05:
		sub := v[4]
		data := v[5:]
		if sub == 0x02 {
			if len(data) < 4 {
				return nil, bsonMalformedAt(e.key, "old binary subtype has no inner declared length")
			}
			if uint64(binary.LittleEndian.Uint32(data))+4 != uint64(len(data)) {
				return nil, bsonMalformedAt(e.key, "old binary subtype has wrong inner declared length")
			}
			data = data[4:]
		}
		return &bsonVal{kind: bsonBinary, sub: sub, raw: data}, nil
	case 0x06:
		return &bsonVal{kind: bsonUndefined}, nil
	case 0x07:
		return &bsonVal{kind: bsonObjectID, raw: v}, nil
	case 0x08:
		if v[0] > 1 {
			return nil, bsonMalformedAt(e.key, "malformed value: "+rustDebugString(fmt.Sprintf("boolean must be stored as 0 or 1, got %d", v[0])))
		}
		return &bsonVal{kind: bsonBool, i: int64(v[0])}, nil
	case 0x09:
		return &bsonVal{kind: bsonDateTime, i: int64(binary.LittleEndian.Uint64(v))}, nil
	case 0x0A:
		return &bsonVal{kind: bsonNull}, nil
	case 0x0B:
		// Both strings were checked when the element was read.
		p := bsonCheckedCString(e.b, e.start)
		return bsonRegexVal(p, bsonCheckedCString(e.b, e.start+len(p)+1)), nil
	case 0x0C:
		ns, err := bsonStr(v[:len(v)-12])
		if err != nil {
			return nil, err
		}
		return &bsonVal{kind: bsonDBPointer, s: ns, raw: v[len(v)-12:]}, nil
	case 0x0F:
		return d.codeWithScope(e)
	case 0x10:
		return &bsonVal{kind: bsonInt32, i: int64(int32(binary.LittleEndian.Uint32(v)))}, nil
	case 0x11:
		return &bsonVal{kind: bsonTimestamp, inc: binary.LittleEndian.Uint32(v), t: binary.LittleEndian.Uint32(v[4:])}, nil
	case 0x12:
		return &bsonVal{kind: bsonInt64, i: int64(binary.LittleEndian.Uint64(v))}, nil
	case 0x13:
		return &bsonVal{kind: bsonDecimal, s: bsonDecimal128(v)}, nil
	case 0x7F:
		return &bsonVal{kind: bsonMaxKey}, nil
	default: // 0xFF
		return &bsonVal{kind: bsonMinKey}, nil
	}
}

func bsonRegexVal(pattern, options string) *bsonVal {
	opts := []rune(options)
	sort.Slice(opts, func(i, j int) bool { return opts[i] < opts[j] })
	return &bsonVal{kind: bsonRegex, s: pattern, s2: string(opts)}
}

func (d *bsonDecoder) enter() error {
	d.depth++
	if d.depth > bsonMaxDepth {
		return bsonMalformed("recursion limit exceeded")
	}
	return nil
}

func (d *bsonDecoder) array(v []byte) (*bsonVal, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer func() { d.depth-- }()
	out := &bsonVal{kind: bsonArrayKind}
	it := &bsonIter{b: v, off: 4}
	for {
		e, err := it.next()
		if err != nil {
			return nil, err
		}
		if e == nil {
			return out, nil
		}
		x, err := d.value(e)
		if err != nil {
			return nil, err
		}
		out.vals = append(out.vals, x)
	}
}

// codeWithScopeRaw makes bson's raw checks of a code with scope value and
// returns its code and its scope document.
func (d *bsonDecoder) codeWithScopeRaw(e *bsonElem) (string, []byte, error) {
	v := e.v
	if len(v) < 14 {
		return "", nil, bsonMalformedAt(e.key, "code with scope length too small")
	}
	n, err := bsonStringLen(v[4:])
	if err != nil {
		return "", nil, unkeyed(err)
	}
	code, err := bsonStr(v[4 : 4+n])
	if err != nil {
		return "", nil, err
	}
	scope := v[4+n:]
	if len(scope) < 5 {
		return "", nil, bsonMalformed("document too short")
	}
	if uint64(len(scope)) != uint64(int64(int32(binary.LittleEndian.Uint32(scope)))) {
		return "", nil, bsonMalformed("document length incorrect")
	}
	if scope[len(scope)-1] != 0 {
		return "", nil, bsonMalformed("document not null-terminated")
	}
	return code, scope, nil
}

func (d *bsonDecoder) codeWithScope(e *bsonElem) (*bsonVal, error) {
	code, scope, err := d.codeWithScopeRaw(e)
	if err != nil {
		return nil, err
	}
	doc, err := d.visitMap(&bsonIter{b: scope, off: 4})
	if err != nil {
		return nil, err
	}
	if doc.kind != bsonDocument {
		return nil, bsonNotDocument(doc)
	}
	return &bsonVal{kind: bsonCodeWithScope, s: code, keys: doc.keys, vals: doc.vals}, nil
}

// visitMap is bson's BsonVisitor::visit_map: the keys become a document
// until an extended JSON key turns the whole map into the value it names
// (what came before is dropped and what follows is not read).
func (d *bsonDecoder) visitMap(it *bsonIter) (*bsonVal, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer func() { d.depth-- }()
	out := &bsonVal{kind: bsonDocument}
	var index map[string]int
	for {
		e, err := it.next()
		if err != nil {
			return nil, err
		}
		if e == nil {
			return out, nil
		}
		if strings.HasPrefix(e.key, "$") {
			if v, handled, err := d.special(e, it); handled {
				return v, err
			}
		}
		x, err := d.value(e)
		if err != nil {
			return nil, err
		}
		if i, ok := index[e.key]; ok {
			out.vals[i] = x
			continue
		}
		if index == nil {
			index = make(map[string]int)
		}
		index[e.key] = len(out.keys)
		out.keys = append(out.keys, e.key)
		out.vals = append(out.vals, x)
	}
}

// special reads the value of an extended JSON key.
func (d *bsonDecoder) special(e *bsonElem, it *bsonIter) (*bsonVal, bool, error) {
	switch e.key {
	case "$oid":
		v, err := d.oidValue(e)
		return v, true, err
	case "$symbol":
		s, err := d.asString(e)
		return &bsonVal{kind: bsonSymbol, s: s}, true, err
	case "$numberInt", "$numberLong":
		s, err := d.asString(e)
		if err != nil {
			return nil, true, err
		}
		bits, kind, what := 32, bsonInt32, "32-bit signed integer as a string"
		if e.key == "$numberLong" {
			bits, kind, what = 64, bsonInt64, "64-bit signed integer as a string"
		}
		n, ok := rustParseInt(s, bits)
		if !ok {
			return nil, true, bsonInvalidValue("string "+rustDebugString(s), what)
		}
		return &bsonVal{kind: kind, i: n}, true, nil
	case "$numberDouble":
		s, err := d.asString(e)
		if err != nil {
			return nil, true, err
		}
		var f float64
		switch s {
		case "Infinity":
			f = math.Inf(1)
		case "-Infinity":
			f = math.Inf(-1)
		case "NaN":
			f = math.NaN()
		default:
			var ok bool
			if f, ok = rustParseFloat(s); !ok {
				return nil, true, bsonInvalidValue("string "+rustDebugString(s), "64-bit signed integer as a string")
			}
		}
		return &bsonVal{kind: bsonDouble, f: f}, true, nil
	case "$numberDecimal":
		s, err := d.asString(e)
		if err != nil {
			return nil, true, err
		}
		text, ok := parseDecimal128(s)
		if !ok {
			return nil, true, bsonInvalidValue("string "+rustDebugString(s), "decimal128 as a string")
		}
		return &bsonVal{kind: bsonDecimal, s: text}, true, nil
	case "$numberDecimalBytes":
		if e.tag == 0x05 && e.v[4] == 0 {
			if len(e.v)-5 != 16 {
				return nil, true, bsonErr("invalid length %d, expected 16 bytes", len(e.v)-5)
			}
			return &bsonVal{kind: bsonDecimal, s: bsonDecimal128(e.v[5:])}, true, nil
		}
		x, err := d.unexpected(e)
		if err != nil {
			return nil, true, err
		}
		return nil, true, bsonInvalidType(x, "byte array")
	case "$binary":
		var body [2]string
		err := d.asStruct(e, "BinaryBody", []string{"base64", "subType"}, func(i int, f *bsonElem) error {
			s, err := d.asString(f)
			body[i] = s
			return err
		})
		if err != nil {
			return nil, true, err
		}
		data, ok := rustBase64(body[0])
		if !ok {
			return nil, true, bsonInvalidValue("string "+rustDebugString(body[0]), "base64 encoded bytes")
		}
		sub, err := hex.DecodeString(body[1])
		if err != nil {
			return nil, true, bsonInvalidValue("string "+rustDebugString(body[1]), "hexadecimal number as a string")
		}
		if len(sub) != 1 {
			return nil, true, bsonInvalidValue("byte array", "one byte subtype")
		}
		return &bsonVal{kind: bsonBinary, sub: sub[0], raw: data}, true, nil
	case "$uuid":
		s, err := d.asString(e)
		if err != nil {
			return nil, true, err
		}
		u, ok := parseUUID(s)
		if !ok {
			return nil, true, bsonInvalidValue("string "+rustDebugString(s), "$uuid value does not follow RFC 4122 format regarding length and hyphens")
		}
		return &bsonVal{kind: bsonBinary, sub: 4, raw: u}, true, nil
	case "$code":
		code, err := d.asString(e)
		if err != nil {
			return nil, true, err
		}
		next, err := it.next()
		if err != nil {
			return nil, true, err
		}
		if next == nil {
			return &bsonVal{kind: bsonCode, s: code}, true, nil
		}
		if next.key != "$scope" {
			return nil, true, bsonErr("unknown field `%s`, expected `$scope`", next.key)
		}
		scope, err := d.asDocument(next)
		if err != nil {
			return nil, true, err
		}
		return &bsonVal{kind: bsonCodeWithScope, s: code, keys: scope.keys, vals: scope.vals}, true, nil
	case "$scope":
		scope, err := d.asDocument(e)
		if err != nil {
			return nil, true, err
		}
		next, err := it.next()
		if err != nil {
			return nil, true, err
		}
		if next == nil {
			return nil, true, bsonErr("missing field `$code`")
		}
		if next.key != "$code" {
			return nil, true, bsonErr("unknown field `%s`, expected `$code`", next.key)
		}
		code, err := d.asString(next)
		if err != nil {
			return nil, true, err
		}
		return &bsonVal{kind: bsonCodeWithScope, s: code, keys: scope.keys, vals: scope.vals}, true, nil
	case "$timestamp":
		var ti [2]uint32
		err := d.asStruct(e, "TimestampBody", []string{"t", "i"}, func(i int, f *bsonElem) error {
			n, err := d.asUint(f, 32)
			ti[i] = uint32(n)
			return err
		})
		if err != nil {
			return nil, true, err
		}
		return &bsonVal{kind: bsonTimestamp, t: ti[0], inc: ti[1]}, true, nil
	case "$regularExpression":
		var body [2]string
		err := d.asStruct(e, "RegexBody", []string{"pattern", "options"}, func(i int, f *bsonElem) error {
			s, err := d.asString(f)
			body[i] = s
			return err
		})
		if err != nil {
			return nil, true, err
		}
		return bsonRegexVal(body[0], body[1]), true, nil
	case "$dbPointer":
		var ns, oid string
		err := d.asStruct(e, "DbPointerBody", []string{"$ref", "$id"}, func(i int, f *bsonElem) error {
			if i == 0 {
				s, err := d.asString(f)
				ns = s
				return err
			}
			return d.asStruct(f, "ObjectId", []string{"$oid"}, func(_ int, g *bsonElem) error {
				s, err := d.asString(g)
				oid = s
				return err
			})
		})
		if err != nil {
			return nil, true, err
		}
		raw, err := parseObjectIDHex(oid)
		if err != nil {
			return nil, true, err
		}
		return &bsonVal{kind: bsonDBPointer, s: ns, raw: raw}, true, nil
	case "$date":
		ms, err := d.dateBody(e)
		if err != nil {
			return nil, true, err
		}
		return &bsonVal{kind: bsonDateTime, i: ms}, true, nil
	case "$maxKey", "$minKey":
		n, err := d.asUint(e, 8)
		if err != nil {
			return nil, true, err
		}
		if n != 1 {
			return nil, true, bsonInvalidValue(fmt.Sprintf("integer `%d`", n), "value of "+e.key+" should always be 1")
		}
		if e.key == "$maxKey" {
			return &bsonVal{kind: bsonMaxKey}, true, nil
		}
		return &bsonVal{kind: bsonMinKey}, true, nil
	case "$undefined":
		if e.tag != 0x08 {
			x, err := d.unexpected(e)
			if err != nil {
				return nil, true, err
			}
			return nil, true, bsonInvalidType(x, "a boolean")
		}
		v, err := d.value(e)
		if err != nil {
			return nil, true, err
		}
		if v.i == 0 {
			return nil, true, bsonInvalidValue("boolean `false`", "$undefined should always be true")
		}
		return &bsonVal{kind: bsonUndefined}, true, nil
	}
	return nil, false, nil
}

func bsonInvalidType(unexpected, expected string) error {
	return bsonErr("invalid type: %s, expected %s", unexpected, expected)
}

func bsonInvalidValue(unexpected, expected string) error {
	return bsonErr("invalid value: %s, expected %s", unexpected, expected)
}

// unexpected describes an element as serde's Unexpected does for a
// visitor that does not take it.
func (d *bsonDecoder) unexpected(e *bsonElem) (string, error) {
	v, err := d.valueChecked(e)
	if err != nil {
		return "", err
	}
	switch e.tag {
	case 0x10, 0x12:
		return fmt.Sprintf("integer `%d`", v.i), nil
	case 0x01:
		return "floating point `" + rustFloat(v.f) + "`", nil
	case 0x02:
		return "string " + rustDebugString(v.s), nil
	case 0x08:
		return fmt.Sprintf("boolean `%t`", v.i == 1), nil
	case 0x0A:
		return "unit value", nil
	case 0x04:
		return "sequence", nil
	case 0x05:
		if e.v[4] == 0 {
			return "byte array", nil
		}
	}
	return "map", nil
}

// valueChecked runs the raw checks bson makes reading a value, without
// reading a subdocument as extended JSON.
func (d *bsonDecoder) valueChecked(e *bsonElem) (*bsonVal, error) {
	switch e.tag {
	case 0x03, 0x04:
		return &bsonVal{}, nil
	case 0x0F:
		_, _, err := d.codeWithScopeRaw(e)
		return &bsonVal{}, err
	}
	return d.value(e)
}

// deepCheck reads a value whole without extended JSON interpretation, as
// serde buffering it for an untagged enum does, raising the errors that
// reading finds.
func (d *bsonDecoder) deepCheck(e *bsonElem) error {
	if _, err := d.valueChecked(e); err != nil {
		return err
	}
	var body []byte
	switch e.tag {
	case 0x03, 0x04:
		body = e.v
	case 0x0F:
		_, scope, err := d.codeWithScopeRaw(e)
		if err != nil {
			return err
		}
		body = scope
	default:
		return nil
	}
	if err := d.enter(); err != nil {
		return err
	}
	defer func() { d.depth-- }()
	it := &bsonIter{b: body, off: 4}
	for {
		f, err := it.next()
		if err != nil {
			return err
		}
		if f == nil {
			return nil
		}
		if err := d.deepCheck(f); err != nil {
			return err
		}
	}
}

// contentString is a buffered value read as a string: a string, or
// generic binary holding UTF-8.
func contentString(e *bsonElem) (string, bool) {
	switch e.tag {
	case 0x02:
		s, err := bsonStr(e.v)
		return s, err == nil
	case 0x05:
		if e.v[4] == 0 && utf8.Valid(e.v[5:]) {
			return string(e.v[5:]), true
		}
	}
	return "", false
}

// bsonSyntheticKey is the key bson's deserializer shows a map visitor for
// a value of a type that has no JSON form ("" for the others).
func bsonSyntheticKey(e *bsonElem) string {
	switch e.tag {
	case 0x05:
		if e.v[4] != 0 {
			return "$binary"
		}
	case 0x06:
		return "$undefined"
	case 0x07:
		return "$oid"
	case 0x09:
		return "$date"
	case 0x0B:
		return "$regularExpression"
	case 0x0C:
		return "$dbPointer"
	case 0x0D, 0x0F:
		return "$code"
	case 0x0E:
		return "$symbol"
	case 0x11:
		return "$timestamp"
	case 0x13:
		return "$numberDecimalBytes"
	case 0x7F:
		return "$maxKey"
	case 0xFF:
		return "$minKey"
	}
	return ""
}

// bsonInt reads an int32 or int64 element.
func bsonInt(e *bsonElem) int64 {
	if e.tag == 0x10 {
		return int64(int32(binary.LittleEndian.Uint32(e.v)))
	}
	return int64(binary.LittleEndian.Uint64(e.v))
}

func (d *bsonDecoder) asString(e *bsonElem) (string, error) {
	switch e.tag {
	case 0x02:
		return bsonStr(e.v)
	case 0x05:
		if e.v[4] == 0 {
			if data := e.v[5:]; utf8.Valid(data) {
				return string(data), nil
			}
			return "", bsonInvalidValue("byte array", "a string")
		}
	}
	x, err := d.unexpected(e)
	if err != nil {
		return "", err
	}
	return "", bsonInvalidType(x, "a string")
}

func (d *bsonDecoder) asUint(e *bsonElem, bits int) (uint64, error) {
	name := fmt.Sprintf("u%d", bits)
	if e.tag == 0x10 || e.tag == 0x12 {
		n := bsonInt(e)
		if n < 0 || (bits < 64 && n >= 1<<bits) {
			return 0, bsonInvalidValue(fmt.Sprintf("integer `%d`", n), name)
		}
		return uint64(n), nil
	}
	x, err := d.unexpected(e)
	if err != nil {
		return 0, err
	}
	return 0, bsonInvalidType(x, name)
}

// asDocument reads a value as bson's Document deserializer does.
func (d *bsonDecoder) asDocument(e *bsonElem) (*bsonVal, error) {
	v, err := d.value(e)
	if err != nil {
		return nil, err
	}
	if v.kind != bsonDocument {
		return nil, bsonNotDocument(v)
	}
	return v, nil
}

func bsonNotDocument(v *bsonVal) error {
	return bsonInvalidType("map", "expected document, found extended JSON data type: "+v.display())
}

// asStruct reads a subdocument into a struct with these fields, the way
// serde's derived Deserialize with deny_unknown_fields does.
func (d *bsonDecoder) asStruct(e *bsonElem, name string, fields []string, set func(int, *bsonElem) error) error {
	if e.tag == 0x04 {
		// serde's derived visit_seq: the fields in order.
		it := &bsonIter{b: e.v, off: 4}
		for i := range fields {
			f, err := it.next()
			if err != nil {
				return err
			}
			if f == nil {
				return bsonErr("invalid length %d, expected struct %s with %d elements", i, name, len(fields))
			}
			if err := set(i, f); err != nil {
				return err
			}
		}
		return nil
	}
	if e.tag != 0x03 {
		x, err := d.unexpected(e)
		if err != nil {
			return err
		}
		if k := bsonSyntheticKey(e); k != "" && !slices.Contains(fields, k) {
			return bsonErr("unknown field `%s`, %s", k, serdeExpected(fields))
		}
		return bsonInvalidType(x, "struct "+name)
	}
	if err := d.enter(); err != nil {
		return err
	}
	defer func() { d.depth-- }()
	seen := make([]bool, len(fields))
	it := &bsonIter{b: e.v, off: 4}
	for {
		f, err := it.next()
		if err != nil {
			return err
		}
		if f == nil {
			break
		}
		i := -1
		for j, name := range fields {
			if f.key == name {
				i = j
			}
		}
		if i < 0 {
			return bsonErr("unknown field `%s`, %s", f.key, serdeExpected(fields))
		}
		if seen[i] {
			return bsonErr("duplicate field `%s`", f.key)
		}
		seen[i] = true
		if err := set(i, f); err != nil {
			return err
		}
	}
	for i, ok := range seen {
		if !ok {
			return bsonErr("missing field `%s`", fields[i])
		}
	}
	return nil
}

// serdeExpected lists the expected fields as serde's unknown_field does.
func serdeExpected(fields []string) string {
	switch len(fields) {
	case 0:
		return "there are no fields"
	case 1:
		return "expected `" + fields[0] + "`"
	case 2:
		return "expected `" + fields[0] + "` or `" + fields[1] + "`"
	}
	return "expected one of `" + strings.Join(fields, "`, `") + "`"
}

func (d *bsonDecoder) oidValue(e *bsonElem) (*bsonVal, error) {
	switch e.tag {
	case 0x02:
		s, err := bsonStr(e.v)
		if err != nil {
			return nil, err
		}
		raw, err := hex.DecodeString(s)
		if err != nil || len(raw) != 12 {
			return nil, bsonInvalidValue("string "+rustDebugString(s), "24-character, big-endian hex string")
		}
		return &bsonVal{kind: bsonObjectID, raw: raw}, nil
	case 0x05:
		if e.v[4] == 0 {
			if len(e.v)-5 != 12 {
				return nil, bsonErr("could not convert slice to array")
			}
			return &bsonVal{kind: bsonObjectID, raw: e.v[5:]}, nil
		}
	}
	x, err := d.unexpected(e)
	if err != nil {
		return nil, err
	}
	return nil, bsonInvalidType(x, "hexstring or byte array")
}

func parseObjectIDHex(s string) ([]byte, error) {
	if len(s) != 24 {
		return nil, bsonErr("provided hex string representation must be exactly 12 bytes, instead got: %s, length %d", rustDebugString(s), len(s))
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		for i, r := range s {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return nil, bsonErr("invalid character %s was found at index %d in the provided hex string: %s", rustDebugChar(r), i, rustDebugString(s))
			}
		}
		return nil, err
	}
	return raw, nil
}

func rustDebugChar(r rune) string {
	s := rustDebugString(string(r))
	return "'" + strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`) + "'"
}

// dateBody reads $date's value as serde's untagged DateTimeBody: a
// {"$numberLong": "<ms>"} struct (from a map or a one-element sequence),
// an RFC 3339 string, or a number of milliseconds.
func (d *bsonDecoder) dateBody(e *bsonElem) (int64, error) {
	noMatch := bsonErr("data did not match any variant of untagged enum DateTimeBody")
	if err := d.deepCheck(e); err != nil {
		return 0, err
	}
	canonical := func(text string) (int64, error) {
		ms, ok := rustParseInt(text, 64)
		if !ok {
			return 0, bsonInvalidValue("string "+rustDebugString(text), "i64 as a string")
		}
		return ms, nil
	}
	switch e.tag {
	case 0x10, 0x12:
		return bsonInt(e), nil
	case 0x02, 0x05:
		s, ok := contentString(e)
		if !ok {
			return 0, noMatch
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || !rfc3339Strict(s) {
			return 0, bsonInvalidValue("string "+rustDebugString(s), "rfc3339 formatted utc datetime")
		}
		return t.UnixMilli(), nil
	case 0x03, 0x04:
		var elems []*bsonElem
		it := &bsonIter{b: e.v, off: 4}
		for {
			f, err := it.next()
			if err != nil {
				return 0, err
			}
			if f == nil {
				break
			}
			elems = append(elems, f)
		}
		if len(elems) != 1 || (e.tag == 0x03 && elems[0].key != "$numberLong") {
			return 0, noMatch
		}
		text, ok := contentString(elems[0])
		if !ok {
			return 0, noMatch
		}
		return canonical(text)
	}
	return 0, noMatch
}

// rfc3339Strict refuses what Go's time.Parse takes but RFC 3339 does not:
// a lower-case t or z.
func rfc3339Strict(s string) bool {
	return len(s) > 10 && s[10] == 'T' && !strings.HasSuffix(s, "z")
}

// ---- number and text parsing as Rust does it ----

// rustParseInt is str::parse for i32 or i64: an optional sign, then digits.
func rustParseInt(s string, bits int) (int64, bool) {
	t := s
	if strings.HasPrefix(t, "+") && !strings.HasPrefix(t, "+-") {
		t = t[1:]
	}
	if t == "" || t == "-" {
		return 0, false
	}
	for i, c := range t {
		if (c < '0' || c > '9') && (i != 0 || c != '-') {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(t, 10, bits)
	return n, err == nil
}

// rustParseFloat is str::parse::<f64>: decimal notation or inf, infinity
// and nan in any case; out of range values become infinities.
func rustParseFloat(s string) (float64, bool) {
	t := strings.TrimLeft(s, "+-")
	if len(s)-len(t) > 1 || t == "" {
		return 0, false
	}
	switch strings.ToLower(t) {
	case "inf", "infinity", "nan":
	default:
		for _, c := range t {
			if (c < '0' || c > '9') && !strings.ContainsRune(".eE+-", c) {
				return 0, false
			}
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		var ne *strconv.NumError
		if errors.As(err, &ne) && errors.Is(ne.Err, strconv.ErrRange) {
			return f, true
		}
		return 0, false
	}
	return f, true
}

// rustBase64 decodes standard, padded base64 as the base64 crate does.
func rustBase64(s string) ([]byte, bool) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	return b, err == nil
}

// parseUUID takes the forms the uuid crate parses: 32 hex digits, the
// hyphenated form, braced, or with a urn:uuid: prefix.
func parseUUID(s string) ([]byte, bool) {
	switch {
	case len(s) == 45 && strings.HasPrefix(s, "urn:uuid:"):
		s = s[9:]
	case len(s) == 38 && s[0] == '{' && s[37] == '}':
		s = s[1:37]
	}
	if len(s) == 36 {
		for _, i := range []int{8, 13, 18, 23} {
			if s[i] != '-' {
				return nil, false
			}
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	if len(s) != 32 {
		return nil, false
	}
	b, err := hex.DecodeString(s)
	return b, err == nil
}

// rustFloat is Rust's Display for f64 as serde's Unexpected::Float shows it.
func rustFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// ---- output ----

// appendJSON writes the value as relaxed extended JSON, as bson's
// into_relaxed_extjson and serde_json would.
func (v *bsonVal) appendJSON(out []byte) []byte { return v.appendJSONMode(out, false) }

// appendJSONMode writes the value; serialized (for a code with scope's
// scope, which bson writes through its Serialize impl rather than the
// relaxed conversion) writes datetimes as {"$numberLong": ...}, generic
// binary as an array of bytes, and NaN and the infinities as null.
func (v *bsonVal) appendJSONMode(out []byte, serialized bool) []byte {
	obj := func(out []byte, key string, inner func([]byte) []byte) []byte {
		out = append(out, '{')
		out = jsonQuote(out, key)
		out = append(out, ':')
		out = inner(out)
		return append(out, '}')
	}
	str := func(s string) func([]byte) []byte {
		return func(out []byte) []byte { return jsonQuote(out, s) }
	}
	switch v.kind {
	case bsonDouble:
		if serialized && (math.IsNaN(v.f) || math.IsInf(v.f, 0)) {
			return append(out, "null"...)
		}
		switch {
		case math.IsNaN(v.f):
			if math.Signbit(v.f) {
				return append(out, `{"$numberDouble":"-NaN"}`...)
			}
			return append(out, `{"$numberDouble":"NaN"}`...)
		case math.IsInf(v.f, 1):
			return append(out, `{"$numberDouble":"Infinity"}`...)
		case math.IsInf(v.f, -1):
			return append(out, `{"$numberDouble":"-Infinity"}`...)
		}
		s := strconv.FormatFloat(v.f, 'g', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		return append(out, s...)
	case bsonString:
		return jsonQuote(out, v.s)
	case bsonDocument:
		return appendBSONObject(out, v.keys, v.vals, serialized)
	case bsonArrayKind:
		out = append(out, '[')
		for i, x := range v.vals {
			if i > 0 {
				out = append(out, ',')
			}
			out = x.appendJSONMode(out, serialized)
		}
		return append(out, ']')
	case bsonBinary:
		if serialized && v.sub == 0 {
			out = append(out, '[')
			for i, c := range v.raw {
				if i > 0 {
					out = append(out, ',')
				}
				out = strconv.AppendUint(out, uint64(c), 10)
			}
			return append(out, ']')
		}
		return obj(out, "$binary", func(out []byte) []byte {
			out = append(out, `{"base64":`...)
			out = jsonQuote(out, base64.StdEncoding.EncodeToString(v.raw))
			out = append(out, `,"subType":`...)
			out = jsonQuote(out, hex.EncodeToString([]byte{v.sub}))
			return append(out, '}')
		})
	case bsonUndefined:
		return append(out, `{"$undefined":true}`...)
	case bsonObjectID:
		return obj(out, "$oid", str(hex.EncodeToString(v.raw)))
	case bsonBool:
		if v.i == 1 {
			return append(out, "true"...)
		}
		return append(out, "false"...)
	case bsonDateTime:
		t := time.UnixMilli(v.i).UTC()
		if !serialized && v.i >= 0 && t.Year() <= 9999 {
			return obj(out, "$date", str(t.Format(time.RFC3339Nano)))
		}
		return obj(out, "$date", func(out []byte) []byte {
			return obj(out, "$numberLong", str(strconv.FormatInt(v.i, 10)))
		})
	case bsonNull:
		return append(out, "null"...)
	case bsonRegex:
		return obj(out, "$regularExpression", func(out []byte) []byte {
			out = append(out, `{"pattern":`...)
			out = jsonQuote(out, v.s)
			out = append(out, `,"options":`...)
			out = jsonQuote(out, v.s2)
			return append(out, '}')
		})
	case bsonDBPointer:
		return obj(out, "$dbPointer", func(out []byte) []byte {
			out = append(out, `{"$ref":`...)
			out = jsonQuote(out, v.s)
			out = append(out, `,"$id":`...)
			out = obj(out, "$oid", str(hex.EncodeToString(v.raw)))
			return append(out, '}')
		})
	case bsonCode:
		return obj(out, "$code", str(v.s))
	case bsonSymbol:
		return obj(out, "$symbol", str(v.s))
	case bsonCodeWithScope:
		out = append(out, `{"$code":`...)
		out = jsonQuote(out, v.s)
		out = append(out, `,"$scope":`...)
		out = appendBSONObject(out, v.keys, v.vals, true)
		return append(out, '}')
	case bsonInt32, bsonInt64:
		return strconv.AppendInt(out, v.i, 10)
	case bsonTimestamp:
		return obj(out, "$timestamp", func(out []byte) []byte {
			return fmt.Appendf(out, `{"t":%d,"i":%d}`, v.t, v.inc)
		})
	case bsonDecimal:
		return obj(out, "$numberDecimal", str(v.s))
	case bsonMinKey:
		return append(out, `{"$minKey":1}`...)
	default: // bsonMaxKey
		return append(out, `{"$maxKey":1}`...)
	}
}

func appendBSONObject(out []byte, keys []string, vals []*bsonVal, serialized bool) []byte {
	out = append(out, '{')
	for i, k := range keys {
		if i > 0 {
			out = append(out, ',')
		}
		out = jsonQuote(out, k)
		out = append(out, ':')
		out = vals[i].appendJSONMode(out, serialized)
	}
	return append(out, '}')
}

// display is bson's Display for a Bson value, which its "expected
// document" error shows.
func (v *bsonVal) display() string {
	switch v.kind {
	case bsonDouble:
		return strings.TrimSuffix(rustFloat(v.f), ".0")
	case bsonString:
		return `"` + v.s + `"`
	case bsonDocument, bsonCodeWithScope:
		if v.kind == bsonCodeWithScope {
			return v.s
		}
		if len(v.keys) == 0 {
			return "{}"
		}
		parts := make([]string, len(v.keys))
		for i, k := range v.keys {
			parts[i] = `"` + k + `": ` + v.vals[i].display()
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	case bsonArrayKind:
		parts := make([]string, len(v.vals))
		for i, x := range v.vals {
			parts[i] = x.display()
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case bsonBinary:
		return fmt.Sprintf("Binary(%#x, %s)", v.sub, base64.StdEncoding.EncodeToString(v.raw))
	case bsonUndefined:
		return "undefined"
	case bsonObjectID:
		return `ObjectId("` + hex.EncodeToString(v.raw) + `")`
	case bsonBool:
		return strconv.FormatBool(v.i == 1)
	case bsonDateTime:
		return `DateTime("` + bsonDateDisplay(v.i) + `")`
	case bsonNull:
		return "null"
	case bsonRegex:
		return "/" + v.s + "/" + v.s2
	case bsonDBPointer:
		return "DbPointer(" + v.s + ", " + hex.EncodeToString(v.raw) + ")"
	case bsonCode:
		return v.s
	case bsonSymbol:
		return `Symbol("` + v.s + `")`
	case bsonInt32, bsonInt64:
		return strconv.FormatInt(v.i, 10)
	case bsonTimestamp:
		return fmt.Sprintf("Timestamp(%d, %d)", v.t, v.inc)
	case bsonDecimal:
		return v.s
	case bsonMinKey:
		return "MinKey"
	default:
		return "MaxKey"
	}
}

// bsonDateDisplay is bson's Display for a DateTime: the time crate's
// OffsetDateTime Display (built with large dates), or the milliseconds
// past its year range.
func bsonDateDisplay(ms int64) string {
	t := time.UnixMilli(ms).UTC()
	y := t.Year()
	if y < -999999 || y > 999999 {
		return strconv.FormatInt(ms, 10)
	}
	date := fmt.Sprintf("%04d-%02d-%02d", y, t.Month(), t.Day())
	switch {
	case y < 0:
		date = fmt.Sprintf("-%04d-%02d-%02d", -y, t.Month(), t.Day())
	case y > 9999:
		date = "+" + date
	}
	frac := strings.TrimRight(fmt.Sprintf("%09d", t.Nanosecond()), "0")
	if frac == "" {
		frac = "0"
	}
	return fmt.Sprintf("%s %d:%02d:%02d.%s +00:00:00", date, t.Hour(), t.Minute(), t.Second(), frac)
}

// ---- decimal128 ----

const decimal128MaxDigits = 34

// bsonDecimal128 formats a BSON decimal128 (IEEE 754 BID, little endian)
// as bson's Display does.
func bsonDecimal128(v []byte) string {
	lo := binary.LittleEndian.Uint64(v)
	hi := binary.LittleEndian.Uint64(v[8:])
	neg := hi>>63 == 1
	if (hi>>59)&0xF == 0xF {
		if (hi>>58)&1 == 1 {
			return "NaN"
		}
		if neg {
			return "-Infinity"
		}
		return "Infinity"
	}
	var exp int
	coeff := new(big.Int)
	if (hi>>61)&3 == 3 {
		// The 0b100 coefficient prefix is always past the largest
		// coefficient, which bson reads as zero.
		exp = int((hi>>47)&0x3FFF) - 6176
	} else {
		exp = int((hi>>49)&0x3FFF) - 6176
		coeff.SetUint64(hi & (1<<49 - 1))
		coeff.Lsh(coeff, 64)
		coeff.Or(coeff, new(big.Int).SetUint64(lo))
		if len(coeff.String()) > decimal128MaxDigits {
			coeff.SetUint64(0)
		}
	}
	return formatDecimal128(neg, coeff.String(), exp)
}

func formatDecimal128(neg bool, digits string, exp int) string {
	var sb strings.Builder
	if neg {
		sb.WriteByte('-')
	}
	adj := exp + len(digits) - 1
	if exp <= 0 && adj >= -6 {
		switch {
		case exp == 0:
			sb.WriteString(digits)
		case -exp >= len(digits):
			sb.WriteString("0.")
			sb.WriteString(strings.Repeat("0", -exp-len(digits)))
			sb.WriteString(digits)
		default:
			sb.WriteString(digits[:len(digits)+exp])
			sb.WriteByte('.')
			sb.WriteString(digits[len(digits)+exp:])
		}
		return sb.String()
	}
	sb.WriteString(digits[:1])
	if len(digits) > 1 {
		sb.WriteByte('.')
		sb.WriteString(digits[1:])
	}
	sb.WriteByte('E')
	if adj > 0 {
		sb.WriteByte('+')
	}
	sb.WriteString(strconv.Itoa(adj))
	return sb.String()
}

// parseDecimal128 parses a decimal128 string as bson does and returns how
// bson then prints it.
func parseDecimal128(s string) (string, bool) {
	neg := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg = s[0] == '-'
		s = s[1:]
	}
	switch strings.ToLower(s) {
	case "nan", "snan":
		return "NaN", true
	case "infinity", "inf":
		if neg {
			return "-Infinity", true
		}
		return "Infinity", true
	}
	lower := strings.ToLower(s)
	digits, expText := lower, "0"
	if i := strings.IndexByte(lower, 'e'); i >= 0 {
		digits, expText = lower[:i], lower[i+1:]
		if expText == "" {
			return "", false
		}
	}
	e64, ok := rustParseInt(expText, 16)
	if !ok {
		return "", false
	}
	exp := int(e64)
	if i := strings.IndexByte(digits, '.'); i >= 0 {
		frac := digits[i+1:]
		exp -= len(frac)
		if exp < math.MinInt16 {
			return "", false
		}
		digits = digits[:i] + frac
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		digits = "0"
	}
	round := func(d string, precision int) (string, bool) {
		if precision < 0 || precision > len(d) {
			return "", false
		}
		if strings.Trim(d[precision:], "0") != "" {
			return "", false
		}
		if precision == 0 {
			return "0", true
		}
		return d[:precision], true
	}
	if len(digits) > decimal128MaxDigits {
		n := len(digits)
		if digits, ok = round(digits, decimal128MaxDigits); !ok {
			return "", false
		}
		exp += n - len(digits)
		if exp > math.MaxInt16 {
			return "", false
		}
	}
	const tiny, maxExp = -6176, 6111
	if exp < tiny {
		if digits != "0" {
			if digits, ok = round(digits, len(digits)-(tiny-exp)); !ok {
				return "", false
			}
		}
		exp = tiny
	}
	if exp > maxExp {
		if digits != "0" {
			delta := exp - maxExp
			if len(digits)+delta > decimal128MaxDigits {
				return "", false
			}
			digits += strings.Repeat("0", delta)
		}
		exp = maxExp
	}
	// The coefficient is then read as a u128, which takes one leading +.
	coeff := strings.TrimPrefix(digits, "+")
	for _, c := range coeff {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	if coeff == "" {
		return "", false
	}
	n, _ := new(big.Int).SetString(coeff, 10)
	return formatDecimal128(neg, n.String(), exp), true
}

// jsonQuote appends s as a JSON string.
func jsonQuote(out []byte, s string) []byte {
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c < 0x20:
			out = fmt.Appendf(out, `\u%04x`, c)
		default:
			out = append(out, c)
		}
	}
	return append(out, '"')
}
