package server

import (
	"strings"
	"testing"
)

// INFO keysizes counts each database's strings by length and collections
// by element count in power-of-two bins, as Redis 8 does, following every
// way a key is written, emptied, moved, expired and flushed.
func TestInfoKeysizes(t *testing.T) {
	s := startReplServerCfg(t, replTestConfig(t, nil))
	c := dialRepl(t, s)
	keysizes := func() string {
		info := str(c.do("INFO", "keysizes"))
		if !strings.HasPrefix(info, "# Keysizes\r\n") {
			t.Fatalf("INFO keysizes: %q", info)
		}
		return strings.TrimSpace(strings.TrimPrefix(info, "# Keysizes\r\n"))
	}
	expect := func(step, want string) {
		t.Helper()
		if got := keysizes(); got != strings.ReplaceAll(want, "\n", "\r\n") {
			t.Fatalf("%s:\n%s\nwant\n%s", step, got, want)
		}
	}
	expect("empty", "")
	c.str("SET", "s0", "")
	c.str("SET", "s1", "a")
	c.str("SET", "s5", "12345")
	c.do("INCRBY", "n", "123456789")
	c.do("SETBIT", "bm", "16383", "1")
	c.do("PFADD", "hll", "a", "b")
	expect("strings", "db0_distrib_strings_sizes:0=1,1=1,4=1,8=1,16=1,2K=1")

	c.do("APPEND", "s1", "bcd")
	c.do("RPUSH", "l", "a", "b", "c")
	c.do("SADD", "st", "1", "2")
	c.do("ZADD", "z", "1", "a")
	c.do("GEOADD", "g", "13.36", "38.11", "p", "13.37", "38.12", "q")
	c.do("HSET", "h", "f", "v", "g", "w", "x", "y", "z", "q")
	expect("collections", "db0_distrib_strings_sizes:0=1,4=2,8=1,16=1,2K=1\n"+
		"db0_distrib_lists_items:2=1\ndb0_distrib_sets_items:2=1\ndb0_distrib_zsets_items:1=1,2=1\ndb0_distrib_hashes_items:4=1")

	c.do("LPOP", "l", "3")
	c.do("SREM", "st", "1")
	c.do("ZADD", "z", "2", "b", "3", "c")
	c.do("HDEL", "h", "f")
	c.do("DEL", "s0", "bm", "hll", "g")
	c.do("RENAME", "n", "n2")
	expect("in place", "db0_distrib_strings_sizes:4=2,8=1\n"+
		"db0_distrib_sets_items:1=1\ndb0_distrib_zsets_items:2=1\ndb0_distrib_hashes_items:2=1")

	c.str("MULTI")
	c.do("SADD", "st", "2", "3", "4")
	c.do("EVAL", "redis.call('rpush', KEYS[1], 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h') return 1", "1", "l2")
	c.do("EXEC")
	c.do("MOVE", "z", "1")
	c.do("PEXPIRE", "s1", "1")
	waitFor(t, "s1 to expire", func() bool { return str(c.do("EXISTS", "s1")) == "0" })
	expect("multi, move and expiry", "db0_distrib_strings_sizes:4=1,8=1\n"+
		"db0_distrib_lists_items:8=1\ndb0_distrib_sets_items:2=1\ndb0_distrib_hashes_items:2=1\n"+
		"db1_distrib_zsets_items:2=1")

	c.str("SWAPDB", "0", "1")
	expect("swapdb", "db0_distrib_zsets_items:2=1\n"+
		"db1_distrib_strings_sizes:4=1,8=1\ndb1_distrib_lists_items:8=1\ndb1_distrib_sets_items:2=1\ndb1_distrib_hashes_items:2=1")
	c.str("FLUSHALL")
	expect("flushall", "")

	if all := str(c.do("INFO")); !strings.Contains(all, "# Keysizes\r\n") {
		t.Fatal("default INFO lacks the Keysizes section")
	}
}

// Redis 8's INFO fields and Threads section are all there.
func TestInfoRedis8Fields(t *testing.T) {
	s := startReplServerCfg(t, replTestConfig(t, nil))
	c := dialRepl(t, s)
	info := str(c.do("INFO", "everything"))
	for _, want := range []string{
		"\r\nused_memory_peak_time:", "\r\nmem_replica_full_sync_buffer:0\r\n",
		"\r\nio_threaded_total_prefetch_batches:0\r\n", "\r\nio_threaded_total_prefetch_entries:0\r\n",
		"# Persistence\r\n", "# Threads\r\nio_thread_0:clients=", "# Stats\r\n",
	} {
		if !strings.Contains(info, want) {
			t.Fatalf("INFO lacks %q", want)
		}
	}
	if strings.Contains(info, "used_memory_peak_time:0\r\n") {
		t.Fatal("used_memory_peak_time is 0")
	}
	if strings.Index(info, "# Threads") > strings.Index(info, "# Stats") {
		t.Fatal("Threads comes before Stats")
	}
}

// INFO keyspace's subexpiry counts the hashes with field expiries.
func TestInfoKeyspaceSubexpiry(t *testing.T) {
	s := startReplServerCfg(t, replTestConfig(t, nil))
	c := dialRepl(t, s)
	sub := func() string {
		for _, l := range strings.Split(str(c.do("INFO", "keyspace")), "\r\n") {
			if strings.HasPrefix(l, "db0:") {
				_, v, _ := strings.Cut(l, "subexpiry=")
				return v
			}
		}
		return "none"
	}
	c.do("HSET", "h", "a", "1", "b", "2")
	c.do("HSET", "h2", "a", "1")
	if got := sub(); got != "0" {
		t.Fatalf("no field expiry: subexpiry=%s", got)
	}
	c.do("HEXPIRE", "h", "100", "FIELDS", "1", "a")
	c.do("HEXPIRE", "h2", "100", "FIELDS", "1", "a")
	if got := sub(); got != "2" {
		t.Fatalf("two hashes with expiries: subexpiry=%s", got)
	}
	c.do("HDEL", "h", "a")
	c.do("RENAME", "h2", "h3")
	if got := sub(); got != "1" {
		t.Fatalf("after HDEL and RENAME: subexpiry=%s", got)
	}
	c.do("HPEXPIRE", "h3", "1", "FIELDS", "1", "a")
	waitFor(t, "h3 to expire", func() bool { return str(c.do("EXISTS", "h3")) == "0" })
	if got := sub(); got != "0" {
		t.Fatalf("after the field expired: subexpiry=%s", got)
	}
}

// With key-memory-histograms on, INFO keysizes also counts each collection
// type's keys by their memory (Redis 8.12), strings left out; turning it on at
// runtime counts the keys already there.
func TestInfoKeysizesMemory(t *testing.T) {
	s := startReplServerCfg(t, replTestConfig(t, nil))
	c := dialRepl(t, s)
	c.str("SET", "s", "hello")
	c.do("RPUSH", "l", "a", "b", "c")
	c.do("HSET", "h", "f", "v")
	c.do("SADD", "st", "1", "2")
	c.do("ZADD", "z", "1", "a")
	c.do("XADD", "x", "*", "f", "v")
	if got := c.str("CONFIG", "SET", "key-memory-histograms", "yes"); got != "OK" {
		t.Fatalf("CONFIG SET: %s", got)
	}
	defer c.str("CONFIG", "SET", "key-memory-histograms", "no")
	rows := func() map[string]string {
		out := map[string]string{}
		for _, line := range strings.Split(str(c.do("INFO", "keysizes")), "\r\n") {
			if name, v, ok := strings.Cut(line, ":"); ok {
				out[name] = v
			}
		}
		return out
	}
	got := rows()
	for _, typ := range []string{"lists", "sets", "zsets", "hashes", "streams"} {
		v, ok := got["db0_distrib_"+typ+"_sizes"]
		if !ok || !strings.HasSuffix(v, "=1") || strings.Contains(v, ",") {
			t.Fatalf("db0_distrib_%s_sizes = %q in %v", typ, v, got)
		}
	}
	if len(got) != 11 {
		t.Fatalf("INFO keysizes rows %v", got)
	}
	// The bin follows the key's memory.
	before := got["db0_distrib_lists_sizes"]
	c.do("RPUSH", "l", strings.Repeat("x", 100000))
	if after := rows()["db0_distrib_lists_sizes"]; after == before || !strings.HasPrefix(after, "64K=") {
		t.Fatalf("lists sizes after a 100000-byte push: %q, before %q", after, before)
	}
	c.do("DEL", "l")
	if _, ok := rows()["db0_distrib_lists_sizes"]; ok {
		t.Fatal("lists sizes row after the only list was deleted")
	}
	c.str("CONFIG", "SET", "key-memory-histograms", "no")
	if got := rows(); len(got) != 5 {
		t.Fatalf("rows with key-memory-histograms off: %v", got)
	}
}
