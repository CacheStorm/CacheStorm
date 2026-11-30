package search

import (
	"math"
	"strconv"
	"strings"
)

// FastFloatWhole is RediSearch's fast_float_strtod of a whole string,
// built to skip leading space and allow a '+': no hex; inf, infinity and
// nan(...) in any case; a string of spaces, which it does not read, is 0.
func FastFloatWhole(s string) (float64, bool) {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	if s == "" {
		return 0, true
	}
	t := s
	neg := false
	if t[0] == '-' || t[0] == '+' {
		neg, t = t[0] == '-', t[1:]
	}
	low := strings.ToLower(t)
	switch {
	case low == "inf" || low == "infinity":
		if neg {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	case low == "nan":
		return math.NaN(), true
	case strings.HasPrefix(low, "nan(") && strings.HasSuffix(low, ")"):
		for _, ch := range low[4 : len(low)-1] {
			if ch != '_' && (ch < '0' || ch > '9') && (ch < 'a' || ch > 'z') {
				return 0, false
			}
		}
		return math.NaN(), true
	}
	digits, i := 0, 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i, digits = i+1, digits+1
	}
	if i < len(t) && t[i] == '.' {
		i++
		for i < len(t) && t[i] >= '0' && t[i] <= '9' {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return 0, false
	}
	if i < len(t) && (t[i] == 'e' || t[i] == 'E') {
		i++
		if i < len(t) && (t[i] == '+' || t[i] == '-') {
			i++
		}
		start := i
		for i < len(t) && t[i] >= '0' && t[i] <= '9' {
			i++
		}
		if i == start {
			return 0, false
		}
	}
	if i != len(t) {
		return 0, false
	}
	// An overflow is infinite, an underflow 0.
	v, err := strconv.ParseFloat(t, 64)
	if err != nil && !math.IsInf(v, 0) && v != 0 {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// FastFloatPrefix is RediSearch's fast_float_strtod of the start of s,
// as SchemaRule_Create reads SCORE: it fails only when nothing was read
// from the very start (leading space it skips counts as read).
func FastFloatPrefix(s string) (float64, bool) {
	t := strings.TrimLeft(s, " \t\n\v\f\r")
	skipped := len(t) != len(s)
	end := 0
	if end < len(t) && (t[end] == '+' || t[end] == '-') {
		end++
	}
	digits := 0
	for end < len(t) && t[end] >= '0' && t[end] <= '9' {
		end, digits = end+1, digits+1
	}
	if end < len(t) && t[end] == '.' {
		end++
		for end < len(t) && t[end] >= '0' && t[end] <= '9' {
			end, digits = end+1, digits+1
		}
	}
	if digits == 0 {
		low := strings.ToLower(strings.TrimLeft(t, "+-"))
		for _, w := range []string{"infinity", "inf", "nan"} {
			if strings.HasPrefix(low, w) {
				v, _ := FastFloatWhole(t[:len(t)-len(low)+len(w)])
				return v, true
			}
		}
		return 0, skipped
	}
	if end < len(t) && (t[end] == 'e' || t[end] == 'E') {
		e := end + 1
		if e < len(t) && (t[e] == '+' || t[e] == '-') {
			e++
		}
		start := e
		for e < len(t) && t[e] >= '0' && t[e] <= '9' {
			e++
		}
		if e > start {
			end = e
		}
	}
	v, _ := FastFloatWhole(t[:end])
	return v, true
}
