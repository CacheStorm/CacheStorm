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

// Redis 8.12's INFO Streams: empty while stream-stats is off (and left out
// of the default INFO), then the histograms of groups per stream and of
// pending entries and consumers per group. Redis 8.12.0's replies.
func TestInfoStreams(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	if got := c.str("INFO", "streams"); got != "# Streams\r\n" {
		t.Fatalf("INFO streams with stream-stats off = %q", got)
	}
	if strings.Contains(c.str("INFO"), "# Streams") {
		t.Fatal("the default INFO has a Streams section")
	}
	c.do("CONFIG", "SET", "stream-stats", "yes")
	c.do("XADD", "s2", "*", "a", "1")
	for i := 0; i < 5; i++ {
		c.do("XADD", "s1", "*", "a", strconv.Itoa(i))
	}
	for _, g := range []string{"g", "g2", "g3"} {
		c.do("XGROUP", "CREATE", "s1", g, "0")
	}
	c.do("XREADGROUP", "GROUP", "g", "c", "COUNT", "3", "STREAMS", "s1", ">")
	c.do("XREADGROUP", "GROUP", "g", "c2", "COUNT", "2", "STREAMS", "s1", ">")
	c.do("XGROUP", "CREATECONSUMER", "s1", "g2", "x")
	want := "# Streams\r\ndb0_stream_distrib_streams_cgroups:0=1,2=1\r\ndb0_stream_distrib_cgroups_pel:0=2,4=1\r\ndb0_stream_distrib_cgroups_consumers:0=1,1=1,2=1\r\n"
	if got := c.str("INFO", "streams"); got != want {
		t.Fatalf("INFO streams = %q, want %q", got, want)
	}
	c.do("CONFIG", "SET", "stream-stats", "no")
}

// Redis 8.12's INFO keysizes counts streams by their entries, an empty
// stream in bin 0. Redis 8.12.0's reply.
func TestInfoKeysizesStreams(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	for _, cmd := range [][]string{
		{"XADD", "s1", "*", "a", "1"}, {"XADD", "s1", "*", "a", "2"}, {"XADD", "s3", "MAXLEN", "0", "*", "a", "1"},
		{"XGROUP", "CREATE", "s5", "g", "$", "MKSTREAM"}, {"XADD", "s7", "*", "b", "1"}, {"XADD", "s7", "*", "b", "2"},
		{"XADD", "s7", "*", "b", "3"}, {"XADD", "s7", "*", "b", "4"}, {"XTRIM", "s1", "MAXLEN", "1"},
	} {
		c.do(cmd...)
	}
	var got []string
	for _, line := range strings.Split(c.str("INFO", "keysizes"), "\r\n") {
		if strings.HasPrefix(line, "db0_") {
			got = append(got, line)
		}
	}
	if want := "db0_distrib_streams_items:0=2,1=1,4=1"; strings.Join(got, " ") != want {
		t.Fatalf("INFO keysizes = %q, want %q", got, want)
	}
}
