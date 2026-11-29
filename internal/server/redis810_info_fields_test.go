package server

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// INFO's Redis 8.10 fields: active_clients, the active expire cycle's part
// of expired_keys and expired_subkeys, and the slow log's counters, in
// INFO stats and in the command's cmdstat line. The statistics are shared
// by the package's tests, so only growth is checked.
func TestInfoRedis810Fields(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	field := func(section, name string) string {
		t.Helper()
		for _, line := range strings.Split(c.str("INFO", section), "\r\n") {
			if v, ok := strings.CutPrefix(line, name+":"); ok {
				return v
			}
		}
		t.Fatalf("INFO %s has no %s", section, name)
		return ""
	}
	num := func(section, name string) int64 {
		t.Helper()
		n, _ := strconv.ParseInt(field(section, name), 10, 64)
		return n
	}
	if n := num("clients", "active_clients"); n < 1 {
		t.Fatalf("active_clients = %d", n)
	}
	c.do("SET", "k", "v", "PX", "30")
	c.do("HSET", "h", "f", "1", "g", "2")
	c.do("HPEXPIRE", "h", "30", "FIELDS", "1", "f")
	eventually(t, 5*time.Second, "the active cycle to expire k and h's f", func() bool {
		return num("stats", "expired_keys_active") >= 1 && num("stats", "expired_subkeys_active") >= 1
	})
	before := num("stats", "slowlog_commands_count")
	c.do("CONFIG", "SET", "slowlog-log-slower-than", "0")
	c.do("ECHO", "x")
	c.do("CONFIG", "SET", "slowlog-log-slower-than", "10000")
	if n := num("stats", "slowlog_commands_count"); n < before+2 {
		t.Fatalf("slowlog_commands_count went from %d to %d", before, n)
	}
	if line := field("commandstats", "cmdstat_echo"); !strings.Contains(line, ",slowlog_count=") || !strings.Contains(line, ",slowlog_time_ms_sum=") {
		t.Fatalf("cmdstat_echo = %s", line)
	}
}
