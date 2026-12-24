package search

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// cNaN is C's NAN, which Go's math.NaN() is not.
const cNaN = 0x7ff8000000000000

// parseGeoRS is RediSearch 8.10's parse_geo (its geo crate): "lon,lat" or
// "lon lat", split at the first comma or space, each side trimmed and read
// as Rust reads an f64; msg is the error it sets.
func parseGeoRS(s string) (lon, lat float64, msg string) {
	if !utf8.ValidString(s) {
		return 0, 0, "Invalid geo string: not valid UTF-8"
	}
	i := strings.IndexAny(s, ", ")
	if i < 0 {
		return 0, 0, "Invalid geo string: missing separator"
	}
	read := func(part string) (float64, string) {
		part = strings.TrimFunc(part, unicode.IsSpace)
		f, err := rustParseFloat(part)
		if err != "" {
			return 0, "Invalid geo string " + rustDebugString(part) + ": " + err
		}
		if math.IsInf(f, 0) || f != f {
			return 0, "Geo coordinates must be finite"
		}
		return f, ""
	}
	var m string
	if lon, m = read(s[:i]); m != "" {
		return 0, 0, m
	}
	if lat, m = read(s[i+1:]); m != "" {
		return 0, 0, m
	}
	return lon, lat, ""
}

// rustParseFloat is Rust's f64::from_str: an optional sign, then digits
// with an optional point and exponent, or inf, infinity or nan in any case;
// an out of range value is infinite. The error is ParseFloatError's text.
func rustParseFloat(s string) (float64, string) {
	if s == "" {
		return 0, "cannot parse float from empty string"
	}
	body := s
	if body[0] == '+' || body[0] == '-' {
		body = body[1:]
	}
	switch strings.ToLower(body) {
	case "inf", "infinity":
		if s[0] == '-' {
			return math.Inf(-1), ""
		}
		return math.Inf(1), ""
	case "nan":
		if s[0] == '-' {
			return math.Float64frombits(cNaN | 1<<63), ""
		}
		return math.Float64frombits(cNaN), ""
	}
	digits, i := 0, 0
	for i < len(body) && body[i] >= '0' && body[i] <= '9' {
		i, digits = i+1, digits+1
	}
	if i < len(body) && body[i] == '.' {
		i++
		for i < len(body) && body[i] >= '0' && body[i] <= '9' {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return 0, "invalid float literal"
	}
	if i < len(body) && (body[i] == 'e' || body[i] == 'E') {
		i++
		if i < len(body) && (body[i] == '+' || body[i] == '-') {
			i++
		}
		exp := 0
		for i < len(body) && body[i] >= '0' && body[i] <= '9' {
			i, exp = i+1, exp+1
		}
		if exp == 0 {
			return 0, "invalid float literal"
		}
	}
	if i != len(body) {
		return 0, "invalid float literal"
	}
	// The literal is a valid one: a range error is Rust's infinity or zero.
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, "invalid float literal"
	}
	return f, ""
}

// rustDebugString is Rust's {:?} of a string: quoted, with quotes,
// backslashes and control characters escaped.
func rustDebugString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			if unicode.IsControl(r) {
				fmt.Fprintf(&b, `\u{%x}`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
