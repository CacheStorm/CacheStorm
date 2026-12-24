package command

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// testdata/redisbloom_r8.jsonl holds commands and the replies Redis 8.2
// (RedisBloom 8.2.16) gave them: Bloom, cuckoo, count-min, top-k (decay 1,
// so without randomness) and t-digest, in RESP2 and then RESP3. The
// structures must be bit-for-bit the same as RedisBloom's for every false
// positive, eviction and centroid to agree. TDIGEST.INFO's Memory usage
// is RedisBloom 8.10's and 8.12's, 72 bytes more than the recorded 8.2.
func TestSketchesReplayRedisBloomCorpus(t *testing.T) {
	router := NewRouter()
	RegisterProbabilisticCommands(router)
	RegisterStatsCommands(router)
	replayRedisCorpus(t, router, "testdata/redisbloom_r8.jsonl")
}

// testdata/redisjson_r8.jsonl holds random JSON commands, and probes of
// paths that select nothing, overlap or name missing keys, with Redis 8.2's
// (RedisJSON 8.2.9) replies, except four where Redis 8.10 (RedisJSON
// 8.10.0) changed and CacheStorm follows it: a filter tests only the
// children of an array or object, and JSON.MSET replies nil when a path
// selects nothing. JSON.GET with several paths is left out: its object's
// key order is a hash order that varies between Redis calls.
func TestJSONReplaysRedisJSONCorpus(t *testing.T) {
	router := NewRouter()
	RegisterJSONCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	replayRedisCorpus(t, router, "testdata/redisjson_r8.jsonl")
}

// testdata/redisearch_r8.jsonl holds FT commands and Redis 8.2's
// (RediSearch 8.2.13) replies: random documents and queries, the parse
// trees FT.EXPLAIN prints for random DIALECT 1 queries and their syntax
// errors, in RESP2 and RESP3. Replies left without "want" differ by
// design: hash-ordered lists and groups, FT.INFO's statistics, and scores
// that depend on the order RediSearch's iterators visit a union's terms.
// Two FT.EXPLAIN replies are RediSearch 8.12's, which prints a tag value of
// several words on one line where 8.2 printed an INTERSECT of its words. Five
// errors name the field they are about, which Redis leaves out after a w'$p'.
func TestSearchReplaysRediSearchCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterJSONCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_r8.jsonl")
}

// testdata/redisearch_requests_r8.jsonl holds the options and steps of
// FT.SEARCH, FT.AGGREGATE and FT.EXPLAIN, right and wrong, alone and in
// pairs, and the totals and pages WITHCOUNT, WITHOUTCOUNT and dialect 4
// give each kind of step, with Redis 8.12's replies.
func TestSearchReplaysRequestCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_requests_r8.jsonl")
}

// testdata/redisearch_phonetic_geoshape_r8.jsonl holds Redis 8.2's
// replies to PHONETIC fields and $phonetic, every scorer over terms at
// various distances (the slop TFIDF and BM25 divide by), INDEXEMPTY and
// NOHL/NOOFFSETS, and GEOSHAPE fields, FLAT and SPHERICAL, with their
// predicates, boundaries, holes and invalid shapes.
func TestSearchReplaysPhoneticGeoshapeCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_phonetic_geoshape_r8.jsonl")
}

// testdata/redisearch_vectors_r8.jsonl holds random vector indexes (FLAT
// and HNSW, single and double precision, L2, IP and cosine, 2 to 40
// dimensions) and KNN, hybrid and range queries with Redis 8.2's replies;
// vector blobs are written in hex. Redis ran on an x86 CPU with AVX and
// without AVX-512; with the same kernels the distances agree to the last
// bit.
func TestSearchReplaysVectorCorpus(t *testing.T) {
	t.Cleanup(search.SetVectorKernels(true, false))
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_vectors_r8.jsonl")
}

// testdata/redisearch_spellcheck_r8.jsonl holds FT.SPELLCHECK on random
// documents, with misspelt terms, distances 1 to 4 and INCLUDE and
// EXCLUDE dictionaries, and FT.DICTADD, FT.DICTDEL and FT.DICTDUMP, with
// Redis 8.2's replies, except that terms of equal score come in alphabetical
// order.
func TestSearchReplaysSpellCheckCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_spellcheck_r8.jsonl")
}

// testdata/redisearch_scoring_r8.jsonl holds random documents and
// queries whose scores depend on how RediSearch's iterators visit them:
// unions of stems and synonyms inside intersections, negations, optional
// and numeric clauses, in both dialects, with Redis 8.2's replies.
func TestSearchReplaysScoringCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_scoring_r8.jsonl")
}

// testdata/redisearch_synonyms_r8.jsonl holds random synonym groups,
// documents and single-term queries with their scores, FT.AGGREGATE
// pipelines that sort, page and filter in one arrange step, and the
// properties each step may read, with Redis 8.2's replies.
func TestSearchReplaysSynonymCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_synonyms_r8.jsonl")
}

// testdata/redisearch_groupby_r8.jsonl holds random documents grouped by
// one or two properties (strings, numbers, nulls and computed values) with
// every reducer but RANDOM_SAMPLE, then filtered, sorted (ties included),
// paged and grouped again, with Redis 8.2's replies: the groups come in the
// order RediSearch's hash table holds them.
func TestSearchReplaysGroupByCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_groupby_r8.jsonl")
}

// testdata/redisearch_expr_r8.jsonl holds random APPLY and FILTER
// expressions, well formed or not, on documents with numbers, strings and
// missing fields, with Redis 8.2's replies: values and types, syntax and
// lookup errors as RediSearch's parser reports them, and the evaluator's
// error status as it carries from row to row.
func TestSearchReplaysExpressionCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSearchCommands(router)
	RegisterHashCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	search.GetIndexManager().Reset()
	t.Cleanup(search.GetIndexManager().Reset)
	replayRedisCorpus(t, router, "testdata/redisearch_expr_r8.jsonl")
}

// testdata/redisearch_suggest_r8.jsonl holds auto-complete dictionaries
// built and queried at random (scores, INCR, payloads, deletes, fuzzy and
// case-folded prefixes) with Redis 8.2's replies, except that equal scores
// come in alphabetical order, that FUZZY finds every string within an edit
// (Redis misses some), that a negative score does not hide an exact match,
// and that the character \x01 stands for itself. TRIM is left out where it
// would drop results: RediSearch then frees results it still replies with.
func TestSuggestReplaysCorpus(t *testing.T) {
	router := NewRouter()
	RegisterSuggestCommands(router)
	RegisterStringCommands(router)
	RegisterKeyCommands(router)
	replayRedisCorpus(t, router, "testdata/redisearch_suggest_r8.jsonl")
}

// searchDialect1 runs a test whose replies were recorded from a Redis 8.2
// with search-default-dialect 1, Redis' default, whatever another test left.
func searchDialect1(t *testing.T) {
	search.SetConfigValue("DEFAULT_DIALECT", "1")
	t.Cleanup(func() { search.SetConfigValue("DEFAULT_DIALECT", "1") })
}

func replayRedisCorpus(t *testing.T, router *Router, file string) {
	t.Helper()
	searchDialect1(t)
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st := store.NewStore()
	resp3 := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		var c struct {
			Cmd  []string `json:"cmd"`
			Hex  []int    `json:"hex"`
			Want *string  `json:"want"`
			// Unordered marks a reply whose rows Redis gives in an order of
			// its own (RediSearch 8.12 hashes groups with a per-process
			// random seed): the rows are compared as a multiset.
			Unordered bool `json:"unordered"`
		}
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		switch strings.ToUpper(c.Cmd[0]) {
		case "FLUSHALL":
			st = store.NewStore()
			search.GetIndexManager().Reset()
			continue
		case "HELLO":
			resp3 = c.Cmd[1] == "3"
			continue
		}
		var out bytes.Buffer
		w := resp.NewWriter(&out)
		w.SetRESP3(resp3)
		args := bytesArgs(c.Cmd[1:]...)
		for _, i := range c.Hex {
			b, err := hex.DecodeString(c.Cmd[i])
			if err != nil {
				t.Fatal(err)
			}
			args[i-1] = b
		}
		ctx := NewContext(strings.ToUpper(c.Cmd[0]), args, st, w)
		if err := router.Execute(ctx); err != nil {
			t.Fatalf("line %d %v: %v", n, c.Cmd, err)
		}
		ctx.Writer.Flush()
		if got := out.String(); c.Want != nil && got != *c.Want && (!c.Unordered || !sameRows(got, *c.Want)) {
			t.Errorf("line %d %v:\n got %q\nwant %q", n, c.Cmd, got, *c.Want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
}

// sameRows reports whether two RESP replies hold the same rows: an array
// (its first element, the total, kept in place) or a map, its elements
// compared as a multiset.
func sameRows(a, b string) bool {
	ea, oka := respElements(a)
	eb, okb := respElements(b)
	if !oka || !okb || len(ea) != len(eb) || len(ea) == 0 || a[0] != b[0] {
		return false
	}
	head := 0
	if a[0] == '*' {
		if ea[0] != eb[0] {
			return false
		}
		head = 1
	}
	ra, rb := append([]string(nil), ea[head:]...), append([]string(nil), eb[head:]...)
	sort.Strings(ra)
	sort.Strings(rb)
	for i := range ra {
		if ra[i] != rb[i] {
			return false
		}
	}
	return true
}

// respElements splits a RESP array or map reply into its elements' raw
// encodings (a map's pairs as one element each).
func respElements(s string) ([]string, bool) {
	if s == "" || (s[0] != '*' && s[0] != '%') {
		return nil, false
	}
	e := strings.Index(s, "\r\n")
	n, err := strconv.Atoi(s[1:e])
	if err != nil || n < 0 {
		return nil, false
	}
	pos := e + 2
	var out []string
	per := 1
	if s[0] == '%' {
		per = 2
	}
	for i := 0; i < n; i++ {
		start := pos
		for k := 0; k < per; k++ {
			end, ok := respEnd(s, pos)
			if !ok {
				return nil, false
			}
			pos = end
		}
		out = append(out, s[start:pos])
	}
	return out, pos == len(s)
}

// respEnd returns where the RESP value at pos ends.
func respEnd(s string, pos int) (int, bool) {
	if pos >= len(s) {
		return 0, false
	}
	e := strings.Index(s[pos:], "\r\n")
	if e < 0 {
		return 0, false
	}
	e += pos
	switch s[pos] {
	case '+', '-', ':', '_', ',', '#', '(':
		return e + 2, true
	}
	n, err := strconv.Atoi(s[pos+1 : e])
	if err != nil {
		return 0, false
	}
	switch s[pos] {
	case '$', '=', '!':
		if n < 0 {
			return e + 2, true
		}
		return e + 2 + n + 2, true
	case '*', '~', '>', '%', '|':
		cnt := n
		if s[pos] == '%' || s[pos] == '|' {
			cnt = 2 * n
		}
		p := e + 2
		for i := 0; i < cnt; i++ {
			var ok bool
			if p, ok = respEnd(s, p); !ok {
				return 0, false
			}
		}
		return p, true
	}
	return 0, false
}
