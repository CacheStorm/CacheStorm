package command

import "testing"

// Found by comparing JSON indexes' replies with Redis 8.2; the replies
// are Redis 8.2's.

// From dialect 3 on, RediSearch replies a JSON document's values as every
// match of their path serialized as a JSON array ([doc] for the whole
// document), but for a SORTABLE field of one value, and compares them by
// their first value; FORMAT EXPAND (RESP3, JSON, dialect 3 or more when
// DIALECT comes after it) sends them as RESP3 values.
func TestSearchJSONDialect3AndExpand(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "jy", "ON", "JSON", "PREFIX", "1", "jy:", "SCHEMA", "$.t", "AS", "t", "TEXT", "SORTABLE", "$.n", "AS", "n", "NUMERIC", "SORTABLE", "$.arr[*]", "AS", "arr", "NUMERIC", "SORTABLE", "$.tags[*]", "AS", "tags", "TAG", "SORTABLE")
	h.expect("+OK\r\n", "FT.CREATE", "jx", "ON", "JSON", "PREFIX", "1", "jx:", "SCHEMA", "$.t", "AS", "t", "TEXT", "$.n", "AS", "n", "NUMERIC", "$.arr[*]", "AS", "arr", "NUMERIC")
	h.expect("+OK\r\n", "JSON.SET", "jy:1", "$", "{\"t\":\"Hello\",\"n\":5,\"arr\":[3,1,2],\"tags\":[\"X\",\"y\"]}")
	h.expect("+OK\r\n", "JSON.SET", "jx:1", "$", "{\"t\":\"hello\",\"n\":5.5,\"arr\":[1,2],\"o\":{\"k\":true,\"z\":null}}")
	h.expect("*3\r\n:1\r\n$4\r\njy:1\r\n*8\r\n$1\r\nt\r\n$5\r\nHello\r\n$1\r\nn\r\n$1\r\n5\r\n$3\r\narr\r\n$7\r\n[3,1,2]\r\n$4\r\ntags\r\n$9\r\n[\"X\",\"y\"]\r\n", "FT.SEARCH", "jy", "hello", "RETURN", "4", "t", "n", "arr", "tags", "DIALECT", "3")
	h.expect("*3\r\n:1\r\n$4\r\njy:1\r\n*8\r\n$1\r\nt\r\n$5\r\nHello\r\n$1\r\nn\r\n$1\r\n5\r\n$3\r\narr\r\n$1\r\n3\r\n$4\r\ntags\r\n$1\r\nX\r\n", "FT.SEARCH", "jy", "hello", "RETURN", "4", "t", "n", "arr", "tags", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n*8\r\n$1\r\nt\r\n$5\r\nHello\r\n$1\r\nn\r\n$1\r\n5\r\n$3\r\narr\r\n$7\r\n[3,1,2]\r\n$4\r\ntags\r\n$9\r\n[\"X\",\"y\"]\r\n", "FT.AGGREGATE", "jy", "hello", "LOAD", "4", "@t", "@n", "@arr", "@tags", "DIALECT", "3")
	h.expect("*2\r\n:1\r\n*4\r\n$3\r\narr\r\n$7\r\n[3,1,2]\r\n$1\r\nx\r\n$7\r\n[3,1,2]\r\n", "FT.AGGREGATE", "jy", "hello", "APPLY", "@arr", "AS", "x", "DIALECT", "3")
	h.expect("*3\r\n:1\r\n$4\r\njx:1\r\n*6\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$1\r\nn\r\n$5\r\n[5.5]\r\n$3\r\narr\r\n$5\r\n[1,2]\r\n", "FT.SEARCH", "jx", "hello", "RETURN", "3", "t", "n", "arr", "DIALECT", "3")
	h.expect("*3\r\n:1\r\n$4\r\njx:1\r\n*2\r\n$1\r\n$\r\n$59\r\n[{\"t\":\"hello\",\"n\":5.5,\"arr\":[1,2],\"o\":{\"k\":true,\"z\":null}}]\r\n", "FT.SEARCH", "jx", "hello", "DIALECT", "3")
	h.expect("*3\r\n:1\r\n$4\r\njx:1\r\n*4\r\n$3\r\n$.o\r\n$21\r\n[{\"k\":true,\"z\":null}]\r\n$8\r\n$.arr[*]\r\n$5\r\n[1,2]\r\n", "FT.SEARCH", "jx", "hello", "RETURN", "2", "$.o", "$.arr[*]", "DIALECT", "4")
	h.expect("*2\r\n:1\r\n*6\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$3\r\narr\r\n$5\r\n[1,2]\r\n$3\r\n$.o\r\n$21\r\n[{\"k\":true,\"z\":null}]\r\n", "FT.AGGREGATE", "jx", "hello", "LOAD", "3", "@t", "@arr", "$.o", "DIALECT", "3")
	h.expect("*2\r\n:1\r\n*4\r\n$1\r\nn\r\n$5\r\n[5.5]\r\n$1\r\nx\r\n$3\r\n6.5\r\n", "FT.AGGREGATE", "jx", "hello", "LOAD", "1", "@n", "APPLY", "@n + 1", "AS", "x", "DIALECT", "3")
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\n$\r\n$59\r\n[{\"t\":\"hello\",\"n\":5.5,\"arr\":[1,2],\"o\":{\"k\":true,\"z\":null}}]\r\n", "FT.AGGREGATE", "jx", "hello", "LOAD", "*", "DIALECT", "3")
	h.expect("-SEARCH_VALUE_BAD EXPAND format is only supported with RESP3\r\n", "FT.SEARCH", "jx", "hello", "FORMAT", "EXPAND")
	h.resp3 = true
	h.expect("-SEARCH_LIMIT_OVER EXPAND format requires dialect 3 or greater\r\n", "FT.SEARCH", "jx", "hello", "FORMAT", "EXPAND", "DIALECT", "2")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%3\r\n+id\r\n$4\r\njx:1\r\n+extra_attributes\r\n%1\r\n$1\r\n$\r\n*1\r\n%4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n,5.5\r\n$3\r\narr\r\n*2\r\n:1\r\n:2\r\n$1\r\no\r\n%2\r\n$1\r\nk\r\n:1\r\n$1\r\nz\r\n_\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.SEARCH", "jx", "hello", "DIALECT", "2", "FORMAT", "EXPAND")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%3\r\n+id\r\n$4\r\njx:1\r\n+extra_attributes\r\n%1\r\n$1\r\n$\r\n*1\r\n%4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n,5.5\r\n$3\r\narr\r\n*2\r\n:1\r\n:2\r\n$1\r\no\r\n%2\r\n$1\r\nk\r\n:1\r\n$1\r\nz\r\n_\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.SEARCH", "jx", "hello", "FORMAT", "EXPAND")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%3\r\n+id\r\n$4\r\njx:1\r\n+extra_attributes\r\n%3\r\n$1\r\nt\r\n*1\r\n$5\r\nhello\r\n$3\r\narr\r\n*2\r\n:1\r\n:2\r\n$3\r\n$.o\r\n*1\r\n%2\r\n$1\r\nk\r\n:1\r\n$1\r\nz\r\n_\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.SEARCH", "jx", "hello", "FORMAT", "EXPAND", "RETURN", "3", "t", "arr", "$.o")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%2\r\n+extra_attributes\r\n%3\r\n$1\r\nt\r\n*1\r\n$5\r\nhello\r\n$3\r\narr\r\n*2\r\n:1\r\n:2\r\n$1\r\nn\r\n*1\r\n,5.5\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "jx", "hello", "FORMAT", "EXPAND", "LOAD", "3", "@t", "@arr", "@n")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%3\r\n+id\r\n$4\r\njy:1\r\n+extra_attributes\r\n%3\r\n$1\r\nt\r\n$5\r\nHello\r\n$3\r\narr\r\n*3\r\n:3\r\n:1\r\n:2\r\n$4\r\ntags\r\n*2\r\n$1\r\nX\r\n$1\r\ny\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.SEARCH", "jy", "hello", "FORMAT", "EXPAND", "RETURN", "3", "t", "arr", "tags")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%2\r\n+extra_attributes\r\n%1\r\n$1\r\n$\r\n*1\r\n%4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n,5.5\r\n$3\r\narr\r\n*2\r\n:1\r\n:2\r\n$1\r\no\r\n%2\r\n$1\r\nk\r\n:1\r\n$1\r\nz\r\n_\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "jx", "hello", "FORMAT", "EXPAND", "LOAD", "*")
}
