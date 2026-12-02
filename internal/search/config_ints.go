package search

import (
	"fmt"
	"math"
	"strconv"
)

// acInt is how RediSearch 8.12 reads an integer FT.CONFIG option: its
// args cursor takes a whole integer, or a double with an integral value
// ("3.0", "1e3"), refusing anything else as of the wrong type; the
// option's C type bounds it (0 or 1 below for the unsigned ones and
// those that must be positive), and its setter may then clamp it or
// check a limit of its own.
type acInt struct {
	lo, hi int64
	// clamp32 clamps a value past 2^32-1 to it, as the uint32 options do.
	clamp32 bool
	// show32 shows the value as the C unsigned its getter prints.
	show32 bool
	// limit is the setter's own check, after the cursor's.
	limit func(n int64) error
}

const (
	acSize = math.MaxInt64  // size_t and long long, read as long long
	acUint = math.MaxUint32 // unsigned and uint32_t
	acI32  = math.MaxInt32  // int
)

func limitOver(msg string) error { return CodedError("SEARCH_LIMIT_OVER ", msg) }

func maxWorkers(n int64) error {
	if n > 16 {
		return limitOver("Number of worker threads cannot exceed 16")
	}
	return nil
}

var configInts = map[string]acInt{
	"MINPREFIX": {lo: 1, hi: acSize, clamp32: true},
	"MINSTEMLEN": {lo: 1, hi: acUint, limit: func(n int64) error {
		if n < 2 {
			return CodedError("SEARCH_SYNTAX ", "Minimum stem length cannot be lower than 2")
		}
		return nil
	}},
	"FORKGC_SLEEP_BEFORE_EXIT": {lo: 0, hi: acSize},
	"MAXSEARCHRESULTS":         {lo: math.MinInt64, hi: acSize},
	"MAXAGGREGATERESULTS":      {lo: math.MinInt64, hi: acSize},
	"MAX_AGGREGATE_GROUPS": {lo: 1, hi: acSize, limit: func(n int64) error {
		if n > 1<<26 {
			return limitOver("Value exceeds maximum possible aggregate groups")
		}
		return nil
	}},
	"MAXEXPANSIONS":                 {lo: 1, hi: acSize, clamp32: true},
	"MAXPREFIXEXPANSIONS":           {lo: 1, hi: acSize, clamp32: true},
	"TIMEOUT":                       {lo: 0, hi: acSize},
	"_MAX_FOREGROUND_TIMEOUT_LIMIT": {lo: 0, hi: acSize},
	"WORKERS":                       {lo: 0, hi: acSize, limit: maxWorkers},
	"MIN_OPERATION_WORKERS":         {lo: 0, hi: acSize, limit: maxWorkers},
	"GCSCANSIZE":                    {lo: 1, hi: acSize},
	"MIN_PHONETIC_TERM_LEN":         {lo: 1, hi: acSize},
	"FORK_GC_RUN_INTERVAL":          {lo: 1, hi: acSize},
	"FORK_GC_CLEAN_THRESHOLD":       {lo: 0, hi: acSize},
	"FORK_GC_RETRY_INTERVAL":        {lo: 1, hi: acSize},
	"UNION_ITERATOR_HEAP":           {lo: 1, hi: acSize, clamp32: true},
	"CURSOR_MAX_IDLE":               {lo: 1, hi: acSize, clamp32: true},
	"INDEX_CURSOR_LIMIT":            {lo: 0, hi: acSize},
	"_NUMERIC_RANGES_PARENTS": {lo: 0, hi: acSize, limit: func(n int64) error {
		if n > 2 {
			return CodedError("SEARCH_PARSE_ARGS ", "Max depth for range cannot be higher than max depth for balance")
		}
		return nil
	}},
	"DEFAULT_DIALECT": {lo: 1, hi: acUint, limit: func(n int64) error {
		if n > 4 {
			return CodedError("SEARCH_VALUE_BAD ", "Default dialect version cannot be higher than 4")
		}
		return nil
	}},
	"VSS_MAX_RESIZE": {lo: 0, hi: acSize, show32: true},
	"_BG_INDEX_MEM_PCT_THR": {lo: 0, hi: math.MaxUint8, limit: func(n int64) error {
		if n > 100 {
			return limitOver("Memory limit for indexing cannot be greater then 100%")
		}
		return nil
	}},
	"BM25STD_TANH_FACTOR": {lo: 1, hi: acUint, limit: func(n int64) error {
		if n > 10000 {
			return limitOver("BM25STD_TANH_FACTOR must be between 1 and 10000 inclusive")
		}
		return nil
	}},
	"_BG_INDEX_OOM_PAUSE_TIME": {lo: 0, hi: acUint},
	"INDEXER_YIELD_EVERY_OPS":  {lo: 1, hi: acUint},
	"BG_INDEX_SLEEP_DURATION_US": {lo: 1, hi: acUint, limit: func(n int64) error {
		if n > 999999 {
			return limitOver("BG_INDEX_SLEEP_DURATION_US must be between 1 and 999999 (usleep POSIX limit)")
		}
		return nil
	}},
	"_MIN_TRIM_DELAY_MS":             {lo: 1, hi: acUint, limit: minTrimDelay},
	"_MAX_TRIM_DELAY_MS":             {lo: 1, hi: acUint, limit: maxTrimDelay},
	"_TRIMMING_STATE_CHECK_DELAY_MS": {lo: 1, hi: acUint},
	"CLUSTER_TIMEOUT":                {lo: 1, hi: acI32},
	"CONN_PER_SHARD":                 {lo: 0, hi: acSize},
	"CURSOR_REPLY_THRESHOLD":         {lo: 1, hi: acSize},
	"TOPOLOGY_VALIDATION_TIMEOUT":    {lo: 0, hi: acSize},
	"CONNECT_TIMEOUT":                {lo: 0, hi: acI32},
}

// minTrimDelay and maxTrimDelay keep _MIN_TRIM_DELAY_MS below
// _MAX_TRIM_DELAY_MS.
func minTrimDelay(n int64) error {
	if hi := configInt("_MAX_TRIM_DELAY_MS", 5000); n >= hi {
		return CodedError("SEARCH_PARSE_ARGS ", fmt.Sprintf("_MIN_TRIM_DELAY_MS (%d) must be less than _MAX_TRIM_DELAY_MS (%d)", n, hi))
	}
	return nil
}

func maxTrimDelay(n int64) error {
	if lo := configInt("_MIN_TRIM_DELAY_MS", 2000); n <= lo {
		return CodedError("SEARCH_PARSE_ARGS ", fmt.Sprintf("_MAX_TRIM_DELAY_MS (%d) must be greater than _MIN_TRIM_DELAY_MS (%d)", n, lo))
	}
	return nil
}

// acLongLong reads an integer argument as RediSearch's AC_GetLongLong
// does: Redis' string2ll, else a double (Redis' string2d) that converts
// to a long long and back unchanged. A double below the option's 0 or 1
// lower bound fails as the double it is, so as the wrong type ("-1.0").
func acLongLong(arg string, lo int64) (int64, bool) {
	if n, ok := RedisString2ll(arg); ok {
		return n, true
	}
	d, ok := RedisString2d(arg)
	if !ok || (lo >= 0 && d < float64(lo)) {
		return 0, false
	}
	if !(d >= math.MinInt64 && d < math.MaxInt64) || float64(int64(d)) != d {
		return 0, false
	}
	return int64(d), true
}

// parse reads an integer option's value as RediSearch's setter does,
// returning the value FT.CONFIG GET then shows.
func (spec acInt) parse(name, arg string) (string, error) {
	n, ok := acLongLong(arg, spec.lo)
	if !ok {
		return "", errConfigType
	}
	if n < spec.lo || n > spec.hi {
		return "", errConfigBounds
	}
	if spec.limit != nil {
		if err := spec.limit(n); err != nil {
			return "", err
		}
	}
	return ClampConfigInt(name, strconv.FormatInt(n, 10)), nil
}

// ClampConfigInt is an integer option's value as RediSearch keeps it when
// CONFIG SET, which has checked it, sets it: clamped to its C type.
func ClampConfigInt(name, v string) string {
	spec, ok := configInts[name]
	n, err := strconv.ParseInt(v, 10, 64)
	if !ok || err != nil {
		return v
	}
	if spec.clamp32 && n > math.MaxUint32 {
		n = math.MaxUint32
	}
	if spec.show32 {
		n = int64(uint32(n))
	}
	return strconv.FormatInt(n, 10)
}
