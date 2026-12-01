package command

import (
	"strings"
	"testing"
)

// expectInfo checks that FT.INFO of index replies each part, in order.
func (h *cursorHarness) expectInfo(index string, parts ...string) {
	h.t.Helper()
	got := h.do("FT.INFO", index)
	at := 0
	for _, p := range parts {
		i := strings.Index(got[at:], p)
		if i < 0 {
			h.t.Errorf("FT.INFO %s: missing %q after offset %d in\n%q", index, p, at, got)
			return
		}
		at += i + len(p)
	}
}

// Documents that fail to index, as Redis 8.2 counts and reports them (the
// replies are Redis 8.2's). A GEO value RediSearch's parseGeo cannot read
// (split at the first space or comma) or outside the geohash's range, a
// NUMERIC value Redis' strtod refuses, a vector of another size and a JSON
// value of a type its field cannot hold fail the document, which leaves
// the index; a GEOSHAPE RediSearch's WKT reader cannot read is counted
// and the document stays. FT.INFO counts each time a document fails: for
// the index ("hash_indexing_failures", "Index Errors") and for the field
// it failed on, with the last error and key. A write RediSearch reindexes
// the key on counts again (COPY its destination only), EXPIRE, PERSIST and
// RENAME do not, and FT.CREATE's scan counts the documents already there.
func TestSearchIndexingFailures(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "h", "ON", "HASH", "PREFIX", "1", "h:", "SCHEMA", "n", "NUMERIC", "g", "GEO", "t", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "sh", "GEOSHAPE")
	// geo values RediSearch's parseGeo reads, and those that fail the document
	h.expect(":2\r\n", "HSET", "h:g0", "g", "1,2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g1", "g", "1 2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g2", "g", "1, 2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g3", "g", " 1,2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g4", "g", "1,2 ", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g5", "g", "1,,2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g6", "g", "a,b", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g7", "g", "1", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g8", "g", "", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g9", "g", "500,1", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g10", "g", "1,-85.06", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g11", "g", "1,85.05", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g12", "g", "inf,0", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g13", "g", "1e2,3", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g14", "g", "180,0", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g15", "g", "-180.0001,0", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g16", "g", "+1,+2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g17", "g", "1,2,3", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g18", "g", "1 ,2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:g19", "g", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx,1", "t", "x")
	h.expectInfo("h", "+hash_indexing_failures\r\n:12\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:12\r\n+last indexing error\r\n+SEARCH_PARSE_ARGS Invalid geo string \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\": invalid float literal\r\n+last indexing error key\r\n$5\r\nh:g19\r\n+background indexing status\r\n+OK\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:12\r\n+last indexing error\r\n+SEARCH_PARSE_ARGS Invalid geo string \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\": invalid float literal\r\n+last indexing error key\r\n$5\r\nh:g19\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n")
	// numbers as Redis' strtod reads them
	h.expect(":2\r\n", "HSET", "h:n0", "n", "0x10", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n1", "n", "1_000", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n2", "n", " 1", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n3", "n", "nan", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n4", "n", "1e400", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n5", "n", "1e-400", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n6", "n", "0X1p3", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n7", "n", "-inf", "t", "x")
	h.expect(":2\r\n", "HSET", "h:n8", "n", "", "t", "x")
	h.expectInfo("h", "+hash_indexing_failures\r\n:18\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:18\r\n+last indexing error\r\n+SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value: ''\r\n+last indexing error key\r\n$4\r\nh:n8\r\n+background indexing status\r\n+OK\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:6\r\n+last indexing error\r\n+SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value: ''\r\n+last indexing error key\r\n$4\r\nh:n8\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:12\r\n+last indexing error\r\n+SEARCH_PARSE_ARGS Invalid geo string \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\": invalid float literal\r\n+last indexing error key\r\n$5\r\nh:g19\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n")
	// a vector of another size; GEOSHAPE values RediSearch cannot read count, and leave the document indexed
	h.expect(":2\r\n", "HSET", "h:v", "v", "short", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s0", "sh", "xx", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s1", "sh", "point(1 2)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s2", "sh", "POINTX(1 2)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s3", "sh", "POINT", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s4", "sh", "POINT(1 2", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s5", "sh", "POINT(1 2 3)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s6", "sh", "POINT(a b)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s7", "sh", "POLYGON((0 0,1 1))", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s8", "sh", "POINT(1 2) x", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s9", "sh", "POINT(1 2)(3 4)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s10", "sh", "POINT EMPTY", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s11", "sh", "POINT(1 2)", "t", "x")
	h.expect(":2\r\n", "HSET", "h:s12", "sh", "POLYGON((0 0,1 1,1 0,0 0))", "t", "x")
	h.expectInfo("h", "+hash_indexing_failures\r\n:29\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:29\r\n+last indexing error\r\n+SEARCH_VALUE_BAD Error indexing geoshape: Too many tokens at '(' in 'POINT(1 2)(3 4)'\r\n+last indexing error key\r\n$4\r\nh:s9\r\n+background indexing status\r\n+OK\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:6\r\n+last indexing error\r\n+SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value: ''\r\n+last indexing error key\r\n$4\r\nh:n8\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:12\r\n+last indexing error\r\n+SEARCH_PARSE_ARGS Invalid geo string \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\": invalid float literal\r\n+last indexing error key\r\n$5\r\nh:g19\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:1\r\n+last indexing error\r\n+SEARCH_VECTOR_BLOB_SIZE_MISMATCH Could not add vector with blob size 5 (expected size 8)\r\n+last indexing error key\r\n$3\r\nh:v\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:10\r\n+last indexing error\r\n+SEARCH_VALUE_BAD Error indexing geoshape: Too many tokens at '(' in 'POINT(1 2)(3 4)'\r\n+last indexing error key\r\n$4\r\nh:s9\r\n")
	h.expect("*25\r\n:24\r\n$4\r\nh:g0\r\n$4\r\nh:g1\r\n$4\r\nh:g2\r\n$4\r\nh:g4\r\n$5\r\nh:g11\r\n$5\r\nh:g13\r\n$5\r\nh:g14\r\n$5\r\nh:g16\r\n$4\r\nh:n0\r\n$4\r\nh:n6\r\n$4\r\nh:n7\r\n$4\r\nh:s0\r\n$4\r\nh:s1\r\n$4\r\nh:s2\r\n$4\r\nh:s3\r\n$4\r\nh:s4\r\n$4\r\nh:s5\r\n$4\r\nh:s6\r\n$4\r\nh:s7\r\n$4\r\nh:s8\r\n$4\r\nh:s9\r\n$5\r\nh:s10\r\n$5\r\nh:s11\r\n$5\r\nh:s12\r\n", "FT.SEARCH", "h", "@t:{x}", "NOCONTENT", "LIMIT", "0", "100", "SORTBY", "t")
	h.expect("*8\r\n:7\r\n$4\r\nh:g0\r\n$4\r\nh:g1\r\n$4\r\nh:g2\r\n$4\r\nh:g4\r\n$5\r\nh:g11\r\n$5\r\nh:g13\r\n$5\r\nh:g16\r\n", "FT.SEARCH", "h", "@g:[0 0 20000 km]", "NOCONTENT", "LIMIT", "0", "100")
	// each write RediSearch reindexes a failing document on counts again, COPY its destination only; EXPIRE and RENAME do not
	h.expect(":1\r\n", "HSET", "h:n3", "z", "1")
	h.expect(":1\r\n", "HDEL", "h:n3", "z")
	h.expect(":1\r\n", "HINCRBY", "h:n3", "q", "1")
	h.expect(":1\r\n", "EXPIRE", "h:n3", "1000")
	h.expect(":1\r\n", "PERSIST", "h:n3")
	h.expect("+OK\r\n", "RENAME", "h:n3", "h:n3b")
	h.expect(":1\r\n", "COPY", "h:n3b", "h:n3c")
	h.expectInfo("h", "+hash_indexing_failures\r\n:33\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:33\r\n+last indexing error\r\n+SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value: 'nan'\r\n+last indexing error key\r\n$5\r\nh:n3c\r\n+background indexing status\r\n+OK\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:10\r\n+last indexing error\r\n+SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value: 'nan'\r\n+last indexing error key\r\n$5\r\nh:n3c\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:12\r\n+last indexing error\r\n+SEARCH_PARSE_ARGS Invalid geo string \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\": invalid float literal\r\n+last indexing error key\r\n$5\r\nh:g19\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:1\r\n+last indexing error\r\n+SEARCH_VECTOR_BLOB_SIZE_MISMATCH Could not add vector with blob size 5 (expected size 8)\r\n+last indexing error key\r\n$3\r\nh:v\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:10\r\n+last indexing error\r\n+SEARCH_VALUE_BAD Error indexing geoshape: Too many tokens at '(' in 'POINT(1 2)(3 4)'\r\n+last indexing error key\r\n$4\r\nh:s9\r\n")
	// FT.CREATE's scan counts the documents already there (in an order of
	// its own, so the last error is not compared)
	h.expect("+OK\r\n", "FT.CREATE", "h2", "ON", "HASH", "PREFIX", "1", "h:n", "SCHEMA", "n", "NUMERIC")
	h.expectInfo("h2", "+hash_indexing_failures\r\n:7\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:7\r\n")
	// JSON values a field cannot hold
	h.expect("+OK\r\n", "FT.CREATE", "je", "ON", "JSON", "PREFIX", "1", "je:", "SCHEMA", "$.t", "AS", "t", "TEXT", "$.n", "AS", "n", "NUMERIC", "$.g", "AS", "g", "TAG", "$.m[*]", "AS", "m", "TAG", "$.s", "AS", "s", "NUMERIC", "SORTABLE", "$.geo", "AS", "geo", "GEO", "$.v", "AS", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "$.sh", "AS", "sh", "GEOSHAPE")
	h.expect("+OK\r\n", "JSON.SET", "je:0", "$", "{\"n\":\"x\"}")
	h.expect("+OK\r\n", "JSON.SET", "je:1", "$", "{\"n\":true}")
	h.expect("+OK\r\n", "JSON.SET", "je:2", "$", "{\"g\":1}")
	h.expect("+OK\r\n", "JSON.SET", "je:3", "$", "{\"t\":5}")
	h.expect("+OK\r\n", "JSON.SET", "je:4", "$", "{\"n\":[1,\"x\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:5", "$", "{\"g\":[1,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:6", "$", "{\"n\":[[1]]}")
	h.expect("+OK\r\n", "JSON.SET", "je:7", "$", "{\"t\":{\"a\":1}}")
	h.expect("+OK\r\n", "JSON.SET", "je:8", "$", "{\"m\":[true,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:9", "$", "{\"m\":[1]}")
	h.expect("+OK\r\n", "JSON.SET", "je:10", "$", "{\"s\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:11", "$", "{\"geo\":\"500,1\"}")
	h.expect("+OK\r\n", "JSON.SET", "je:12", "$", "{\"geo\":[\"1,2\",\"x\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:13", "$", "{\"geo\":[1]}")
	h.expect("+OK\r\n", "JSON.SET", "je:14", "$", "{\"v\":[1,2,3]}")
	h.expect("+OK\r\n", "JSON.SET", "je:15", "$", "{\"v\":\"ab\"}")
	h.expect("+OK\r\n", "JSON.SET", "je:16", "$", "{\"v\":[1,\"a\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:17", "$", "{\"v\":[]}")
	h.expect("+OK\r\n", "JSON.SET", "je:18", "$", "{\"v\":[[1,2]]}")
	h.expect("+OK\r\n", "JSON.SET", "je:19", "$", "{\"v\":null}")
	h.expect("+OK\r\n", "JSON.SET", "je:20", "$", "{\"sh\":[\"POINT(1 2)\"]}")
	h.expect("+OK\r\n", "JSON.SET", "je:21", "$", "{\"sh\":\"garbage\"}")
	h.expect("+OK\r\n", "JSON.SET", "je:22", "$", "{\"g\":true,\"n\":[null],\"t\":[null,\"a\"]}")
	h.expectInfo("je", "+hash_indexing_failures\r\n:21\r\n", "+Index Errors\r\n*8\r\n+indexing failures\r\n:21\r\n+last indexing error\r\n+SEARCH_VALUE_BAD Error indexing geoshape: unknown geometry type\r\n+last indexing error key\r\n$5\r\nje:21\r\n+background indexing status\r\n+OK\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:2\r\n+last indexing error\r\n+SEARCH_JSON_TYPE_INVALID Invalid JSON type: Object type can represent only GEOMETRY fields\r\n+last indexing error key\r\n$4\r\nje:7\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:4\r\n+last indexing error\r\n+SEARCH_VALUE_BAD NUMERIC fields can only contain numeric or nulls\r\n+last indexing error key\r\n$4\r\nje:6\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:2\r\n+last indexing error\r\n+SEARCH_VALUE_BAD TEXT/TAG fields can only contain strings or nulls\r\n+last indexing error key\r\n$4\r\nje:5\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:2\r\n+last indexing error\r\n+SEARCH_JSON_TYPE_INVALID Invalid JSON type: Numeric type can represent only NUMERIC field\r\n+last indexing error key\r\n$4\r\nje:9\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:1\r\n+last indexing error\r\n+SEARCH_GENERIC Failed to get value from iterator\r\n+last indexing error key\r\n$5\r\nje:10\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:3\r\n+last indexing error\r\n+SEARCH_VALUE_BAD TEXT/TAG fields can only contain strings or nulls\r\n+last indexing error key\r\n$5\r\nje:13\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:5\r\n+last indexing error\r\n+Success (not an error)\r\n+last indexing error key\r\n$5\r\nje:18\r\n", "+Index Errors\r\n*6\r\n+indexing failures\r\n:2\r\n+last indexing error\r\n+SEARCH_VALUE_BAD Error indexing geoshape: unknown geometry type\r\n+last indexing error key\r\n$5\r\nje:21\r\n")
	h.expect("*4\r\n:3\r\n$5\r\nje:19\r\n$5\r\nje:21\r\n$5\r\nje:22\r\n", "FT.SEARCH", "je", "*", "NOCONTENT", "LIMIT", "0", "100")
}
