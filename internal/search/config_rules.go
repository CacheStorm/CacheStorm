package search

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// configRule reads the value FT.CONFIG SET gives an option and returns what the
// option then holds.
type configRule interface {
	read(arg string) (string, error)
}

// wholeOption takes whole numbers.
type wholeOption struct {
	least, most int64
	// ceiling is held in place of a larger number, if it is not 0.
	ceiling int64
	// low32 holds the lowest 32 bits of the number.
	low32 bool
	// unlimited holds a negative number, or one an int32 cannot, as no limit.
	unlimited bool
	// refuse tells what else is wrong with a number.
	refuse func(n int64) error
}

// wordOption takes one of some words, in any case, or is refused with err.
type wordOption struct {
	words []string
	err   error
}

// scorerOption takes a scorer by its exact name.
type scorerOption struct{}

// switchOption takes no value: naming it turns it on.
type switchOption struct{}

// droppedOption takes a value and forgets it.
type droppedOption struct{}

func (w wholeOption) read(arg string) (string, error) {
	n, plain := ParseDecimal(arg)
	if !plain {
		var ok bool
		if n, ok = ParseInteger(arg); !ok || w.least >= 0 && n < w.least {
			return "", errConfigType
		}
	}
	if n < w.least || n > w.most {
		return "", errConfigBounds
	}
	if w.refuse != nil {
		if err := w.refuse(n); err != nil {
			return "", err
		}
	}
	return w.held(n), nil
}

func (w wholeOption) held(n int64) string {
	switch {
	case w.unlimited && (n < 0 || n > math.MaxInt32):
		return "unlimited"
	case w.ceiling != 0:
		n = min(n, w.ceiling)
	case w.low32:
		n = int64(uint32(n))
	}
	return strconv.FormatInt(n, 10)
}

func (w wordOption) read(arg string) (string, error) {
	word := strings.ToLower(arg)
	if !slices.Contains(w.words, word) {
		return "", w.err
	}
	return word, nil
}

func (scorerOption) read(arg string) (string, error) {
	if !slices.Contains(scorerNames, arg) {
		return "", CodedError("SEARCH_VALUE_BAD ", "Invalid default scorer value")
	}
	return arg, nil
}

func (switchOption) read(string) (string, error)  { return "true", nil }
func (droppedOption) read(string) (string, error) { return "", nil }

// ConfigHeld is what an option holds once CONFIG SET, which has checked the
// value, sets it.
func ConfigHeld(name, value string) string {
	w, ok := configRules[name].(wholeOption)
	if !ok {
		return value
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return value
	}
	return w.held(n)
}

// above refuses numbers over most.
func above(most int64, err error) func(int64) error {
	return func(n int64) error {
		if n > most {
			return err
		}
		return nil
	}
}

func below(least int64, err error) func(int64) error {
	return func(n int64) error {
		if n < least {
			return err
		}
		return nil
	}
}

const (
	max32 = math.MaxUint32
	max64 = math.MaxInt64
)

func tooMuch(msg string) error { return CodedError("SEARCH_LIMIT_OVER ", msg) }

// configRules are the options that can be set, as Redis 8.12 answers for each.
var configRules map[string]configRule

func init() {
	yesNo := wordOption{[]string{"true", "false"}, errConfigType}
	any0, any1 := wholeOption{most: max64}, wholeOption{least: 1, most: max64}
	capped := wholeOption{least: 1, most: max64, ceiling: max32}
	size0, size1 := wholeOption{most: max32}, wholeOption{least: 1, most: max32}
	results := wholeOption{least: math.MinInt64, most: max64, unlimited: true}
	workers := wholeOption{most: max64, refuse: above(16, tooMuch("Number of worker threads cannot exceed 16"))}
	with := func(w wholeOption, refuse func(int64) error) wholeOption {
		w.refuse = refuse
		return w
	}
	configRules = map[string]configRule{
		"OSS_GLOBAL_PASSWORD": droppedOption{},

		"DEFAULT_SCORER": scorerOption{},
		"ON_TIMEOUT": wordOption{[]string{"return", "fail", "return-strict"},
			CodedError("SEARCH_VALUE_BAD ", "Invalid ON_TIMEOUT value")},
		"ON_OOM": wordOption{[]string{"return", "fail", "ignore"},
			CodedError("SEARCH_VALUE_BAD ", "Invalid ON_OOM value")},

		"FORK_GC_CLEAN_NUMERIC_EMPTY_NODES":    switchOption{},
		"_FORK_GC_CLEAN_NUMERIC_EMPTY_NODES":   yesNo,
		"_NUMERIC_COMPRESS":                    yesNo,
		"_FREE_RESOURCE_ON_THREAD":             yesNo,
		"_PRINT_PROFILE_CLOCK":                 yesNo,
		"_PRIORITIZE_INTERSECT_UNION_CHILDREN": yesNo,
		"ENABLE_UNSTABLE_FEATURES":             yesNo,
		"OPTIMIZE_PARTIAL_UPDATE":              yesNo,

		"MAXSEARCHRESULTS":    results,
		"MAXAGGREGATERESULTS": results,
		"MAX_AGGREGATE_GROUPS": with(any1, above(1<<26,
			tooMuch("Value exceeds maximum possible aggregate groups"))),

		"MINPREFIX":           capped,
		"MAXEXPANSIONS":       capped,
		"MAXPREFIXEXPANSIONS": capped,
		"UNION_ITERATOR_HEAP": capped,
		"CURSOR_MAX_IDLE":     capped,

		"MINSTEMLEN": with(size1, below(2,
			CodedError("SEARCH_SYNTAX ", "Minimum stem length cannot be lower than 2"))),
		"MIN_PHONETIC_TERM_LEN": any1,
		"DEFAULT_DIALECT": with(size1, above(4,
			CodedError("SEARCH_VALUE_BAD ", "Default dialect version cannot be higher than 4"))),
		"BM25STD_TANH_FACTOR": with(size1, above(10000,
			tooMuch("BM25STD_TANH_FACTOR must be between 1 and 10000 inclusive"))),
		"_NUMERIC_RANGES_PARENTS": with(any0, above(2,
			CodedError("SEARCH_PARSE_ARGS ", "Max depth for range cannot be higher than max depth for balance"))),
		"VSS_MAX_RESIZE":     wholeOption{most: max64, low32: true},
		"INDEX_CURSOR_LIMIT": any0,

		"TIMEOUT":                       any0,
		"_MAX_FOREGROUND_TIMEOUT_LIMIT": any0,
		"WORKERS":                       workers,
		"MIN_OPERATION_WORKERS":         workers,

		"GCSCANSIZE":               any1,
		"FORKGC_SLEEP_BEFORE_EXIT": any0,
		"FORK_GC_RUN_INTERVAL":     any1,
		"FORK_GC_CLEAN_THRESHOLD":  any0,
		"FORK_GC_RETRY_INTERVAL":   any1,

		"_BG_INDEX_MEM_PCT_THR": with(wholeOption{most: math.MaxUint8}, above(100,
			tooMuch("Memory limit for indexing cannot be greater then 100%"))),
		"_BG_INDEX_OOM_PAUSE_TIME": size0,
		"INDEXER_YIELD_EVERY_OPS":  size1,
		"BG_INDEX_SLEEP_DURATION_US": with(size1, above(999999,
			tooMuch("BG_INDEX_SLEEP_DURATION_US must be between 1 and 999999 (usleep POSIX limit)"))),

		"_MIN_TRIM_DELAY_MS":             with(size1, refuseMinTrim),
		"_MAX_TRIM_DELAY_MS":             with(size1, refuseMaxTrim),
		"_TRIMMING_STATE_CHECK_DELAY_MS": size1,

		"CLUSTER_TIMEOUT":             wholeOption{least: 1, most: math.MaxInt32},
		"CONN_PER_SHARD":              any0,
		"CURSOR_REPLY_THRESHOLD":      any1,
		"TOPOLOGY_VALIDATION_TIMEOUT": any0,
		"CONNECT_TIMEOUT":             wholeOption{most: math.MaxInt32},
	}
}

// refuseMinTrim and refuseMaxTrim keep the least trim delay under the most.
func refuseMinTrim(n int64) error {
	if most := configInt("_MAX_TRIM_DELAY_MS", 5000); n >= most {
		return CodedError("SEARCH_PARSE_ARGS ", fmt.Sprintf("_MIN_TRIM_DELAY_MS (%d) must be less than _MAX_TRIM_DELAY_MS (%d)", n, most))
	}
	return nil
}

func refuseMaxTrim(n int64) error {
	if least := configInt("_MIN_TRIM_DELAY_MS", 2000); n <= least {
		return CodedError("SEARCH_PARSE_ARGS ", fmt.Sprintf("_MAX_TRIM_DELAY_MS (%d) must be greater than _MIN_TRIM_DELAY_MS (%d)", n, least))
	}
	return nil
}
