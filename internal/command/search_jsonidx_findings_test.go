package command

import "testing"

// Found by a scratch fuzzer of JSON indexes against Redis 8.2; the
// replies are Redis 8.2's.

// A JSON value a field's type cannot hold fails the document (a number
// for TEXT or TAG, a string or boolean for NUMERIC, an object, an array
// of other types, an empty array of a SORTABLE field), as RediSearch's
// JSON_LoadDocumentField refuses it. A SORTBY's field comes in the reply
// before the document, as RediSearch's sorter loaded it; values sort as
// RediSearch's RSValues compare (a SORTABLE array by its first value,
// below the strings it is compared with as text; a null below all, a
// missing value last); LOAD reads the first match before dialect 3 (an
// array serialized, a null as null).
func TestSearchJSONIndexValues(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "je", "ON", "JSON", "PREFIX", "1", "je:", "SCHEMA", "$.t", "AS", "t", "TEXT", "$.n", "AS", "n", "NUMERIC", "$.g", "AS", "g", "TAG", "$.m[*]", "AS", "m", "TAG", "$.k[*]", "AS", "k", "NUMERIC", "$.s", "AS", "s", "NUMERIC", "SORTABLE")
	h.expect("+OK\r\n", "FT.CREATE", "js", "ON", "JSON", "PREFIX", "1", "js:", "SCHEMA", "$.t", "AS", "t", "TEXT", "$.u", "AS", "u", "TEXT", "SORTABLE", "$.n", "AS", "n", "NUMERIC", "$.s", "AS", "s", "NUMERIC", "SORTABLE")
	h.expect("+OK\r\n", "JSON.SET", "je:1", "$", "{\"n\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:2", "$", "{\"g\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:3", "$", "{\"t\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:4", "$", "{\"n\":null}")
	h.expect("+OK\r\n", "JSON.SET", "je:5", "$", "{\"n\":\"x\"}")
	h.expect("+OK\r\n", "JSON.SET", "je:6", "$", "{\"n\":true}")
	h.expect("+OK\r\n", "JSON.SET", "je:7", "$", "{\"g\":null}")
	h.expect("+OK\r\n", "JSON.SET", "je:8", "$", "{\"t\":null}")
	h.expect("+OK\r\n", "JSON.SET", "je:9", "$", "{\"g\":1}")
	h.expect("+OK\r\n", "JSON.SET", "je:10", "$", "{\"t\":5}")
	h.expect("+OK\r\n", "JSON.SET", "je:11", "$", "{\"n\":[1,\"x\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:12", "$", "{\"g\":[1,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:13", "$", "{\"t\":[\"a\",1]}")
	h.expect("+OK\r\n", "JSON.SET", "je:14", "$", "{\"n\":[[1]]}")
	h.expect("+OK\r\n", "JSON.SET", "je:15", "$", "{\"g\":true}")
	h.expect("+OK\r\n", "JSON.SET", "je:16", "$", "{\"t\":{\"a\":1}}")
	h.expect("+OK\r\n", "JSON.SET", "je:17", "$", "{\"n\":[null]}")
	h.expect("+OK\r\n", "JSON.SET", "je:18", "$", "{\"g\":[null]}")
	h.expect("+OK\r\n", "JSON.SET", "je:19", "$", "{\"m\":[true,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:20", "$", "{\"m\":[\"a\",null]}")
	h.expect("+OK\r\n", "JSON.SET", "je:21", "$", "{\"k\":[1,null]}")
	h.expect("+OK\r\n", "JSON.SET", "je:22", "$", "{\"k\":[1,\"2\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:23", "$", "{\"m\":[[\"a\"]]}")
	h.expect("+OK\r\n", "JSON.SET", "je:24", "$", "{\"g\":[true]}")
	h.expect("+OK\r\n", "JSON.SET", "je:25", "$", "{\"m\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:26", "$", "{\"g\":{\"a\":1}}")
	h.expect("+OK\r\n", "JSON.SET", "je:27", "$", "{\"s\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:28", "$", "{\"s\":[3]}")
	h.expect("+OK\r\n", "JSON.SET", "js:1", "$", "{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}")
	h.expect("+OK\r\n", "JSON.SET", "js:2", "$", "{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}")
	h.expect("+OK\r\n", "JSON.SET", "js:3", "$", "{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}")
	h.expect("*15\r\n:14\r\n$4\r\nje:1\r\n$4\r\nje:2\r\n$4\r\nje:3\r\n$4\r\nje:4\r\n$4\r\nje:7\r\n$4\r\nje:8\r\n$5\r\nje:15\r\n$5\r\nje:17\r\n$5\r\nje:18\r\n$5\r\nje:20\r\n$5\r\nje:21\r\n$5\r\nje:23\r\n$5\r\nje:25\r\n$5\r\nje:28\r\n", "FT.SEARCH", "je", "*", "NOCONTENT", "LIMIT", "0", "50")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:3\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "t", "DIALECT", "1")
	h.expect("*7\r\n:3\r\n$4\r\njs:3\r\n*4\r\n$1\r\nu\r\n$2\r\nAb\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "u", "DIALECT", "1")
	h.expect("-Error converting string '[2]' to number\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "n", "DIALECT", "1")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$1\r\n4\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DIALECT", "1")
	h.expect("*7\r\n:3\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$1\r\n4\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DESC", "DIALECT", "1")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$3\r\n$.n\r\n$1\r\n3\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$3\r\n$.n\r\n$3\r\n[2]\r\n$4\r\njs:3\r\n*6\r\n$5\r\n$.o.k\r\n$-1\r\n$1\r\nu\r\n$11\r\n[\"Ab\",\"Zz\"]\r\n$3\r\n$.n\r\n$-1\r\n", "FT.SEARCH", "js", "hello", "RETURN", "3", "$.o.k", "u", "$.n", "DIALECT", "1")
	h.expect("*4\r\n:3\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@t", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nu\r\n$11\r\n[\"Ab\",\"Zz\"]\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@u", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nn\r\n$1\r\n3\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nn\r\n$3\r\n[2]\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nn\r\n$-1\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@n", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\ns\r\n$5\r\n[4,1]\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\ns\r\n$-1\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@s", "SORTBY", "2", "@t", "ASC", "DIALECT", "1")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:3\r\n*4\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "t", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:3\r\n*4\r\n$1\r\nu\r\n$2\r\nAb\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "u", "DIALECT", "2")
	h.expect("-Error converting string '[2]' to number\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "n", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$1\r\n4\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$36\r\n{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$1\r\n4\r\n$1\r\n$\r\n$38\r\n{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$62\r\n{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DESC", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$3\r\n$.n\r\n$1\r\n3\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$3\r\n$.n\r\n$3\r\n[2]\r\n$4\r\njs:3\r\n*6\r\n$5\r\n$.o.k\r\n$-1\r\n$1\r\nu\r\n$11\r\n[\"Ab\",\"Zz\"]\r\n$3\r\n$.n\r\n$-1\r\n", "FT.SEARCH", "js", "hello", "RETURN", "3", "$.o.k", "u", "$.n", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n*2\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@t", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nu\r\n$11\r\n[\"Ab\",\"Zz\"]\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@u", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nn\r\n$1\r\n3\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nn\r\n$3\r\n[2]\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\nn\r\n$-1\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@n", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\ns\r\n$5\r\n[4,1]\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\nt\r\n$5\r\nhello\r\n*4\r\n$1\r\ns\r\n$-1\r\n$1\r\nt\r\n$5\r\nhello\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@s", "SORTBY", "2", "@t", "ASC", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$1\r\n$\r\n$40\r\n[{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}]\r\n$4\r\njs:2\r\n*4\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$1\r\n$\r\n$38\r\n[{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}]\r\n$4\r\njs:3\r\n*4\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n$1\r\n$\r\n$64\r\n[{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}]\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "t", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:3\r\n*4\r\n$1\r\nu\r\n$13\r\n[[\"Ab\",\"Zz\"]]\r\n$1\r\n$\r\n$64\r\n[{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}]\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\n$\r\n$40\r\n[{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}]\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\n$\r\n$38\r\n[{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}]\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "u", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:3\r\n*4\r\n$1\r\nn\r\n$6\r\n[null]\r\n$1\r\n$\r\n$64\r\n[{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}]\r\n$4\r\njs:2\r\n*4\r\n$1\r\nn\r\n$5\r\n[[2]]\r\n$1\r\n$\r\n$38\r\n[{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}]\r\n$4\r\njs:1\r\n*4\r\n$1\r\nn\r\n$3\r\n[3]\r\n$1\r\n$\r\n$40\r\n[{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}]\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "n", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$7\r\n[[4,1]]\r\n$1\r\n$\r\n$40\r\n[{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}]\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$38\r\n[{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}]\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$64\r\n[{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}]\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:2\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\n$\r\n$38\r\n[{\"t\":\"hello\",\"u\":\"Ho\",\"n\":[2],\"s\":5}]\r\n$4\r\njs:1\r\n*4\r\n$1\r\ns\r\n$7\r\n[[4,1]]\r\n$1\r\n$\r\n$40\r\n[{\"t\":\"hello\",\"u\":\"Hi\",\"n\":3,\"s\":[4,1]}]\r\n$4\r\njs:3\r\n*2\r\n$1\r\n$\r\n$64\r\n[{\"t\":\"hello\",\"u\":[\"Ab\",\"Zz\"],\"n\":null,\"s\":null,\"o\":{\"k\":null}}]\r\n", "FT.SEARCH", "js", "hello", "SORTBY", "s", "DESC", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$3\r\n$.n\r\n$3\r\n[3]\r\n$4\r\njs:2\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$3\r\n$.n\r\n$5\r\n[[2]]\r\n$4\r\njs:3\r\n*6\r\n$5\r\n$.o.k\r\n$6\r\n[null]\r\n$1\r\nu\r\n$13\r\n[[\"Ab\",\"Zz\"]]\r\n$3\r\n$.n\r\n$6\r\n[null]\r\n", "FT.SEARCH", "js", "hello", "RETURN", "3", "$.o.k", "u", "$.n", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*2\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*2\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*2\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@t", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nu\r\n$2\r\nHi\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*4\r\n$1\r\nu\r\n$2\r\nHo\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*4\r\n$1\r\nu\r\n$13\r\n[[\"Ab\",\"Zz\"]]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@u", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nn\r\n$3\r\n[3]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*4\r\n$1\r\nn\r\n$5\r\n[[2]]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*4\r\n$1\r\nn\r\n$6\r\n[null]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@n", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\ns\r\n$7\r\n[[4,1]]\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*4\r\n$1\r\ns\r\n$1\r\n5\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n*2\r\n$1\r\nt\r\n$9\r\n[\"hello\"]\r\n", "FT.AGGREGATE", "js", "hello", "LOAD", "1", "@s", "SORTBY", "2", "@t", "ASC", "DIALECT", "3")
}
