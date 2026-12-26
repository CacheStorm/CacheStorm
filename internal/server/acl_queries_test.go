package server

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
)

// Commands that reach keys they do not name: queries of a search index and of
// time series by label, SORT's patterns; and the keys of FT.SUGADD. Checked
// against Redis 8.12.0, which lets FT.ALIASDEL and the _IFX forms pass.
func TestACLOfQueries(t *testing.T) {
	s := startReplServer(t, nil)
	admin := dialRepl(t, s)
	defer admin.do("ACL", "DELUSER", "q")
	login := func(rules ...string) *replClient {
		t.Helper()
		if got := str(admin.do(append([]string{"ACL", "SETUSER", "q", "reset", "on", "nopass", "+@all"}, rules...)...)); got != "OK" {
			t.Fatalf("ACL SETUSER %q = %s", rules, got)
		}
		c := dialRepl(t, s)
		c.do("AUTH", "q", "x")
		return c
	}
	const denied = "ERR:NOPERM"
	refused := func(c *replClient, want bool, line string) {
		t.Helper()
		if got := str(c.do(strings.Fields(line)...)); strings.HasPrefix(got, denied) != want {
			t.Errorf("%s = %s, want refused: %v", line, got, want)
		}
	}
	for _, line := range []string{
		"HSET a:1 t hello g x", "HSET b:1 t secret g x",
		"FT.CREATE ia PREFIX 1 a: SCHEMA t TEXT g TAG", "FT.CREATE ib PREFIX 1 b: SCHEMA t TEXT g TAG",
		"FT.CREATE iab PREFIX 2 a: b: SCHEMA t TEXT", "FT.CREATE iall SCHEMA t TEXT", "FT.ALIASADD alias ib",
		"TS.CREATE a:t LABELS l x only a", "TS.CREATE b:t LABELS l x secret b", "TS.ADD a:t 1 1", "TS.ADD b:t 1 1",
		"RPUSH a:l 1", "SET b:w1 5", "FT.SUGADD b:s hello 1", "SET ab 1", "RPUSH a? 1 2",
	} {
		if got := str(admin.do(strings.Fields(line)...)); strings.HasPrefix(got, "ERR") {
			t.Fatalf("%s = %s", line, got)
		}
	}

	c := login("~a:*")
	for _, line := range []string{
		"FT.SEARCH ib *", "FT.SEARCH alias *", "FT.SEARCH iab *", "FT.SEARCH iall *", "FT.AGGREGATE ib *",
		"FT.PROFILE ib SEARCH QUERY *", "FT.EXPLAIN ib *", "FT.EXPLAINCLI ib *", "FT.TAGVALS ib g", "FT.INFO ib",
		"FT.SPELLCHECK ib helo", "FT.SYNDUMP ib", "FT.SYNUPDATE ib g x", "FT.ALTER ib SCHEMA ADD z TEXT",
		"FT.MGET ib a:1", "FT.GET ib a:1", "FT.DEL ib a:1", "FT.CURSOR READ ib 1", "FT.ALIASADD n ib", "FT.ALIASUPDATE n ib",
		"FT.ALIASLIST ib", "FT.ALIASDEL alias", "FT._DROPIFX ib", "FT.DROPINDEX ib", "FT.DROP ib",
		"FT.HYBRID ib SEARCH * VSIM @v $q PARAMS 2 q x",
		"FT.SUGADD b:s x 1", "FT.SUGGET b:s h", "FT.SUGLEN b:s", "FT.SUGDEL b:s hello",
		"TS.MGET FILTER l=x", "TS.MRANGE - + FILTER l=x", "TS.MREVRANGE - + FILTER l=x", "TS.MRANGE - + FILTER l=x GROUPBY l REDUCE sum",
		"SORT a:l BY b:w*", "SORT a:l GET b:w*", "SORT_RO a:l GET *",
	} {
		refused(c, true, line)
	}
	for _, line := range []string{
		"FT.SEARCH ia *", "FT.AGGREGATE ia *", "FT.INFO ia", "FT.SEARCH nope *", "FT._LIST",
		"FT.SUGADD a:s x 1", "FT.SUGGET a:s x", "TS.MGET FILTER only=a", "TS.MRANGE - + FILTER l=x only=a",
		"SORT a:l BY nosort GET #", "SORT a:l BY a:w*->f",
	} {
		refused(c, false, line)
	}
	if got := str(c.do("EVAL", "return redis.pcall('FT.SEARCH','ib','*')", "0")); !strings.Contains(got, "NOPERM") {
		t.Errorf("FT.SEARCH from a script = %s", got)
	}
	c.do("MULTI")
	c.do("FT.SEARCH", "ib", "*")
	if got := c.do("EXEC").Array; len(got) != 1 || !strings.HasPrefix(str(got[0]), denied) {
		t.Errorf("FT.SEARCH in a transaction = %v", got)
	}
	if got := str(c.do("TS.QUERYLABELS", "LABELS")); strings.Contains(got, "secret") || !strings.Contains(got, "only") {
		t.Errorf("TS.QUERYLABELS shows %s", got)
	}

	cursor := str(admin.do("FT.AGGREGATE", "ib", "*", "WITHCURSOR", "COUNT", "1").Array[1])
	refused(c, true, "FT.CURSOR READ ia "+cursor)
	refused(c, true, "FT.CURSOR DEL ia "+cursor)
	refused(admin, false, "FT.CURSOR READ ib "+cursor)

	refused(login("~a?"), true, "SORT a? GET a*")

	c = login("%R~*")
	for _, line := range []string{"FT.SEARCH iall *", "TS.GET b:t", "TS.MGET FILTER l=x", "JSON.GET a:j", "BF.EXISTS a:b x", "SORT_RO a:l GET b:w*"} {
		refused(c, false, line)
	}
	for _, line := range []string{"JSON.SET a:j $ 1", "BF.ADD a:b x", "TS.ADD a:t 2 2", "FT.SUGADD a:s x 1", "FT.DROPINDEX ia DD", "TS.CREATERULE a:t b:t AGGREGATION avg 1"} {
		refused(c, true, line)
	}
	refused(c, false, "FT.DROPINDEX ia")
	refused(login("%R~a:*", "~b:*"), true, "TS.CREATERULE a:t b:t AGGREGATION avg 1")
	refused(login("%W~*"), true, "TS.MGET FILTER l=x")
	refused(login("%W~*"), true, "JSON.GET a:j")
	if got := admin.do("EXISTS", "a:1", "b:1").Int; got != 2 {
		t.Errorf("%d documents left, want 2", got)
	}
}

func TestSearchWritesInvalidateTrackedKeys(t *testing.T) {
	s := startReplServer(t, nil)
	c, w := dialRepl(t, s), dialRepl(t, s)
	hello3(t, c)
	c.do("CLIENT", "TRACKING", "ON")
	w.do("FT.CREATE", "i", "SCHEMA", "t", "TEXT")
	w.do("FT.SUGADD", "s", "hello", "1")
	for _, tc := range [][3]string{
		{"HGETALL d", "FT.ADD i d 1 FIELDS t x", "d"},
		{"HGETALL d", "FT.DEL i d", "d"},
		{"FT.SUGLEN s", "FT.SUGADD s world 1", "s"},
	} {
		c.do(strings.Fields(tc[0])...)
		w.do(strings.Fields(tc[1])...)
		if keys := invalidated(t, c); len(keys) != 1 || keys[0] != tc[2] {
			t.Errorf("%s invalidated %v, want [%s]", tc[1], keys, tc[2])
		}
	}
}

func TestSuggestionsAreKeys(t *testing.T) {
	for _, name := range []string{"FT.SUGADD", "FT.SUGGET", "FT.SUGDEL", "FT.SUGLEN"} {
		if got := command.CommandKeys(name, [][]byte{[]byte("k"), []byte("v"), []byte("1")}); len(got) != 1 || got[0] != "k" {
			t.Errorf("CommandKeys(%s) = %q, want k", name, got)
		}
	}
}
