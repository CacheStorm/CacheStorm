package search

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// CString is an argument as C reads it, up to its first NUL.
func CString(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

func IsCSpaceByte(b byte) bool { return b == ' ' || (b >= '\t' && b <= '\r') }

// CStrtoll reads a whole argument as C's strtoll does, failing on the
// clamped LLONG_MIN and LLONG_MAX too, as rmutil does.
func CStrtoll(s string) (int64, bool) {
	s = CString(s)
	i := 0
	for i < len(s) && IsCSpaceByte(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	var v uint64
	over := false
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		d := uint64(s[i] - '0')
		if v > (math.MaxUint64-d)/10 {
			over = true
		} else {
			v = v*10 + d
		}
		i++
	}
	if i == start {
		return 0, s == ""
	}
	if i != len(s) {
		return 0, false
	}
	if over || (!neg && v >= math.MaxInt64) || (neg && v >= 1<<63) {
		return 0, false
	}
	if neg {
		return -int64(v), true
	}
	return int64(v), true
}

// CStrtod reads a whole argument as C's strtod does: an empty one is 0;
// an overflow is infinite.
func CStrtod(s string) (float64, bool) {
	s = CString(s)
	if s == "" {
		return 0, true
	}
	i := 0
	for i < len(s) && IsCSpaceByte(s[i]) {
		i++
	}
	t := s[i:]
	if t == "" || strings.ContainsAny(t, "_ \t\n\v\f\r") {
		return 0, false
	}
	body := strings.TrimLeft(t, "+-")
	if len(t)-len(body) > 1 {
		return 0, false
	}
	low := strings.ToLower(body)
	if strings.HasPrefix(low, "0x") {
		if !strings.ContainsAny(low, "p") {
			t += "p0"
		}
	} else if strings.ContainsAny(low, "p") {
		return 0, false
	}
	if strings.HasPrefix(low, "nan(") && strings.HasSuffix(low, ")") {
		return math.NaN(), true
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		var ne *strconv.NumError
		if errors.As(err, &ne) && ne.Err == strconv.ErrRange {
			return f, true
		}
		return 0, false
	}
	return f, true
}

// RedisString2d is Redis' string2d: C's strtod over the whole string, not
// empty, without leading space, refusing NaN and a result out of range.
func RedisString2d(s string) (float64, bool) {
	if s == "" || IsCSpaceByte(s[0]) || strings.IndexByte(s, 0) >= 0 {
		return 0, false
	}
	d, ok := CStrtod(s)
	if !ok || d != d {
		return 0, false
	}
	body := strings.ToLower(strings.TrimLeft(s, "+-"))
	if math.IsInf(d, 0) && !strings.HasPrefix(body, "inf") {
		// An overflow (ERANGE).
		return 0, false
	}
	if d == 0 {
		// An underflow to zero (ERANGE): a mantissa digit other than 0.
		mant := body
		if strings.HasPrefix(mant, "0x") {
			mant = mant[2:]
			if i := strings.IndexByte(mant, 'p'); i >= 0 {
				mant = mant[:i]
			}
		} else if i := strings.IndexByte(mant, 'e'); i >= 0 {
			mant = mant[:i]
		}
		if strings.Trim(mant, "0.") != "" {
			return 0, false
		}
	}
	return d, true
}

// RedisString2ll is Redis' string2ll: an optional '-' and digits, no
// leading zero but "0" itself, nothing else.
func RedisString2ll(s string) (int64, bool) {
	n := len(s)
	if n == 0 || n > 20 {
		return 0, false
	}
	if s == "0" {
		return 0, true
	}
	i := 0
	if s[0] == '-' {
		i = 1
		if n == 1 {
			return 0, false
		}
	}
	if s[i] < '1' || s[i] > '9' {
		return 0, false
	}
	for j := i + 1; j < n; j++ {
		if s[j] < '0' || s[j] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil
}

// RArgInt reads an integer as RediSearch's argument cursor over
// RedisModuleStrings does (FT.CREATE, FT.ALTER): Redis' string2ll, or a
// whole number string2d reads.
func RArgInt(s string) (int64, bool) {
	if v, ok := RedisString2ll(s); ok {
		return v, true
	}
	d, ok := RedisString2d(s)
	if !ok || math.IsInf(d, 0) || d >= 9223372036854775808.0 || d < -9223372036854775808.0 || float64(int64(d)) != d {
		return 0, false
	}
	return int64(d), true
}
