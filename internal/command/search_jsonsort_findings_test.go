package command

import "testing"

// JSON values in aggregate sorts, groups and expressions, as Redis 8.2
// replies them (the replies are Redis 8.2's). A field not SORTABLE loads
// implicitly as LOAD does (an array serialized, a null as null); a
// SORTABLE array is a pair compared by its first value; from dialect 3
// every value is a pair, which groups, computes and sorts as its first
// value. Values compare as RSValue_Cmp does, failing on a number against a
// string that reads as none (the first failed comparison of RediSearch's
// sorter, in index order, names the string; a pair holding a null prints
// as C's "(null)").
func TestSearchJSONSortValues(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "jn", "ON", "JSON", "PREFIX", "1", "jn:", "SCHEMA", "$.n", "AS", "n", "NUMERIC", "$.t", "AS", "t", "TEXT", "$.g", "AS", "g", "TAG")
	h.expect("+OK\r\n", "FT.CREATE", "js", "ON", "JSON", "PREFIX", "1", "js:", "SCHEMA", "$.n", "AS", "n", "NUMERIC", "SORTABLE", "$.t", "AS", "t", "TEXT", "SORTABLE")
	h.expect("+OK\r\n", "JSON.SET", "jn:0", "$", "{\"n\":[7,2,5],\"t\":[\"running red\",\"x\"],\"g\":\"c\"}")
	h.expect("+OK\r\n", "JSON.SET", "js:0", "$", "{\"n\":[7,2,5],\"t\":[\"running red\",\"x\"],\"g\":\"c\"}")
	h.expect("+OK\r\n", "JSON.SET", "jn:1", "$", "{\"n\":2,\"t\":\"blue\",\"g\":[\"c\"]}")
	h.expect("+OK\r\n", "JSON.SET", "js:1", "$", "{\"n\":2,\"t\":\"blue\",\"g\":[\"c\"]}")
	h.expect("+OK\r\n", "JSON.SET", "jn:2", "$", "{\"n\":null,\"t\":\"the\",\"g\":[\"b\",\"c\"]}")
	h.expect("+OK\r\n", "JSON.SET", "js:2", "$", "{\"n\":null,\"t\":\"the\",\"g\":[\"b\",\"c\"]}")
	h.expect("+OK\r\n", "JSON.SET", "jn:3", "$", "{\"x\":1,\"g\":\"b\"}")
	h.expect("+OK\r\n", "JSON.SET", "js:3", "$", "{\"x\":1,\"g\":\"b\"}")
	h.expect("+OK\r\n", "JSON.SET", "jn:4", "$", "{\"n\":[],\"t\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "js:4", "$", "{\"n\":[],\"t\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "jn:5", "$", "{\"n\":[1],\"t\":[\"data\"],\"g\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "js:5", "$", "{\"n\":[1],\"t\":[\"data\"],\"g\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "jn:6", "$", "{\"n\":5,\"t\":\"fox\",\"k\":\"v\"}")
	h.expect("+OK\r\n", "JSON.SET", "js:6", "$", "{\"n\":5,\"t\":\"fox\",\"k\":\"v\"}")
	h.expect("+OK\r\n", "JSON.SET", "jn:7", "$", "{\"n\":[null],\"t\":[null],\"k\":1}")
	h.expect("+OK\r\n", "JSON.SET", "js:7", "$", "{\"n\":[null],\"t\":[null],\"k\":1}")
	// index jn
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "1")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "1")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"data\"]\r\n*2\r\n$1\r\nt\r\n$19\r\n[\"running red\",\"x\"]\r\n*2\r\n$1\r\nt\r\n$2\r\n[]\r\n*2\r\n$1\r\nt\r\n$6\r\n[null]\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n*2\r\n$1\r\nt\r\n$3\r\nthe\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.SEARCH", "jn", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "1")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.SEARCH", "jn", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "1")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "2")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "2")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"data\"]\r\n*2\r\n$1\r\nt\r\n$19\r\n[\"running red\",\"x\"]\r\n*2\r\n$1\r\nt\r\n$2\r\n[]\r\n*2\r\n$1\r\nt\r\n$6\r\n[null]\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n*2\r\n$1\r\nt\r\n$3\r\nthe\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.SEARCH", "jn", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "2")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.SEARCH", "jn", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "2")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nn\r\n$6\r\n[null]\r\n*2\r\n$1\r\nn\r\n$8\r\n[[null]]\r\n*2\r\n$1\r\nn\r\n$5\r\n[[1]]\r\n*2\r\n$1\r\nn\r\n$3\r\n[2]\r\n*2\r\n$1\r\nn\r\n$3\r\n[5]\r\n*2\r\n$1\r\nn\r\n$9\r\n[[7,2,5]]\r\n*0\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "3")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nn\r\n$9\r\n[[7,2,5]]\r\n*2\r\n$1\r\nn\r\n$3\r\n[5]\r\n*2\r\n$1\r\nn\r\n$3\r\n[2]\r\n*2\r\n$1\r\nn\r\n$5\r\n[[1]]\r\n*2\r\n$1\r\nn\r\n$8\r\n[[null]]\r\n*2\r\n$1\r\nn\r\n$6\r\n[null]\r\n*0\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "3")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nt\r\n$8\r\n[[null]]\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"blue\"]\r\n*2\r\n$1\r\nt\r\n$10\r\n[[\"data\"]]\r\n*2\r\n$1\r\nt\r\n$7\r\n[\"fox\"]\r\n*2\r\n$1\r\nt\r\n$21\r\n[[\"running red\",\"x\"]]\r\n*2\r\n$1\r\nt\r\n$7\r\n[\"the\"]\r\n*0\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
	h.expect("*9\r\n:8\r\n$4\r\njn:0\r\n$4\r\njn:6\r\n$4\r\njn:1\r\n$4\r\njn:5\r\n$4\r\njn:7\r\n$4\r\njn:2\r\n$4\r\njn:4\r\n$4\r\njn:3\r\n", "FT.SEARCH", "jn", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "3")
	h.expect("*9\r\n:4\r\n$4\r\njn:5\r\n*2\r\n$1\r\nt\r\n$10\r\n[[\"data\"]]\r\n$4\r\njn:1\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"blue\"]\r\n$4\r\njn:6\r\n*2\r\n$1\r\nt\r\n$7\r\n[\"fox\"]\r\n$4\r\njn:0\r\n*2\r\n$1\r\nt\r\n$21\r\n[[\"running red\",\"x\"]]\r\n", "FT.SEARCH", "jn", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "3")
	h.expect("*8\r\n:7\r\n*4\r\n$1\r\nn\r\n$-1\r\n$1\r\nc\r\n$1\r\n2\r\n*4\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$2\r\n[]\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$6\r\n[null]\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$1\r\n5\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$3\r\n[1]\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$7\r\n[7,2,5]\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "jn", "*", "GROUPBY", "1", "@n", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "DIALECT", "2")
	// index js
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "1")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "1")
	h.expect("*8\r\n:7\r\n*2\r\n$1\r\nt\r\n$-1\r\n*2\r\n$1\r\nt\r\n$4\r\ndata\r\n*2\r\n$1\r\nt\r\n$11\r\nrunning red\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n*2\r\n$1\r\nt\r\n$3\r\nthe\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.SEARCH", "js", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "1")
	h.expect("*9\r\n:4\r\n$4\r\njs:5\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"data\"]\r\n$4\r\njs:1\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n$4\r\njs:6\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n$4\r\njs:0\r\n*2\r\n$1\r\nt\r\n$19\r\n[\"running red\",\"x\"]\r\n", "FT.SEARCH", "js", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "1")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "2")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "2")
	h.expect("*8\r\n:7\r\n*2\r\n$1\r\nt\r\n$-1\r\n*2\r\n$1\r\nt\r\n$4\r\ndata\r\n*2\r\n$1\r\nt\r\n$11\r\nrunning red\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n*2\r\n$1\r\nt\r\n$3\r\nthe\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.SEARCH", "js", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "2")
	h.expect("*9\r\n:4\r\n$4\r\njs:5\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"data\"]\r\n$4\r\njs:1\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n$4\r\njs:6\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n$4\r\njs:0\r\n*2\r\n$1\r\nt\r\n$19\r\n[\"running red\",\"x\"]\r\n", "FT.SEARCH", "js", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "2")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "ASC", "DIALECT", "3")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@n", "DESC", "DIALECT", "3")
	h.expect("*8\r\n:7\r\n*2\r\n$1\r\nt\r\n$8\r\n[[null]]\r\n*2\r\n$1\r\nt\r\n$10\r\n[[\"data\"]]\r\n*2\r\n$1\r\nt\r\n$21\r\n[[\"running red\",\"x\"]]\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n*2\r\n$1\r\nt\r\n$3\r\nthe\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
	h.expect("-Error converting string '(null)' to number\r\n", "FT.SEARCH", "js", "*", "SORTBY", "n", "DESC", "NOCONTENT", "DIALECT", "3")
	h.expect("*9\r\n:4\r\n$4\r\njs:5\r\n*2\r\n$1\r\nt\r\n$10\r\n[[\"data\"]]\r\n$4\r\njs:1\r\n*2\r\n$1\r\nt\r\n$4\r\nblue\r\n$4\r\njs:6\r\n*2\r\n$1\r\nt\r\n$3\r\nfox\r\n$4\r\njs:0\r\n*2\r\n$1\r\nt\r\n$21\r\n[[\"running red\",\"x\"]]\r\n", "FT.SEARCH", "js", "@n:[-inf +inf]", "SORTBY", "n", "ASC", "RETURN", "1", "t", "DIALECT", "3")
	h.expect("*6\r\n:5\r\n*4\r\n$1\r\nn\r\n$-1\r\n$1\r\nc\r\n$1\r\n3\r\n*4\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$1\r\n5\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nn\r\n$1\r\n7\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "js", "*", "GROUPBY", "1", "@n", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "DIALECT", "2")
	// dialect 3 values group, compute and sort by their first value
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\ng\r\n$-1\r\n$1\r\nc\r\n$1\r\n4\r\n*4\r\n$1\r\ng\r\n$11\r\n[[\"b\",\"c\"]]\r\n$1\r\nc\r\n$1\r\n2\r\n*4\r\n$1\r\ng\r\n$5\r\n[\"c\"]\r\n$1\r\nc\r\n$1\r\n2\r\n", "FT.AGGREGATE", "jn", "*", "LOAD", "1", "@g", "GROUPBY", "1", "@g", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "DIALECT", "3")
	h.expect("-Could not find the value for a parameter name, consider using EXISTS if applicable for t\r\n", "FT.AGGREGATE", "jn", "*", "LOAD", "1", "@t", "APPLY", "upper(@t)", "AS", "u", "SORTBY", "2", "@u", "ASC", "DIALECT", "3")
	h.expect("*9\r\n:8\r\n*2\r\n$1\r\nt\r\n$7\r\n[\"the\"]\r\n*2\r\n$1\r\nt\r\n$21\r\n[[\"running red\",\"x\"]]\r\n*2\r\n$1\r\nt\r\n$7\r\n[\"fox\"]\r\n*2\r\n$1\r\nt\r\n$10\r\n[[\"data\"]]\r\n*2\r\n$1\r\nt\r\n$8\r\n[\"blue\"]\r\n*2\r\n$1\r\nt\r\n$8\r\n[[null]]\r\n*0\r\n*0\r\n", "FT.AGGREGATE", "jn", "*", "LOAD", "1", "@t", "SORTBY", "2", "@t", "DESC", "DIALECT", "3")
	h.expect("-MISSING ASC or DESC after sort field ($.k)\r\n", "FT.AGGREGATE", "jn", "*", "LOAD", "1", "$.k", "SORTBY", "2", "$.k", "ASC", "DIALECT", "2")
	h.expect("-Error converting string '[7,2,5]' to number\r\n", "FT.AGGREGATE", "jn", "@n:[-inf 3]", "SORTBY", "2", "@n", "DESC", "DIALECT", "2")
	h.expect("*5\r\n:2\r\n$4\r\njn:2\r\n*4\r\n$1\r\nn\r\n$-1\r\n$1\r\n$\r\n$34\r\n{\"n\":null,\"t\":\"the\",\"g\":[\"b\",\"c\"]}\r\n$4\r\njn:3\r\n*2\r\n$1\r\n$\r\n$15\r\n{\"x\":1,\"g\":\"b\"}\r\n", "FT.SEARCH", "jn", "@g:{b}", "SORTBY", "n", "ASC", "DIALECT", "1")
}
