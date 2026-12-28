package command

import (
	"errors"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// parseRedisInt parses b as Redis reads integers: an optional '-'
// followed by digits with no leading zero ("0" itself is allowed), and nothing
// else. strconv.ParseInt also accepts "+1", "01" and "-0", which Redis
// rejects.
func parseRedisInt(b []byte) (int64, bool) {
	n := len(b)
	if n == 0 || n > 20 {
		return 0, false
	}
	if n == 1 && b[0] == '0' {
		return 0, true
	}
	i := 0
	if b[0] == '-' {
		i = 1
		if n == 1 {
			return 0, false
		}
	}
	if b[i] < '1' || b[i] > '9' {
		return 0, false
	}
	var abs int64
	for _, c := range b[i:] {
		if c < '0' || c > '9' {
			return 0, false
		}
		abs = abs*10 + int64(c-'0')
	}
	if n-i <= 18 {
		if i == 1 {
			abs = -abs
		}
		return abs, true
	}
	v, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// redisAtoi64 is strconv.ParseInt(s, 10, 64) with the syntax
// Redis has for integer arguments: no '+', no leading zero, no
// "-0", no spaces.
func redisAtoi64(s string) (int64, error) {
	v, ok := parseRedisInt([]byte(s))
	if !ok {
		return 0, strconv.ErrSyntax
	}
	return v, nil
}

// redisAtoi is redisAtoi64 for an int.
func redisAtoi(s string) (int, error) {
	v, err := redisAtoi64(s)
	if err != nil || int64(int(v)) != v {
		return 0, strconv.ErrSyntax
	}
	return int(v), nil
}

// parseScanCursor parses a SCAN cursor: an integer that is not negative or,
// failing that, whatever C's strtoull takes whole -- leading whitespace, a sign, leading zeros, a negative
// number wrapping around.
func parseScanCursor(s string) (uint64, bool) {
	if v, ok := parseRedisInt([]byte(s)); ok {
		return uint64(v), v >= 0
	}
	t := strings.TrimLeft(s, " \t\n\v\f\r")
	neg := false
	if t != "" && (t[0] == '+' || t[0] == '-') {
		neg = t[0] == '-'
		t = t[1:]
	}
	if t == "" || t[0] < '0' || t[0] > '9' {
		return 0, false
	}
	v, err := strconv.ParseUint(t, 10, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// scanHash orders the keyspace for SCAN; the top bit is dropped so that the
// cursor (hash+1) always fits in an unsigned 64-bit integer.

// redisTypeName is the name TYPE reports for v.
func redisTypeName(v store.Value) string {
	return v.Type().String()
}

func errInvalidExpireIn(cmd string) error {
	return errors.New("ERR invalid expire time in '" + cmd + "' command")
}

const (
	strOptNX = 1 << iota
	strOptXX
	strOptGET
	strOptKEEPTTL
	strOptPERSIST
	strOptEX
	strOptPX
	strOptEXAT
	strOptPXAT

	strOptIFEQ
	strOptIFNE
	strOptIFDEQ
	strOptIFDNE

	strOptExpire = strOptEX | strOptPX | strOptEXAT | strOptPXAT
	strOptIf     = strOptIFEQ | strOptIFNE | strOptIFDEQ | strOptIFDNE
	// strOptCond are the conditions, of which a command takes at most one.
	strOptCond = strOptNX | strOptXX | strOptIf
)

// The commands parseStringArgs parses the options of.
const (
	strModeSet = iota
	strModeGetex
	strModeMsetex
)

// parseInt64 parses a decimal integer, 0 when s is not one.
func parseInt64(s string) int64 {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
