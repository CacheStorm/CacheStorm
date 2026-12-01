package search

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/cmath"
	"github.com/cachestorm/cachestorm/internal/snowball"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Document is a key as an index reads it. The indexed form keeps what
// queries match on: each schema field's tokens, numbers and tags, the
// document's index terms with their weighted frequencies, and the raw value
// of SORTABLE fields. A full document (Content) also holds the hash fields
// in their order or the JSON document, for replies.
type Document struct {
	Key    string
	Fields [][2]string
	JSON   *store.JNode
	full   bool
	fields []docField
	// terms are the document's text index terms, as RediSearch's forward
	// index has them: each token, and "+stem" for a token whose stem
	// differs, with its frequency weighted by the field and the fields it
	// occurs in.
	terms  map[string]termFreq
	length uint32
	// lang is the language the document's text was stemmed in.
	lang string
	// termOrder holds the terms as the document first gave them, and
	// fwdChars the characters of its fields, which RediSearch sizes its
	// forward index by; kept for an index with a suffix trie, whose terms
	// it files in the forward index's order.
	termOrder []string
	fwdChars  int
	// gaps are where the document's positions skip, in token order.
	gaps []posGap
	// id orders documents as RediSearch's document ids do: by when the key
	// was last indexed.
	id int64
	// entry and value are what the document was read from, to tell when
	// the key changed since.
	entry *store.Entry
	value store.Value
	// score and payload are what the index's SCORE_FIELD and
	// PAYLOAD_FIELD read from the document (scoreSet: a SCORE_FIELD it
	// has as a number; the index's SCORE otherwise).
	score      float64
	scoreSet   bool
	payload    string
	hasPayload bool
}

// Payload returns the document's payload (PAYLOAD_FIELD), if it has one.
func (d *Document) Payload() (string, bool) { return d.payload, d.hasPayload }

type termFreq struct {
	freq uint32
	mask uint64
}

// docField is one schema field of a document, by position in the schema.
type docField struct {
	strs []string // TEXT tokens in position order, TAG tags
	nums []float64
	vec  []float64 // a VECTOR field's vector
	raw  []string  // full documents and SORTABLE fields
	// shape is a GEOSHAPE field's point or polygon.
	shape *geoShape
}

func fieldBit(pos int) uint64 { return 1 << (uint(pos) & 63) }

var noField docField

// field returns a schema field of the document; a field FT.ALTER added
// after the document was indexed is empty.
func (d *Document) field(pos int) *docField {
	if pos < len(d.fields) {
		return &d.fields[pos]
	}
	return &noField
}

// posGap is where a document's positions stop following its TEXT tokens
// one by one: from the token at (counted over all TEXT fields from 0) on,
// positions are extra more than the token's count.
type posGap struct{ at, extra uint32 }

// position is the document position, from 1, of its TEXT token at ord
// (counted over all TEXT fields from 0): an empty value and the gap
// between the values of a multi-value field take positions too.
func (d *Document) position(ord int) int {
	extra := uint32(0)
	for _, g := range d.gaps {
		if int(g.at) > ord {
			break
		}
		extra = g.extra
	}
	return ord + 1 + int(extra)
}

// termWeight is what one occurrence adds to a term's frequency and the
// document's length: the field weight, at least 1.
func termWeight(w float64) uint32 {
	return max(1, uint32(float32(w)))
}

// stemWeight is the same for a stem, which counts a fifth.
func stemWeight(w float64) uint32 {
	return max(1, uint32(float32(float64(float32(w))*0.2)))
}

// Load reads key's value as idx indexes it; ok is false when the value is
// not of the index's type. full keeps the content for replies.
func (idx *Index) Load(key string, entry *store.Entry, full bool) (*Document, bool) {
	doc, f := idx.load(key, entry, full, false)
	if f != nil && !f.kept {
		return nil, false
	}
	return doc, doc != nil
}

// loadFailure is why RediSearch fails to index a document: the schema
// field it failed on (by position) and RediSearch's error text.
type loadFailure struct {
	field int
	msg   string
	// kept marks a failure that leaves the document indexed (a GEOSHAPE
	// value RediSearch cannot read).
	kept bool
}

// load is Load that also reports why a document fails. check only checks
// the values, without tokenizing the text.
func (idx *Index) load(key string, entry *store.Entry, full, check bool) (*Document, *loadFailure) {
	var kept *loadFailure
	value := entry.Value
	doc := &Document{Key: key, entry: entry, value: value, full: full, fields: make([]docField, len(idx.Fields))}
	values := make([][]string, len(idx.Fields))
	var jsonVecs [][]*store.JNode
	// lastPos is the tokenizer's last position in the document, and ord
	// the TEXT tokens so far.
	var lastPos, ord uint32
	// language is the document's: its LANGUAGE_FIELD's, or the index's.
	language := idx.Language
	switch v := value.(type) {
	case *store.HashValue:
		if idx.JSON {
			return nil, nil
		}
		v.RLock()
		if full {
			v.Range(func(f string, val []byte) bool {
				doc.Fields = append(doc.Fields, [2]string{f, string(val)})
				return true
			})
		}
		for i, f := range idx.Fields {
			if val, ok := v.Get(f.Identifier); ok {
				values[i] = []string{string(val)}
			}
		}
		keep := idx.passesFilter(key, func(path string) (string, bool, bool) {
			val, ok := v.Get(path)
			return string(val), false, ok
		})
		if idx.HasScoreField {
			if val, ok := v.Get(idx.ScoreField); ok {
				if f, ok := RedisString2d(string(val)); ok {
					doc.score, doc.scoreSet = f, true
				}
			}
		}
		if idx.HasPayloadField {
			if val, ok := v.Get(idx.PayloadField); ok {
				doc.payload, doc.hasPayload = string(val), true
			}
		}
		if idx.HasLanguageField {
			if val, ok := v.Get(idx.LanguageField); ok && rsLanguageNames[strings.ToLower(string(val))] {
				language = strings.ToLower(string(val))
			}
		}
		v.RUnlock()
		if !keep {
			return nil, nil
		}
	case *store.JSONValue:
		if !idx.JSON {
			return nil, nil
		}
		v.RLock()
		root := v.Root
		jsonVecs = make([][]*store.JNode, len(idx.Fields))
		for i, f := range idx.Fields {
			ms := f.path.Eval(root)
			if f.Type == FieldVector {
				for _, m := range ms {
					jsonVecs[i] = append(jsonVecs[i], m.Node)
				}
				continue
			}
			vals, msg := jsonFieldValues(f.Type, ms)
			// A SORTABLE field's sorting vector keeps an array's first
			// value, which an empty array lacks: RediSearch fails it.
			if msg == "" && f.Sortable && len(ms) == 1 && ms[0].Node.Kind == store.JArray && len(ms[0].Node.Arr) == 0 {
				msg = "Failed to get value from iterator"
			}
			if msg != "" {
				// RediSearch fails a document whose value the field's
				// type cannot hold, and leaves it out of the index.
				v.RUnlock()
				return nil, &loadFailure{field: i, msg: msg}
			}
			values[i] = vals
		}
		if full {
			doc.JSON = root.Clone()
		}
		keep := idx.passesFilter(key, func(path string) (string, bool, bool) {
			p, err := parseJSONPathCached(path)
			if err != nil {
				return "", false, false
			}
			ms := p.Eval(root)
			if len(ms) == 0 {
				return "", false, false
			}
			n := ms[0].Node
			return jsonOut(n), n.Kind == store.JInt || n.Kind == store.JUint || n.Kind == store.JFloat, true
		})
		first := func(path string) *store.JNode {
			if path == "" {
				return nil
			}
			p, err := parseJSONPathCached(path)
			if err != nil {
				return nil
			}
			if ms := p.Eval(root); len(ms) > 0 {
				return ms[0].Node
			}
			return nil
		}
		if n := first(idx.ScoreField); idx.HasScoreField && n != nil {
			if f, err := strconv.ParseFloat(jsonOut(n), 64); err == nil && (n.Kind == store.JInt || n.Kind == store.JUint || n.Kind == store.JFloat) {
				doc.score, doc.scoreSet = f, true
			}
		}
		if n := first(idx.LanguageField); idx.HasLanguageField && n != nil && n.Kind == store.JString {
			if l := strings.ToLower(n.Str); rsLanguageNames[l] {
				language = l
			}
		}
		v.RUnlock()
		if !keep {
			return nil, nil
		}
	default:
		return nil, nil
	}
	doc.lang = language
	stemming := snowball.Has(language)
	if idx.suffixMask() != 0 {
		doc.termOrder = []string{}
	}
	for i := range idx.Fields {
		if idx.JSON && idx.Fields[i].Type == FieldNumeric {
			// A JSON number is no string to count.
			continue
		}
		for _, v := range values[i] {
			doc.fwdChars += len(v)
		}
	}
	for i := range idx.Fields {
		f := &idx.Fields[i]
		df := &doc.fields[i]
		if full || f.Sortable {
			df.raw = values[i]
		}
		switch f.Type {
		case FieldNumeric:
			// A value that is not a number fails the whole document, which
			// RediSearch then leaves out of the index.
			for _, raw := range values[i] {
				n, err := parseIndexNumber(raw)
				if err != nil {
					return nil, &loadFailure{field: i, msg: "Invalid numeric value: '" + raw + "'"}
				}
				df.nums = append(df.nums, n)
			}
		case FieldVector:
			if jsonVecs != nil {
				for _, n := range jsonVecs[i] {
					if n.Kind == store.JNull {
						// A null leaves the document without a vector.
						continue
					}
					vec, msg := f.Vector.jsonVectorErr(n)
					if msg != "" {
						return nil, &loadFailure{field: i, msg: msg}
					}
					df.vec = vec
				}
				continue
			}
			for _, raw := range values[i] {
				vec, ok := f.Vector.decode([]byte(raw))
				if !ok {
					return nil, &loadFailure{field: i, msg: "Could not add vector with blob size " + strconv.Itoa(len(raw)) + " (expected size " + strconv.Itoa(f.Vector.blobSize()) + ")"}
				}
				df.vec = vec
			}
		case FieldGeoShape:
			if len(values[i]) > 0 {
				// An invalid shape is an indexing failure: the document
				// has none, as in RediSearch.
				if msg := wktTypeError(values[i][0]); msg != "" {
					// RediSearch counts the failure and keeps the document,
					// without the shape.
					if kept == nil {
						kept = &loadFailure{field: i, msg: msg, kept: true}
					}
				} else if s, err := parseWKT(values[i][0]); err == nil {
					if s.sph = f.CoordSystem == "SPHERICAL"; s.valid() {
						df.shape = s
					}
				}
			}
		case FieldGeo:
			for _, raw := range values[i] {
				// A value RediSearch's parseGeo cannot read, or out of the
				// geohash's range, fails the document.
				lon, lat, msg := parseGeoValue(raw)
				if msg != "" {
					return nil, &loadFailure{field: i, msg: msg}
				}
				df.nums = append(df.nums, lon, lat)
			}
		case FieldTag:
			for _, raw := range values[i] {
				for _, tag := range strings.Split(raw, string(f.Separator)) {
					tag = strings.TrimSpace(tag)
					if tag == "" && !f.IndexEmpty {
						// An empty tag is indexed only with INDEXEMPTY.
						continue
					}
					if !f.CaseSensitive {
						tag = strings.ToLower(tag)
					}
					df.strs = append(df.strs, tag)
				}
			}
		case FieldText:
			if f.NoIndex || check {
				continue
			}
			bit, w, sw := fieldBit(i), termWeight(f.Weight), stemWeight(f.Weight)
			// Positions run on across the document's fields; the values of
			// a multi-value field lie MULTI_TEXT_SLOP apart.
			gap := uint32(0)
			if len(values[i]) > 1 {
				gap = uint32(max(multiTextSlop()-1, 0))
			}
			for vi, raw := range values[i] {
				if vi > 0 {
					lastPos += gap
				}
				if raw == "" {
					// The tokenizer gives an empty value one empty token,
					// which takes a position, and with INDEXEMPTY is the
					// empty term that '' and an empty parameter look for.
					lastPos++
					if f.IndexEmpty {
						doc.addTerm("", w, bit)
						doc.length += w
					}
				}
				for _, t := range Tokenize(raw) {
					if idx.Stopwords[t] {
						continue
					}
					lastPos++
					if extra := lastPos - ord - 1; extra != 0 && (len(doc.gaps) == 0 || doc.gaps[len(doc.gaps)-1].extra != extra) {
						doc.gaps = append(doc.gaps, posGap{ord, extra})
					}
					ord++
					df.strs = append(df.strs, t)
					doc.addTerm(t, w, bit)
					doc.length += w
					if stemming && !f.NoStem && len(t) >= minStemLength() {
						if st, _ := snowball.Stem(language, t); st != t {
							doc.addTerm("+"+st, sw, bit)
						}
					}
					for _, g := range idx.synonymGroups(t) {
						doc.addTerm(g, w, bit)
					}
					if f.Phonetic && len(t) >= minPhoneticLength() {
						if code := phoneticCode(t); code != "" {
							doc.addTerm(code, w, bit)
						}
					}
				}
			}
		}
	}
	return doc, kept
}

// parseIndexNumber reads a NUMERIC field's value as RediSearch does, with
// Redis' strtod: hex and inf too, not NaN, spaces or a value out of range.
func parseIndexNumber(s string) (float64, error) {
	f, ok := RedisString2d(s)
	if !ok {
		return 0, strconv.ErrSyntax
	}
	return f, nil
}

// parseGeoValue is RediSearch's parseGeo and its geohash range check:
// longitude and latitude split at the first space or comma, each read
// whole by fast_float.
func parseGeoValue(s string) (lon, lat float64, msg string) {
	if len(s) > 128 {
		return 0, 0, "Geo string cannot be longer than 128 bytes"
	}
	i := strings.IndexAny(s, " ,")
	if i < 0 {
		return 0, 0, "Invalid geo string"
	}
	lon, ok1 := FastFloatWhole(s[:i])
	lat, ok2 := FastFloatWhole(s[i+1:])
	if !ok1 || !ok2 {
		return 0, 0, "Invalid geo string"
	}
	if lon > 180 || lon < -180 || lat > 85.05112878 || lat < -85.05112878 {
		return 0, 0, "Invalid geo coordinates: " + cFormatF(lon) + ", " + cFormatF(lat)
	}
	return lon, lat, ""
}

// cFormatF is C's %f.
func cFormatF(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case f != f:
		return "nan"
	}
	return strconv.FormatFloat(f, 'f', 6, 64)
}

// wktTypeError is the error RediSearch's WKT reader (boost.geometry's)
// gives a GEOSHAPE value it reads no point or polygon from, or "". It
// names the errors of boost's reader (its tokens split at spaces, with
// "(", ")" and "," tokens of their own) but for a polygon's validity
// beyond its ring sizes.
func wktTypeError(s string) string {
	const prefix = "Error indexing geoshape: "
	var keyword string
	switch {
	case strings.HasPrefix(s, "POINT"):
		keyword = "POINT"
	case strings.HasPrefix(s, "POLYGON"):
		keyword = "POLYGON"
	default:
		return prefix + "unknown geometry type"
	}
	var toks []string
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ', '\n', '\t', '\r':
			i++
		case '(', ')', ',':
			toks = append(toks, s[i:i+1])
			i++
		default:
			j := i
			for j < len(s) && !strings.ContainsRune(" \n\t\r(),", rune(s[j])) {
				j++
			}
			toks = append(toks, s[i:j])
			i = j
		}
	}
	if toks[0] != keyword {
		return prefix + "Should start with '" + keyword + "'' in (" + s + ")"
	}
	pos := 1
	at := func() string {
		if pos < len(toks) {
			return " at '" + toks[pos] + "'"
		}
		return ""
	}
	expect := func(tok string) string {
		if pos < len(toks) && toks[pos] == tok {
			pos++
			return ""
		}
		return prefix + "Expected '" + tok + "'" + at() + " in '" + s + "'"
	}
	// coords reads a point's coordinates: two numbers, or fewer before a
	// closing token.
	coords := func() string {
		for n := 0; n < 2 && pos < len(toks) && toks[pos] != ")" && toks[pos] != ","; n++ {
			if _, err := strconv.ParseFloat(toks[pos], 64); err != nil {
				return prefix + "bad lexical cast: source type value could not be interpreted as target" + at() + " in '" + s + "'"
			}
			pos++
		}
		return ""
	}
	if pos < len(toks) && strings.EqualFold(toks[pos], "EMPTY") {
		pos++
	} else {
		if msg := expect("("); msg != "" {
			return msg
		}
		if keyword == "POINT" {
			if msg := coords(); msg != "" {
				return msg
			}
		} else {
			for {
				if msg := expect("("); msg != "" {
					return msg
				}
				points := 0
				for {
					if msg := coords(); msg != "" {
						return msg
					}
					points++
					if pos < len(toks) && toks[pos] == "," {
						pos++
						continue
					}
					break
				}
				if msg := expect(")"); msg != "" {
					return msg
				}
				if points < 4 {
					return prefix + "invalid geometry: Geometry has too few points"
				}
				if pos < len(toks) && toks[pos] == "," {
					pos++
					continue
				}
				break
			}
		}
		if msg := expect(")"); msg != "" {
			return msg
		}
	}
	if pos < len(toks) {
		return prefix + "Too many tokens" + at() + " in '" + s + "'"
	}
	return ""
}

func (d *Document) addTerm(t string, freq uint32, bit uint64) {
	if d.terms == nil {
		d.terms = make(map[string]termFreq)
	}
	tf, seen := d.terms[t]
	if !seen && d.termOrder != nil {
		d.termOrder = append(d.termOrder, t)
	}
	tf.freq += freq
	tf.mask |= bit
	d.terms[t] = tf
}

// JSON type errors RediSearch's FieldSpec_CheckJsonType gives a value of
// a type the field cannot hold.
const (
	jsonErrString  = "Invalid JSON type: String type can represent only TEXT, TAG, GEO or GEOMETRY field"
	jsonErrNumeric = "Invalid JSON type: Numeric type can represent only NUMERIC field"
	jsonErrBool    = "Invalid JSON type: Boolean type can be represent only TAG field"
	jsonErrArray   = "Invalid JSON type: Array type cannot represent GEOMETRY field"
	jsonErrObject  = "Invalid JSON type: Object type can represent only GEOMETRY fields"
	jsonErrText    = "TEXT/TAG fields can only contain strings or nulls"
	jsonErrNums    = "NUMERIC fields can only contain numeric or nulls"
)

// jsonTypeError is FieldSpec_CheckJsonType: "" when a field of type t can
// hold a value of n's type.
func jsonTypeError(t FieldType, n *store.JNode) string {
	switch n.Kind {
	case store.JString:
		if t == FieldText || t == FieldTag || t == FieldGeo || t == FieldGeoShape {
			return ""
		}
		return jsonErrString
	case store.JInt, store.JUint, store.JFloat:
		if t == FieldNumeric {
			return ""
		}
		return jsonErrNumeric
	case store.JBool:
		if t == FieldTag {
			return ""
		}
		return jsonErrBool
	case store.JArray:
		if t == FieldGeoShape {
			return jsonErrArray
		}
		return ""
	case store.JObject:
		if t == FieldGeoShape {
			return ""
		}
		return jsonErrObject
	}
	return ""
}

// jsonFieldValues returns the values a JSON field's matches give: one
// value of a type the field can hold (a string for TEXT, TAG and GEO, a
// number for NUMERIC, a boolean for TAG, an array of those or nulls, a
// null); several matches each a string (or number, for NUMERIC) or null.
// For a value the field cannot hold, which fails the document, it returns
// RediSearch's error text.
func jsonFieldValues(t FieldType, ms []store.JSONMatch) ([]string, string) {
	textual := t == FieldText || t == FieldTag || t == FieldGeo
	// item is a value of an array or of several matches.
	item := func(n *store.JNode) ([]string, string) {
		switch n.Kind {
		case store.JNull:
			return nil, ""
		case store.JString:
			if textual {
				return []string{n.Str}, ""
			}
		case store.JInt, store.JUint, store.JFloat:
			if t == FieldNumeric {
				return []string{string(store.AppendJSON(nil, n))}, ""
			}
		}
		if t == FieldNumeric {
			return nil, jsonErrNums
		}
		return nil, jsonErrText
	}
	if len(ms) == 1 {
		n := ms[0].Node
		if msg := jsonTypeError(t, n); msg != "" {
			return nil, msg
		}
		switch n.Kind {
		case store.JNull:
			return nil, ""
		case store.JString:
			return []string{n.Str}, ""
		case store.JInt, store.JUint, store.JFloat:
			return []string{string(store.AppendJSON(nil, n))}, ""
		case store.JBool:
			if n.Bool {
				return []string{"true"}, ""
			}
			return []string{"false"}, ""
		case store.JObject:
			return nil, ""
		case store.JArray:
			var out []string
			for _, e := range n.Arr {
				v, msg := item(e)
				if msg != "" {
					return nil, msg
				}
				out = append(out, v...)
			}
			return out, ""
		}
		return nil, ""
	}
	if !textual && t != FieldNumeric {
		if len(ms) == 0 {
			return nil, ""
		}
		return nil, jsonErrArray
	}
	var out []string
	for _, m := range ms {
		v, msg := item(m.Node)
		if msg != "" {
			return nil, msg
		}
		out = append(out, v...)
	}
	return out, ""
}

// HashField returns a hash field of a full document.
func (d *Document) HashField(name string) (string, bool) {
	for _, kv := range d.Fields {
		if kv[0] == name {
			return kv[1], true
		}
	}
	return "", false
}

// tokenSeparators are the bytes that split text into tokens, as
// RediSearch's tokenizer has them; a backslash escapes one.
var tokenSeparators = func() (t [256]bool) {
	for _, c := range []byte(" \t,./(){}[]:;~!@#$%^&*-=+|'`\"<>?") {
		t[c] = true
	}
	return t
}()

// Tokenize splits text into lower-case terms, as RediSearch does: at the
// separators, dropping escaping backslashes, unescaped blanks and control
// characters from each token.
func Tokenize(text string) []string {
	var out []string
	for _, sp := range tokenSpans(text) {
		out = append(out, sp.tok)
	}
	return out
}

// span is a token and the offset and text it was read from.
type span struct {
	start int
	raw   string
	tok   string
}

func tokenSpans(text string) []span {
	var out []span
	start, escaped := 0, false
	for i := 0; i <= len(text); i++ {
		if i < len(text) {
			c := text[i]
			if !tokenSeparators[c] || escaped {
				escaped = !escaped && c == '\\'
				continue
			}
		}
		if t := normalizeToken(text[start:i]); t != "" {
			out = append(out, span{start, text[start:i], t})
		}
		start, escaped = i+1, false
	}
	return out
}

func normalizeToken(s string) string {
	var b []byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case (c == ' ' || c == '\t') && !escaped || c < 0x20 || c == 0x7f:
		case c == '\\' && !escaped:
			escaped = true
			continue
		default:
			b = append(b, c)
		}
		escaped = false
	}
	return strings.ToLower(string(b))
}

// QueryOptions change how a query is read.
type QueryOptions struct {
	Dialect  int
	InFields []string
	// InKeys are INKEYS's keys; nil without INKEYS.
	InKeys []string
	Params map[string]string
	// Scorer is the SCORER, "" for the default (see scorers.go).
	Scorer string
	// Extra holds what few queries take: their PAYLOAD and FILTERs.
	Extra *QueryExtras
	// Slop (with HasSlop) and InOrder are SLOP and INORDER: the terms of
	// every intersection lie within Slop other terms, in the query's order.
	Slop        int
	HasSlop     bool
	InOrder     bool
	Verbatim    bool
	NoStopwords bool
	// MatchedTerms has Search list each hit's matched terms.
	MatchedTerms bool
	// ExplainScore asks for each hit's score explanation (EXPLAINSCORE).
	ExplainScore bool
	// RediSearch810 scores as RediSearch 8.10 does (FT.HYBRID): BM25's
	// IDF in double precision, and unions keep every child a skip stops
	// on.
	RediSearch810 bool
	// NoTagScore scores tags as 0, as FT.HYBRID's text subquery does.
	NoTagScore bool
}

// EmptyNode is RediSearch's NULL node, which matches nothing and
// FT.EXPLAIN prints as <empty>.
func EmptyNode() Node {
	n := newNode(qIDs)
	n.keys, n.null = map[string]bool{}, true
	return n
}

// QueryExtras are QueryOptions few queries use.
type QueryExtras struct {
	// Payload is the query's PAYLOAD, for the HAMMING scorer; nil without
	// one.
	Payload *string
	// Filters are FT.SEARCH's FILTER and GEOFILTER nodes, which
	// RediSearch puts in front of the query, numeric ones first.
	Filters []Node
	// Language is the query's LANGUAGE (lowercase), whose stemmer expands
	// its terms; the index's language without one.
	Language string
}

// ErrSyntax is a query syntax error, in RediSearch's words.
type ErrSyntax struct {
	Offset int
	Near   string
}

func (e *ErrSyntax) Error() string {
	return fmt.Sprintf("Syntax error at offset %d near %s", e.Offset, e.Near)
}

// ParseQuery parses a RediSearch query against idx: in the default
// dialect with RediSearch's own grammar, then adds the stems of its terms.
func ParseQuery(idx *Index, q string, opts QueryOptions) (Node, error) {
	var n Node
	var err error
	if opts.Dialect == 0 {
		opts.Dialect = DefaultDialect()
	}
	if idx.usage != nil && opts.Dialect >= 1 && opts.Dialect <= 4 {
		idx.usage.dialects.Or(1 << (opts.Dialect - 1))
	}
	if opts.Dialect <= 1 {
		n, err = parseDialect1(idx, q, opts)
	} else {
		n, err = parseDialect2(idx, q, opts)
		if err == nil && n != nil && len(opts.InFields) > 0 {
			var mask uint64
			for _, f := range opts.InFields {
				mask |= idx.textFieldBit(f)
			}
			n.applyInFields(mask)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := idx.validate(n, opts.HasSlop && opts.Slop >= 0 || opts.InOrder); err != nil {
		return nil, err
	}
	if opts.Extra != nil && n != nil {
		for _, f := range opts.Extra.Filters {
			n = idx.setFilterNode(n, f, opts)
		}
	}
	if opts.InKeys != nil && n != nil {
		n = idx.withInKeys(n, opts)
	}
	if opts.HasSlop || opts.InOrder {
		applySlop(n, opts)
	}
	if !opts.Verbatim {
		lang := idx.Language
		if opts.Extra != nil && opts.Extra.Language != "" {
			lang = opts.Extra.Language
		}
		idx.expand(&n, lang)
	}
	return n, nil
}

var errIndexEmpty = errors.New("Use `INDEXEMPTY` in field creation in order to index and query for empty strings") //nolint:staticcheck // RediSearch's reply text

// indexEmptyIn reports whether mask holds a TEXT field with INDEXEMPTY.
func (idx *Index) indexEmptyIn(mask uint64) bool {
	for i := range idx.Fields {
		f := &idx.Fields[i]
		if f.Type == FieldText && f.IndexEmpty && mask&fieldBit(i) != 0 {
			return true
		}
	}
	return false
}

// CheckEmptyTags refuses FT.SEARCH's search for the empty tag of a TAG
// field without INDEXEMPTY; FT.EXPLAIN shows it and FT.AGGREGATE finds
// nothing, as in RediSearch.
func (idx *Index) CheckEmptyTags(n *qnode) error {
	if n == nil {
		return nil
	}
	if n.typ == qTag {
		if f := idx.Field(n.field); f != nil && !f.IndexEmpty && hasEmptyToken(n) {
			return errIndexEmpty
		}
		return nil
	}
	for _, c := range n.children {
		if err := idx.CheckEmptyTags(c); err != nil {
			return err
		}
	}
	return nil
}

// hasEmptyToken reports whether a tag query looks for the empty tag.
func hasEmptyToken(n *qnode) bool {
	if n.typ == qToken && n.str == "" {
		return true
	}
	for _, c := range n.children {
		if hasEmptyToken(c) {
			return true
		}
	}
	return false
}

// validate checks what RediSearch checks of a parsed query; ordered tells
// that the query has SLOP or INORDER.
func (idx *Index) validate(n Node, ordered bool) error {
	if n == nil {
		return nil
	}
	if n.typ == qPhrase && (ordered || n.slopAttr || n.inOrderSet) {
		// INFIELDS does not narrow the fields checked.
		mask := n.mask
		if n.inFields {
			mask = n.scopeMask
		}
		if err := idx.checkOrder(mask); err != nil {
			return err
		}
	}
	// An empty term of a field without INDEXEMPTY is refused when the
	// query is parsed; '' over every field is not (it matches nothing).
	if n.typ == qToken && n.str == "" && n.mask != allFields && !idx.indexEmptyIn(n.mask) {
		return errIndexEmpty
	}
	if n.phonetic != 0 && !idx.phoneticIn(n.mask) {
		return errors.New("field does not support phonetics") //nolint:staticcheck // RediSearch's reply text
	}
	if n.typ == qNumeric && n.lo > n.hi {
		return fmt.Errorf("Invalid numeric range (min > max): @%s:[%s %s]", n.field, cfmtF(n.lo), cfmtF(n.hi)) //nolint:staticcheck // RediSearch's reply text
	}
	if n.typ == qVector {
		if f := idx.Field(n.field); f != nil && f.Vector != nil {
			if err := checkVectorAttrs(f.Vector, n); err != nil {
				return err
			}
		}
	}
	for _, c := range n.children {
		if err := idx.validate(c, ordered); err != nil {
			return err
		}
	}
	return nil
}

// checkOrder refuses SLOP and INORDER over a JSON TEXT field whose values
// have no defined order.
func (idx *Index) checkOrder(mask uint64) error {
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.undefinedOrder && mask&fieldBit(i) != 0 {
			return errors.New("slop/inorder are not supported for field with undefined ordering `" + f.Name + "`") //nolint:staticcheck // RediSearch's reply text
		}
	}
	return nil
}

//nolint:staticcheck // RediSearch's reply texts
var errGeoUnit = errors.New("Invalid GeoFilter unit")

var geoUnits = map[string]float64{"m": 0.001, "km": 1, "mi": 1.609344, "ft": 0.0003048}

func geoNode(field string, lon, lat, radius float64, unit string) (Node, error) {
	if _, ok := geoUnits[strings.ToLower(unit)]; !ok {
		return nil, errGeoUnit
	}
	n := newNode(qGeo)
	n.field, n.lon, n.lat, n.radius, n.unit = field, lon, lat, radius, strings.ToLower(unit)
	return n, nil
}

// NumericFilter and GeoFilter build the nodes of FT.SEARCH's FILTER and
// GEOFILTER options.
func NumericFilter(field string, lo, hi float64, loIncl, hiIncl bool) Node {
	n := newNode(qNumeric)
	n.field, n.lo, n.hi, n.loIncl, n.hiIncl = field, lo, hi, loIncl, hiIncl
	return n
}

func GeoFilter(field string, lon, lat, radius float64, unit string) (Node, error) {
	return geoNode(field, lon, lat, radius, unit)
}

// And joins nodes into one that requires all of them.
func And(nodes ...Node) Node {
	for _, n := range nodes {
		if n == nil {
			return nil
		}
	}
	return newNode(qPhrase).add(nodes...)
}

// Match reports whether doc satisfies n and the score it earns there:
// RediSearch's BM25STD, a sum over the index terms the document matched.
func (idx *Index) Match(n Node, doc *Document, opts QueryOptions, stats *Stats) (bool, float64) {
	if n == nil {
		return false, 0
	}
	switch n.typ {
	case qWildcard:
		return true, stats.bm25(1, 1, doc) * n.weight
	case qPhrase:
		if len(n.children) > 1 && n.mask == 0 {
			// RediSearch's intersection keeps a match only if it is in one of
			// the intersection's fields (a NOT, a number or a tag is in all):
			// limited to no field (@title:(@body:(...))), it keeps none. A
			// single clause is not an intersection there.
			return false, 0
		}
		total := 0.0
		for _, c := range n.children {
			ok, s := idx.Match(c, doc, opts, stats)
			if !ok {
				return false, 0
			}
			total += s
		}
		if n.exact && !idx.exactPhrase(n, doc) {
			return false, 0
		}
		if !n.exact && (n.hasSlop || n.inOrder) && stats.slopDocs == nil && !idx.phraseWithin(n, doc) {
			return false, 0
		}
		return true, total * n.weight
	case qIDs:
		// A virtual result: it scores nothing.
		return n.keys[doc.Key], 0
	case qUnion:
		matched, total := false, 0.0
		for _, c := range n.children {
			if ok, s := idx.Match(c, doc, opts, stats); ok {
				matched, total = true, total+s
			}
		}
		return matched, total * n.weight
	case qToken:
		tf, ok := doc.terms[n.str]
		if !ok || tf.mask&n.mask == 0 {
			return false, 0
		}
		return true, stats.termScore(n.str, tf.freq, doc) * n.weight
	case qVector:
		f := idx.Field(n.field)
		if f == nil || f.Vector == nil || stats.vectors == nil {
			return false, 0
		}
		vec := doc.field(f.pos).vec
		return vec != nil && f.Vector.distance(vec, stats.vectors[n]) <= n.radius, 0
	case qGeoShape:
		f := idx.Field(n.field)
		if f == nil || f.Type != FieldGeoShape || n.shape == nil {
			return false, 0
		}
		s := doc.field(f.pos).shape
		return s != nil && geoshapeMatch(n.dist, s, n.shape), 0
	case qMissing:
		f := idx.Field(n.field)
		if f == nil {
			return false, 0
		}
		df := doc.field(f.pos)
		return len(df.strs) == 0 && len(df.nums) == 0 && df.vec == nil && len(df.raw) == 0, 0
	case qPrefix, qFuzzy, qWildcardQuery:
		// A union that stops at its first term the document holds.
		for _, t := range n.terms {
			if tf, ok := doc.terms[t]; ok && tf.mask&n.mask != 0 {
				return true, stats.termScore(t, tf.freq, doc) * n.weight
			}
		}
		return false, 0
	case qNot:
		ok, _ := idx.Match(n.children[0], doc, opts, stats)
		return !ok, 0
	case qOptional:
		if ok, s := idx.Match(n.children[0], doc, opts, stats); ok {
			return true, s * n.weight
		}
		return true, 0
	case qNumeric:
		f := idx.Field(n.field)
		if f == nil || f.Type != FieldNumeric {
			return false, 0
		}
		for _, v := range doc.field(f.pos).nums {
			if (v > n.lo || v == n.lo && n.loIncl) && (v < n.hi || v == n.hi && n.hiIncl) {
				return true, 0
			}
		}
		return false, 0
	case qTag:
		return idx.matchTag(n, doc, stats)
	case qGeo:
		f := idx.Field(n.field)
		if f == nil || f.Type != FieldGeo {
			return false, 0
		}
		km := n.radius * geoUnits[n.unit]
		coords := doc.field(f.pos).nums
		for i := 0; i+1 < len(coords); i += 2 {
			if haversineKm(n.lon, n.lat, coords[i], coords[i+1]) <= km {
				return true, 0
			}
		}
		return false, 0
	}
	return false, 0
}

func haversineKm(lon1, lat1, lon2, lat2 float64) float64 {
	const r = 6372.797560856
	rad := math.Pi / 180
	dLat, dLon := (lat2-lat1)*rad, (lon2-lon1)*rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}

// Stats are the corpus figures BM25 scoring needs: the number of documents
// and their total length, and an index term's or a tag's document count.
type Stats struct {
	Docs     int
	total    uint64
	termDocs func(term string) int
	tagDocs  func(pos int, tag string) int
	// score is the documents' score, the index's default score.
	score float64
	// vectors are the query vectors of a query's vector ranges.
	vectors map[*qnode][]float64
	// v810 scores as RediSearch 8.10 does: BM25's IDF in double
	// precision, and a union a skip passed keeps every child at the
	// document it stopped on.
	v810 bool
	// noTagScore leaves tags out of scores, as RediSearch 8.10's tag
	// readers do when they skip rich results (FT.HYBRID's text subquery).
	noTagScore bool
	// slopDocs are the documents the iterators found where SLOP or
	// INORDER apply: they decide, on the results they read.
	slopDocs map[*Document]bool
}

func (s *Stats) add(d *Document, sign int) {
	s.Docs += sign
	if sign > 0 {
		s.total += uint64(d.length)
	} else {
		s.total -= uint64(d.length)
	}
}

func (s *Stats) avgLen() float64 {
	if s.Docs == 0 {
		return 0
	}
	return float64(s.total) / float64(s.Docs)
}

// idf is BM25's inverse document frequency of a term n documents hold,
// computed in single precision as RediSearch does.
func (s *Stats) idf(n int) float64 {
	total := max(s.Docs, n)
	if s.v810 {
		return cmath.Log(1 + (float64(total-n)+0.5)/(float64(n)+0.5))
	}
	return logF32(1 + (float32(total-n)+0.5)/(float32(n)+0.5))
}

// logF32 is C's log of a single-precision argument, cached: the IDF
// arguments repeat from query to query.
var (
	logCache     sync.Map
	logCacheSize atomic.Int64
)

func logF32(x float32) float64 {
	if v, ok := logCache.Load(x); ok {
		return v.(float64)
	}
	v := cmath.Log(float64(x))
	if logCacheSize.Add(1) > 1<<16 {
		logCache.Clear()
		logCacheSize.Store(1)
	}
	logCache.Store(x, v)
	return v
}

func (s *Stats) termScore(term string, freq uint32, doc *Document) float64 {
	return s.bm25(s.idf(s.termDocs(term)), float64(freq), doc)
}

// bm25 is one term's BM25STD score, with RediSearch's single-precision
// constants (k1 1.2, b 0.75) and the document score applied.
func (s *Stats) bm25(idf, f float64, doc *Document) float64 {
	const k1, b = float32(1.2), float32(0.75)
	norm := float64(1-b) + float64(b*float32(doc.length))/s.avgLen()
	return s.docScore(doc) * (idf * f * float64(k1+1) / (f + float64(k1)*norm))
}

// jsonText is a JSON document as RETURN or LOAD * shows it.
func jsonText(doc *Document) string { return string(store.AppendJSON(nil, doc.JSON)) }

// jsonOut shows a JSON match: a string as its text, anything else as JSON.
func jsonOut(n *store.JNode) string {
	if n.Kind == store.JString {
		return n.Str
	}
	return string(store.AppendJSON(nil, n))
}

func parseJSONPathCached(s string) (*store.JSONPath, error) { return store.ParseJSONPath(s) }

// withInKeys adds INKEYS's id list to the query as RediSearch's
// setFilterNode does: the first child of an intersection at the root (which
// then counts its slop with it), otherwise in an intersection with the
// root, limited to INFIELDS's fields.
func (idx *Index) withInKeys(n *qnode, opts QueryOptions) *qnode {
	ids := newNode(qIDs)
	ids.keys = make(map[string]bool, len(opts.InKeys))
	for _, k := range opts.InKeys {
		ids.keys[k] = true
	}
	ids.keyList = opts.InKeys
	return idx.setFilterNode(n, ids, opts)
}

// setFilterNode is RediSearch's: a filter leads the root's intersection,
// or a KNN query's filter, or an intersection made for it.
func (idx *Index) setFilterNode(n, ids *qnode, opts QueryOptions) *qnode {
	if n.typ == qPhrase {
		n.children = append([]*qnode{ids}, n.children...)
		return n
	}
	if n.typ == qVector && n.knn {
		if len(n.children) == 0 {
			n.children = []*qnode{ids}
			return n
		}
		n.children[0] = newNode(qPhrase).add(ids, n.children[0])
		return n
	}
	root := newNode(qPhrase).add(ids, n)
	if len(opts.InFields) > 0 {
		var mask uint64
		for _, f := range opts.InFields {
			mask |= idx.textFieldBit(f)
		}
		root.mask = mask
	}
	return root
}

// passesFilter is SchemaRule_ShouldIndex's FILTER: the expression over
// the properties it names, each loaded by its schema field's path (or as
// it is named) as a string, a JSON number as a number, and __key as the
// key. A document it fails on, or that it cannot evaluate, is not
// indexed.
func (idx *Index) passesFilter(key string, get func(path string) (value string, isNum, ok bool)) bool {
	if !idx.HasFilter {
		return true
	}
	expr := idx.filterParsed
	if expr == nil {
		return true
	}
	r := &Row{idx: idx}
	for _, prop := range expr.Properties() {
		name, path := prop, prop
		for i := range idx.Fields {
			if f := &idx.Fields[i]; f.Name == prop || f.Identifier == prop {
				name, path = f.Name, f.Identifier
				break
			}
		}
		if path == "__key" {
			r.Set(name, key)
			continue
		}
		v, isNum, ok := get(path)
		switch {
		case !ok:
		case isNum:
			r.SetNumber(name, v)
		default:
			r.Set(name, v)
		}
	}
	keep, ok := expr.Keep(r, &EvalState{})
	return ok && keep
}

// rsLanguageNames are the languages RediSearch knows (RSLanguage_Find).
var rsLanguageNames = map[string]bool{
	"arabic": true, "armenian": true, "basque": true, "catalan": true, "danish": true, "dutch": true,
	"english": true, "finnish": true, "french": true, "german": true, "greek": true, "hindi": true,
	"hungarian": true, "indonesian": true, "irish": true, "italian": true, "lithuanian": true,
	"nepali": true, "norwegian": true, "portuguese": true, "romanian": true, "russian": true,
	"serbian": true, "spanish": true, "swedish": true, "tamil": true, "turkish": true, "yiddish": true,
	"chinese": true,
}

// docScore is the document's score: its SCORE_FIELD's, or the index's.
func (s *Stats) docScore(d *Document) float64 {
	if d != nil && d.scoreSet {
		return d.score
	}
	return s.score
}

// QueryNeedsScore is the scorer check of RediSearch's query optimizer
// (checkQueryTypes): a text term, prefix, fuzzy term or pattern anywhere a
// union, NOT, optional or unweighted intersection reaches needs scores; a
// wildcard, tags, numbers, geo, vectors and id lists do not.
func QueryNeedsScore(n Node) bool {
	if n == nil {
		return false
	}
	switch n.typ {
	case qToken, qPrefix, qFuzzy, qWildcardQuery:
		return true
	case qPhrase:
		if n.weight != 1 {
			return false
		}
	case qUnion, qNot, qOptional:
	default:
		return false
	}
	for _, c := range n.children {
		if QueryNeedsScore(c) {
			return true
		}
	}
	return false
}
