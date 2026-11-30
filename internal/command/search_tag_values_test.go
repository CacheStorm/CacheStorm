package command

import "testing"

// A TAG query value is looked up as RediSearch 8.12 looks it up: a value
// of several words keeps its case in a CASESENSITIVE field (8.2 lowered it),
// and a w'...' pattern matches the field's values. FT.EXPLAIN prints a
// value on one line, as the query wrote it while the field holds no value
// and as it is looked up once it does. The replies are Redis 8.12.0's.
func TestTagQueryValues(t *testing.T) {
	h := newCursorHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "tv", "PREFIX", "1", "tv:", "SCHEMA", "t", "TAG", "c", "TAG", "CASESENSITIVE", "e", "TAG")
	h.expect("$37\r\nTAG:@t {\n  New\\ York\n  PREFIX{Ab*}\n}\n\r\n", "FT.EXPLAIN", "tv", "@t:{New\\ York | Ab*}")
	h.expect(":2\r\n", "HSET", "tv:1", "t", "New York,Big Apple", "c", "New York")
	h.expect(":1\r\n", "HSET", "tv:2", "c", "new york")
	h.expect("$53\r\nTAG:@t {\n  new york\n  PREFIX{ab*}\n  WILDCARD{n?w*}\n}\n\r\n", "FT.EXPLAIN", "tv", "@t:{New\\ York | Ab* | w'N?w*'}", "DIALECT", "2")
	h.expect("$50\r\nTAG:@c {\n  New York\n  New York\n  WILDCARD{N?w*}\n}\n\r\n", "FT.EXPLAIN", "tv", "@c:{New York | New\\ York | w'N?w*'}", "DIALECT", "2")
	h.expect("$23\r\nTAG:@e {\n  New\\ York\n}\n\r\n", "FT.EXPLAIN", "tv", "@e:{New\\ York}")
	h.expect("$23\r\nTAG:@t {\n  big apple\n}\n\r\n", "FT.EXPLAIN", "tv", "@t:{$p}", "DIALECT", "2", "PARAMS", "2", "p", "Big Apple")
	h.expect("*2\r\n:1\r\n$4\r\ntv:1\r\n", "FT.SEARCH", "tv", "@c:{New York}", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\ntv:2\r\n", "FT.SEARCH", "tv", "@c:{new york}", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\ntv:1\r\n", "FT.SEARCH", "tv", "@t:{w'n?w*'}", "NOCONTENT", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n$4\r\ntv:1\r\n", "FT.SEARCH", "tv", "@c:{w'N*'}", "NOCONTENT", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n$4\r\ntv:1\r\n", "FT.SEARCH", "tv", "@t:{w'*APPLE'}", "NOCONTENT", "DIALECT", "2")
}
