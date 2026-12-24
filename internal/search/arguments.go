package search

import (
	"math"
	"strconv"
	"strings"
)

// ArgError says what is wrong with an argument; it is empty when nothing is.
type ArgError string

const (
	ArgMissing ArgError = "Expected an argument, but none provided"
	ArgType    ArgError = "Could not convert argument to expected type"
	ArgBounds  ArgError = "Value is outside acceptable bounds"
	ArgUnknown ArgError = "Unknown argument"
)

// Arguments reads a command's arguments in order.
type Arguments struct {
	list []string
	at   int
}

// NewArguments reads a list from its start.
func NewArguments(list []string) *Arguments { return &Arguments{list: list} }

// At is how many arguments were read.
func (a *Arguments) At() int { return a.at }

// Seek goes to the argument at an index.
func (a *Arguments) Seek(at int) { a.at = at }

// Left is how many arguments there are to read.
func (a *Arguments) Left() int { return len(a.list) - a.at }

// Peek is the next argument, "" when there is none.
func (a *Arguments) Peek() string {
	if a.Left() <= 0 {
		return ""
	}
	return a.list[a.at]
}

// Accept reads the next argument if it is the word, in any case.
func (a *Arguments) Accept(word string) bool {
	if a.Left() <= 0 || !strings.EqualFold(CString(a.list[a.at]), word) {
		return false
	}
	a.at++
	return true
}

// Text reads an argument.
func (a *Arguments) Text() (string, ArgError) {
	if a.Left() <= 0 {
		return "", ArgMissing
	}
	a.at++
	return a.list[a.at-1], ""
}

// Integer reads a whole number from low to high. An argument that is wrong is
// not read.
func (a *Arguments) Integer(low, high int64) (int64, ArgError) {
	return a.integer(low, high, false)
}

// Truncated is Integer for an argument that may have a fraction, which it
// drops.
func (a *Arguments) Truncated(low, high int64) (int64, ArgError) {
	return a.integer(low, high, true)
}

func (a *Arguments) integer(low, high int64, fraction bool) (int64, ArgError) {
	if a.Left() <= 0 {
		return 0, ArgMissing
	}
	n, plain := ParseDecimal(a.list[a.at])
	if !plain {
		f, ok := ParseNumber(a.list[a.at])
		// Only plain decimals are told that they are negative.
		if !ok || low >= 0 && f < float64(low) {
			return 0, ArgType
		}
		if n, ok = wholeNumber(f); !ok {
			if !fraction {
				return 0, ArgType
			}
			n = truncate(f)
		}
	}
	if n < low || n > high {
		return 0, ArgBounds
	}
	a.at++
	return n, ""
}

// Number reads a number; when there is no argument, it says of that too that it
// does not convert.
func (a *Arguments) Number() (float64, ArgError) {
	f, ok := ParseNumber(a.Peek())
	if !ok {
		return 0, ArgType
	}
	a.at++
	return f, ""
}

// Count reads how many arguments follow.
func (a *Arguments) Count() (int64, ArgError) { return a.Integer(0, math.MaxUint32) }

// List reads a count and as many arguments.
func (a *Arguments) List() ([]string, ArgError) {
	n, wrong := a.Count()
	if wrong != "" {
		return nil, wrong
	}
	return a.Take(n)
}

// Take reads n arguments, or none when there are fewer.
func (a *Arguments) Take(n int64) ([]string, ArgError) {
	if n > int64(a.Left()) {
		return nil, ArgMissing
	}
	a.at += int(n)
	return a.list[a.at-int(n) : a.at : a.at], ""
}

// ParseInteger reads a whole number: a decimal one, or one that ParseNumber
// reads.
func ParseInteger(s string) (int64, bool) {
	if n, ok := ParseDecimal(s); ok {
		return n, true
	}
	f, ok := ParseNumber(s)
	if !ok {
		return 0, false
	}
	return wholeNumber(f)
}

func wholeNumber(f float64) (int64, bool) {
	if f != math.Trunc(f) || f < math.MinInt64 || f >= -math.MinInt64 {
		return 0, false
	}
	return int64(f), true
}

// truncate drops the fraction of a number and keeps it within an integer.
func truncate(f float64) int64 {
	switch {
	case f >= -math.MinInt64:
		return math.MaxInt64
	case f < math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

// ParseDecimal reads an integer written the one usual way: without spaces, a
// plus sign or needless zeros.
func ParseDecimal(s string) (int64, bool) {
	digits := strings.TrimPrefix(s, "-")
	if digits == "" || digits[0] == '+' || digits[0] == '-' || digits[0] == '0' && s != "0" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// ParseNumber reads a decimal or hexadecimal number or an infinity, with
// nothing around it. One that a double cannot hold, be it too large or too
// small, is none.
func ParseNumber(s string) (float64, bool) {
	unsigned := strings.TrimLeft(s, "+-")
	if len(s)-len(unsigned) > 1 || strings.Contains(s, "_") || strings.EqualFold(unsigned, "nan") {
		return 0, false
	}
	hex := len(unsigned) > 2 && unsigned[0] == '0' && unsigned[1]|0x20 == 'x'
	if hex && !strings.ContainsAny(unsigned, "pP") {
		// Go asks for an exponent.
		s += "p0"
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, f != 0 || isZero(unsigned, hex)
}

// isZero tells a zero from a number too small to be another one.
func isZero(unsigned string, hex bool) bool {
	digits, exponent := "123456789", "eE"
	if hex {
		unsigned, digits, exponent = unsigned[2:], "123456789abcdefABCDEF", "pP"
	}
	if i := strings.IndexAny(unsigned, exponent); i >= 0 {
		unsigned = unsigned[:i]
	}
	return !strings.ContainsAny(unsigned, digits)
}

// CString is an argument up to its first NUL.
func CString(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

func trimSpaceLeft(s string) string { return strings.TrimLeft(s, " \t\n\v\f\r") }
