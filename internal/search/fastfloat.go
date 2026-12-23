package search

import (
	"math"
	"strconv"
	"strings"
)

// scanFloat reads the number s starts with, after any space, and returns it
// with the length read: 0 without a number. A number is decimal, or inf,
// infinity, nan or nan(...) in any case; one too large is infinite.
func scanFloat(s string) (value float64, length int) {
	at := 0
	for at < len(s) && IsCSpaceByte(s[at]) {
		at++
	}
	start := at
	if at < len(s) && (s[at] == '+' || s[at] == '-') {
		at++
	}
	for _, word := range []string{"infinity", "inf", "nan"} {
		if len(s)-at < len(word) || !strings.EqualFold(s[at:at+len(word)], word) {
			continue
		}
		value = math.Inf(1)
		if word == "nan" {
			value = math.NaN()
		}
		if s[start] == '-' {
			value = -value
		}
		at += len(word)
		if word == "nan" {
			at += nanNote(s[at:])
		}
		return value, at
	}
	digits := func() int {
		from := at
		for at < len(s) && s[at] >= '0' && s[at] <= '9' {
			at++
		}
		return at - from
	}
	n := digits()
	if at < len(s) && s[at] == '.' {
		at++
		n += digits()
	}
	if n == 0 {
		return 0, 0
	}
	if end := at; at < len(s) && (s[at] == 'e' || s[at] == 'E') {
		at++
		if at < len(s) && (s[at] == '+' || s[at] == '-') {
			at++
		}
		if digits() == 0 {
			at = end
		}
	}
	value, err := strconv.ParseFloat(s[start:at], 64)
	if err != nil && !math.IsInf(value, 0) {
		return 0, 0
	}
	return value, at
}

// nanNote is the length of the (...) after a nan: letters, digits and _.
func nanNote(s string) int {
	if s == "" || s[0] != '(' {
		return 0
	}
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == ')':
			return i + 1
		case c == '_', c >= '0' && c <= '9', c|0x20 >= 'a' && c|0x20 <= 'z':
		default:
			return 0
		}
	}
	return 0
}

func onlySpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if !IsCSpaceByte(s[i]) {
			return false
		}
	}
	return true
}

// FastFloatWhole reads a string that is a number to its end. One with only
// spaces, or nothing, is 0.
func FastFloatWhole(s string) (float64, bool) {
	value, n := scanFloat(s)
	if n == 0 {
		return 0, onlySpace(s)
	}
	if n < len(s) {
		return 0, false
	}
	return value, true
}

// FastFloatPrefix reads the number a string starts with, whatever follows.
// It fails when there is none, unless there is space where it would be, which
// is 0.
func FastFloatPrefix(s string) (float64, bool) {
	value, n := scanFloat(s)
	return value, n > 0 || s != "" && IsCSpaceByte(s[0])
}
