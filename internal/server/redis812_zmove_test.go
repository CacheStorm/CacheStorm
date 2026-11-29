package server

import (
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
)

// Redis 8.12's ZMOVE, BZMOVE and ZMOVEMEMBER move members with their scores
// between sorted sets. The replies are Redis 8.12.0's; the moves reach a
// replica and the AOF, a woken BZMOVE as the ZMOVE it made.
func TestZMOVE(t *testing.T) {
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
	expect(c, "5", "ZADD", "s", "1", "a", "2", "b", "3", "c", "3", "d", "5", "e")
	expect(c, "OK", "SET", "str", "x")
	expect(c, "[[a 1]]", "ZMOVE", "s", "d", "MIN")
	expect(c, "[[e 5] [d 3]]", "ZMOVE", "s", "d", "MAX", "COUNT", "2")
	expect(c, "[[b 2] [c 3]]", "ZMOVE", "s", "d", "BYSCORE", "2", "(5")
	expect(c, "0", "EXISTS", "s")
	expect(c, "<nullarray>", "ZMOVE", "s", "d", "MIN")
	expect(c, "<nullarray>", "ZMOVE", "d", "d", "MIN")
	expect(c, "ERR:WRONGTYPE Operation against a key holding the wrong kind of value", "ZMOVE", "d", "str", "MIN")
	expect(c, "ERR:ERR syntax error", "ZMOVE", "d", "x", "MID")
	expect(c, "ERR:ERR count should be greater than 0", "ZMOVE", "d", "x", "MIN", "COUNT", "0")
	expect(c, "ERR:ERR min or max is not a float", "ZMOVE", "d", "x", "BYSCORE", "x", "1")
	expect(c, "ERR:ERR wrong number of arguments for 'zmove' command", "ZMOVE", "d", "x", "BYSCORE", "1")

	expect(c, "3", "ZADD", "s2", "1", "a", "2", "b", "3", "x")
	expect(c, "1", "ZADD", "d2", "9", "a")
	// NX keeps a out (the destination has it); b moves, zz is not there.
	expect(c, "[[b 2]]", "ZMOVEMEMBER", "s2", "d2", "NX", "MEMBERS", "3", "a", "b", "zz")
	expect(c, "[[a 1]]", "ZMOVEMEMBER", "s2", "d2", "XX", "MEMBERS", "2", "a", "x")
	expect(c, "<nullarray>", "ZMOVEMEMBER", "s2", "nod", "XX", "MEMBERS", "1", "x")
	expect(c, "0", "EXISTS", "nod")
	expect(c, "ERR:ERR Number of members must be a positive integer", "ZMOVEMEMBER", "s2", "d2", "MEMBERS", "0", "a")
	expect(c, "ERR:ERR The `num-members` parameter must match the number of arguments", "ZMOVEMEMBER", "s2", "d2", "MEMBERS", "5", "a")
	expect(c, "ERR:ERR XX and NX options at the same time are not compatible", "ZMOVEMEMBER", "s2", "d2", "NX", "XX", "MEMBERS", "1", "a")
	expect(c, "ERR:ERR syntax error", "ZMOVEMEMBER", "s2", "d2", "NX", "x", "y")

	// A BZMOVE that waited, woken by a write.
	out := make(chan string, 1)
	b := dialRepl(t, master)
	go func() { out <- b.str("BZMOVE", "bs", "bd", "MAX", "0", "COUNT", "5") }()
	time.Sleep(100 * time.Millisecond)
	expect(c, "2", "ZADD", "bs", "1", "q", "2", "r")
	select {
	case got := <-out:
		if got != "[[r 2] [q 1]]" {
			t.Fatalf("BZMOVE = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BZMOVE did not return")
	}
	expect(c, "<nullarray>", "BZMOVE", "bs", "bd", "MIN", "0.05")

	want := map[string]string{
		"d":  "[a 1 b 2 c 3 d 3 e 5]",
		"d2": "[a 1 b 2]",
		"s2": "[x 3]",
		"bd": "[q 1 r 2]",
	}
	check := func(conn *replClient) {
		t.Helper()
		for k, v := range want {
			expect(conn, v, "ZRANGE", k, "0", "-1", "WITHSCORES")
		}
		expect(conn, "0", "EXISTS", "bs")
	}
	check(c)
	waitSynced(t, replica, master)
	check(rc)
	stopReplServer(master)
	check(dialRepl(t, startReplServerCfg(t, cfg)))
}

// Redis 8.12's BITRANGEINTARRAY: offsets of the set (or ZEROS: clear) bits
// in a BITCOUNT-style range; LIMIT in BYTE units finishes the byte. The
// replies are Redis 8.12.0's.
func TestBITRANGEINTARRAY(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect("OK", "SET", "bk", "\x80\x0f\xff\x01")
	expect("[0 12 13 14 15 16 17 18 19 20 21 22 23 31]", "BITRANGEINTARRAY", "bk", "0", "-1")
	expect("[0 12 13 14 15]", "BITRANGEINTARRAY", "bk", "0", "-1", "LIMIT", "2")
	expect("[0 12]", "BITRANGEINTARRAY", "bk", "0", "-1", "BIT", "LIMIT", "2")
	expect("[8 9 10 11]", "BITRANGEINTARRAY", "bk", "1", "1", "ZEROS")
	expect("[31]", "BITRANGEINTARRAY", "bk", "-1", "-1")
	expect("[5 6 7 8 9]", "BITRANGEINTARRAY", "bk", "5", "9", "BIT", "ZEROS")
	expect("[]", "BITRANGEINTARRAY", "nokey", "0", "-1")
	expect("ERR:ERR LIMIT can't be negative", "BITRANGEINTARRAY", "bk", "0", "1", "LIMIT", "-1")
	expect("ERR:ERR syntax error", "BITRANGEINTARRAY", "bk", "0", "1", "FOO")
}
