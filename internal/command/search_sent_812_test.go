package command

import "testing"

// A SORTBY replies its field under the name it sorted by, beside the hash
// field. The replies are Redis 8.12's.
func TestSortedAliasInSearchReplyAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "nh", "PREFIX", "1", "nh:", "SCHEMA", "ts", "TEXT", "SORTABLE", "t", "TEXT", "n", "NUMERIC", "w", "AS", "al", "NUMERIC", "SORTABLE", "x", "AS", "xs", "TEXT", "SORTABLE", "y", "AS", "yy", "TEXT")
	h.expect(":6\r\n", "HSET", "nh:1", "ts", "Hello World", "t", "Tee", "n", "2.50", "w", "0.50", "x", "ABC", "y", "Yy")
	h.expect(":2\r\n", "HSET", "nh:2", "t", "hello", "n", "07")
	h.expect("*5\r\n:2\r\n$4\r\nnh:1\r\n*14\r\n$2\r\nal\r\n$3\r\n0.5\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nt\r\n$3\r\nTee\r\n$1\r\nn\r\n$4\r\n2.50\r\n$1\r\nw\r\n$4\r\n0.50\r\n$1\r\nx\r\n$3\r\nABC\r\n$1\r\ny\r\n$2\r\nYy\r\n$4\r\nnh:2\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$2\r\n07\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "al")
	h.expect("*5\r\n:2\r\n$4\r\nnh:1\r\n*14\r\n$2\r\nxs\r\n$3\r\nabc\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nt\r\n$3\r\nTee\r\n$1\r\nn\r\n$4\r\n2.50\r\n$1\r\nw\r\n$4\r\n0.50\r\n$1\r\nx\r\n$3\r\nABC\r\n$1\r\ny\r\n$2\r\nYy\r\n$4\r\nnh:2\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$2\r\n07\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "xs")
	h.expect("*5\r\n:2\r\n$4\r\nnh:1\r\n*14\r\n$2\r\nyy\r\n$2\r\nYy\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nt\r\n$3\r\nTee\r\n$1\r\nn\r\n$4\r\n2.50\r\n$1\r\nw\r\n$4\r\n0.50\r\n$1\r\nx\r\n$3\r\nABC\r\n$1\r\ny\r\n$2\r\nYy\r\n$4\r\nnh:2\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$2\r\n07\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "yy")
	h.expect("*5\r\n:2\r\n$4\r\nnh:1\r\n*2\r\n$1\r\nt\r\n$3\r\nTee\r\n$4\r\nnh:2\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "t", "RETURN", "3", "yy", "AS", "t")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for al\r\n", "FT.SEARCH", "nh", "*", "APPLY", "@al", "AS", "c", "LIMIT", "0", "1")
}

// What a coordinator is sent of hashes: a RETURN names a column anew, a
// SORTABLE field sends what the index keeps and joins the reply. The replies
// are Redis 8.12's.
func TestSentValuesOfHashesAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "nh", "PREFIX", "1", "nh:", "SCHEMA", "ts", "TEXT", "SORTABLE", "t", "TEXT", "n", "NUMERIC", "w", "AS", "al", "NUMERIC", "SORTABLE", "x", "AS", "xs", "TEXT", "SORTABLE", "y", "AS", "yy", "TEXT")
	h.expect(":6\r\n", "HSET", "nh:1", "ts", "Hello World", "t", "Tee", "n", "2.50", "w", "0.50", "x", "ABC", "y", "Yy")
	h.expect(":2\r\n", "HSET", "nh:2", "t", "hello", "n", "07")
	h.expect("*15\r\n:2\r\n$4\r\nnh:2\r\n$-1\r\n$-1\r\n$-1\r\n$6\r\n$hello\r\n$2\r\n#7\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$2\r\n07\r\n$4\r\nnh:1\r\n$4\r\n#0.5\r\n$4\r\n$abc\r\n$-1\r\n$4\r\n$Tee\r\n$4\r\n#2.5\r\n*16\r\n$1\r\nt\r\n$3\r\nTee\r\n$1\r\nn\r\n$4\r\n2.50\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nw\r\n$4\r\n0.50\r\n$1\r\nx\r\n$3\r\nABC\r\n$1\r\ny\r\n$2\r\nYy\r\n$2\r\nal\r\n$3\r\n0.5\r\n$2\r\nxs\r\n$3\r\nabc\r\n", "FT.SEARCH", "nh", "*", "_REQUIRED_FIELDS", "5", "al", "xs", "yy", "t", "n")
	h.expect("*9\r\n:2\r\n$4\r\nnh:2\r\n$-1\r\n$-1\r\n$-1\r\n$4\r\nnh:1\r\n$4\r\n#0.5\r\n$4\r\n$abc\r\n$-1\r\n", "FT.SEARCH", "nh", "*", "NOCONTENT", "_REQUIRED_FIELDS", "3", "al", "xs", "t")
	h.expect("*9\r\n:2\r\n$4\r\nnh:2\r\n$-1\r\n$-1\r\n*0\r\n$4\r\nnh:1\r\n$12\r\n$hello world\r\n$-1\r\n*2\r\n$1\r\nq\r\n$11\r\nHello World\r\n", "FT.SEARCH", "nh", "*", "RETURN", "3", "ts", "AS", "q", "_REQUIRED_FIELDS", "2", "q", "t")
	h.expect("*7\r\n:2\r\n$4\r\nnh:2\r\n$6\r\n$hello\r\n*2\r\n$2\r\nts\r\n$5\r\nhello\r\n$4\r\nnh:1\r\n$4\r\n$Tee\r\n*2\r\n$2\r\nts\r\n$3\r\nTee\r\n", "FT.SEARCH", "nh", "*", "RETURN", "3", "t", "AS", "ts", "_REQUIRED_FIELDS", "1", "ts")
	h.expect("*7\r\n:2\r\n$4\r\nnh:2\r\n$-1\r\n*0\r\n$4\r\nnh:1\r\n$5\r\n$0.50\r\n*2\r\n$1\r\nq\r\n$4\r\n0.50\r\n", "FT.SEARCH", "nh", "*", "RETURN", "3", "w", "AS", "q", "_REQUIRED_FIELDS", "1", "q")
	h.expect("*9\r\n:2\r\n$4\r\nnh:1\r\n$12\r\n$hello world\r\n$4\r\n$Tee\r\n*2\r\n$2\r\nts\r\n$3\r\nTee\r\n$4\r\nnh:2\r\n$6\r\n$hello\r\n$6\r\n$hello\r\n*2\r\n$2\r\nts\r\n$5\r\nhello\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "ts", "RETURN", "3", "t", "AS", "ts", "WITHSORTKEYS", "_REQUIRED_FIELDS", "2", "ts", "ts")
	h.expect("*9\r\n:2\r\n$4\r\nnh:1\r\n$4\r\n$Tee\r\n$4\r\n$Tee\r\n*2\r\n$1\r\nt\r\n$3\r\nTee\r\n$4\r\nnh:2\r\n$6\r\n$hello\r\n$6\r\n$hello\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.SEARCH", "nh", "*", "SORTBY", "t", "RETURN", "3", "yy", "AS", "t", "WITHSORTKEYS", "_REQUIRED_FIELDS", "2", "t", "t")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `RETURN` at position 5 for <main>\r\n", "FT.SEARCH", "nh", "*", "LOAD", "*", "RETURN", "3", "t", "AS", "q", "_REQUIRED_FIELDS", "1", "q")
	h.expect("*9\r\n:2\r\n$4\r\n$abc\r\n$4\r\n$Tee\r\n$-1\r\n*14\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nt\r\n$3\r\nTee\r\n$1\r\nn\r\n$4\r\n2.50\r\n$1\r\nw\r\n$4\r\n0.50\r\n$1\r\nx\r\n$3\r\nABC\r\n$1\r\ny\r\n$2\r\nYy\r\n$2\r\nxs\r\n$3\r\nabc\r\n$-1\r\n$6\r\n$hello\r\n$-1\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$2\r\n07\r\n", "FT.AGGREGATE", "nh", "*", "LOAD", "*", "_REQUIRED_FIELDS", "3", "xs", "t", "yy")
}

// What a coordinator is sent of JSON: the first of several values, a boolean
// by name, nothing for a copy of matches. The replies are Redis 8.12's.
func TestSentValuesOfJSONAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "nj", "ON", "JSON", "PREFIX", "1", "nj:", "SCHEMA", "$.ts", "AS", "ts", "TEXT", "SORTABLE", "$.t", "AS", "t", "TEXT", "$.n", "AS", "n", "NUMERIC", "SORTABLE", "$.x", "AS", "x", "TAG", "SORTABLE")
	h.expect("+OK\r\n", "JSON.SET", "nj:1", "$", "{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}")
	h.expect("+OK\r\n", "JSON.SET", "nj:2", "$", "{\"ts\":[null],\"t\":\"hello\"}")
	h.expect("*13\r\n:2\r\n$4\r\nnj:2\r\n$-1\r\n$-1\r\n$-1\r\n$-1\r\n*4\r\n$1\r\n$\r\n$25\r\n{\"ts\":[null],\"t\":\"hello\"}\r\n$2\r\nts\r\n$-1\r\n$4\r\nnj:1\r\n$12\r\n$Hello World\r\n$-1\r\n$23\r\n#1.2345678901234568e+17\r\n$5\r\n$true\r\n*8\r\n$1\r\n$\r\n$76\r\n{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nn\r\n$18\r\n123456789012345680\r\n$1\r\nx\r\n$4\r\ntrue\r\n", "FT.SEARCH", "nj", "*", "_REQUIRED_FIELDS", "4", "ts", "t", "n", "x", "DIALECT", "2")
	h.expect("*11\r\n:2\r\n$4\r\nnj:2\r\n$-1\r\n$-1\r\n$-1\r\n*4\r\n$2\r\nts\r\n$-1\r\n$1\r\n$\r\n$25\r\n{\"ts\":[null],\"t\":\"hello\"}\r\n$4\r\nnj:1\r\n$12\r\n$Hello World\r\n$23\r\n#1.2345678901234568e+17\r\n$5\r\n$true\r\n*8\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\n$\r\n$76\r\n{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}\r\n$1\r\nn\r\n$18\r\n123456789012345680\r\n$1\r\nx\r\n$4\r\ntrue\r\n", "FT.SEARCH", "nj", "*", "SORTBY", "ts", "WITHSORTKEYS", "_REQUIRED_FIELDS", "3", "ts", "n", "x", "DIALECT", "2")
	h.expect("*9\r\n:2\r\n$4\r\nnj:2\r\n$6\r\n$hello\r\n$-1\r\n*4\r\n$2\r\nts\r\n$-1\r\n$1\r\nt\r\n$5\r\nhello\r\n$4\r\nnj:1\r\n$14\r\n$[\"Hello\",\"C\"]\r\n$12\r\n$Hello World\r\n*4\r\n$2\r\nts\r\n$11\r\nHello World\r\n$1\r\nt\r\n$13\r\n[\"Hello\",\"C\"]\r\n", "FT.SEARCH", "nj", "*", "SORTBY", "ts", "RETURN", "2", "t", "ts", "_REQUIRED_FIELDS", "2", "t", "ts", "DIALECT", "2")
	h.expect("*9\r\n:2\r\n$4\r\nnj:2\r\n$6\r\n$hello\r\n$6\r\n$hello\r\n*6\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nc\r\n$5\r\nhello\r\n$1\r\n$\r\n$25\r\n{\"ts\":[null],\"t\":\"hello\"}\r\n$4\r\nnj:1\r\n$14\r\n$[\"Hello\",\"C\"]\r\n$14\r\n$[\"Hello\",\"C\"]\r\n*6\r\n$1\r\nt\r\n$13\r\n[\"Hello\",\"C\"]\r\n$1\r\nc\r\n$13\r\n[\"Hello\",\"C\"]\r\n$1\r\n$\r\n$76\r\n{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}\r\n", "FT.SEARCH", "nj", "*", "LOAD", "1", "@t", "APPLY", "@t", "AS", "c", "_REQUIRED_FIELDS", "2", "t", "c", "DIALECT", "2")
	h.expect("*13\r\n:2\r\n$4\r\nnj:2\r\n$-1\r\n$-1\r\n$-1\r\n$-1\r\n*4\r\n$1\r\n$\r\n$27\r\n[{\"ts\":[null],\"t\":\"hello\"}]\r\n$2\r\nts\r\n$8\r\n[[null]]\r\n$4\r\nnj:1\r\n$12\r\n$Hello World\r\n$-1\r\n$23\r\n#1.2345678901234568e+17\r\n$5\r\n$true\r\n*8\r\n$1\r\n$\r\n$78\r\n[{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}]\r\n$2\r\nts\r\n$21\r\n[[\"Hello World\",\"B\"]]\r\n$1\r\nn\r\n$18\r\n123456789012345680\r\n$1\r\nx\r\n$4\r\ntrue\r\n", "FT.SEARCH", "nj", "*", "_REQUIRED_FIELDS", "4", "ts", "t", "n", "x", "DIALECT", "3")
	h.expect("*11\r\n:2\r\n$4\r\nnj:2\r\n$-1\r\n$-1\r\n$-1\r\n*4\r\n$2\r\nts\r\n$8\r\n[[null]]\r\n$1\r\n$\r\n$27\r\n[{\"ts\":[null],\"t\":\"hello\"}]\r\n$4\r\nnj:1\r\n$12\r\n$Hello World\r\n$23\r\n#1.2345678901234568e+17\r\n$5\r\n$true\r\n*8\r\n$2\r\nts\r\n$21\r\n[[\"Hello World\",\"B\"]]\r\n$1\r\n$\r\n$78\r\n[{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}]\r\n$1\r\nn\r\n$18\r\n123456789012345680\r\n$1\r\nx\r\n$4\r\ntrue\r\n", "FT.SEARCH", "nj", "*", "SORTBY", "ts", "WITHSORTKEYS", "_REQUIRED_FIELDS", "3", "ts", "n", "x", "DIALECT", "3")
	h.expect("*9\r\n:2\r\n$4\r\nnj:2\r\n$6\r\n$hello\r\n$-1\r\n*4\r\n$2\r\nts\r\n$8\r\n[[null]]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$4\r\nnj:1\r\n$6\r\n$Hello\r\n$12\r\n$Hello World\r\n*4\r\n$2\r\nts\r\n$21\r\n[[\"Hello World\",\"B\"]]\r\n$1\r\nt\r\n$15\r\n[[\"Hello\",\"C\"]]\r\n", "FT.SEARCH", "nj", "*", "SORTBY", "ts", "RETURN", "2", "t", "ts", "_REQUIRED_FIELDS", "2", "t", "ts", "DIALECT", "3")
	h.expect("*9\r\n:2\r\n$4\r\nnj:2\r\n$6\r\n$hello\r\n$-1\r\n*6\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$1\r\nc\r\n$9\r\n[\"hello\"]\r\n$1\r\n$\r\n$27\r\n[{\"ts\":[null],\"t\":\"hello\"}]\r\n$4\r\nnj:1\r\n$6\r\n$Hello\r\n$-1\r\n*6\r\n$1\r\nt\r\n$15\r\n[[\"Hello\",\"C\"]]\r\n$1\r\nc\r\n$15\r\n[[\"Hello\",\"C\"]]\r\n$1\r\n$\r\n$78\r\n[{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}]\r\n", "FT.SEARCH", "nj", "*", "LOAD", "1", "@t", "APPLY", "@t", "AS", "c", "_REQUIRED_FIELDS", "2", "t", "c", "DIALECT", "3")
	h.expect("*9\r\n:2\r\n$12\r\n$Hello World\r\n$5\r\n$true\r\n$-1\r\n*4\r\n$2\r\nts\r\n$19\r\n[\"Hello World\",\"B\"]\r\n$1\r\nx\r\n$1\r\n1\r\n$-1\r\n$-1\r\n$-1\r\n*2\r\n$2\r\nts\r\n$6\r\n[null]\r\n", "FT.AGGREGATE", "nj", "*", "LOAD", "2", "@ts", "@x", "_REQUIRED_FIELDS", "3", "ts", "x", "t", "DIALECT", "2")
	h.expect("*9\r\n:2\r\n$12\r\n$Hello World\r\n$5\r\n$true\r\n$-1\r\n*4\r\n$2\r\nts\r\n$21\r\n[[\"Hello World\",\"B\"]]\r\n$1\r\nx\r\n$4\r\ntrue\r\n$-1\r\n$-1\r\n$-1\r\n*2\r\n$2\r\nts\r\n$8\r\n[[null]]\r\n", "FT.AGGREGATE", "nj", "*", "LOAD", "2", "@ts", "@x", "_REQUIRED_FIELDS", "3", "ts", "x", "t", "DIALECT", "3")
	h.expect("*9\r\n:2\r\n$77\r\n${\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}\r\n$-1\r\n$23\r\n#1.2345678901234568e+17\r\n*4\r\n$1\r\n$\r\n$78\r\n[{\"ts\":[\"Hello World\",\"B\"],\"t\":[\"Hello\",\"C\"],\"n\":123456789012345678,\"x\":true}]\r\n$1\r\nn\r\n$18\r\n123456789012345680\r\n$26\r\n${\"ts\":[null],\"t\":\"hello\"}\r\n$-1\r\n$-1\r\n*2\r\n$1\r\n$\r\n$27\r\n[{\"ts\":[null],\"t\":\"hello\"}]\r\n", "FT.AGGREGATE", "nj", "*", "LOAD", "*", "_REQUIRED_FIELDS", "3", "$", "t", "n", "DIALECT", "3")
}
