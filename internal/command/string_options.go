package command

import (
	"math"
	"strings"
)

// stringOption is a word SET, GETEX or MSETEX takes.
type stringOption struct {
	flag int
	// modes are the commands that take it, as bits of 1 << strMode....
	modes int
	// excludes are the options it cannot stand beside.
	excludes int
	// argument is set when the next word belongs to it.
	argument bool
}

const (
	inSet    = 1 << strModeSet
	inGetex  = 1 << strModeGetex
	inMsetex = 1 << strModeMsetex
	// strOptLife are the options that say how long the key lives.
	strOptLife = strOptExpire | strOptKEEPTTL | strOptPERSIST
)

var stringOptions = map[string]stringOption{
	"NX":      {flag: strOptNX, modes: inSet | inMsetex, excludes: strOptCond},
	"XX":      {flag: strOptXX, modes: inSet | inMsetex, excludes: strOptCond},
	"IFEQ":    {flag: strOptIFEQ, modes: inSet, excludes: strOptCond, argument: true},
	"IFNE":    {flag: strOptIFNE, modes: inSet, excludes: strOptCond, argument: true},
	"IFDEQ":   {flag: strOptIFDEQ, modes: inSet, excludes: strOptCond, argument: true},
	"IFDNE":   {flag: strOptIFDNE, modes: inSet, excludes: strOptCond, argument: true},
	"GET":     {flag: strOptGET, modes: inSet},
	"KEEPTTL": {flag: strOptKEEPTTL, modes: inSet | inMsetex, excludes: strOptLife},
	"PERSIST": {flag: strOptPERSIST, modes: inGetex, excludes: strOptLife},
	"EX":      {flag: strOptEX, modes: inSet | inGetex | inMsetex, excludes: strOptLife, argument: true},
	"PX":      {flag: strOptPX, modes: inSet | inGetex | inMsetex, excludes: strOptLife, argument: true},
	"EXAT":    {flag: strOptEXAT, modes: inSet | inGetex | inMsetex, excludes: strOptLife, argument: true},
	"PXAT":    {flag: strOptPXAT, modes: inSet | inGetex | inMsetex, excludes: strOptLife, argument: true},
}

// parseStringOptions parses the options of SET (forSet) or GETEX.
func parseStringOptions(args [][]byte, forSet bool) (int, []byte, error) {
	mode := strModeGetex
	if forSet {
		mode = strModeSet
	}
	flags, expire, _, err := parseStringArgs(args, mode)
	return flags, expire, err
}

// parseStringArgs parses the options of the command mode names. It returns
// which were given, the argument of the one that sets the expiry and the value
// or digest a condition compares with. An option may be repeated, the last
// argument counting, but not joined by one it excludes.
func parseStringArgs(args [][]byte, mode int) (flags int, expire, match []byte, err error) {
	for i := 0; i < len(args); i++ {
		o, known := stringOptions[strings.ToUpper(string(args[i]))]
		if !known || o.modes&(1<<mode) == 0 || flags&o.excludes&^o.flag != 0 {
			return 0, nil, nil, ErrSyntaxError
		}
		flags |= o.flag
		if !o.argument {
			continue
		}
		if i++; i == len(args) {
			return 0, nil, nil, ErrSyntaxError
		}
		if o.flag&strOptExpire != 0 {
			expire = args[i]
		} else {
			match = args[i]
		}
	}
	return flags, expire, match, nil
}

// stringOptionsExpireMs is the time the parsed options let the key expire at,
// in Unix milliseconds.
func stringOptionsExpireMs(flags int, expire []byte, cmd string, now int64) (int64, error) {
	return stringExpireMs(expire, flags&(strOptEX|strOptEXAT) != 0, flags&(strOptEX|strOptPX) != 0, cmd, now)
}

// stringExpireMs is the time arg says a string expires at, in Unix
// milliseconds. arg is a number of seconds or milliseconds above 0, a relative
// one counting from now, the command's time, which stands still in a
// transaction or a script.
func stringExpireMs(arg []byte, seconds, relative bool, cmd string, now int64) (int64, error) {
	at, ok := parseRedisInt(arg)
	if !ok {
		return 0, ErrNotInteger
	}
	unit, from := int64(1), int64(0)
	if seconds {
		unit = 1000
	}
	if relative {
		from = now
	}
	if at <= 0 || at > (math.MaxInt64-from)/unit {
		return 0, errInvalidExpireIn(cmd)
	}
	return from + at*unit, nil
}
