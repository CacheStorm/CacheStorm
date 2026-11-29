package server

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
)

// Redis 8.12's BLESS: a key blessed NO-EVICT keeps the flag across
// overwrites, RENAME, COPY and MOVE, loses it when deleted, and the flag
// reaches a replica and survives an AOF restart. The replies are Redis
// 8.12.0's.
func TestBLESS(t *testing.T) {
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
	expect(c, "OK", "SET", "a", "1")
	expect(c, "1", "HSET", "h", "f", "v")
	expect(c, "1", "BLESS", "SET", "a", "NO-EVICT")
	expect(c, "0", "BLESS", "SET", "a", "no-evict")
	expect(c, "[NO-EVICT]", "BLESS", "GET", "a")
	expect(c, "ERR:ERR no such key", "BLESS", "GET", "none")
	expect(c, "ERR:ERR syntax error", "BLESS", "SET", "a", "OTHER")
	expect(c, "ERR:ERR wrong number of arguments for 'bless|set' command", "BLESS", "SET", "a")
	expect(c, "ERR:ERR unknown subcommand 'FOO'. Try BLESS HELP.", "BLESS", "FOO", "x")
	expect(c, "1", "BLESS", "SET", "h", "NO-EVICT")
	expect(c, "OK", "SET", "h", "now a string")
	expect(c, "[NO-EVICT]", "BLESS", "GET", "h")
	expect(c, "1", "COPY", "a", "c")
	expect(c, "OK", "RENAME", "c", "d")
	expect(c, "[NO-EVICT]", "BLESS", "GET", "d")
	expect(c, "OK", "SET", "e", "1")
	expect(c, "OK", "RENAME", "e", "d")
	expect(c, "[]", "BLESS", "GET", "d")
	expect(c, "1", "DEL", "h")
	expect(c, "OK", "SET", "h", "x")
	expect(c, "[]", "BLESS", "GET", "h")
	expect(c, "OK", "SET", "b", "2")
	expect(c, "1", "BLESS", "SET", "b", "NO-EVICT")
	expect(c, "1", "BLESS", "CLEAR", "b", "NO-EVICT")
	expect(c, "1", "BLESS", "SET", "b", "NO-EVICT")
	expect(c, "[0 [a b]]", "BLESS", "SCAN", "0", "NO-EVICT")
	expect(c, "[1 [a]]", "BLESS", "SCAN", "0", "NO-EVICT", "COUNT", "1")
	expect(c, "[0 [b]]", "BLESS", "SCAN", "1", "NO-EVICT", "COUNT", "1")

	check := func(conn *replClient) {
		t.Helper()
		expect(conn, "[0 [a b]]", "BLESS", "SCAN", "0", "NO-EVICT")
		expect(conn, "[]", "BLESS", "GET", "d")
	}
	waitSynced(t, replica, master)
	check(rc)
	expect(rc, "ERR:READONLY You can't write against a read only replica.", "BLESS", "CLEAR", "a", "NO-EVICT")
	stopReplServer(master)
	check(dialRepl(t, startReplServerCfg(t, cfg)))

	// A snapshot keeps the flag too (as an aux field before the key).
	snapDir := t.TempDir()
	snapCfg := replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.DataDir = snapDir
	})
	s := startReplServerCfg(t, snapCfg)
	sc := dialRepl(t, s)
	expect(sc, "OK", "SET", "a", "1")
	expect(sc, "OK", "SET", "p", "plain")
	expect(sc, "1", "BLESS", "SET", "a", "NO-EVICT")
	expect(sc, "OK", "SAVE")
	stopReplServer(s)
	restarted := dialRepl(t, startReplServerCfg(t, snapCfg))
	expect(restarted, "[NO-EVICT]", "BLESS", "GET", "a")
	expect(restarted, "[]", "BLESS", "GET", "p")
}

// Eviction passes over blessed keys; when every key it finds is blessed a
// write may still take memory up to 1.25 times maxmemory, as in Redis 8.12.
func TestBLESSEviction(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	used := func() int64 {
		t.Helper()
		for _, line := range strings.Split(c.str("INFO", "memory"), "\r\n") {
			if v, ok := strings.CutPrefix(line, "used_memory:"); ok {
				n, _ := strconv.ParseInt(v, 10, 64)
				return n
			}
		}
		t.Fatal("no used_memory")
		return 0
	}
	c.do("CONFIG", "SET", "maxmemory-policy", "allkeys-random")
	value := strings.Repeat("y", 1000)
	for i := 0; i < 200; i++ {
		c.do("SET", fmt.Sprintf("b:%d", i), value)
		c.do("BLESS", "SET", fmt.Sprintf("b:%d", i), "NO-EVICT")
	}
	all := used()
	// Within 1.25x: tolerated, the write runs.
	c.do("CONFIG", "SET", "maxmemory", strconv.FormatInt(all*9/10, 10))
	if got := c.str("SET", "small", "z"); got != "OK" {
		t.Fatalf("write within the blessed overshoot = %q", got)
	}
	// Past it: OOM.
	c.do("CONFIG", "SET", "maxmemory", strconv.FormatInt(all/2, 10))
	if got := c.str("SET", "nope", value); !strings.Contains(got, "OOM") {
		t.Fatalf("write past the blessed overshoot = %q", got)
	}
	// With unblessed keys around, those are the ones evicted.
	c.do("CONFIG", "SET", "maxmemory", "0")
	for i := 0; i < 200; i++ {
		c.do("SET", fmt.Sprintf("u:%d", i), value)
	}
	c.do("CONFIG", "SET", "maxmemory", strconv.FormatInt(used()*8/10, 10))
	for i := 0; i < 50; i++ {
		c.do("SET", fmt.Sprintf("w:%d", i), value)
	}
	for i := 0; i < 200; i++ {
		if got := c.str("EXISTS", fmt.Sprintf("b:%d", i)); got != "1" {
			t.Fatalf("blessed key b:%d was evicted", i)
		}
	}
	if n, _ := strconv.Atoi(c.str("DBSIZE")); n >= 200+200+50+1 {
		t.Fatalf("nothing was evicted (%d keys)", n)
	}
	c.do("CONFIG", "SET", "maxmemory", "0")
}
