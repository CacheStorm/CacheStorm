package server

import (
	"strconv"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
)

// Redis 8.12's set member expiration: SADDEX, the SEXPIRE and STTL families
// and SPERSIST, with the replies of Redis 8.12.0. What the master decides
// reaches a replica and the AOF: the member expiries (as SPEXPIREAT), the
// members removed by a time already past, by a lookup of an expired member
// and by active expiry (as SREM). A replica attached afterwards gets them in
// its full sync, and the master restarted from its AOF, before and after a
// rewrite, has them too.
func TestSetMemberExpiration(t *testing.T) {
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
	far := strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)
	farS := strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)

	expect(c, "3", "SADD", "s", "a", "b", "c")
	expect(c, "[1]", "SPEXPIRE", "s", "100000", "MEMBERS", "1", "b")
	expect(c, "listpackex", "OBJECT", "ENCODING", "s")
	expect(c, "[b a c]", "SMEMBERS", "s")
	expect(c, "[1]", "SPERSIST", "s", "MEMBERS", "1", "b")
	expect(c, "[a c b]", "SMEMBERS", "s")
	expect(c, "[-1 -2]", "SPTTL", "s", "MEMBERS", "2", "b", "zz")
	expect(c, "3", "SADD", "i", "1", "2", "3")
	expect(c, "[1 -2]", "SPEXPIREAT", "i", far, "MEMBERS", "2", "2", "9")
	expect(c, "[2 1 3]", "SMEMBERS", "i")
	expect(c, "[-1 "+far+"]", "SPEXPIRETIME", "i", "MEMBERS", "2", "1", "2")

	// SADDEX: the conditions are all or nothing, KEEPTTL keeps an expiry,
	// a time in the past deletes.
	expect(c, "1", "SADDEX", "n", "PXAT", far, "MEMBERS", "3", "x", "y", "z")
	expect(c, "0", "SADDEX", "n", "MNX", "EX", "100", "MEMBERS", "2", "w", "x")
	expect(c, "0", "SADDEX", "n", "MXX", "KEEPTTL", "MEMBERS", "2", "x", "y")
	expect(c, "1", "SADDEX", "n", "MXX", "MEMBERS", "1", "x")
	expect(c, "[-1 "+far+"]", "SPEXPIRETIME", "n", "MEMBERS", "2", "x", "y")
	expect(c, "1", "SADDEX", "n", "EXAT", "1", "MEMBERS", "2", "z", "nope")
	expect(c, "[y x]", "SMEMBERS", "n")
	expect(c, "1", "SADDEX", "n", "EX", "1000", "MEMBERS", "1", "w")

	// The conditions of the SEXPIRE family, member by member.
	expect(c, "[0 1]", "SEXPIREAT", "n", farS, "NX", "MEMBERS", "2", "y", "x")
	expect(c, "[0 1 -2]", "SPEXPIREAT", "n", far, "GT", "MEMBERS", "3", "y", "w", "q")
	expect(c, "[2 -2]", "SPEXPIRE", "n", "0", "MEMBERS", "2", "w", "w")

	// A member moves with its expiry, which overrides the destination's.
	expect(c, "1", "SADD", "m1", "a")
	expect(c, "[1]", "SPEXPIREAT", "m1", far, "MEMBERS", "1", "a")
	expect(c, "1", "SADD", "m2", "a")
	expect(c, "1", "SMOVE", "m1", "m2", "a")
	expect(c, "["+far+"]", "SPEXPIRETIME", "m2", "MEMBERS", "1", "a")
	expect(c, "0", "EXISTS", "m1")

	// The STORE commands keep the expiries: the nearest for SINTERSTORE.
	expect(c, "1", "SADD", "o", "y")
	expect(c, "[1]", "SPEXPIREAT", "o", "9999999999999", "MEMBERS", "1", "y")
	expect(c, "1", "SINTERSTORE", "inter", "n", "o")
	expect(c, "[y]", "SMEMBERS", "inter")
	expect(c, "["+far+"]", "SPEXPIRETIME", "inter", "MEMBERS", "1", "y")
	expect(c, "3", "SUNIONSTORE", "union", "n", "o", "m2")

	// Lazy expiry: with active expiry off, an expired member stays counted
	// until a lookup removes it.
	expect(c, "OK", "DEBUG", "SET-ACTIVE-EXPIRE", "0")
	expect(c, "3", "SADD", "lz", "a", "b", "c")
	soon := strconv.FormatInt(time.Now().Add(30*time.Millisecond).UnixMilli(), 10)
	expect(c, "[1 1]", "SPEXPIREAT", "lz", soon, "MEMBERS", "2", "a", "b")
	time.Sleep(60 * time.Millisecond)
	expect(c, "3", "SCARD", "lz")
	expect(c, "[c]", "SMEMBERS", "lz")
	expect(c, "[-2 -2 -1]", "STTL", "lz", "MEMBERS", "3", "a", "b", "c")
	expect(c, "0", "SISMEMBER", "lz", "a")
	expect(c, "2", "SCARD", "lz")
	expect(c, "1", "SADD", "lz", "d")
	expect(c, "2", "SCARD", "lz")
	expect(c, "OK", "DEBUG", "SET-ACTIVE-EXPIRE", "1")

	// Active expiry, of some members and of a whole set. The expiry is far
	// enough ahead for the writes to land before it on a slow runner.
	soon = strconv.FormatInt(time.Now().Add(500*time.Millisecond).UnixMilli(), 10)
	expect(c, "1", "SADDEX", "ae", "PXAT", soon, "MEMBERS", "2", "p", "q")
	expect(c, "1", "SADD", "ae", "r")
	expect(c, "1", "SADDEX", "gone", "PXAT", soon, "MEMBERS", "1", "p")
	eventually(t, 5*time.Second, "active member expiry", func() bool {
		return c.str("SCARD", "ae") == "1" && c.str("EXISTS", "gone") == "0"
	})

	expect(c, "OK", "SET", "str", "x")
	expect(c, "ERR:WRONGTYPE Operation against a key holding the wrong kind of value", "SEXPIRE", "str", "10", "MEMBERS", "1", "a")
	expect(c, "ERR:WRONGTYPE Operation against a key holding the wrong kind of value", "SADDEX", "str", "MEMBERS", "1", "a")
	expect(c, "ERR:ERR Multiple condition flags specified", "SEXPIRE", "n", "10", "NX", "XX", "MEMBERS", "1", "a")
	expect(c, "ERR:ERR missing MEMBERS argument", "SADDEX", "n", "EX", "10", "MNX")
	expect(c, "ERR:ERR The `nummembers` parameter must match the number of arguments", "STTL", "n", "MEMBERS", "2", "a")

	keys := []string{"s", "i", "n", "m2", "inter", "union", "lz", "ae"}
	snapshot := func(conn *replClient) map[string]string {
		out := map[string]string{}
		for _, k := range keys {
			out[k] = conn.str("SMEMBERS", k) + " " + conn.str("SPEXPIRETIME", k, "MEMBERS", "6", "a", "b", "x", "y", "2", "r")
		}
		return out
	}
	want := snapshot(c)
	check := func(conn *replClient) {
		t.Helper()
		for k, v := range snapshot(conn) {
			if v != want[k] {
				t.Fatalf("%s: %s, want %s", k, v, want[k])
			}
		}
		expect(conn, "0", "EXISTS", "gone")
		expect(conn, "2", "SCARD", "lz")
		expect(conn, "1", "SCARD", "ae")
	}
	check(c)
	waitSynced(t, replica, master)
	check(rc)

	// A replica attached now gets the expiries in its full sync.
	late := startReplServer(t, nil)
	lc := replicate(t, late, master)
	waitSynced(t, late, master)
	check(lc)

	stopReplServer(master)
	m2 := startReplServerCfg(t, cfg)
	c2 := dialRepl(t, m2)
	check(c2)
	expect(c2, "listpackex", "OBJECT", "ENCODING", "s")
	c2.str("BGREWRITEAOF")
	eventually(t, 10*time.Second, "AOF rewrite", func() bool {
		return c2.info("persistence")["aof_rewrite_in_progress"] == "0"
	})
	stopReplServer(m2)
	check(dialRepl(t, startReplServerCfg(t, cfg)))
}
