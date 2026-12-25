package server

import (
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
)

// Redis 8.4's VRANGE: vector set elements in a byte-order range. The
// replies are Redis 8.10.3's.
func TestVRANGE(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	for i, e := range []string{"b", "a", "c", "ab"} {
		c.do("VADD", "v", "VALUES", "2", "1", string(rune('2'+i)), e)
	}
	expect("[a ab b c]", "VRANGE", "v", "-", "+")
	expect("[a ab b]", "VRANGE", "v", "[a", "(c")
	expect("[ab b]", "VRANGE", "v", "(a", "+", "2")
	expect("[a ab b c]", "VRANGE", "v", "-", "+", "-1")
	expect("[]", "VRANGE", "v", "-", "+", "0")
	expect("[]", "VRANGE", "v", "[c", "[a")
	expect("[]", "VRANGE", "nokey", "-", "+")
	expect("ERR:ERR '-' can only be used as first argument, '+' only as second", "VRANGE", "v", "+", "-")
	expect("ERR:ERR invalid start range format", "VRANGE", "v", "a", "+")
	expect("ERR:ERR invalid start range format", "VRANGE", "v", "[", "+")
	expect("ERR:ERR invalid end range format", "VRANGE", "v", "-", "x")
	expect("ERR:ERR invalid COUNT value", "VRANGE", "v", "-", "+", "x")
	expect("ERR:ERR wrong number of arguments for 'VRANGE' command", "VRANGE", "v", "-")
	c.do("SET", "s", "x")
	expect("ERR:WRONGTYPE Operation against a key holding the wrong kind of value", "VRANGE", "s", "-", "+")
	expect("[v]", "COMMAND", "GETKEYS", "VRANGE", "v", "-", "+")
}

// RediSearch's FT.ALIASLIST lists an index's aliases in RediSearch's
// order (appended, a removed one replaced by the last), which a replica and
// a restart keep.
func TestFTALIASLIST(t *testing.T) {
	dir := t.TempDir()
	cfg := replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.DataDir = dir
		c.Persistence.AOF = true
		c.Persistence.AOFSync = "always"
	})
	master := startReplServerCfg(t, cfg)
	replica := startReplServer(t, nil)
	rc := replicate(t, replica, master)
	c := dialRepl(t, master)
	expect := func(conn *replClient, want string, args ...string) {
		t.Helper()
		if got := conn.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	c.do("FT.CREATE", "idx", "SCHEMA", "t", "TEXT")
	c.do("FT.CREATE", "idx2", "SCHEMA", "t", "TEXT")
	expect(c, "[]", "FT.ALIASLIST", "idx")
	for _, a := range []string{"a", "b", "c", "d"} {
		c.do("FT.ALIASADD", a, "idx")
	}
	c.do("FT.ALIASDEL", "a")
	expect(c, "[d b c]", "FT.ALIASLIST", "idx")
	c.do("FT.ALIASUPDATE", "b", "idx2")
	expect(c, "[d c]", "FT.ALIASLIST", "idx")
	expect(c, "[b]", "FT.ALIASLIST", "idx2")
	c.do("FT.ALIASUPDATE", "b", "idx")
	c.do("FT.ALIASUPDATE", "c", "idx")
	expect(c, "[d b c]", "FT.ALIASLIST", "idx")
	// RediSearch 8.12 names the index it did not find.
	expect(c, "ERR:SEARCH_INDEX_NOT_FOUND Index not found: c", "FT.ALIASLIST", "c")
	expect(c, "ERR:ERR wrong number of arguments for 'FT.ALIASLIST' command", "FT.ALIASLIST")

	waitSynced(t, replica, master)
	expect(rc, "[d b c]", "FT.ALIASLIST", "idx")
	stopReplServer(master)
	restarted := dialRepl(t, startReplServerCfg(t, cfg))
	expect(restarted, "[d b c]", "FT.ALIASLIST", "idx")
	expect(restarted, "[]", "FT.ALIASLIST", "idx2")
}

// RedisTimeSeries 8.10's TS.QUERYLABELS: label names, or one label's
// values, of the matching series in byte order. The replies are Redis
// 8.10.3's; a module command with the wrong argument count is refused
// before MULTI queues it, as in Redis.
func TestTSQUERYLABELS(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	c.do("TS.CREATE", "t1", "LABELS", "area", "eu", "kind", "cpu")
	c.do("TS.CREATE", "t2", "LABELS", "area", "us", "kind", "mem", "x", "1")
	c.do("TS.CREATE", "t3")
	c.do("TS.CREATE", "t4", "LABELS", "Area", "EU")
	expect("[Area area kind x]", "TS.QUERYLABELS", "LABELS")
	expect("[eu us]", "TS.QUERYLABELS", "values", "area")
	expect("[area kind]", "TS.QUERYLABELS", "LABELS", "FILTER", "area=eu")
	expect("[cpu mem]", "TS.QUERYLABELS", "VALUES", "kind", "FILTER", "area=(eu,us)")
	expect("[us]", "TS.QUERYLABELS", "VALUES", "area", "FILTER", "area=(eu,us)", "kind!=cpu")
	expect("[]", "TS.QUERYLABELS", "VALUES", "nosuch")
	expect("ERR:ERR TSDB: unknown subtype, must be one of LABELS|VALUES", "TS.QUERYLABELS", "BAD")
	expect("ERR:ERR TSDB: FILTER given with no filter expressions", "TS.QUERYLABELS", "LABELS", "FILTER")
	expect("ERR:ERR TSDB: failed parsing labels", "TS.QUERYLABELS", "LABELS", "FILTER", "bad")
	expect("ERR:ERR TSDB: unknown argument, expected FILTER", "TS.QUERYLABELS", "LABELS", "x")
	expect("ERR:ERR TSDB: please provide at least one matcher", "TS.QUERYLABELS", "LABELS", "FILTER", "area!=eu")
	expect("ERR:ERR wrong number of arguments for 'ts.querylabels' command", "TS.QUERYLABELS", "VALUES")
	c.do("MULTI")
	expect("ERR:ERR wrong number of arguments for 'ts.querylabels' command", "TS.QUERYLABELS")
	expect("ERR:ERR wrong number of arguments for 'VRANGE' command", "VRANGE", "k")
	expect("ERR:EXECABORT Transaction discarded because of previous errors.", "EXEC")
}

// RedisTimeSeries 8.10's TS.NRANGE/TS.NREVRANGE: several series merged by
// timestamp, one value per key (and aggregator), NaN where a key has no
// sample. The replies are Redis 8.10.3's.
func TestTSNRANGE(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	for _, cmd := range [][]string{
		{"TS.ADD", "a", "1", "1"}, {"TS.ADD", "a", "12", "nan"}, {"TS.ADD", "a", "20", "3"},
		{"TS.ADD", "b", "1", "5"}, {"TS.ADD", "b", "15", "6"}, {"SET", "s", "x"},
	} {
		c.do(cmd...)
	}
	steps := [][]string{
		{"[[1 [1 5]] [12 [NaN NaN]] [15 [NaN 6]] [20 [3 NaN]]]", "TS.NRANGE", "2", "a", "b", "-", "+"},
		{"[[20 [3 NaN]] [15 [NaN 6]]]", "TS.NREVRANGE", "2", "a", "b", "-", "+", "COUNT", "2"},
		{"[[0 [1 5 1]] [10 [NaN 6 1]] [20 [3 NaN NaN]]]", "TS.NRANGE", "2", "a", "b", "0", "30", "AGGREGATION", "avg", "sum,count", "10"},
		{"[[0 [1 1]] [20 [3 3]]]", "TS.NRANGE", "1", "a", "0", "30", "AGGREGATION", "avg,max", "10"},
		{"[[1 [1 5]] [20 [3 NaN]]]", "TS.NRANGE", "2", "a", "b", "-", "+", "FILTER_BY_VALUE", "0", "5"},
		{"ERR:ERR TSDB: the number of AGGREGATION arguments must be equal to numkeys", "TS.NRANGE", "2", "a", "b", "0", "30", "AGGREGATION", "avg", "10"},
		{"ERR:ERR TSDB: the number of AGGREGATION arguments must be equal to numkeys", "TS.NRANGE", "2", "a", "b", "0", "30", "AGGREGATION", "avg", "sum", "max", "10"},
		{"ERR:ERR TSDB: Unknown aggregation type", "TS.NRANGE", "2", "a", "b", "0", "30", "AGGREGATION", "avg", "foo", "10"},
		{"ERR:ERR TSDB: Couldn't parse AGGREGATION", "TS.NRANGE", "1", "a", "0", "30", "AGGREGATION", "avg"},
		{"ERR:ERR TSDB: numkeys must be a positive integer", "TS.NRANGE", "0", "a", "-", "+"},
		{"ERR:ERR wrong number of arguments for 'ts.nrange' command", "TS.NRANGE", "5", "a", "-", "+"},
		{"ERR:ERR TSDB: the key does not exist", "TS.NRANGE", "2", "a", "nokey", "-", "+"},
		{"ERR:ERR WRONGTYPE Operation against a key holding the wrong kind of value", "TS.NRANGE", "2", "a", "s", "-", "+"},
		{"[a b]", "COMMAND", "GETKEYS", "TS.NRANGE", "2", "a", "b", "-", "+"},
	}
	for _, s := range steps {
		if got := c.str(s[1:]...); got != s[0] {
			t.Fatalf("%v = %q, want %q", s[1:], got, s[0])
		}
	}
}

// RediSearch's FT._LIST WITHCLUSTERSTATE: each index with its state ("ok"
// outside a cluster). Any other argument is refused, as Redis 8.12 refuses
// it (Redis 8.2 ignored one and refused two).
func TestFTLISTWithClusterState(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect("OK", "FT.CREATE", "lstate", "PREFIX", "1", "ls:", "SCHEMA", "t", "TEXT")
	expect("[[index lstate status ok]]", "FT._LIST", "WITHCLUSTERSTATE")
	expect("[[index lstate status ok]]", "FT._LIST", "withclusterstate")
	expect("ERR:SEARCH_ARG_UNRECOGNIZED Unknown argument", "FT._LIST", "x")
	expect("ERR:ERR wrong number of arguments for 'FT._LIST' command", "FT._LIST", "WITHCLUSTERSTATE", "x")
	c.do("HELLO", "3")
	expect("[{index:lstate status:ok}]", "FT._LIST", "WITHCLUSTERSTATE")
}

// RedisTimeSeries 8.10's TS.READ: the samples from a cursor (- all, + from
// the newest, $ after it), and with BLOCK a wait until min_count of them
// exist, ended early by a sample, a deletion or the timeout. The replies
// are Redis 8.10.3's.
func TestTSREAD(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect("OK", "SET", "str", "x")
	expect("10", "TS.ADD", "r", "10", "1")
	expect("20", "TS.ADD", "r", "20", "2.5")
	expect("30", "TS.ADD", "r", "30", "nan")
	expect("[[10 1] [20 2.5] [30 NaN]]", "TS.READ", "r", "-")
	expect("[[20 2.5] [30 NaN]]", "TS.READ", "r", "15")
	expect("[[30 NaN]]", "TS.READ", "r", "+")
	expect("[]", "TS.READ", "r", "$")
	expect("[[10 1] [20 2.5]]", "TS.READ", "r", "-", "max_count", "2")
	expect("[]", "TS.READ", "nokey", "+")
	expect("ERR:WRONGTYPE Operation against a key holding the wrong kind of value", "TS.READ", "str", "-")
	expect("ERR:TSDB: invalid timestamp", "TS.READ", "r", "+5")
	expect("ERR:ERR wrong number of arguments for 'ts.read' command", "TS.READ", "r", "-", "BLOCK", "10")
	expect("ERR:TSDB: BLOCK milliseconds must be a non-negative integer", "TS.READ", "r", "-", "BLOCK", "10", "x")
	expect("ERR:TSDB: BLOCK min_count must be a positive integer", "TS.READ", "r", "-", "BLOCK", "10", "0")
	expect("ERR:TSDB: MAX_COUNT must be a positive integer", "TS.READ", "r", "-", "MAX_COUNT", "0")
	expect("ERR:TSDB: BLOCK min_count must be <= MAX_COUNT", "TS.READ", "r", "-", "BLOCK", "10", "3", "MAX_COUNT", "2")
	// Enough samples already: no wait.
	expect("[[10 1] [20 2.5]]", "TS.READ", "r", "-", "BLOCK", "0", "2", "MAX_COUNT", "2")
	// The timeout answers with what there is.
	expect("[[30 NaN]]", "TS.READ", "r", "25", "BLOCK", "50", "2")
	expect("OK", "MULTI")
	expect("QUEUED", "TS.READ", "r", "$", "BLOCK", "10", "1")
	expect("QUEUED", "TS.READ", "r", "+", "BLOCK", "10", "1")
	expect("[ERR:TSDB: blocking TS.READ (with BLOCK) is not allowed inside MULTI, EVAL, or a deny-blocking context [[30 NaN]]]", "EXEC")

	waitFor := func(args ...string) <-chan string {
		out := make(chan string, 1)
		r := dialRepl(t, s)
		go func() { out <- str(r.do(args...)) }()
		time.Sleep(100 * time.Millisecond)
		return out
	}
	got := func(ch <-chan string, want string) {
		t.Helper()
		select {
		case v := <-ch:
			if v != want {
				t.Fatalf("blocked TS.READ = %q, want %q", v, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("blocked TS.READ did not return")
		}
	}
	// $ waits for a sample after the newest; one before it does not count.
	ch := waitFor("TS.READ", "r", "$", "BLOCK", "0", "2")
	expect("5", "TS.ADD", "r", "5", "9")
	expect("40", "TS.ADD", "r", "40", "4")
	expect("41", "TS.ADD", "r", "41", "5")
	got(ch, "[[40 4] [41 5]]")
	// Woken by one sample of two, the wait still ends when its time is up.
	ch = waitFor("TS.READ", "r", "$", "BLOCK", "400", "2")
	expect("42", "TS.ADD", "r", "42", "6")
	got(ch, "[[42 6]]")
	// A deleted series ends the wait with nothing.
	ch = waitFor("TS.READ", "r", "$", "BLOCK", "0", "1")
	expect("1", "DEL", "r")
	got(ch, "[]")
	// A series created while waiting.
	ch = waitFor("TS.READ", "fresh", "-", "BLOCK", "0", "1")
	expect("1", "TS.ADD", "fresh", "1", "1")
	got(ch, "[[1 1]]")
}

// LATEST adds a compaction's open bucket after the destination's own
// samples, even when it is older than some of them (samples written to the
// destination directly). RedisTimeSeries 8.10's first and last go by
// timestamp, and TS.READ finds nothing past the series' last timestamp. The
// replies are Redis 8.10.3's.
func TestTSLatestOutOfOrder(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect("OK", "TS.CREATE", "src")
	expect("OK", "TS.CREATE", "dst")
	expect("OK", "TS.CREATERULE", "src", "dst", "AGGREGATION", "avg", "5")
	expect("245", "TS.ADD", "src", "245", "10")
	expect("246", "TS.ADD", "src", "246", "20")
	expect("248", "TS.ADD", "dst", "248", "0.25")
	expect("249", "TS.ADD", "dst", "249", "-2")
	expect("[[248 2.5E-1] [249 -2] [245 15]]", "TS.RANGE", "dst", "-", "+", "LATEST")
	expect("[[245 15]]", "TS.RANGE", "dst", "-", "+", "LATEST", "AGGREGATION", "first", "5")
	expect("[[245 -2]]", "TS.RANGE", "dst", "-", "+", "LATEST", "AGGREGATION", "last", "5")
	expect("[[245 2.5E-1]]", "TS.RANGE", "dst", "-", "+", "AGGREGATION", "first", "5")
	expect("200", "TS.ADD", "dst", "200", "1")
	expect("[]", "TS.READ", "dst", "$")
	expect("[[249 -2]]", "TS.READ", "dst", "+")
}
