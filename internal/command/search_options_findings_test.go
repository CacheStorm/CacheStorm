package command

import "testing"

// Found by scripts/diff-fuzz-search.py with FUZZ_OPTS; the replies are
// Redis 8.2's.

// HIGHLIGHT and SUMMARIZE cut a TEXT field into fragments around the
// positions where the query's terms were indexed, as RediSearch's
// fragmenter does: whole fields with the terms tagged, or the best
// fragments with context; a field they cannot fragment is left as it is
// (HIGHLIGHT) or cut to its first words (SUMMARIZE), and a NUMERIC field
// RETURN loads is a number they leave. The fields they name come first.
func TestSearchHighlightAndSummarize(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "hx", "ON", "HASH", "PREFIX", "1", "hx:", "SCHEMA", "title", "TEXT", "body", "TEXT", "n", "NUMERIC", "SORTABLE", "t", "TAG")
	h.expect(":4\r\n", "HSET", "hx:1", "title", "the quick brown fox", "body", "a lazy dog jumps over the quick brown fox", "n", "10", "t", "Red,Blue Sky")
	h.expect(":3\r\n", "HSET", "hx:2", "title", "Quick quick", "body", "Running runners run; the quick-witted fox ran", "n", "3")
	h.expect(":2\r\n", "HSET", "hx:3", "title", "nothing here", "body", "one two three four five six seven eight nine ten quick eleven twelve thirteen fox")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*6\r\n$5\r\ntitle\r\n$25\r\n<b>Quick</b> <b>quick</b>\r\n$4\r\nbody\r\n$52\r\nRunning runners run; the <b>quick</b>-witted fox ran\r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$26\r\nthe <b>quick</b> brown fox\r\n$4\r\nbody\r\n$48\r\na lazy dog jumps over the <b>quick</b> brown fox\r\n$1\r\nn\r\n$2\r\n10\r\n$1\r\nt\r\n$12\r\nRed,Blue Sky\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$12\r\nnothing here\r\n$4\r\nbody\r\n$88\r\none two three four five six seven eight nine ten <b>quick</b> eleven twelve thirteen fox\r\n", "FT.SEARCH", "hx", "quick", "HIGHLIGHT")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*6\r\n$5\r\ntitle\r\n$15\r\nQuick quick... \r\n$4\r\nbody\r\n$37\r\nrunners run; the quick-witted fox... \r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$15\r\nquick brown... \r\n$4\r\nbody\r\n$39\r\nlazy dog jumps over the quick brown... \r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nt\r\n$8\r\nRed,Blue\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$7\r\nnothing\r\n$4\r\nbody\r\n$77\r\ntwo three four five six seven eight nine ten quick eleven twelve thirteen... \r\n", "FT.SEARCH", "hx", "quick", "SUMMARIZE")
	h.expect("*7\r\n:3\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$23\r\n[quick] brown [fox]... \r\n$4\r\nbody\r\n$47\r\nlazy dog jumps over the [quick] brown [fox]... \r\n$1\r\nn\r\n$2\r\n10\r\n$1\r\nt\r\n$12\r\nRed,Blue Sky\r\n$4\r\nhx:2\r\n*6\r\n$5\r\ntitle\r\n$19\r\n[Quick] [quick]... \r\n$4\r\nbody\r\n$42\r\nrunners run; the [quick]-witted [fox] ... \r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$12\r\nnothing here\r\n$4\r\nbody\r\n$85\r\ntwo three four five six seven eight nine ten [quick] eleven twelve thirteen [fox]... \r\n", "FT.SEARCH", "hx", "quick fox", "SUMMARIZE", "HIGHLIGHT", "TAGS", "[", "]")
	h.expect("*7\r\n:3\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$16\r\nquick brown fox|\r\n$4\r\nbody\r\n$20\r\nthe quick brown fox|\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nt\r\n$8\r\nRed,Blue\r\n$4\r\nhx:2\r\n*6\r\n$5\r\ntitle\r\n$12\r\nQuick quick|\r\n$4\r\nbody\r\n$22\r\nthe quick-witted fox |\r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$7\r\nnothing\r\n$4\r\nbody\r\n$33\r\nquick eleven twelve thirteen fox|\r\n", "FT.SEARCH", "hx", "quick | fox", "SUMMARIZE", "FRAGS", "2", "LEN", "4", "SEPARATOR", "|")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*6\r\n$4\r\nbody\r\n$14\r\nthe quick-... \r\n$5\r\ntitle\r\n$11\r\nQuick quick\r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:1\r\n*8\r\n$4\r\nbody\r\n$19\r\nthe quick brown... \r\n$5\r\ntitle\r\n$19\r\nthe quick brown fox\r\n$1\r\nn\r\n$2\r\n10\r\n$1\r\nt\r\n$12\r\nRed,Blue Sky\r\n$4\r\nhx:3\r\n*4\r\n$4\r\nbody\r\n$14\r\nten quick ... \r\n$5\r\ntitle\r\n$12\r\nnothing here\r\n", "FT.SEARCH", "hx", "quick", "SUMMARIZE", "FIELDS", "1", "body", "FRAGS", "1", "LEN", "3")
	h.expect("*3\r\n:1\r\n$4\r\nhx:2\r\n*6\r\n$4\r\nbody\r\n$59\r\n<b>Running</b> runners <b>run</b>; the quick-witted fox ran\r\n$5\r\ntitle\r\n$11\r\nQuick quick\r\n$1\r\nn\r\n$1\r\n3\r\n", "FT.SEARCH", "hx", "running", "HIGHLIGHT", "FIELDS", "1", "body")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*4\r\n$5\r\ntitle\r\n$25\r\n<b>Quick</b> <b>quick</b>\r\n$4\r\nbody\r\n$45\r\nRunning runners run; the quick-witted fox ran\r\n$4\r\nhx:1\r\n*4\r\n$5\r\ntitle\r\n$26\r\nthe <b>quick</b> brown fox\r\n$4\r\nbody\r\n$41\r\na lazy dog jumps over the quick brown fox\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$12\r\nnothing here\r\n$4\r\nbody\r\n$81\r\none two three four five six seven eight nine ten quick eleven twelve thirteen fox\r\n", "FT.SEARCH", "hx", "quick", "RETURN", "2", "body", "title", "HIGHLIGHT", "FIELDS", "1", "title")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*2\r\n$1\r\nx\r\n$41\r\nRunning runners run; the quick-witted fox\r\n$4\r\nhx:1\r\n*2\r\n$1\r\nx\r\n$37\r\na lazy dog jumps over the quick brown\r\n$4\r\nhx:3\r\n*2\r\n$1\r\nx\r\n$77\r\none two three four five six seven eight nine ten quick eleven twelve thirteen\r\n", "FT.SEARCH", "hx", "quick", "RETURN", "3", "body", "AS", "x", "SUMMARIZE")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*2\r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:1\r\n*2\r\n$1\r\nn\r\n$2\r\n10\r\n$4\r\nhx:3\r\n*0\r\n", "FT.SEARCH", "hx", "quick", "RETURN", "1", "n", "SUMMARIZE")
	h.expect("-SEARCH_PROP_NOT_FOUND No such property `nosuch`\r\n", "FT.SEARCH", "hx", "quick", "HIGHLIGHT", "FIELDS", "1", "nosuch")
	h.expect("-SEARCH_QUERY_BAD Property `nosuch` is not in schema\r\n", "FT.SEARCH", "hx", "quick", "RETURN", "1", "nosuch", "HIGHLIGHT")
	h.expect("*1\r\n:3\r\n", "FT.SEARCH", "hx", "quick", "RETURN", "1", "nosuch", "HIGHLIGHT", "LIMIT", "0", "0")
	h.expect("*3\r\n:1\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$15\r\nthe quick brown\r\n$4\r\nbody\r\n$37\r\na lazy dog jumps over the quick brown\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nt\r\n$8\r\nRed,Blue\r\n", "FT.SEARCH", "hx", "@t:{red}", "SUMMARIZE")
	h.expect("*7\r\n:3\r\n$4\r\nhx:2\r\n*6\r\n$5\r\ntitle\r\n$0\r\n\r\n$4\r\nbody\r\n$0\r\n\r\n$1\r\nn\r\n$1\r\n3\r\n$4\r\nhx:1\r\n*8\r\n$5\r\ntitle\r\n$0\r\n\r\n$4\r\nbody\r\n$0\r\n\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nt\r\n$4\r\nRed,\r\n$4\r\nhx:3\r\n*4\r\n$5\r\ntitle\r\n$1\r\nn\r\n$4\r\nbody\r\n$0\r\n\r\n", "FT.SEARCH", "hx", "quick", "SUMMARIZE", "FRAGS", "0")
}

// INKEYS is an id list the query is intersected with (the first child of
// an intersection at the root, which then counts SLOP with it), limited to
// INFIELDS's fields; SLOP and INORDER are checked on the results the
// iterators read (a prefix's term, a single tag value's reader without
// positions, a union of numbers that counts as having some), also inside a
// NOT; INFIELDS limits what is read, not which words a term expands to or
// the suffix trie's check.
func TestSearchInKeysAndSlop(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "fz", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "title", "TEXT", "WITHSUFFIXTRIE", "body", "TEXT", "NOSTEM", "tag", "TAG", "n", "NUMERIC", "SORTABLE")
	h.expect(":4\r\n", "HSET", "d:1", "title", "running fox", "body", "quick brown", "tag", "red", "n", "1")
	h.expect(":4\r\n", "HSET", "d:2", "title", "walk", "body", "running dog", "tag", "blue", "n", "5")
	h.expect(":4\r\n", "HSET", "d:3", "title", "quick fox runs", "body", "brown dog", "tag", "red", "n", "7")
	h.expect(":4\r\n", "HSET", "d:4", "title", "data runs base", "body", "hello run", "tag", "b", "n", "2")
	h.expect("*5\r\n:2\r\n$3\r\nd:1\r\n$18\r\n1.0757081499653984\r\n$3\r\nd:2\r\n$18\r\n0.7879545476287585\r\n", "FT.SEARCH", "fz", "running", "NOCONTENT", "WITHSCORES", "INKEYS", "2", "d:1", "d:2")
	h.expect("*3\r\n:2\r\n$3\r\nd:1\r\n$3\r\nd:2\r\n", "FT.SEARCH", "fz", "running", "NOCONTENT", "INKEYS", "2", "d:1", "d:2", "SLOP", "3")
	h.expect("*2\r\n:1\r\n$3\r\nd:2\r\n", "FT.SEARCH", "fz", "-quick", "NOCONTENT", "INKEYS", "1", "d:2", "INFIELDS", "1", "tag")
	h.expect("*2\r\n:1\r\n$3\r\nd:3\r\n", "FT.SEARCH", "fz", "quick fox", "NOCONTENT", "SLOP", "0", "INKEYS", "1", "d:3")
	h.expect("*2\r\n:1\r\n$3\r\nd:4\r\n", "FT.SEARCH", "fz", "dat* runs", "NOCONTENT", "SLOP", "3")
	h.expect("*3\r\n:2\r\n$3\r\nd:1\r\n$3\r\nd:3\r\n", "FT.SEARCH", "fz", "@tag:{re*} fox", "NOCONTENT", "SLOP", "3", "DIALECT", "2")
	h.expect("*3\r\n:2\r\n$3\r\nd:1\r\n$3\r\nd:2\r\n", "FT.SEARCH", "fz", "@n:[0 10] | @n:[1 5]", "NOCONTENT", "INKEYS", "2", "d:1", "d:2", "SLOP", "0", "DIALECT", "2")
	h.expect("*3\r\n:2\r\n$3\r\nd:2\r\n$3\r\nd:4\r\n", "FT.SEARCH", "fz", "-(quick fox)", "NOCONTENT", "SLOP", "0", "DIALECT", "1")
	h.expect("*3\r\n:2\r\n$3\r\nd:4\r\n$3\r\nd:2\r\n", "FT.SEARCH", "fz", "running", "NOCONTENT", "INFIELDS", "1", "body")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "fz", "*ogs", "NOCONTENT", "INFIELDS", "1", "body", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n", "FT.AGGREGATE", "fz", "running", "INKEYS", "1", "d:2", "LOAD", "1", "@n")
}
