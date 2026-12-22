package vectorset

import (
	"bytes"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// maxAttrDepth is how deep the lists of an attribute may nest, counting the
// attribute's own value.
const maxAttrDepth = 1000

// attrReader reads JSON just far enough to find the attributes a filter names.
type attrReader struct {
	b []byte
	i int
}

// readFields appends to out the values of the named members of the object in
// doc, reading it once and no further than the last of them. The first of
// repeated members counts.
func readFields(doc []byte, names []string, out []value) ([]value, bool) {
	out = append(out, make([]value, len(names))...)
	found := make([]bool, len(names))
	missing := len(names)
	r := attrReader{b: doc}
	if !r.accept('{') {
		return nil, false
	}
	for {
		key, ok := r.quoted()
		if !ok || !r.accept(':') {
			return nil, false
		}
		want := -1
		for i, name := range names {
			if !found[i] && string(key) == name {
				want = i
				break
			}
		}
		if want < 0 {
			if !r.skip() {
				return nil, false
			}
		} else {
			if out[want], ok = r.value(1); !ok {
				return nil, false
			}
			found[want] = true
			if missing--; missing == 0 {
				return out, true
			}
		}
		if !r.accept(',') {
			return nil, false
		}
	}
}

// peek returns the next byte that is not white space, or 0 at the end.
func (r *attrReader) peek() byte {
	for r.i < len(r.b) && isSpace(r.b[r.i]) {
		r.i++
	}
	if r.i == len(r.b) {
		return 0
	}
	return r.b[r.i]
}

func (r *attrReader) accept(c byte) bool {
	if r.peek() != c {
		return false
	}
	r.i++
	return true
}

// quoted reads a string and returns what is between its quotes, escapes and
// all.
func (r *attrReader) quoted() ([]byte, bool) {
	if !r.accept('"') {
		return nil, false
	}
	for start := r.i; r.i < len(r.b); r.i++ {
		switch r.b[r.i] {
		case '\\':
			r.i++
		case '"':
			r.i++
			return r.b[start : r.i-1], true
		}
	}
	return nil, false
}

// scalar reads a number, true, false or null.
func (r *attrReader) scalar() (value, bool) {
	r.peek()
	start := r.i
	for r.i < len(r.b) {
		c := r.b[r.i]
		if !isDigit(c) && !isLetter(c) && c != '+' && c != '-' && c != '.' {
			break
		}
		r.i++
	}
	switch word := string(r.b[start:r.i]); word {
	case "true":
		return number(1), true
	case "false":
		return number(0), true
	case "null":
		return value{}, true
	case "":
		return value{}, false
	default:
		if last := word[len(word)-1]; isLetter(word[0]) || word[0] == '.' || !isDigit(last) && last != '.' {
			return value{}, false
		}
		f, err := strconv.ParseFloat(word, 64)
		return number(f), err == nil || math.IsInf(f, 0)
	}
}

// value reads any value but an object.
func (r *attrReader) value(depth int) (value, bool) {
	if depth > maxAttrDepth {
		return value{}, false
	}
	switch r.peek() {
	case '"':
		s, ok := r.quoted()
		return value{kind: kindString, str: unescape(s)}, ok
	case '[':
		r.i++
		v := value{kind: kindList}
		if r.accept(']') {
			return v, true
		}
		for {
			item, ok := r.value(depth + 1)
			if !ok {
				return value{}, false
			}
			v.list = append(v.list, item)
			if r.accept(']') {
				return v, true
			}
			if !r.accept(',') {
				return value{}, false
			}
		}
	}
	return r.scalar()
}

// skip passes over a value. It only matches up the brackets of a list or an
// object, which is all it takes to find its end.
func (r *attrReader) skip() bool {
	depth := 0
	for {
		switch r.peek() {
		case '"':
			if _, ok := r.quoted(); !ok {
				return false
			}
		case '[', '{':
			r.i++
			depth++
		case ']', '}':
			r.i++
			depth--
		case ',', ':':
			if depth == 0 {
				return false
			}
			r.i++
		default:
			if _, ok := r.scalar(); !ok {
				return false
			}
		}
		if depth <= 0 {
			return depth == 0
		}
	}
}

var escapes = map[byte]byte{'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

// unescape resolves JSON's escapes. A backslash before anything else stands
// for that character.
func unescape(s []byte) []byte {
	if bytes.IndexByte(s, '\\') < 0 {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out = append(out, s[i])
			continue
		}
		i++
		if s[i] == 'u' {
			if r, ok := hex4(s[i+1:]); ok {
				i += 4
				if utf16.IsSurrogate(r) && i+2 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
					if low, ok := hex4(s[i+3:]); ok {
						if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
							r = pair
							i += 6
						}
					}
				}
				out = utf8.AppendRune(out, r)
				continue
			}
		}
		if c, ok := escapes[s[i]]; ok {
			out = append(out, c)
		} else {
			out = append(out, s[i])
		}
	}
	return out
}

func hex4(s []byte) (rune, bool) {
	if len(s) < 4 {
		return 0, false
	}
	n, err := strconv.ParseUint(string(s[:4]), 16, 16)
	return rune(n), err == nil
}
