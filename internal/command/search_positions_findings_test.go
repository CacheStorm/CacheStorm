package command

import "testing"

// A document's positions run on across its TEXT fields as RediSearch's
// tokenizer counts them (the replies are Redis 8.2's): an empty value takes
// one, and the values of a multi-value JSON field lie MULTI_TEXT_SLOP
// apart. They decide the slop a union or intersection scores by, and what
// SLOP and INORDER match.
func TestSearchTextPositions(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	// an empty value takes a position: fox and red lie two apart in h:1, one in h:2 (a stopword takes none), so h:1's union scores half
	h.expect("+OK\r\n", "FT.CREATE", "h", "ON", "HASH", "PREFIX", "1", "h:", "SCHEMA", "a", "TEXT", "b", "TEXT", "c", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "e", "ON", "HASH", "PREFIX", "1", "e:", "SCHEMA", "a", "TEXT", "b", "TEXT", "INDEXEMPTY", "c", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "j", "ON", "JSON", "PREFIX", "1", "j:", "SCHEMA", "$.t[*]", "AS", "t", "TEXT", "$.u", "AS", "u", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "k", "ON", "JSON", "PREFIX", "1", "k:", "SCHEMA", "$.t", "AS", "t", "TEXT")
	h.expect(":3\r\n", "HSET", "h:1", "a", "fox", "b", "", "c", "red")
	h.expect(":3\r\n", "HSET", "h:2", "a", "fox", "b", "the", "c", "red")
	h.expect(":3\r\n", "HSET", "h:3", "a", "fox", "b", "   ", "c", "red")
	h.expect("*7\r\n:3\r\n$3\r\nh:2\r\n$1\r\n2\r\n$3\r\nh:3\r\n$1\r\n2\r\n$3\r\nh:1\r\n$1\r\n1\r\n", "FT.SEARCH", "h", "fox|red", "WITHSCORES", "NOCONTENT", "SCORER", "TFIDF")
	h.expect("*3\r\n:2\r\n$3\r\nh:2\r\n$3\r\nh:3\r\n", "FT.SEARCH", "h", "fox red", "SLOP", "0", "NOCONTENT")
	h.expect("*4\r\n:3\r\n$3\r\nh:1\r\n$3\r\nh:2\r\n$3\r\nh:3\r\n", "FT.SEARCH", "h", "fox red", "SLOP", "1", "NOCONTENT")
	// with INDEXEMPTY the empty value is a term of the document's length too
	h.expect(":3\r\n", "HSET", "e:1", "a", "fox", "b", "", "c", "red")
	h.expect(":3\r\n", "HSET", "e:2", "a", "fox", "b", "x", "c", "red")
	h.expect(":2\r\n", "HSET", "e:3", "a", "fox dog", "c", "red")
	h.expect(":2\r\n", "HSET", "e:4", "a", "fox", "c", "red")
	h.expect("*9\r\n:4\r\n$3\r\ne:4\r\n$17\r\n0.615384598455486\r\n$3\r\ne:1\r\n$17\r\n0.307692299227743\r\n$3\r\ne:2\r\n$17\r\n0.307692299227743\r\n$3\r\ne:3\r\n$17\r\n0.307692299227743\r\n", "FT.SEARCH", "e", "fox|red", "WITHSCORES", "NOCONTENT", "SCORER", "BM25")
	h.expect("*3\r\n:1\r\n$3\r\ne:1\r\n*2\r\n$17\r\n0.307692299227743\r\n*2\r\n+Final BM25 : words BM25 0.31 * document score 1.00 / slop 1\r\n*1\r\n*2\r\n+(Weight 1.00 * children BM25 0.31)\r\n*2\r\n+Frequency 0 -> value 0\r\n+(0.31 = Weight 1.00 * IDF 1.00 * F 1 / (F 1 + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len 2.75)))\r\n", "FT.SEARCH", "e", "fox", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "BM25", "INKEYS", "1", "e:1")
	// the values of a multi-value field lie MULTI_TEXT_SLOP (100) apart; an empty value takes a position, a value of stopwords none
	h.expect("+OK\r\n", "JSON.SET", "j:1", "$", "{\"t\":[\"fox\",\"red\"]}")
	h.expect("+OK\r\n", "JSON.SET", "j:2", "$", "{\"t\":[\"fox\",\"\",\"red\"]}")
	h.expect("+OK\r\n", "JSON.SET", "j:3", "$", "{\"t\":[\"fox\"],\"u\":\"red\"}")
	h.expect("+OK\r\n", "JSON.SET", "j:4", "$", "{\"t\":[\"fox\",\"x\"],\"u\":\"red\"}")
	h.expect("+OK\r\n", "JSON.SET", "j:5", "$", "{\"t\":[\"fox red\",\"a b\"],\"u\":\"x\"}")
	h.expect("+OK\r\n", "JSON.SET", "j:6", "$", "{\"t\":[\"fox\",\"the\"],\"u\":\"red\"}")
	h.expect("+OK\r\n", "JSON.SET", "j:7", "$", "{\"t\":[\"fox\",\"the\",\"red\"]}")
	h.expect("*15\r\n:7\r\n$3\r\nj:3\r\n$1\r\n2\r\n$3\r\nj:5\r\n$1\r\n2\r\n$3\r\nj:1\r\n$4\r\n0.02\r\n$3\r\nj:6\r\n$4\r\n0.02\r\n$3\r\nj:4\r\n$20\r\n0.019801980198019802\r\n$3\r\nj:7\r\n$20\r\n0.010050251256281407\r\n$3\r\nj:2\r\n$4\r\n0.01\r\n", "FT.SEARCH", "j", "fox|red", "WITHSCORES", "NOCONTENT", "SCORER", "TFIDF")
	h.expect("*15\r\n:7\r\n$3\r\nj:3\r\n$1\r\n1\r\n$3\r\nj:5\r\n$3\r\n0.5\r\n$3\r\nj:1\r\n$4\r\n0.01\r\n$3\r\nj:6\r\n$4\r\n0.01\r\n$3\r\nj:4\r\n$18\r\n0.0066006600660066\r\n$3\r\nj:7\r\n$20\r\n0.005025125628140704\r\n$3\r\nj:2\r\n$5\r\n0.005\r\n", "FT.SEARCH", "j", "fox red", "WITHSCORES", "NOCONTENT", "SCORER", "TFIDF.DOCNORM")
	// a path of defined order to an array takes SLOP and INORDER: the values lie 100 apart
	h.expect("+OK\r\n", "JSON.SET", "k:1", "$", "{\"t\":[\"fox\",\"red\"]}")
	h.expect("+OK\r\n", "JSON.SET", "k:2", "$", "{\"t\":[\"red\",\"\",\"fox\"]}")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "k", "fox red", "SLOP", "98", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$3\r\nk:1\r\n", "FT.SEARCH", "k", "fox red", "SLOP", "99", "NOCONTENT")
	h.expect("*3\r\n:2\r\n$3\r\nk:1\r\n$3\r\nk:2\r\n", "FT.SEARCH", "k", "fox red", "SLOP", "199", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$3\r\nk:1\r\n", "FT.SEARCH", "k", "fox red", "SLOP", "200", "INORDER", "NOCONTENT")
	h.expect("*3\r\n:2\r\n$3\r\nk:1\r\n$3\r\nk:2\r\n", "FT.SEARCH", "k", "fox red", "SLOP", "200", "NOCONTENT")
}

// SLOP and INORDER refuse a JSON TEXT field whose path gives its values in
// no defined order; FT.EXPLAIN prints $slop and $inorder; FT.AGGREGATE
// keeps to SLOP and INORDER; an empty SORTBY property is refused; and a
// LIMIT's dropped rows leave their document id to the grouped rows after
// them, which breaks a sorter's ties (the replies are Redis 8.2's).
func TestSearchSlopOrder(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	// once a field is named with AS, a JSON TEXT field whose path gives values in no defined order refuses SLOP and INORDER
	h.expect("+OK\r\n", "FT.CREATE", "o1", "ON", "JSON", "PREFIX", "1", "o:", "SCHEMA", "$.t[*]", "AS", "t", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "o2", "ON", "JSON", "PREFIX", "1", "o:", "SCHEMA", "$.t[*]", "TEXT", "$.u", "AS", "u", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "o3", "ON", "JSON", "PREFIX", "1", "o:", "SCHEMA", "$.u", "AS", "u", "TEXT", "$.t[*]", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "o4", "ON", "JSON", "NOOFFSETS", "PREFIX", "1", "o:", "SCHEMA", "$.u", "AS", "u", "TEXT", "$.t[*]", "AS", "t", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "o5", "ON", "JSON", "PREFIX", "1", "o:", "SCHEMA", "$.u", "AS", "u", "TEXT")
	h.expect("+OK\r\n", "FT.ALTER", "o5", "SCHEMA", "ADD", "$.t[*]", "AS", "t", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "p1", "ON", "JSON", "PREFIX", "1", "o:", "SCHEMA", "$.t[0]", "AS", "t", "TEXT", "$..a", "AS", "a", "TEXT", "$.b[0:2]", "AS", "b", "TEXT", "$.c[?(@)]", "AS", "c", "TEXT", "$['d','e']", "AS", "d", "TEXT", "$.f.g", "AS", "f", "TEXT", "$.h[-1]", "AS", "h", "TEXT")
	h.expect("+OK\r\n", "JSON.SET", "o:1", "$", "{\"t\":[\"fox\",\"red\"],\"u\":\"fox red\"}")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `t`\r\n", "FT.SEARCH", "o1", "fox red", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `t`\r\n", "FT.SEARCH", "o1", "fox red", "INORDER")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o1", "fox red", "SLOP", "-1", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o1", "fox", "SLOP", "1", "NOCONTENT")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "o1", "\"fox red\"", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `t`\r\n", "FT.SEARCH", "o1", "\"fox red\"", "SLOP", "1")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o2", "fox red", "SLOP", "1", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "fox red", "SLOP", "1")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o3", "@u:(fox red)", "SLOP", "1", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "fox red", "INFIELDS", "1", "u", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "-(fox red)", "SLOP", "1")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o3", "fox red", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "(fox red) => {$slop:1}")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "(fox red) => {$inorder:false}")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o3", "(fox red) => {$slop:-1}", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o3", "@u:(fox red) => {$slop:1}", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.SEARCH", "o3", "(@u:fox @u:red) => {$slop:1}", "NOCONTENT", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o3", "@u:fox | (fox red) => {$slop:1}", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.EXPLAIN", "o3", "fox red", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `$.t[*]`\r\n", "FT.AGGREGATE", "o3", "fox red", "INORDER")
	h.expect("*2\r\n:1\r\n$3\r\no:1\r\n", "FT.SEARCH", "o4", "fox red", "SLOP", "1", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `t`\r\n", "FT.SEARCH", "o5", "fox red", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `a`\r\n", "FT.SEARCH", "p1", "fox red", "SLOP", "1", "NOCONTENT")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `a`\r\n", "FT.SEARCH", "p1", "@a:(fox red)", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `b`\r\n", "FT.SEARCH", "p1", "@b:(fox red)", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `c`\r\n", "FT.SEARCH", "p1", "@c:(fox red)", "SLOP", "1")
	h.expect("-SEARCH_ORDER_OPTION_BAD slop/inorder are not supported for field with undefined ordering `d`\r\n", "FT.SEARCH", "p1", "@d:(fox red)", "SLOP", "1")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "p1", "@f|h|t:(fox red)", "SLOP", "1", "NOCONTENT")
	// FT.EXPLAIN prints $slop and $inorder attributes; FT.AGGREGATE keeps to SLOP and INORDER
	h.expect("+OK\r\n", "FT.CREATE", "s", "ON", "HASH", "PREFIX", "1", "s:", "SCHEMA", "a", "TEXT", "b", "TEXT")
	h.expect(":1\r\n", "HSET", "s:1", "a", "fox x x red")
	h.expect(":1\r\n", "HSET", "s:2", "a", "red fox")
	h.expect(":2\r\n", "HSET", "s:3", "a", "fox", "b", "red")
	h.expect(":1\r\n", "HSET", "s:4", "a", "fox red")
	h.expect("$129\r\nINTERSECT {\n  UNION {\n    fox\n    +fox(expanded)\n  }\n  UNION {\n    red\n    +red(expanded)\n  }\n} => { $slop: 2; $inorder: true; }\n\r\n", "FT.EXPLAIN", "s", "(fox red) => {$slop:2; $inorder:true}")
	h.expect("$130\r\nINTERSECT {\n  UNION {\n    fox\n    +fox(expanded)\n  }\n  UNION {\n    red\n    +red(expanded)\n  }\n} => { $slop: 0; $inorder: false; }\n\r\n", "FT.EXPLAIN", "s", "(fox red) => {$slop:0}")
	h.expect("$96\r\nINTERSECT {\n  UNION {\n    fox\n    +fox(expanded)\n  }\n  UNION {\n    red\n    +red(expanded)\n  }\n}\n\r\n", "FT.EXPLAIN", "s", "(fox red) => {$inorder:false}")
	h.expect("$131\r\nINTERSECT {\n  UNION {\n    fox\n    +fox(expanded)\n  }\n  UNION {\n    red\n    +red(expanded)\n  }\n} => { $weight: 2; $inorder: true; }\n\r\n", "FT.EXPLAIN", "s", "(fox red) => {$inorder:true; $weight:2}")
	h.expect("$96\r\nINTERSECT {\n  UNION {\n    fox\n    +fox(expanded)\n  }\n  UNION {\n    red\n    +red(expanded)\n  }\n}\n\r\n", "FT.EXPLAIN", "s", "(fox red) => {$slop:-1}")
	h.expect("-SEARCH_SYNTAX Invalid value (-2) for `slop`\r\n", "FT.EXPLAIN", "s", "(fox red) => {$slop:-2}")
	h.expect("*4\r\n:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:2\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:4\r\n", "FT.AGGREGATE", "s", "fox red", "SLOP", "0", "LOAD", "1", "@__key", "SORTBY", "1", "@__key")
	h.expect("*3\r\n:2\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:4\r\n", "FT.AGGREGATE", "s", "fox red", "SLOP", "0", "INORDER", "LOAD", "1", "@__key")
	h.expect("*4\r\n:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:1\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:4\r\n", "FT.AGGREGATE", "s", "fox red", "INORDER", "LOAD", "1", "@__key", "SORTBY", "1", "@__key")
	h.expect("*4\r\n:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:2\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:3\r\n*2\r\n$5\r\n__key\r\n$3\r\ns:4\r\n", "FT.AGGREGATE", "s", "fox red", "SLOP", "1", "LOAD", "1", "@__key", "SORTBY", "1", "@__key")
	// an empty SORTBY property is one nothing names
	h.expect("-SEARCH_PROP_NOT_FOUND Property `` not loaded nor in schema\r\n", "FT.SEARCH", "s", "nosuchword", "SORTBY", "")
	h.expect("*1\r\n:4\r\n", "FT.SEARCH", "s", "*", "SORTBY", "", "ASC", "LIMIT", "0", "0")
	// a grouped row sets no document id: the result buffer still holds the last one a LIMIT dropped, which decides the sorter's ties
	h.expect("+OK\r\n", "FT.CREATE", "g", "ON", "HASH", "PREFIX", "1", "g:", "SCHEMA", "t", "TAG", "n", "NUMERIC")
	h.expect(":2\r\n", "HSET", "g:1", "t", "a", "n", "1")
	h.expect(":2\r\n", "HSET", "g:2", "t", "b", "n", "2")
	h.expect(":2\r\n", "HSET", "g:3", "t", "c", "n", "3")
	h.expect(":2\r\n", "HSET", "g:4", "t", "d", "n", "4")
	h.expect(":2\r\n", "HSET", "g:5", "t", "e", "n", "5")
	h.expect("*2\r\n:4\r\n*4\r\n$1\r\nt\r\n$1\r\na\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "g", "*", "LOAD", "1", "@t", "GROUPBY", "1", "@t", "LIMIT", "1", "100", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "MAX", "1")
	h.expect("*3\r\n:4\r\n*4\r\n$1\r\nt\r\n$1\r\na\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nt\r\n$1\r\nd\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "g", "*", "LOAD", "1", "@t", "GROUPBY", "1", "@t", "LIMIT", "1", "100", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "MAX", "2")
	h.expect("*5\r\n:4\r\n*4\r\n$1\r\nt\r\n$1\r\na\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nt\r\n$1\r\nd\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nt\r\n$1\r\nc\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nt\r\n$1\r\nb\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "g", "*", "LOAD", "1", "@t", "GROUPBY", "1", "@t", "LIMIT", "1", "100", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC")
	h.expect("*2\r\n:5\r\n*4\r\n$1\r\nt\r\n$1\r\ne\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "g", "*", "LOAD", "1", "@t", "GROUPBY", "1", "@t", "LIMIT", "0", "100", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "DESC", "MAX", "1")
}
