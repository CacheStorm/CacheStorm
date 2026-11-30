package command

import (
	"testing"

	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Found by scripts/diff-fuzz-search.py.

func newSearchHarness(t *testing.T) *cursorHarness {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	// The order a suffix trie files terms in depends on the documents the
	// process indexed before, as in RediSearch: start as a new process.
	search.ResetForwardIndex()
	return &cursorHarness{t: t, router: router, st: store.NewStore()}
}

// An index with a TEXT field WITHSUFFIXTRIE answers suffix, infix and
// w'...' queries from the suffix trie, as RediSearch does: only terms of
// that field (the body's "dog" is not found by *og), refusing a query
// limited to another field (unless the suffix is shorter than MINPREFIX),
// and in the trie's order, which decides the term a document scores by
// ("database" before "base", as the document wrote them). An intersection
// limited to no field (@body:(@title:(...))) keeps nothing. The replies are
// Redis 8.2's, but for w'*o?', where RediSearch 8.2 matched "dog" and
// "dogs" against its suffix trie wrongly and 8.12 finds nothing.
func TestSearchSuffixTrieQueries(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ff", "ON", "HASH", "PREFIX", "1", "f:", "SCHEMA", "title", "TEXT", "WITHSUFFIXTRIE", "body", "TEXT", "tag", "TAG", "n", "NUMERIC")
	h.expect(":2\r\n", "HSET", "f:1", "title", "of database runs base", "tag", "Red")
	h.expect(":4\r\n", "HSET", "f:2", "title", "base", "body", "a dog", "tag", "42", "n", "100")
	h.expect(":3\r\n", "HSET", "f:3", "title", "dogs and cats", "body", "maple x", "tag", "c")
	h.expect("*5\r\n:2\r\n$3\r\nf:1\r\n$18\r\n0.9808291934070797\r\n$3\r\nf:2\r\n$18\r\n0.5442147474063457\r\n", "FT.SEARCH", "ff", "*ase", "NOCONTENT", "WITHSCORES", "DIALECT", "2")
	h.expect("*5\r\n:2\r\n$3\r\nf:1\r\n$18\r\n0.9808291934070797\r\n$3\r\nf:2\r\n$18\r\n0.5442147474063457\r\n", "FT.SEARCH", "ff", "*ase -fox", "NOCONTENT", "WITHSCORES", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "ff", "*og", "NOCONTENT", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "ff", "w'*o?'", "NOCONTENT", "DIALECT", "2")
	h.expect("*4\r\n:3\r\n$3\r\nf:1\r\n$3\r\nf:3\r\n$3\r\nf:2\r\n", "FT.SEARCH", "ff", "w'*'", "NOCONTENT", "DIALECT", "2")
	h.expect("-Contains query on fields without WITHSUFFIXTRIE support\r\n", "FT.SEARCH", "ff", "@body:(*ple)", "NOCONTENT", "DIALECT", "2")
	h.expect("-Contains query on fields without WITHSUFFIXTRIE support\r\n", "FT.EXPLAIN", "ff", "@body:(*ple)", "DIALECT", "2")
	h.expect("-Contains query on fields without WITHSUFFIXTRIE support\r\n", "FT.SEARCH", "ff", "@title|body:(w'*pl?')", "NOCONTENT", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "ff", "@body:(*p)", "NOCONTENT", "DIALECT", "2")
	h.expect("*2\r\n:1\r\n$3\r\nf:3\r\n", "FT.SEARCH", "ff", "@title:(*ats)", "NOCONTENT", "DIALECT", "2")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "ff", "@body:(@title:(@tag:{c} -cafe))", "NOCONTENT", "DIALECT", "1")
	h.expect("*4\r\n:3\r\n$3\r\nf:1\r\n$3\r\nf:2\r\n$3\r\nf:3\r\n", "FT.SEARCH", "ff", "@body:(@title:(-cafe))", "NOCONTENT", "DIALECT", "1")
	h.expect("$62\r\n@body:TAG:@tag {\n  @body:red\n  @body:42\n  @body:PREFIX{ca*}\n}\n\r\n", "FT.EXPLAIN", "ff", "@body:(@tag:{Red | 42 | ca*})", "DIALECT", "1")
}

// Documents written between two queries take the ids RediSearch gives
// them, one after another: a sync of the index took a number for each
// document it read again, so the next write's id left a gap, and a union
// under an intersection, which keeps all its matching terms only for a
// document right after the last one, scored one term for f:38. The
// replies are Redis 8.2's.
func TestSearchDocumentIDsHaveNoGaps(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "gp", "ON", "HASH", "PREFIX", "1", "f:", "SCHEMA", "title", "TEXT", "body", "TEXT")
	h.expect(":2\r\n", "HSET", "f:37", "title", "runner York dog base", "body", "under APPLES over data dog")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "gp", "x", "NOCONTENT")
	h.expect(":2\r\n", "HSET", "f:38", "title", "brown", "body", "cafe re running dogs hello")
	h.expect("*3\r\n:1\r\n$4\r\nf:38\r\n$18\r\n1.5098255442437856\r\n", "FT.SEARCH", "gp", "dogs -ove*", "NOCONTENT", "WITHSCORES", "DIALECT", "2")
	h.expect("*5\r\n:2\r\n$4\r\nf:38\r\n$18\r\n1.5098255442437856\r\n$4\r\nf:37\r\n$18\r\n0.9023217784282431\r\n", "FT.SEARCH", "gp", "dogs -foo", "NOCONTENT", "WITHSCORES", "DIALECT", "2")
}
