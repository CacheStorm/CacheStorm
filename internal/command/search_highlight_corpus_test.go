package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/search"
)

// testdata/redisearch_highlight_r8.jsonl holds HIGHLIGHT and SUMMARIZE with
// Redis 8.12's replies: which matched words share a passage, the context
// around it, which passages FRAGS keeps, white space, fields without a
// match, clauses with and without FIELDS, and JSON documents.
func TestSearchReplaysHighlightCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterJSONCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_highlight_r8.jsonl")
}

// Where Redis marks the bytes at which another field's words lie, a field
// returned under the name of another one stays as it is.
func TestHighlightLeavesAFieldUnderAnothersName(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "a", "TEXT", "b", "TEXT")
	h.expect(":2\r\n", "HSET", "d", "a", "one quick two", "b", "a very quick fox")
	h.expect("*3\r\n:1\r\n$1\r\nd\r\n*2\r\n$1\r\nb\r\n$13\r\none quick two\r\n", "FT.SEARCH", "i", "quick", "RETURN", "3", "a", "AS", "b", "HIGHLIGHT")
}

// The words a vector query's filter, or a query with a vector range,
// matched are highlighted too.
func TestHighlightWithVectorQueries(t *testing.T) {
	h := newSearchHarness(t)
	blob := strings.Repeat("\x00", 4)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "a", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "1", "DISTANCE_METRIC", "L2")
	h.expect(":2\r\n", "HSET", "d", "a", "the quick fox", "v", blob)
	marked := "*3\r\n:1\r\n$1\r\nd\r\n*2\r\n$1\r\na\r\n$20\r\nthe <b>quick</b> fox\r\n"
	for _, q := range []string{"(quick)=>[KNN 2 @v $b]", "quick @v:[VECTOR_RANGE 3 $b]"} {
		h.expect(marked, "FT.SEARCH", "i", q, "HIGHLIGHT", "RETURN", "1", "a", "PARAMS", "2", "b", blob, "DIALECT", "2")
	}
	h.expect("*3\r\n:1\r\n$1\r\nd\r\n*2\r\n$1\r\na\r\n$9\r\nthe quick\r\n", "FT.SEARCH", "i", "*=>[KNN 2 @v $b]", "SUMMARIZE", "RETURN", "1", "a", "PARAMS", "2", "b", blob, "DIALECT", "2")
}
