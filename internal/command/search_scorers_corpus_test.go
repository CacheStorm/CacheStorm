package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/search"
)

// testdata/redisearch_scorers_r8.jsonl holds random queries under every
// scorer, half of them with EXPLAINSCORE, over documents with scores and
// payloads of their own, and scores from 0 to infinity, with Redis 8.12's
// replies.
func TestSearchReplaysScorersCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_scorers_r8.jsonl")
}

// Redis takes tags joined by | for words in front of the text, so that a
// term counts less under a tag filter the later it comes. Here a filter
// leaves the distance between the terms alone, as a single tag does in Redis.
func TestTagsDoNotSpreadTerms(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "a", "TEXT", "t", "TAG")
	h.expect(":2\r\n", "HSET", "d", "a", strings.Repeat("x ", 50)+"one "+strings.Repeat("x ", 9)+"two", "t", "k,l")
	for _, q := range []string{"one two", "one @t:{k} two", "one @t:{k|l} two", "@t:{k|l} one two @t:{l}"} {
		got := h.do("FT.SEARCH", "i", q, "NOCONTENT", "WITHSCORES", "EXPLAINSCORE", "SCORER", "TFIDF", "DIALECT", "2")
		if !strings.Contains(got, "/ slop 10\r\n") {
			t.Errorf("%s: %q", q, got)
		}
	}
}
