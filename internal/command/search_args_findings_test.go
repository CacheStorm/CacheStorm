package command

import "testing"

// Found by scripts/diff-fuzz-search.py and diff-fuzz-aggregate.py with
// FUZZ_ARGERR; the replies are Redis 8.2's.

func argsHarness(t *testing.T) *cursorHarness {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ax", "ON", "HASH", "PREFIX", "1", "ax:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE", "m", "NUMERIC", "g", "GEO")
	h.expect(":4\r\n", "HSET", "ax:1", "t", "hello world", "n", "1", "m", "100", "g", "1,2")
	h.expect(":2\r\n", "HSET", "ax:2", "t", "hello", "n", "5")
	return h
}

// FT.SEARCH's arguments are read as RediSearch's AREQ_Compile reads them:
// the query's options, then the options any place takes, then the steps;
// numbers as C's strtoll and strtod read them, FILTER's bounds as
// fast_float does; the first malformed argument is the reply, before the
// checks that need the index (language, scorer, FILTER's field from
// dialect 2) and the sorter's property, checked once the query's
// iterators are built.
func TestSearchArgumentsAsRediSearchReadsThem(t *testing.T) {
	h := argsHarness(t)
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO` at position 3 for <main>\r\n", "FT.SEARCH", "ax", "hello", "FOO")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Expected an argument, but none provided\r\n", "FT.SEARCH", "ax", "hello", "SLOP")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Could not convert argument to expected type\r\n", "FT.SEARCH", "ax", "hello", "SLOP", "x")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Could not convert argument to expected type\r\n", "FT.SEARCH", "ax", "hello", "SLOP", "nan")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Value is outside acceptable bounds\r\n", "FT.SEARCH", "ax", "hello", "SLOP", "99999999999")
	h.expect("-SEARCH_PARSE_ARGS Need argument for TIMEOUT\r\n", "FT.SEARCH", "ax", "hello", "TIMEOUT")
	h.expect("-SEARCH_PARSE_ARGS TIMEOUT requires a non negative integer\r\n", "FT.SEARCH", "ax", "hello", "TIMEOUT", "1.5")
	h.expect("-SEARCH_QUERY_BAD No such language\r\n", "FT.SEARCH", "ax", "hello", "LANGUAGE", "xx")
	h.expect("*3\r\n:2\r\n$4\r\nax:2\r\n$4\r\nax:1\r\n", "FT.SEARCH", "ax", "hello", "LANGUAGE", "German", "NOCONTENT")
	h.expect("-SEARCH_QUERY_BAD No such language\r\n", "FT.SEARCH", "ax", "hello", "SCORER", "nope", "LANGUAGE", "xx")
	h.expect("-SEARCH_PARSE_ARGS TIMEOUT requires a non negative integer\r\n", "FT.SEARCH", "ax", "hello", "SCORER", "nope", "TIMEOUT", "x")
	h.expect("-SEARCH_PARSE_ARGS Need an argument for DIALECT\r\n", "FT.SEARCH", "ax", "hello", "DIALECT")
	h.expect("-SEARCH_PARSE_ARGS DIALECT requires a non negative integer >=1 and <= 4\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "9")
	h.expect("*3\r\n:2\r\n$4\r\nax:2\r\n$4\r\nax:1\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "2.0", "NOCONTENT")
	h.expect("-SEARCH_ADD_ARGS Parameters must be specified in PARAM VALUE pairs\r\n", "FT.SEARCH", "ax", "hello", "PARAMS", "1", "a")
	h.expect("-SEARCH_ADD_ARGS Multiple PARAMS are not allowed. Parameters can be defined only once\r\n", "FT.SEARCH", "ax", "hello", "PARAMS", "2", "a", "b", "PARAMS", "2", "c", "d")
	h.expect("-SEARCH_ADD_ARGS Duplicate parameter `a`\r\n", "FT.SEARCH", "ax", "hello", "PARAMS", "4", "a", "b", "a", "d")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for INKEYS: Could not convert argument to expected type\r\n", "FT.SEARCH", "ax", "hello", "INKEYS", "x")
	h.expect("*2\r\n:1\r\n$4\r\nax:1\r\n", "FT.SEARCH", "ax", "hello", "INKEYS", "1.0", "ax:1", "NOCONTENT")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for RETURN: Could not convert argument to expected type\r\n", "FT.SEARCH", "ax", "hello", "RETURN", "1.5", "t")
	h.expect("-SEARCH_PARSE_ARGS FILTER requires 3 arguments\r\n", "FT.SEARCH", "ax", "hello", "FILTER", "n")
	h.expect("-SEARCH_PARSE_ARGS Bad lower range: a\r\n", "FT.SEARCH", "ax", "hello", "FILTER", "n", "a", "b")
	h.expect("*3\r\n:2\r\n$4\r\nax:2\r\n$4\r\nax:1\r\n", "FT.SEARCH", "ax", "hello", "FILTER", "n", " 1", "+5", "NOCONTENT")
	h.expect("-SEARCH_PARSE_ARGS Bad lower range: inf\r\n", "FT.SEARCH", "ax", "hello", "FILTER", "n", "inf", "5")
	h.expect("-SEARCH_PARSE_ARGS GEOFILTER requires 5 arguments\r\n", "FT.SEARCH", "ax", "hello", "GEOFILTER", "g", "1", "2", "3")
	h.expect("-SEARCH_PARSE_ARGS Unknown distance unit xx\r\n", "FT.SEARCH", "ax", "hello", "GEOFILTER", "g", "1", "2", "3", "xx")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for <lon>: Could not convert argument to expected type\r\n", "FT.SEARCH", "ax", "hello", "GEOFILTER", "g", "a", "2", "3", "km")
	h.expect("-SEARCH_QUERY_BAD Unknown Field 'zz'\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "2", "FILTER", "zz", "1", "2")
	h.expect("-SEARCH_QUERY_BAD Field is not a numeric field, field: t\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "2", "FILTER", "t", "1", "2")
	h.expect("-SEARCH_QUERY_BAD Field is not a geo field, field: n\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "2", "GEOFILTER", "n", "1", "2", "3", "km")
	h.expect("-SEARCH_PARSE_ARGS Numeric/Geo filter value/s cannot be empty\r\n", "FT.SEARCH", "ax", "hello", "DIALECT", "2", "FILTER", "n", "", "5")
	h.expect("-SEARCH_QUERY_BAD option `GROUPBY` is mutually exclusive with simple (i.e. search) options\r\n", "FT.SEARCH", "ax", "hello", "GROUPBY", "0")
	h.expect("-SEARCH_PARSE_ARGS Multiple SORTBY steps are not allowed\r\n", "FT.SEARCH", "ax", "hello", "SORTBY", "n", "SORTBY", "t")
	h.expect("-SEARCH_PARSE_ARGS SORTBY MAX is not supported by FT.SEARCH\r\n", "FT.SEARCH", "ax", "hello", "SORTBY", "n", "MAX", "3")
	h.expect("-SEARCH_PARSE_ARGS ADDSCORES is not supported on FT.SEARCH\r\n", "FT.SEARCH", "ax", "hello", "ADDSCORES")
	h.expect("-SEARCH_VALUE_BAD EXPAND format is only supported with RESP3\r\n", "FT.SEARCH", "ax", "hello", "FORMAT", "EXPAND")
	h.expect("-SEARCH_PARSE_ARGS FORMAT x is not supported\r\n", "FT.SEARCH", "ax", "hello", "FORMAT", "x")
	h.expect("-SEARCH_PARSE_ARGS ADDSCORES is not supported on FT.SEARCH\r\n", "FT.SEARCH", "ax", "hello", "WITHSCORES", "EXPLAINSCORE", "ADDSCORES")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `NOCONTENT` at position 7 for <main>\r\n", "FT.SEARCH", "ax", "hello", "APPLY", "1", "AS", "x", "NOCONTENT")
	h.expect("*2\r\n:2\r\n$4\r\nax:2\r\n", "FT.SEARCH", "ax", "hello", "LIMIT", "0", "1.0", "NOCONTENT")
	h.expect("-SEARCH_PROP_NOT_FOUND Property `zz` not loaded nor in schema\r\n", "FT.SEARCH", "ax", "hello", "SORTBY", "zz")
	h.expect("*1\r\n:2\r\n", "FT.SEARCH", "ax", "hello", "SORTBY", "zz", "LIMIT", "0", "0")
	h.expect("-SEARCH_PROP_NOT_FOUND Property `@n` not loaded nor in schema\r\n", "FT.SEARCH", "ax", "nomatch", "SORTBY", "@n")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `NOCONTENT` at position 8 for <main>\r\n", "FT.SEARCH", "ax", "hello", "LOAD", "1", "@zz", "SORTBY", "zz", "NOCONTENT")
	h.expect("*5\r\n:2\r\n$4\r\nax:2\r\n*2\r\n$1\r\nt\r\n$9\r\nhello... \r\n$4\r\nax:1\r\n*2\r\n$1\r\nt\r\n$10\r\nhello ... \r\n", "FT.SEARCH", "ax", "hello", "SUMMARIZE", "FRAGS", "+2", "LEN", "2", "RETURN", "1", "t")
}

// FT.AGGREGATE's options are read the same way; a GROUPBY's reducers are
// built as RediSearch's factories build them (name, then arguments in
// order: QUANTILE's percentile read past its arguments, COUNT without
// any, FIRST_VALUE and QUANTILE refusing extra ones), a LOAD after a
// GROUPBY or with an AS but no name is refused when the steps are built,
// a LOAD ... AS of a missing field makes the name read nothing, and
// WITHSCORES sends each row's score.
func TestAggregateArgumentsReducersAndScores(t *testing.T) {
	h := argsHarness(t)
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Expected an argument, but none provided\r\n", "FT.AGGREGATE", "ax", "hello", "SLOP")
	h.expect("-SEARCH_PARSE_ARGS TIMEOUT requires a non negative integer\r\n", "FT.AGGREGATE", "ax", "hello", "TIMEOUT", "x")
	h.expect("-SEARCH_QUERY_BAD No such language\r\n", "FT.AGGREGATE", "ax", "hello", "LANGUAGE", "xx")
	h.expect("-SEARCH_PARSE_ARGS RETURN is not supported on FT.AGGREGATE\r\n", "FT.AGGREGATE", "ax", "hello", "RETURN", "1", "t")
	h.expect("-SEARCH_PARSE_ARGS HIGHLIGHT is not supported on FT.AGGREGATE\r\n", "FT.AGGREGATE", "ax", "hello", "HIGHLIGHT")
	h.expect("-SEARCH_PARSE_ARGS BM25STD_TANH_FACTOR must be between 1 and 10000 inclusive\r\n", "FT.AGGREGATE", "ax", "hello", "BM25STD_TANH_FACTOR", "0")
	h.expect("-SEARCH_PARSE_ARGS FORMAT x is not supported\r\n", "FT.AGGREGATE", "ax", "hello", "FORMAT", "x")
	h.expect("*3\r\n:2\r\n*2\r\n$1\r\nn\r\n$1\r\n1\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n", "FT.AGGREGATE", "ax", "hello", "LOAD", "1.0", "@n")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for REDUCE: SUCCESS\r\n", "FT.AGGREGATE", "ax", "hello", "GROUPBY", "0", "REDUCE")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for COUNT: Could not convert argument to expected type\r\n", "FT.AGGREGATE", "ax", "hello", "GROUPBY", "0", "REDUCE", "COUNT", "x")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for MAX: Could not convert argument to expected type\r\n", "FT.AGGREGATE", "ax", "hello", "SORTBY", "1", "@n", "MAX")
	h.expect("-SEARCH_LIMIT_OVER Cannot sort by more than 8 fields\r\n", "FT.AGGREGATE", "ax", "hello", "SORTBY", "9", "@a", "@b", "@c", "@d", "@e", "@f", "@g", "@h", "@i")
	h.expect("*3\r\n:2\r\n*2\r\n$1\r\nn\r\n$1\r\n1\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n", "FT.AGGREGATE", "ax", "*", "SORTBY", "1", "@n", "MAX", "2.0")
	h.expect("-SEARCH_LIMIT_OVER LIMIT exceeds maximum of 2147483648\r\n", "FT.AGGREGATE", "ax", "hello", "LIMIT", "0", "99999999999")
	h.expect("-SEARCH_REDUCER_NOT_FOUND No such reducer: nope\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "nope", "0")
	h.expect("-SEARCH_ATTR_BAD Count accepts 0 values only\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "COUNT", "1", "@n")
	h.expect("-SEARCH_REDUCER_NOT_FOUND No such reducer: nope\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "x", "REDUCE", "nope", "0", "AS", "x")
	h.expect("-SEARCH_PARSE_ARGS Percentage must be between 0.0 and 1.0\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "2", "@n", "2")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for QUANTILE: Could not convert argument to expected type\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "1", "@n", "AS", "q")
	h.expect("-SEARCH_PARSE_ARGS Invalid resolution\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "3", "@n", "0.5", "0")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `x` at position 11 for <main>\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "3", "@n", "0.5", "1", "x", "x")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for QUANTILE: Could not convert argument to expected type\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "2", "@n", " 1", "AS", "q")
	h.expect("-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `zz`\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "FIRST_VALUE", "3", "@n", "BY", "@zz")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `DESC` at position 1 for FIRST_VALUE\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "FIRST_VALUE", "3", "@n", "DESC", "x")
	h.expect("-SEARCH_PARSE_ARGS Sample size too large\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "RANDOM_SAMPLE", "2", "@n", "1001")
	h.expect("-SEARCH_PARSE_ARGS Missing arguments for SUM\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "SUM", "0")
	h.expect("*2\r\n:1\r\n*2\r\n$23\r\n__generated_aliassumn,x\r\n$1\r\n6\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "SUM", "2", "@n", "x")
	h.expect("*2\r\n:1\r\n*2\r\n$0\r\n\r\n$1\r\n2\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "")
	h.expect("-SEARCH_QUERY_BAD LOAD cannot be applied after projectors or reducers\r\n", "FT.AGGREGATE", "ax", "*", "GROUPBY", "1", "@n", "LOAD", "1", "@t")
	h.expect("-SEARCH_PARSE_ARGS LOAD path AS name - must be accompanied with NAME\r\n", "FT.AGGREGATE", "ax", "*", "LOAD", "2", "@t", "AS")
	h.expect("-SEARCH_PARSE_ARGS Alias for LOAD cannot be `AS`\r\n", "FT.AGGREGATE", "ax", "*", "LOAD", "3", "@t", "AS", "AS")
	h.expect("*3\r\n:2\r\n*0\r\n*0\r\n", "FT.AGGREGATE", "ax", "*", "LOAD", "3", "nosuch", "AS", "m", "SORTBY", "1", "@m")
	h.expect("*5\r\n:2\r\n$18\r\n1.1578947401443016\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n$18\r\n0.8799999980926514\r\n*2\r\n$1\r\nn\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ax", "*", "WITHSCORES", "LOAD", "1", "@n", "SORTBY", "2", "@n", "DESC")
	h.expect("*5\r\n:2\r\n$1\r\n0\r\n*2\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\n0\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n", "FT.AGGREGATE", "ax", "*", "WITHSCORES", "GROUPBY", "1", "@n", "SORTBY", "1", "@n")
	h.expect("*2\r\n:1\r\n*2\r\n$9\r\nADDSCORES\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ax", "*", "APPLY", "1", "AS", "ADDSCORES", "LIMIT", "0", "1")
}
