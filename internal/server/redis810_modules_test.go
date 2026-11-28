package server

import (
	"testing"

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

// RediSearch 8.10's FT.ALIASLIST lists an index's aliases in RediSearch's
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
	expect(c, "ERR:Unknown index name", "FT.ALIASLIST", "c")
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
