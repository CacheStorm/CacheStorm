package command

import "testing"

// RediSearch 8.12 holds a JSON value it reads from dialect 3 on (and a
// SORTABLE field's array or several values in any dialect) as a trio: its
// first value, which groups, compares and computes, the serialized
// matches, which dialect 3 replies, and the matches, which FORMAT EXPAND
// replies, for a GROUPBY key and a FIRST_VALUE as for a loaded value.
// TOLIST keeps one value per first value and replies a trio inside it, as
// an APPLY copy (a reference), by its serialized matches; before dialect
// 3 a row replies the first value, a null first value as null. Functions
// take a trio for neither a string nor a number: string arguments fail
// on it (RSValueType 7), it tests false, to_str() and upper() read its
// first value, and geodistance() finds no point. The replies are Redis
// 8.12's.
func TestSearchJSONPairsAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "jp", "ON", "JSON", "PREFIX", "1", "jp:", "SCHEMA", "$.t", "AS", "t", "TAG", "$.n", "AS", "n", "NUMERIC", "$.s", "AS", "s", "TAG", "$.ns[*]", "AS", "ns", "NUMERIC", "SORTABLE", "$.z", "AS", "z", "TAG", "SORTABLE")
	h.expect("+OK\r\n", "JSON.SET", "jp:0", "$", "{\"t\":[\"u\",\"v\"],\"n\":[1,2],\"s\":\"k\",\"ns\":[2,1],\"z\":[null,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "jp:1", "$", "{\"t\":[\"u\"],\"n\":[1],\"s\":\"k\",\"ns\":[1],\"z\":\"b\"}")
	h.expect("+OK\r\n", "JSON.SET", "jp:2", "$", "{\"t\":\"u\",\"n\":1,\"s\":\"k\",\"ns\":[3],\"z\":null}")
	h.expect("+OK\r\n", "JSON.SET", "jp:3", "$", "{\"t\":[\"w\"],\"n\":[3,1],\"s\":\"q\",\"ns\":[5,4],\"z\":[\"c\"]}")
	h.expect("*3\r\n:2\r\n*8\r\n$1\r\ns\r\n$5\r\n[\"k\"]\r\n$2\r\nf1\r\n$11\r\n[[\"u\",\"v\"]]\r\n$2\r\nf2\r\n$7\r\n[[1,2]]\r\n$2\r\ntl\r\n*1\r\n$11\r\n[[\"u\",\"v\"]]\r\n*8\r\n$1\r\ns\r\n$5\r\n[\"q\"]\r\n$2\r\nf1\r\n$7\r\n[[\"w\"]]\r\n$2\r\nf2\r\n$7\r\n[[3,1]]\r\n$2\r\ntl\r\n*1\r\n$7\r\n[[\"w\"]]\r\n", "FT.AGGREGATE", "jp", "*", "GROUPBY", "1", "@s", "REDUCE", "FIRST_VALUE", "3", "@t", "BY", "@n", "AS", "f1", "REDUCE", "FIRST_VALUE", "4", "@n", "BY", "@t", "DESC", "AS", "f2", "REDUCE", "TOLIST", "1", "@t", "AS", "tl", "SORTBY", "2", "@s", "ASC", "DIALECT", "3")
	h.expect("*2\r\n:1\r\n*4\r\n$1\r\ns\r\n$1\r\nq\r\n$2\r\ntl\r\n*1\r\n$5\r\n[5,4]\r\n", "FT.AGGREGATE", "jp", "@s:{q}", "GROUPBY", "1", "@s", "REDUCE", "TOLIST", "1", "@ns", "AS", "tl", "DIALECT", "2")
	h.expect("*3\r\n:2\r\n*4\r\n$1\r\ns\r\n$1\r\nk\r\n$2\r\nfz\r\n$-1\r\n*4\r\n$1\r\ns\r\n$1\r\nq\r\n$2\r\nfz\r\n$1\r\nc\r\n", "FT.AGGREGATE", "jp", "*", "GROUPBY", "1", "@s", "REDUCE", "FIRST_VALUE", "1", "@z", "AS", "fz", "SORTBY", "2", "@s", "ASC", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nz\r\n$-1\r\n$1\r\nc\r\n$1\r\n2\r\n*4\r\n$1\r\nz\r\n$1\r\nc\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nz\r\n$1\r\nb\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "jp", "*", "GROUPBY", "1", "@z", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@z", "ASC", "DIALECT", "2")
	h.expect("*5\r\n:4\r\n*6\r\n$5\r\n__key\r\n$4\r\njp:0\r\n$2\r\nns\r\n$1\r\n2\r\n$1\r\ny\r\n$5\r\n[2,1]\r\n*6\r\n$5\r\n__key\r\n$4\r\njp:1\r\n$2\r\nns\r\n$1\r\n1\r\n$1\r\ny\r\n$1\r\n1\r\n*6\r\n$5\r\n__key\r\n$4\r\njp:2\r\n$2\r\nns\r\n$1\r\n3\r\n$1\r\ny\r\n$1\r\n3\r\n*6\r\n$5\r\n__key\r\n$4\r\njp:3\r\n$2\r\nns\r\n$1\r\n5\r\n$1\r\ny\r\n$5\r\n[5,4]\r\n", "FT.AGGREGATE", "jp", "*", "LOAD", "1", "@__key", "APPLY", "@ns", "AS", "y", "SORTBY", "2", "@__key", "ASC", "DIALECT", "2")
	h.expect("*5\r\n:4\r\n*12\r\n$1\r\nt\r\n$11\r\n[[\"u\",\"v\"]]\r\n$5\r\n__key\r\n$4\r\njp:0\r\n$1\r\na\r\n$1\r\nu\r\n$1\r\nb\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n0\r\n$1\r\nd\r\n$3\r\nnan\r\n*12\r\n$1\r\nt\r\n$7\r\n[[\"u\"]]\r\n$5\r\n__key\r\n$4\r\njp:1\r\n$1\r\na\r\n$1\r\nu\r\n$1\r\nb\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n0\r\n$1\r\nd\r\n$3\r\nnan\r\n*12\r\n$1\r\nt\r\n$5\r\n[\"u\"]\r\n$5\r\n__key\r\n$4\r\njp:2\r\n$1\r\na\r\n$1\r\nu\r\n$1\r\nb\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n0\r\n$1\r\nd\r\n$3\r\nnan\r\n*12\r\n$1\r\nt\r\n$7\r\n[[\"w\"]]\r\n$5\r\n__key\r\n$4\r\njp:3\r\n$1\r\na\r\n$1\r\nw\r\n$1\r\nb\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n0\r\n$1\r\nd\r\n$3\r\nnan\r\n", "FT.AGGREGATE", "jp", "*", "LOAD", "2", "@t", "@__key", "APPLY", "to_str(@t)", "AS", "a", "APPLY", "!@t", "AS", "b", "APPLY", "case(@t,1,0)", "AS", "c", "APPLY", "geodistance(@t,'1,1')", "AS", "d", "SORTBY", "2", "@__key", "ASC", "DIALECT", "3")
	h.expect("-SEARCH_PARSE_ARGS Invalid type (7) for argument 0 in function 'strlen'. VALIDATE_ARG__STRING(v, 0) was false.\r\n", "FT.AGGREGATE", "jp", "*", "LOAD", "1", "@t", "APPLY", "strlen(@t)", "AS", "a", "DIALECT", "3")
	h.expect("*2\r\n:1\r\n*8\r\n$1\r\nz\r\n$12\r\n[[null,\"a\"]]\r\n$5\r\n__key\r\n$4\r\njp:0\r\n$1\r\na\r\n$-1\r\n$1\r\nb\r\n$0\r\n\r\n", "FT.AGGREGATE", "jp", "@n:[2 2]", "LOAD", "2", "@z", "@__key", "APPLY", "upper(@z)", "AS", "a", "APPLY", "to_str(@z)", "AS", "b", "SORTBY", "2", "@__key", "ASC", "DIALECT", "3")
	h.resp3 = true
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*2\r\n%2\r\n+extra_attributes\r\n%2\r\n$1\r\nt\r\n*1\r\n*2\r\n$1\r\nu\r\n$1\r\nv\r\n$1\r\nc\r\n:3\r\n+values\r\n*0\r\n%2\r\n+extra_attributes\r\n%2\r\n$1\r\nt\r\n*1\r\n*1\r\n$1\r\nw\r\n$1\r\nc\r\n:1\r\n+values\r\n*0\r\n+total_results\r\n:2\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "jp", "*", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "FORMAT", "EXPAND", "DIALECT", "3")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*2\r\n%2\r\n+extra_attributes\r\n%3\r\n$1\r\ns\r\n*1\r\n$1\r\nk\r\n$2\r\nf1\r\n*1\r\n*2\r\n$1\r\nu\r\n$1\r\nv\r\n$2\r\nf2\r\n*1\r\n*2\r\n:1\r\n:2\r\n+values\r\n*0\r\n%2\r\n+extra_attributes\r\n%3\r\n$1\r\ns\r\n*1\r\n$1\r\nq\r\n$2\r\nf1\r\n*1\r\n*1\r\n$1\r\nw\r\n$2\r\nf2\r\n*1\r\n*2\r\n:3\r\n:1\r\n+values\r\n*0\r\n+total_results\r\n:2\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "jp", "*", "GROUPBY", "1", "@s", "REDUCE", "FIRST_VALUE", "3", "@t", "BY", "@n", "AS", "f1", "REDUCE", "FIRST_VALUE", "4", "@n", "BY", "@t", "DESC", "AS", "f2", "SORTBY", "2", "@s", "ASC", "FORMAT", "EXPAND", "DIALECT", "3")
}
