package command

import (
	"strings"
	"testing"
)

// The replies are Redis 8.12's: module parameters with their ranges and
// errors, kept in step with FT.CONFIG, and the defaults they give new
// filters and series.
func TestModuleConfigParams(t *testing.T) {
	h := newLuaHarness(t)
	RegisterConfigCommands(h.router)
	RegisterSearchCommands(h.router)
	RegisterProbabilisticCommands(h.router)
	RegisterTSCommands(h.router)
	saved := globalConfig.params
	t.Cleanup(func() {
		h.do("CONFIG", "SET", "search-timeout", "500", "search-min-prefix", "2", "bf-error-rate", "0.01", "cf-bucket-size", "2",
			"ts-duplicate-policy", "block", "ts-compaction-policy", "", "ts-chunk-size-bytes", "4096")
		globalConfig.mu.Lock()
		globalConfig.params = saved
		globalConfig.mu.Unlock()
	})
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"CONFIG", "GET", "search-max-aggregate-results"}, "2147483648"},
		{[]string{"CONFIG", "SET", "search-timeout", "0100"}, "argument 'search-timeout') - argument couldn't be parsed into an integer"},
		{[]string{"CONFIG", "SET", "search-min-prefix", "0"}, "argument must be between 1 and 9223372036854775807 inclusive"},
		{[]string{"CONFIG", "SET", "search-no-gc", "yes"}, "can't set immutable config"},
		{[]string{"CONFIG", "SET", "search-default-scorer", "TFIDF"}, "+OK"},
		{[]string{"CONFIG", "SET", "search-default-scorer", "BM25STD"}, "+OK"},
		{[]string{"CONFIG", "SET", "search-min-prefix", "3"}, "+OK"},
		{[]string{"FT.CONFIG", "GET", "MINPREFIX"}, "$1\r\n3"},
		{[]string{"FT.CONFIG", "SET", "TIMEOUT", "900"}, "+OK"},
		{[]string{"CONFIG", "GET", "search-timeout"}, "$3\r\n900"},
		{[]string{"CONFIG", "SET", "bf-error-rate", "1"}, "Value for `bf-error-rate` must be in the range (0.000000, 1.000000)"},
		{[]string{"CONFIG", "SET", "cf-bucket-size", "03"}, "Invalid value for `cf-bucket-size`"},
		{[]string{"CONFIG", "SET", "ts-chunk-size-bytes", "50"}, "TSDB: CHUNK_SIZE value must be a multiple of 8 in the range [48 .. 1048576]"},
		{[]string{"CONFIG", "SET", "ts-duplicate-policy", "x"}, "Invalid duplicate policy: x"},
		{[]string{"CONFIG", "SET", "ts-compaction-policy", "MAX:1M:1H"}, "Invalid compaction policy: MAX:1M:1H"},
		{[]string{"CONFIG", "SET", "ts-compaction-policy", "max:60s:3600s;;avg:10s:1d:5s"}, "+OK"},
		{[]string{"CONFIG", "GET", "ts-compaction-policy"}, "max:1M:1h;avg:10s:1d:5s"},
		{[]string{"CONFIG", "SET", "ts-duplicate-policy", "LAST"}, "+OK"},
		{[]string{"TS.ADD", "t", "1000", "1", "LABELS", "a", "b"}, ":1000"},
		{[]string{"TS.INFO", "t"}, "+duplicatePolicy\r\n+last"},
		{[]string{"TS.INFO", "t_AVG_10000_5000"}, "+duplicatePolicy\r\n$-1"},
		{[]string{"TS.INFO", "t_MAX_60000"}, "*2\r\n$11\r\naggregation\r\n$3\r\nMAX\r\n*2\r\n$11\r\ntime_bucket\r\n$5\r\n60000\r\n+sourceKey\r\n$1\r\nt"},
		{[]string{"CONFIG", "SET", "bf-error-rate", "0.05"}, "+OK"},
		{[]string{"BF.ADD", "b", "x"}, ":1"},
		{[]string{"BF.INFO", "b"}, "+Size\r\n:"},
	} {
		if got := h.do(c.args...); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
}

// Redis 8.12 reads its module settings as RediSearch 8.12, RedisBloom and
// RedisTimeSeries do: FT.CONFIG takes an integer or an integral double,
// bounded by the option's C type and clamped or limited by its setter;
// CONFIG SET takes -1 for unlimited results, a scorer by its exact name,
// and keeps related settings consistent.
func TestModuleConfigParams812(t *testing.T) {
	h := newLuaHarness(t)
	RegisterConfigCommands(h.router)
	RegisterSearchCommands(h.router)
	RegisterProbabilisticCommands(h.router)
	RegisterTSCommands(h.router)
	saved := globalConfig.params
	t.Cleanup(func() {
		for _, kv := range [][2]string{{"MINPREFIX", "2"}, {"MAXSEARCHRESULTS", "1000000"}, {"TIMEOUT", "500"}, {"DEFAULT_SCORER", "BM25STD"},
			{"_MIN_TRIM_DELAY_MS", "2000"}, {"_MAX_TRIM_DELAY_MS", "5000"}, {"VSS_MAX_RESIZE", "0"}, {"MINSTEMLEN", "4"}} {
			h.do("FT.CONFIG", "SET", kv[0], kv[1])
		}
		h.do("CONFIG", "SET", "cf-initial-size", "1024", "bf-error-rate", "0.01", "ts-num-threads", "3", "ts-ignore-max-val-diff", "0")
		h.do("CONFIG", "SET", "cf-bucket-size", "2")
		globalConfig.mu.Lock()
		globalConfig.params = saved
		globalConfig.mu.Unlock()
	})
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"CONFIG", "SET", "search-default-scorer", "tfidf"}, "- Invalid default scorer value"},
		{[]string{"FT.CONFIG", "SET", "DEFAULT_SCORER", "tfidf"}, "-SEARCH_VALUE_BAD Invalid default scorer value"},
		{[]string{"CONFIG", "SET", "search-max-search-results", "-2"}, "- search-max-search-results: value -2 is out of range"},
		{[]string{"CONFIG", "SET", "search-max-search-results", "-1"}, "+OK"},
		{[]string{"FT.CONFIG", "GET", "MAXSEARCHRESULTS"}, "unlimited"},
		{[]string{"CONFIG", "SET", "search-max-search-results", "9999999999"}, "+OK"},
		{[]string{"CONFIG", "GET", "search-max-search-results"}, "2147483648"},
		{[]string{"CONFIG", "SET", "search-timeout", "0"}, "+OK"},
		{[]string{"CONFIG", "SET", "search-_min-trim-delay-ms", "5000"}, "- search-_min-trim-delay-ms (5000) must be less than search-_max-trim-delay-ms (5000)"},
		{[]string{"FT.CONFIG", "SET", "_MAX_TRIM_DELAY_MS", "2000"}, "-SEARCH_PARSE_ARGS _MAX_TRIM_DELAY_MS (2000) must be greater than _MIN_TRIM_DELAY_MS (2000)"},
		{[]string{"CONFIG", "SET", "search-min-prefix", "9999999999"}, "+OK"},
		{[]string{"CONFIG", "GET", "search-min-prefix"}, "4294967295"},
		{[]string{"FT.CONFIG", "SET", "MINPREFIX", "3.0"}, "+OK"},
		{[]string{"FT.CONFIG", "GET", "MINPREFIX"}, "$1\r\n3"},
		{[]string{"FT.CONFIG", "SET", "MINPREFIX", "0.0"}, "-SEARCH_PARSE_ARGS Could not convert argument to expected type"},
		{[]string{"FT.CONFIG", "SET", "MINPREFIX", "0"}, "-SEARCH_PARSE_ARGS Value is outside acceptable bounds"},
		{[]string{"FT.CONFIG", "SET", "TIMEOUT", "-0.0"}, "+OK"},
		{[]string{"FT.CONFIG", "SET", "MINSTEMLEN", "4294967296"}, "-SEARCH_PARSE_ARGS Value is outside acceptable bounds"},
		{[]string{"FT.CONFIG", "SET", "DEFAULT_DIALECT", "-1"}, "-SEARCH_PARSE_ARGS Value is outside acceptable bounds"},
		{[]string{"FT.CONFIG", "SET", "WORKERS", "17"}, "-SEARCH_LIMIT_OVER Number of worker threads cannot exceed 16"},
		{[]string{"FT.CONFIG", "SET", "_BG_INDEX_MEM_PCT_THR", "101"}, "-SEARCH_LIMIT_OVER Memory limit for indexing cannot be greater then 100%"},
		{[]string{"FT.CONFIG", "SET", "WORKER_THREADS", "1"}, "-SEARCH_OPTION_BAD Not modifiable at runtime"},
		{[]string{"FT.CONFIG", "SET", "OSS_GLOBAL_PASSWORD", "x"}, "+OK"},
		{[]string{"FT.CONFIG", "SET", "VSS_MAX_RESIZE", "9999999999"}, "+OK"},
		{[]string{"FT.CONFIG", "GET", "VSS_MAX_RESIZE"}, "1410065407"},
		{[]string{"FT.CONFIG", "SET", "MAXSEARCHRESULTS", "2147483648"}, "+OK"},
		{[]string{"FT.CONFIG", "GET", "MAXSEARCHRESULTS"}, "unlimited"},
		{[]string{"CONFIG", "SET", "ts-num-threads", "2"}, "+OK"},
		{[]string{"CONFIG", "SET", "ts-num-threads", "17"}, "- argument must be between 1 and 16 inclusive"},
		{[]string{"CONFIG", "SET", "ts-ignore-max-val-diff", "1e-400"}, "- Invalid value for `ts-ignore-max-val-diff`\r\n"},
		{[]string{"CONFIG", "SET", "bf-error-rate", "0.5"}, "+OK"},
		{[]string{"CONFIG", "GET", "bf-error-rate"}, "0.25"},
		{[]string{"CONFIG", "SET", "cf-bucket-size", "10"}, "+OK"},
		{[]string{"CONFIG", "SET", "cf-initial-size", "19"}, "Value for `cf-initial-size` must be in the range [20, 1073741824]"},
		{[]string{"CONFIG", "SET", "cf-initial-size", "20"}, "+OK"},
		{[]string{"CONFIG", "SET", "cf-bucket-size", "11"}, "Value for `cf-bucket-size` must be in the range [1, 10]"},
		{[]string{"FT.CREATE", "sc", "SCHEMA", "t", "TEXT"}, "+OK"},
		{[]string{"FT.SEARCH", "sc", "hello", "SCORER", "tfidf"}, "-SEARCH_QUERY_BAD No such scorer tfidf"},
		{[]string{"FT.SEARCH", "sc", "hello", "SCORER", "TFIDF"}, "*1\r\n:0"},
	} {
		if got := h.do(c.args...); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
}
