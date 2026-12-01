package command

import "testing"

// Found by comparing the other FT.* commands' argument errors with Redis
// 8.2; the replies are Redis 8.2's.

// FT.EXPLAIN reads its arguments as a request whose kind the options
// decide: a HIGHLIGHT, SUMMARIZE or RETURN makes it a search (whose
// FILTER and GEOFILTER lead the tree, numeric ones first, then INKEYS's
// IDS; in dialect 1 a filter on a field of another type is <empty>), a
// GROUPBY an aggregation. FT.SPELLCHECK reads DIALECT and PARAMS as
// RediSearch does, and the other commands answer an unknown index with
// "name: no such index".
func TestOtherSearchCommandArguments(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "mx", "PREFIX", "1", "mx:", "SCHEMA", "t", "TEXT", "g", "TAG", "n", "NUMERIC")
	h.expect(":2\r\n", "HSET", "mx:1", "t", "x", "n", "1")
	h.expect(":2\r\n", "HSET", "mx:2", "t", "y", "n", "5")
	h.expect(":2\r\n", "HSET", "mx:3", "t", "x y", "n", "3")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO` at position 3 for <main>\r\n", "FT.EXPLAIN", "mx", "hello", "FOO")
	h.expect("-SEARCH_PARSE_ARGS Need an argument for DIALECT\r\n", "FT.EXPLAIN", "mx", "hello", "DIALECT")
	h.expect("-SEARCH_PARSE_ARGS DIALECT requires a non negative integer >=1 and <= 4\r\n", "FT.EXPLAIN", "mx", "hello", "DIALECT", "x")
	h.expect("-SEARCH_ADD_ARGS Parameters must be specified in PARAM VALUE pairs\r\n", "FT.EXPLAIN", "mx", "hello", "PARAMS", "1", "a")
	h.expect("$6\r\nhello\n\r\n", "FT.EXPLAIN", "mx", "hello", "VERBATIM")
	h.expect("-SEARCH_QUERY_BAD No such language\r\n", "FT.EXPLAIN", "mx", "hello", "LANGUAGE", "xx")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SLOP: Could not convert argument to expected type\r\n", "FT.EXPLAIN", "mx", "hello", "SLOP", "x")
	h.expect("$37\r\nUNION {\n  hello\n  +hello(expanded)\n}\n\r\n", "FT.EXPLAIN", "mx", "hello", "INFIELDS", "1", "t")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for SORTBY: Could not convert argument to expected type\r\n", "FT.EXPLAIN", "mx", "hello", "SORTBY", "n")
	h.expect("-SEARCH_QUERY_BAD No such scorer nope\r\n", "FT.EXPLAIN", "mx", "hello", "SCORER", "nope")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `1` at position 5 for <main>\r\n", "FT.EXPLAIN", "mx", "hello", "FILTER", "n", "1", "2")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `HIGHLIGHT` at position 5 for <main>\r\n", "FT.EXPLAIN", "mx", "hello", "GROUPBY", "0", "HIGHLIGHT")
	h.expect("-SEARCH_QUERY_BAD option `GROUPBY` is mutually exclusive with simple (i.e. search) options\r\n", "FT.EXPLAIN", "mx", "hello", "RETURN", "1", "t", "GROUPBY", "0")
	h.expect("$143\r\nINTERSECT {\n  NUMERIC {1.000000 <= @n <= 2.000000}\n  UNION {\n    hello\n    +hello(expanded)\n  }\n  UNION {\n    world\n    +world(expanded)\n  }\n}\n\r\n", "FT.EXPLAIN", "mx", "hello world", "HIGHLIGHT", "FILTER", "n", "1", "2")
	h.expect("$170\r\nINTERSECT {\n  IDS {3,1,}\n  <empty>\n  NUMERIC {1.000000 < @n <= inf}\n  UNION {\n    NUMERIC {1.000000 <= @n <= 2.000000}\n    UNION {\n      x\n      +x(expanded)\n    }\n  }\n}\n\r\n", "FT.EXPLAIN", "mx", "@n:[1 2] | x", "HIGHLIGHT", "FILTER", "n", "(1", "+inf", "GEOFILTER", "g", "1", "2", "3", "km", "INKEYS", "3", "mx:3", "nope", "mx:1")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO` at position 3 for <main>\r\n", "FT.EXPLAINCLI", "mx", "hello", "FOO")
	h.expect("*2\r\n:1\r\n$4\r\nmx:3\r\n", "FT.SEARCH", "mx", "x", "NOCONTENT", "FILTER", "n", "2", "+inf", "FILTER", "n", "-inf", "4")
	h.expect("-SEARCH_PARSE_ARGS Need an argument for DIALECT\r\n", "FT.SPELLCHECK", "mx", "helo", "DIALECT")
	h.expect("-SEARCH_PARSE_ARGS DIALECT requires a non negative integer >=1 and <= 4\r\n", "FT.SPELLCHECK", "mx", "helo(", "DIALECT", "9")
	h.expect("*1\r\n*3\r\n+TERM\r\n$4\r\nhelo\r\n*0\r\n", "FT.SPELLCHECK", "mx", "helo", "DIALECT", "2.0")
	h.expect("-SEARCH_ADD_ARGS Parameters must be specified in PARAM VALUE pairs\r\n", "FT.SPELLCHECK", "mx", "helo", "PARAMS", "1", "a")
	h.expect("-SEARCH_ADD_ARGS Duplicate parameter `a`\r\n", "FT.SPELLCHECK", "mx", "helo", "PARAMS", "4", "a", "b", "a", "c")
	h.expect("-bad distance given, distance must be a natural number between 1 to 4\r\n", "FT.SPELLCHECK", "mx", "helo", "DISTANCE", "01")
	h.expect("-SEARCH_ATTR_BAD Not a tag field\r\n", "FT.TAGVALS", "mx", "t")
	h.expect("-SEARCH_ATTR_BAD No such field\r\n", "FT.TAGVALS", "mx", "zz")
	h.expect("-ERR wrong number of arguments for 'FT.TAGVALS' command\r\n", "FT.TAGVALS", "mx", "g", "x")
	h.expect("-ERR wrong number of arguments for 'FT.TAGVALS' command\r\n", "FT.TAGVALS", "mx")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.TAGVALS", "nosuch", "g")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.INFO", "nosuch")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.ALIASADD", "a1", "nosuch")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.ALIASUPDATE", "a1", "nosuch")
	h.expect("-ERR wrong number of arguments for 'FT.GET' command\r\n", "FT.GET", "mx")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.GET", "nosuch", "k")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.DEL", "nosuch", "k")
	h.expect("-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", "FT.ADD", "nosuch", "d", "1", "FIELDS", "t", "x")
}
