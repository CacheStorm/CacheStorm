package command

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Element types of the BSON specification (bsonspec.org).
const (
	bsonDouble        = 0x01
	bsonString        = 0x02
	bsonDocument      = 0x03
	bsonArray         = 0x04
	bsonBinary        = 0x05
	bsonUndefined     = 0x06
	bsonObjectID      = 0x07
	bsonBool          = 0x08
	bsonDate          = 0x09
	bsonNull          = 0x0a
	bsonRegex         = 0x0b
	bsonDBPointer     = 0x0c
	bsonCode          = 0x0d
	bsonSymbol        = 0x0e
	bsonCodeWithScope = 0x0f
	bsonInt32         = 0x10
	bsonTimestamp     = 0x11
	bsonInt64         = 0x12
	bsonDecimal       = 0x13
	bsonMaxKey        = 0x7f
	bsonMinKey        = 0xff
)

const (
	bsonBinaryGeneric = 0x00
	bsonBinaryOld     = 0x02
	bsonBinaryUUID    = 0x04
)

const bsonOIDLen = 12

// bsonReader decodes a BSON document straight into JSON nodes. Types JSON
// lacks become MongoDB's relaxed extended JSON ({"$oid": ...}), and a
// subdocument that spells such a value out is read as that value.
type bsonReader struct {
	b     []byte
	pos   int
	end   int // where the innermost open document or value stops
	depth int
	// scope is set inside a code's $scope, whose values are written in a
	// form of their own: dates in milliseconds, generic binary as an array
	// of bytes, and null for a double that is not finite.
	scope bool
}

type bsonField struct {
	key string
	tag byte
	at  int    // where the element starts
	raw []byte // the value as encoded
	val *store.JNode
}

// decodeBSON returns the first value of a BSON document, or null when it is
// empty. The whole document has to be well formed.
func decodeBSON(b []byte) (*store.JNode, error) {
	r := &bsonReader{b: b, end: len(b)}
	fields, err := r.fields()
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return &store.JNode{Kind: store.JNull}, nil
	}
	if i := slices.IndexFunc(fields, bsonField.extended); i >= 0 {
		return nil, bsonError(fields[i].at, "an extended JSON value in place of a document")
	}
	first := fields[0]
	for _, f := range fields[1:] {
		if f.key == first.key {
			first = f
		}
	}
	return first.val, nil
}

func bsonError(at int, format string, args ...any) error {
	return fmt.Errorf("ERR invalid BSON at byte %d: %s", at, fmt.Sprintf(format, args...))
}

func (r *bsonReader) take(n int) ([]byte, error) {
	if n < 0 || n > r.end-r.pos {
		return nil, bsonError(r.pos, "a value of %d bytes where %d are left", n, r.end-r.pos)
	}
	v := r.b[r.pos : r.pos+n]
	r.pos += n
	return v, nil
}

func (r *bsonReader) int32() (int, error) {
	v, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return int(int32(binary.LittleEndian.Uint32(v))), nil
}

func (r *bsonReader) uint64() (uint64, error) {
	v, err := r.take(8)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(v), nil
}

func (r *bsonReader) cstring() (string, error) {
	n := bytes.IndexByte(r.b[r.pos:r.end], 0)
	if n < 0 {
		return "", bsonError(r.pos, "a name without an end")
	}
	return r.text(n)
}

// text reads n bytes of UTF-8 and the zero byte after them.
func (r *bsonReader) text(n int) (string, error) {
	at := r.pos
	v, err := r.take(n + 1)
	if err != nil {
		return "", err
	}
	if v[n] != 0 {
		return "", bsonError(at, "a string without an end")
	}
	if !utf8.Valid(v[:n]) {
		return "", bsonError(at, "a string that is not UTF-8")
	}
	return string(v[:n]), nil
}

func (r *bsonReader) str() (string, error) {
	at := r.pos
	n, err := r.int32()
	if err != nil {
		return "", err
	}
	if n < 1 {
		return "", bsonError(at, "a string length of %d", n)
	}
	return r.text(n - 1)
}

// within runs read on the size bytes that start at start, which it has to
// use up.
func (r *bsonReader) within(start, size, least int, read func() error) error {
	if size < least || size > r.end-start {
		return bsonError(start, "a length of %d where %d to %d fit", size, least, r.end-start)
	}
	outer := r.end
	r.end = start + size
	if err := read(); err != nil {
		return err
	}
	if r.pos != r.end {
		return bsonError(r.pos, "%d bytes left over", r.end-r.pos)
	}
	r.end = outer
	return nil
}

// fields reads a document or an array.
func (r *bsonReader) fields() (fields []bsonField, err error) {
	start := r.pos
	size, err := r.int32()
	if err != nil {
		return nil, err
	}
	err = r.within(start, size, 5, func() error {
		for r.pos < r.end-1 {
			f, err := r.field()
			if err != nil {
				return err
			}
			fields = append(fields, f)
		}
		if end, err := r.take(1); err != nil || end[0] != 0 {
			return bsonError(start, "a document without an end")
		}
		return nil
	})
	return fields, err
}

func (r *bsonReader) field() (f bsonField, err error) {
	f.at = r.pos
	tag, err := r.take(1)
	if err != nil {
		return f, err
	}
	f.tag = tag[0]
	if f.key, err = r.cstring(); err != nil {
		return f, err
	}
	outer := r.scope
	r.scope = outer || f.key == "$scope"
	start := r.pos
	f.val, err = r.value(f.tag)
	f.raw = r.b[start:r.pos]
	r.scope = outer
	return f, err
}

func (r *bsonReader) value(tag byte) (*store.JNode, error) {
	at := r.pos
	switch tag {
	case bsonDocument, bsonArray:
		return r.nested(tag == bsonArray)
	case bsonDouble:
		v, err := r.uint64()
		return r.double(math.Float64frombits(v)), err
	case bsonString:
		s, err := r.str()
		return jsonStr(s), err
	case bsonSymbol:
		s, err := r.str()
		return jsonObj("$symbol", jsonStr(s)), err
	case bsonCode:
		s, err := r.str()
		return jsonObj("$code", jsonStr(s)), err
	case bsonCodeWithScope:
		return r.codeWithScope()
	case bsonBinary:
		return r.binary()
	case bsonObjectID:
		v, err := r.take(bsonOIDLen)
		return bsonOIDNode(v), err
	case bsonDBPointer:
		ns, err := r.str()
		if err != nil {
			return nil, err
		}
		id, err := r.take(bsonOIDLen)
		return bsonPointerNode(ns, bsonOIDNode(id)), err
	case bsonBool:
		v, err := r.take(1)
		if err != nil {
			return nil, err
		}
		if v[0] > 1 {
			return nil, bsonError(at, "a boolean of %d", v[0])
		}
		return &store.JNode{Kind: store.JBool, Bool: v[0] == 1}, nil
	case bsonDate:
		v, err := r.uint64()
		return r.date(int64(v)), err
	case bsonRegex:
		pattern, err := r.cstring()
		if err != nil {
			return nil, err
		}
		options, err := r.cstring()
		return bsonRegexNode(pattern, options), err
	case bsonInt32:
		v, err := r.int32()
		return jsonInt(int64(v)), err
	case bsonInt64:
		v, err := r.uint64()
		return jsonInt(int64(v)), err
	case bsonTimestamp:
		v, err := r.uint64()
		return bsonTimestampNode(jsonInt(int64(v>>32)), jsonInt(int64(uint32(v)))), err
	case bsonDecimal:
		v, err := r.take(16)
		if err != nil {
			return nil, err
		}
		return jsonObj("$numberDecimal", jsonStr(decimalFromBits(v).String())), nil
	case bsonNull:
		return &store.JNode{Kind: store.JNull}, nil
	case bsonUndefined:
		return jsonObj("$undefined", &store.JNode{Kind: store.JBool, Bool: true}), nil
	case bsonMinKey:
		return jsonObj("$minKey", jsonInt(1)), nil
	case bsonMaxKey:
		return jsonObj("$maxKey", jsonInt(1)), nil
	}
	return nil, bsonError(at, "an unknown type 0x%02x", tag)
}

// nested reads a document or array inside another, within the depth that
// JSON text may have.
func (r *bsonReader) nested(array bool) (*store.JNode, error) {
	r.depth++
	if r.depth >= store.JSONMaxDepth {
		return nil, bsonError(r.pos, "documents nested over %d deep", store.JSONMaxDepth-1)
	}
	fields, err := r.fields()
	r.depth--
	if err != nil {
		return nil, err
	}
	if array {
		n := &store.JNode{Kind: store.JArray, Arr: make([]*store.JNode, len(fields))}
		for i, f := range fields {
			n.Arr[i] = f.val
		}
		return n, nil
	}
	if i := slices.IndexFunc(fields, bsonField.extended); i >= 0 {
		return r.extendedValue(fields, fields[i])
	}
	obj := store.NewJObjectBuilder(len(fields))
	for _, f := range fields {
		obj.Put(f.key, f.val)
	}
	return obj.Node(), nil
}

func (r *bsonReader) binary() (*store.JNode, error) {
	n, err := r.int32()
	if err != nil {
		return nil, err
	}
	sub, err := r.take(1)
	if err != nil {
		return nil, err
	}
	at := r.pos
	data, err := r.take(n)
	if err != nil {
		return nil, err
	}
	if sub[0] == bsonBinaryOld {
		// The old form repeats the length in front of the data.
		if n < 4 || int64(binary.LittleEndian.Uint32(data)) != int64(n-4) {
			return nil, bsonError(at, "old binary data with a wrong inner length")
		}
		data = data[4:]
	}
	return r.binaryNode(data, sub[0]), nil
}

func (r *bsonReader) codeWithScope() (*store.JNode, error) {
	start := r.pos
	size, err := r.int32()
	if err != nil {
		return nil, err
	}
	var code string
	var scope *store.JNode
	err = r.within(start, size, 14, func() (err error) {
		if code, err = r.str(); err != nil {
			return err
		}
		outer := r.scope
		r.scope = true
		scope, err = r.nested(false)
		r.scope = outer
		return err
	})
	if err != nil {
		return nil, err
	}
	if scope.Kind != store.JObject {
		return nil, bsonError(start, "a scope that is not a document")
	}
	return jsonObj("$code", jsonStr(code), "$scope", scope), nil
}

func (r *bsonReader) double(f float64) *store.JNode {
	switch {
	case !math.IsNaN(f) && !math.IsInf(f, 0):
		return &store.JNode{Kind: store.JFloat, Float: f}
	case r.scope:
		return &store.JNode{Kind: store.JNull}
	case math.IsNaN(f):
		return jsonObj("$numberDouble", jsonStr("NaN"))
	case f > 0:
		return jsonObj("$numberDouble", jsonStr("Infinity"))
	}
	return jsonObj("$numberDouble", jsonStr("-Infinity"))
}

// date writes a time of the years 1970 to 9999 as text and any other as
// milliseconds.
func (r *bsonReader) date(ms int64) *store.JNode {
	const year10000 = 253402300800000
	if r.scope || ms < 0 || ms >= year10000 {
		return jsonObj("$date", jsonObj("$numberLong", jsonStr(strconv.FormatInt(ms, 10))))
	}
	return jsonObj("$date", jsonStr(time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)))
}

func (r *bsonReader) binaryNode(data []byte, sub byte) *store.JNode {
	if r.scope && sub == bsonBinaryGeneric {
		n := &store.JNode{Kind: store.JArray, Arr: make([]*store.JNode, len(data))}
		for i, c := range data {
			n.Arr[i] = jsonInt(int64(c))
		}
		return n
	}
	return jsonObj("$binary", jsonObj(
		"base64", jsonStr(base64.StdEncoding.EncodeToString(data)),
		"subType", jsonStr(hex.EncodeToString([]byte{sub}))))
}

func bsonOIDNode(id []byte) *store.JNode {
	return jsonObj("$oid", jsonStr(hex.EncodeToString(id)))
}

func bsonPointerNode(ns string, id *store.JNode) *store.JNode {
	return jsonObj("$dbPointer", jsonObj("$ref", jsonStr(ns), "$id", id))
}

func bsonTimestampNode(t, i *store.JNode) *store.JNode {
	return jsonObj("$timestamp", jsonObj("t", t, "i", i))
}

func bsonRegexNode(pattern, options string) *store.JNode {
	sorted := []rune(options)
	slices.Sort(sorted)
	return jsonObj("$regularExpression", jsonObj("pattern", jsonStr(pattern), "options", jsonStr(string(sorted))))
}

func jsonStr(s string) *store.JNode { return &store.JNode{Kind: store.JString, Str: s} }

func jsonInt(i int64) *store.JNode { return &store.JNode{Kind: store.JInt, Int: i} }

// jsonObj builds an object of one or two members.
func jsonObj(key string, val *store.JNode, more ...any) *store.JNode {
	n := &store.JNode{Kind: store.JObject, Keys: []string{key}, Vals: []*store.JNode{val}}
	for i := 0; i+1 < len(more); i += 2 {
		n.Keys = append(n.Keys, more[i].(string))
		n.Vals = append(n.Vals, more[i+1].(*store.JNode))
	}
	return n
}

// extended reports whether the field's name makes its document extended
// JSON.
func (f bsonField) extended() bool {
	switch f.key {
	case "$oid", "$symbol", "$numberInt", "$numberLong", "$numberDouble", "$numberDecimal",
		"$binary", "$uuid", "$code", "$scope", "$timestamp", "$regularExpression",
		"$dbPointer", "$date", "$minKey", "$maxKey", "$undefined":
		return true
	}
	return false
}

// extendedValue is the value a document spells out in extended JSON; f is
// its first field with such a name, the others do not count.
func (r *bsonReader) extendedValue(fields []bsonField, f bsonField) (*store.JNode, error) {
	v := f.val
	text, isText := v.Str, v.Kind == store.JString
	wrong := func(want string) (*store.JNode, error) {
		return nil, bsonError(f.at, "%s takes %s", f.key, want)
	}
	switch f.key {
	case "$oid":
		var id []byte
		if isText {
			id, _ = hex.DecodeString(text) //nolint:errcheck // a short result is refused below
		} else if f.tag == bsonBinary && f.raw[4] == bsonBinaryGeneric {
			id = f.raw[5:]
		}
		if len(id) != bsonOIDLen {
			return wrong("24 hex digits or 12 bytes")
		}
		return bsonOIDNode(id), nil
	case "$symbol":
		if !isText {
			return wrong("a string")
		}
		return jsonObj(f.key, v), nil
	case "$numberInt", "$numberLong":
		bits := 64
		if f.key == "$numberInt" {
			bits = 32
		}
		n, err := strconv.ParseInt(text, 10, bits)
		if !isText || err != nil {
			return wrong(fmt.Sprintf("a %d-bit integer in a string", bits))
		}
		return jsonInt(n), nil
	case "$numberDouble":
		n, ok := parseDecimalFloat(text)
		if !isText || !ok {
			return wrong("a number in a string")
		}
		return r.double(n), nil
	case "$numberDecimal":
		d, ok := parseDecimal128(text)
		if !isText || !ok {
			return wrong("a decimal of up to 34 digits in a string")
		}
		return jsonObj(f.key, jsonStr(d.String())), nil
	case "$binary":
		m, ok := jsonMembers(v, store.JString, "base64", "subType")
		if ok {
			data, ok1 := decodeBase64(m[0].Str)
			sub, err := hex.DecodeString(m[1].Str)
			if ok1 && err == nil && len(sub) == 1 {
				return r.binaryNode(data, sub[0]), nil
			}
		}
		return wrong(`{"base64": padded base64, "subType": two hex digits}`)
	case "$uuid":
		id, ok := parseUUID(text)
		if !isText || !ok {
			return wrong("a UUID in a string")
		}
		return r.binaryNode(id, bsonBinaryUUID), nil
	case "$code", "$scope":
		return bsonCodeValue(fields, f)
	case "$timestamp":
		m, ok := jsonMembers(v, store.JInt, "t", "i")
		if !ok || m[0].Int != int64(uint32(m[0].Int)) || m[1].Int != int64(uint32(m[1].Int)) {
			return wrong(`{"t": seconds, "i": increment}, both unsigned 32-bit integers`)
		}
		return bsonTimestampNode(m[0], m[1]), nil
	case "$regularExpression":
		m, ok := jsonMembers(v, store.JString, "pattern", "options")
		if !ok {
			return wrong(`{"pattern": string, "options": string}`)
		}
		return bsonRegexNode(m[0].Str, m[1].Str), nil
	case "$dbPointer":
		if v.Kind == store.JObject && len(v.Keys) == 2 {
			ref, id := v.Get("$ref"), v.Get("$id")
			if ref != nil && ref.Kind == store.JString && id != nil {
				if _, ok := jsonMembers(id, store.JString, "$oid"); ok {
					return bsonPointerNode(ref.Str, id), nil
				}
			}
		}
		return wrong(`{"$ref": string, "$id": object id}`)
	case "$date":
		if v.Kind == store.JInt {
			return r.date(v.Int), nil
		}
		ms, ok := parseBSONDate(text)
		if !isText || !ok {
			return wrong("an RFC 3339 time or milliseconds")
		}
		return r.date(ms), nil
	case "$minKey", "$maxKey":
		if v.Kind != store.JInt || v.Int != 1 {
			return wrong("1")
		}
		return jsonObj(f.key, v), nil
	default: // $undefined
		if v.Kind != store.JBool || !v.Bool {
			return wrong("true")
		}
		return jsonObj(f.key, v), nil
	}
}

func bsonCodeValue(fields []bsonField, f bsonField) (*store.JNode, error) {
	var code, scope *store.JNode
	var scopeTag byte
	for _, m := range fields {
		switch m.key {
		case "$code":
			code = m.val
		case "$scope":
			scope, scopeTag = m.val, m.tag
		}
	}
	switch {
	case code == nil || code.Kind != store.JString:
		return nil, bsonError(f.at, "%s needs a string as $code", f.key)
	case scope == nil:
		return jsonObj("$code", code), nil
	case scope.Kind != store.JObject || scopeTag != bsonDocument:
		return nil, bsonError(f.at, "%s needs a document as $scope", f.key)
	}
	return jsonObj("$code", code, "$scope", scope), nil
}

// jsonMembers returns the values of an object that has exactly the named
// members, all of one kind.
func jsonMembers(n *store.JNode, kind store.JKind, names ...string) ([]*store.JNode, bool) {
	if n.Kind != store.JObject || len(n.Keys) != len(names) {
		return nil, false
	}
	vals := make([]*store.JNode, len(names))
	for i, name := range names {
		v := n.Get(name)
		if v == nil || v.Kind != kind {
			return nil, false
		}
		vals[i] = v
	}
	return vals, true
}
