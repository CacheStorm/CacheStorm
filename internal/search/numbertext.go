package search

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// positiveNaN is the NaN a text reads as. Go's math.NaN() has other bits, which
// a hash of the value would show.
const positiveNaN = 0x7ff8000000000000

// readFloat reads a number in decimal notation, or inf, infinity or nan in any
// case, each with an optional sign. One out of range is infinite. Hexadecimal
// numbers and underscores, which Go reads too, are none.
func readFloat(s string) (float64, string) {
	const invalid = "invalid float literal"
	if s == "" {
		return 0, "cannot parse float from empty string"
	}
	unsigned := s
	if s[0] == '+' || s[0] == '-' {
		unsigned = s[1:]
	}
	if strings.EqualFold(unsigned, "nan") {
		nan := math.Float64frombits(positiveNaN)
		if s[0] == '-' {
			nan = -nan
		}
		return nan, ""
	}
	if strings.ContainsAny(s, "xXpP_") {
		return 0, invalid
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, invalid
	}
	return f, ""
}

// readPoint reads "longitude,latitude" or "longitude latitude".
func readPoint(s string) (lon, lat float64, err error) {
	bad := func(msg string) (float64, float64, error) {
		return 0, 0, CodedError("SEARCH_PARSE_ARGS ", msg)
	}
	if !utf8.ValidString(s) {
		return bad("Invalid geo string: not valid UTF-8")
	}
	i := strings.IndexAny(s, ", ")
	if i < 0 {
		return bad("Invalid geo string: missing separator")
	}
	var point [2]float64
	for n, part := range []string{s[:i], s[i+1:]} {
		part = strings.TrimSpace(part)
		f, why := readFloat(part)
		if why != "" {
			return bad("Invalid geo string " + quoteText(part) + ": " + why)
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return bad("Geo coordinates must be finite")
		}
		point[n] = f
	}
	return point[0], point[1], nil
}

// quoteText is s in quotes, with what does not print escaped.
func quoteText(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			if unicode.IsPrint(r) {
				b.WriteRune(r)
			} else {
				fmt.Fprintf(&b, `\u{%x}`, r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
