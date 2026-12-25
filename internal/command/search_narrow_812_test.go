package command

import "testing"

// Query attributes: values, parameters, SLOP and phonetics. The replies are
// Redis 8.12's.
func TestQueryAttributeRulesAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "nr", "PREFIX", "1", "nr:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "g", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	h.expect(":4\r\n", "HSET", "nr:1", "t", "hello world", "n", "1", "g", "x", "v", "\x00\x00@@\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:2", "t", "hello big world", "n", "2", "g", "y", "v", "\x00\x00\x80?\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:3", "t", "world hello", "n", "3", "g", "x", "v", "\x00\x00\x00\x00\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:4", "t", "hello world again", "n", "4", "g", "y", "v", "\x00\x00\x00@\x00\x00\x00\x00")
	h.expect("*4\r\n:3\r\n$4\r\nnr:1\r\n$4\r\nnr:3\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:0}", "NOCONTENT", "DIALECT", "2")
	h.expect("*5\r\n:4\r\n$4\r\nnr:1\r\n$4\r\nnr:3\r\n$4\r\nnr:2\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:-1}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (-2) for `slop`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:-2}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (x) for `slop`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:x}", "NOCONTENT", "DIALECT", "2")
	h.expect("*5\r\n:4\r\n$4\r\nnr:1\r\n$4\r\nnr:3\r\n$4\r\nnr:2\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop: 1}", "NOCONTENT", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n$4\r\nnr:1\r\n$4\r\nnr:2\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$inorder:true}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (maybe) for `inorder`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$inorder:maybe}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (-1) for `weight`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$weight:-1}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (x) for `weight`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$weight:x}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_OPTION_INVALID Invalid attribute nosuch\r\n", "FT.SEARCH", "nr", "(hello world)=>{$nosuch:1}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Syntax error at offset 28 near dm\r\n", "FT.SEARCH", "nr", "(hello world)=>{$phonetic:dm:en}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value (zz) for `phonetic`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$phonetic:zz}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_PARAM_NOT_FOUND Parameter not found `s`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:$s}", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_SYNTAX Invalid value () for `slop`\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:$s}", "NOCONTENT", "PARAMS", "2", "s", "", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n$4\r\nnr:1\r\n$4\r\nnr:3\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:$s}", "NOCONTENT", "PARAMS", "2", "s", "0", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n$4\r\nnr:1\r\n$4\r\nnr:3\r\n$4\r\nnr:4\r\n", "FT.SEARCH", "nr", "(hello world)=>{$slop:-1}", "SLOP", "0", "NOCONTENT", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n$4\r\nnr:3\r\n", "FT.SEARCH", "nr", "(world hello)=>{$inorder:false}", "INORDER", "NOCONTENT", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "nr", "the", "SLOP", "0", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_FIELD_DUP Distance field was specified twice for vector query: d and e\r\n", "FT.SEARCH", "nr", "*=>[KNN 2 @v $b AS d]=>{$yield_distance_as:e}", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "NOCONTENT", "DIALECT", "2")
	h.expect("-SEARCH_INDEX_EXISTS Property `n` already exists in schema\r\n", "FT.SEARCH", "nr", "*=>[KNN 2 @v $b AS n]", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "NOCONTENT", "DIALECT", "2")
}

// Phrases, KNN and INKEYS beside FILTER. The replies are Redis 8.12's.
func TestQueryFiltersAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "nr", "PREFIX", "1", "nr:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "g", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	h.expect(":4\r\n", "HSET", "nr:1", "t", "hello world", "n", "1", "g", "x", "v", "\x00\x00@@\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:2", "t", "hello big world", "n", "2", "g", "y", "v", "\x00\x00\x80?\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:3", "t", "world hello", "n", "3", "g", "x", "v", "\x00\x00\x00\x00\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:4", "t", "hello world again", "n", "4", "g", "y", "v", "\x00\x00\x00@\x00\x00\x00\x00")
	h.expect("*2\r\n:1\r\n$4\r\nnr:1\r\n", "FT.SEARCH", "nr", "\"hello world\"", "FILTER", "n", "1", "2", "NOCONTENT", "DIALECT", "1")
	h.expect("*2\r\n:1\r\n$4\r\nnr:1\r\n", "FT.SEARCH", "nr", "\"hello world\"", "FILTER", "n", "1", "2", "NOCONTENT", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\nnr:2\r\n*2\r\n$1\r\nd\r\n$1\r\n1\r\n$4\r\nnr:3\r\n*2\r\n$1\r\nd\r\n$1\r\n0\r\n$4\r\nnr:4\r\n*2\r\n$1\r\nd\r\n$1\r\n4\r\n", "FT.SEARCH", "nr", "*=>[KNN 3 @v $b AS d]", "FILTER", "n", "2", "4", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "RETURN", "1", "d", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\nnr:2\r\n$1\r\n0\r\n$4\r\nnr:3\r\n$1\r\n0\r\n$4\r\nnr:4\r\n$1\r\n0\r\n", "FT.SEARCH", "nr", "*=>[KNN 3 @v $b AS d]", "FILTER", "n", "2", "4", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "WITHSCORES", "NOCONTENT", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\nnr:2\r\n$1\r\n1\r\n$4\r\nnr:3\r\n$1\r\n1\r\n$4\r\nnr:4\r\n$1\r\n1\r\n", "FT.SEARCH", "nr", "*=>[KNN 3 @v $b AS d]", "SCORER", "DOCSCORE", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "WITHSCORES", "NOCONTENT", "DIALECT", "2")
	h.expect("$72\r\nINTERSECT {\n  IDS {1,3,}\n  UNION {\n    hello\n    +hello(expanded)\n  }\n}\n\r\n", "FT.EXPLAIN", "nr", "hello", "INKEYS", "2", "nr:1", "nr:3", "DIALECT", "2")
	h.expect("$37\r\nINTERSECT {\n  IDS {1,3,}\n  <empty>\n}\n\r\n", "FT.EXPLAIN", "nr", "the", "INKEYS", "2", "nr:1", "nr:3", "DIALECT", "2")
	h.expect("$33\r\nINTERSECT {\n  IDS {}\n  <empty>\n}\n\r\n", "FT.EXPLAIN", "nr", "the", "INKEYS", "1", "nokey", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "nr", "the", "INKEYS", "1", "nr:1", "NOCONTENT", "DIALECT", "2")
}

// DIALECT 4 lowers the total only beside the query options, and a KNN's ties
// sort by document. The replies are Redis 8.12's.
func TestAggregateTotalsAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "nr", "PREFIX", "1", "nr:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "g", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	h.expect(":4\r\n", "HSET", "nr:1", "t", "hello world", "n", "1", "g", "x", "v", "\x00\x00@@\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:2", "t", "hello big world", "n", "2", "g", "y", "v", "\x00\x00\x80?\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:3", "t", "world hello", "n", "3", "g", "x", "v", "\x00\x00\x00\x00\x00\x00\x00\x00")
	h.expect(":4\r\n", "HSET", "nr:4", "t", "hello world again", "n", "4", "g", "y", "v", "\x00\x00\x00@\x00\x00\x00\x00")
	h.expect("*3\r\n:3\r\n*2\r\n$1\r\nn\r\n$1\r\n2\r\n*2\r\n$1\r\nn\r\n$1\r\n3\r\n", "FT.AGGREGATE", "nr", "*", "LOAD", "1", "@n", "LIMIT", "1", "2", "DIALECT", "4")
	h.expect("*3\r\n:3\r\n*2\r\n$1\r\nn\r\n$1\r\n2\r\n*2\r\n$1\r\nn\r\n$1\r\n3\r\n", "FT.AGGREGATE", "nr", "*", "LOAD", "1", "@n", "DIALECT", "4", "LIMIT", "1", "2")
	h.expect("*3\r\n:2\r\n*2\r\n$1\r\nn\r\n$1\r\n2\r\n*2\r\n$1\r\nn\r\n$1\r\n3\r\n", "FT.AGGREGATE", "nr", "*", "DIALECT", "4", "LOAD", "1", "@n", "LIMIT", "1", "2")
	h.expect("*2\r\n:3\r\n*2\r\n$1\r\nn\r\n$1\r\n2\r\n", "FT.AGGREGATE", "nr", "*", "LOAD", "1", "@n", "FILTER", "@n>1", "LIMIT", "0", "1", "DIALECT", "4")
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\nn\r\n$1\r\n2\r\n", "FT.AGGREGATE", "nr", "*", "DIALECT", "4", "LOAD", "1", "@n", "FILTER", "@n>1", "LIMIT", "0", "1")
	h.expect("*5\r\n:4\r\n$4\r\nnr:3\r\n*8\r\n$1\r\nn\r\n$1\r\n3\r\n$1\r\nt\r\n$11\r\nworld hello\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nv\r\n$8\r\n\x00\x00\x00\x00\x00\x00\x00\x00\r\n$4\r\nnr:2\r\n*8\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\nt\r\n$15\r\nhello big world\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nv\r\n$8\r\n\x00\x00\x80?\x00\x00\x00\x00\r\n", "FT.SEARCH", "nr", "*", "LOAD", "1", "@n", "LIMIT", "1", "2", "DIALECT", "4")
	h.expect("*5\r\n:2\r\n$4\r\nnr:2\r\n*8\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\nt\r\n$15\r\nhello big world\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nv\r\n$8\r\n\x00\x00\x80?\x00\x00\x00\x00\r\n$4\r\nnr:3\r\n*8\r\n$1\r\nn\r\n$1\r\n3\r\n$1\r\nt\r\n$11\r\nworld hello\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nv\r\n$8\r\n\x00\x00\x00\x00\x00\x00\x00\x00\r\n", "FT.SEARCH", "nr", "*", "DIALECT", "4", "LOAD", "1", "@n", "LIMIT", "1", "2")
	h.expect("*5\r\n:4\r\n*6\r\n$1\r\nd\r\n$1\r\n9\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nn\r\n$1\r\n1\r\n*6\r\n$1\r\nd\r\n$1\r\n0\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nn\r\n$1\r\n3\r\n*6\r\n$1\r\nd\r\n$1\r\n1\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nn\r\n$1\r\n2\r\n*6\r\n$1\r\nd\r\n$1\r\n4\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nn\r\n$1\r\n4\r\n", "FT.AGGREGATE", "nr", "*=>[KNN 4 @v $b AS d]", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "LOAD", "2", "@g", "@n", "SORTBY", "1", "@g", "DIALECT", "2")
	h.expect("*5\r\n:4\r\n*6\r\n$1\r\nd\r\n$1\r\n9\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nn\r\n$1\r\n1\r\n*6\r\n$1\r\nd\r\n$1\r\n0\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nn\r\n$1\r\n3\r\n*6\r\n$1\r\nd\r\n$1\r\n1\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nn\r\n$1\r\n2\r\n*6\r\n$1\r\nd\r\n$1\r\n4\r\n$1\r\ng\r\n$1\r\ny\r\n$1\r\nn\r\n$1\r\n4\r\n", "FT.AGGREGATE", "nr", "*=>[KNN 4 @v $b AS d]", "PARAMS", "2", "b", "\x00\x00\x00\x00\x00\x00\x00\x00", "LOAD", "2", "@g", "@n", "SORTBY", "1", "@g", "DIALECT", "4")
}

// An index FILTER over JSON nulls and names the schema lacks. The replies
// are Redis 8.12's.
func TestIndexFilterOnJSONAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "nf", "ON", "JSON", "PREFIX", "1", "nf:", "FILTER", "@n!='x'", "SCHEMA", "$.n", "AS", "n", "NUMERIC")
	h.expect("+OK\r\n", "FT.CREATE", "ng", "ON", "JSON", "PREFIX", "1", "nf:", "FILTER", "@n>1", "SCHEMA", "$.n", "AS", "n", "NUMERIC")
	h.expect("+OK\r\n", "FT.CREATE", "nu", "ON", "JSON", "PREFIX", "1", "nf:", "FILTER", "exists(@m)", "SCHEMA", "$.n", "AS", "n", "NUMERIC")
	h.expect("+OK\r\n", "JSON.SET", "nf:1", "$", "{\"n\":1,\"m\":1}")
	h.expect("+OK\r\n", "JSON.SET", "nf:2", "$", "{\"n\":2}")
	h.expect("+OK\r\n", "JSON.SET", "nf:3", "$", "{\"n\":null,\"m\":2}")
	h.expect("+OK\r\n", "JSON.SET", "nf:4", "$", "{\"m\":null}")
	h.expect("*4\r\n:3\r\n$4\r\nnf:1\r\n$4\r\nnf:2\r\n$4\r\nnf:3\r\n", "FT.SEARCH", "nf", "*", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\nnf:2\r\n", "FT.SEARCH", "ng", "*", "NOCONTENT")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "nu", "*", "NOCONTENT")
}

// Settings hold what RediSearch makes of a value, and the two names of the
// expansion limit move together. The replies are Redis 8.12's.
func TestSearchSettingRulesAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CONFIG", "SET", "MAXEXPANSIONS", "5")
	h.expect("*1\r\n*2\r\n+MAXPREFIXEXPANSIONS\r\n$1\r\n5\r\n", "FT.CONFIG", "GET", "MAXPREFIXEXPANSIONS")
	h.expect("+OK\r\n", "FT.CONFIG", "SET", "MAXPREFIXEXPANSIONS", "200")
	h.expect("*1\r\n*2\r\n+MAXEXPANSIONS\r\n$3\r\n200\r\n", "FT.CONFIG", "GET", "MAXEXPANSIONS")
	h.expect("-SEARCH_PARSE_ARGS Value is outside acceptable bounds\r\n", "FT.CONFIG", "SET", "MAXEXPANSIONS", "0")
	h.expect("-SEARCH_PARSE_ARGS Could not convert argument to expected type\r\n", "FT.CONFIG", "SET", "MAXEXPANSIONS", "x")
	h.expect("-SEARCH_PARSE_ARGS Expected an argument, but none provided\r\n", "FT.CONFIG", "SET", "MAXEXPANSIONS")
	h.expect("-SEARCH_VALUE_BAD Invalid ON_TIMEOUT value\r\n", "FT.CONFIG", "SET", "ON_TIMEOUT", "nosuch")
	h.expect("-SEARCH_PARSE_ARGS Could not convert argument to expected type\r\n", "FT.CONFIG", "SET", "_NUMERIC_COMPRESS", "maybe")
}
