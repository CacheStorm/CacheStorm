package server

import (
	"testing"
)

// As in Redis 8.10, a slow log entry ends with the command's argument
// count and an upper bound on its CPU time, and a blocking command is
// timed without the time it waited: a BLPOP that times out after 50 ms
// ran for well under that, and its CPU time is not measured (0).
func TestSlowlogEntriesAsRedis810(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	c.do("CONFIG", "SET", "slowlog-log-slower-than", "0")
	t.Cleanup(func() {
		c.do("CONFIG", "SET", "slowlog-log-slower-than", "10000")
		c.do("SLOWLOG", "RESET")
	})
	c.do("SLOWLOG", "RESET")
	c.do("RPUSH", "l", "a", "b", "c")
	c.do("BLPOP", "nolist", "0.05")
	entries := c.do("SLOWLOG", "GET", "2").Array
	if len(entries) != 2 {
		t.Fatalf("SLOWLOG GET 2 = %d entries", len(entries))
	}
	blpop, rpush := entries[0].Array, entries[1].Array
	if len(blpop) != 8 || len(rpush) != 8 {
		t.Fatalf("entries have %d and %d fields, want 8", len(blpop), len(rpush))
	}
	if string(blpop[3].Array[0].Bulk) != "BLPOP" || blpop[2].Int >= 50000 || blpop[6].Int != 3 || blpop[7].Int != 0 {
		t.Fatalf("BLPOP entry: duration %d us, argc %d, cpu %d; want under 50000, 3, 0", blpop[2].Int, blpop[6].Int, blpop[7].Int)
	}
	if rpush[6].Int != 5 || rpush[7].Int != 0 {
		t.Fatalf("RPUSH entry: argc %d, cpu %d; want 5 and 0 (shorter than 10 ms)", rpush[6].Int, rpush[7].Int)
	}
	// With the default threshold the BLPOP, which waited 50 ms, is not slow.
	c.do("CONFIG", "SET", "slowlog-log-slower-than", "10000")
	c.do("SLOWLOG", "RESET")
	c.do("BLPOP", "nolist", "0.05")
	if n := c.do("SLOWLOG", "LEN").Int; n != 0 {
		t.Fatalf("SLOWLOG LEN after a waiting BLPOP = %d, want 0", n)
	}
}
