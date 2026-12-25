package command

import (
	"strings"
	"testing"
)

// Redis 8.12's replies to TS.READ on samples at 10, 20, 30 (NaN) and 41: the
// arguments after the key, and the times read or the error.
func TestTSReadArgumentsAsRedis(t *testing.T) {
	const (
		arity = "-ERR wrong number of arguments for 'ts.read' command"
		stamp = "-TSDB: invalid timestamp"
		ms    = "-TSDB: BLOCK milliseconds must be a non-negative integer"
		least = "-TSDB: BLOCK min_count must be a positive integer"
		most  = "-TSDB: MAX_COUNT must be a positive integer"
		order = "-TSDB: BLOCK min_count must be <= MAX_COUNT"
		wrong = "-WRONGTYPE Operation against a key holding the wrong kind of value"
	)
	h := newTSHarness(t)
	RegisterStringCommands(h.router)
	h.do("SET", "s", "x")
	h.do("TS.CREATE", "e")
	for _, s := range [][2]string{{"10", "1"}, {"20", "2"}, {"30", "nan"}, {"41", "4"}} {
		h.do("TS.ADD", "k", s[0], s[1])
	}
	for _, c := range [][2]string{
		{"k -", "10 20 30 41"}, {"k +", "41"}, {"k $", ""}, {"k 0", "10 20 30 41"}, {"k 11", "20 30 41"}, {"k 42", ""},
		{"k 9223372036854775807", ""}, {"k 9223372036854775808", stamp}, {"k *", stamp}, {"k -1", stamp}, {"k +1", stamp}, {"k 010", stamp},
		{"e -", ""}, {"e +", ""}, {"none $", ""}, {"none x", stamp}, {"s x", stamp}, {"s -", wrong}, {"k", arity},
		{"k - MAX_COUNT 1", "10"}, {"k 15 max_count 2", "20 30"}, {"k - MAX_COUNT", arity}, {"k - MAX_COUNT 01", most},
		{"k x MAX_COUNT 0", most}, {"k - MAX_COUNT 9223372036854775808", most}, {"k - MAX_COUNT 2 MAX_COUNT 1", arity},
		{"k - MAX_COUNT x X", arity}, {"k - COUNT 1", arity},
		{"k - BLOCK 1 1", "10 20 30 41"}, {"k 15 BLOCK 1 9", "20 30 41"}, {"k $ BLOCK 1 1", ""}, {"none - BLOCK 1 1", ""},
		{"k - BLOCK 1", arity}, {"k - BLOCK MAX_COUNT 1", arity}, {"k - BLOCK 1 MAX_COUNT 2", arity}, {"k - MAX_COUNT BLOCK 1 1", arity},
		{"k - BLOCK 1 1 BLOCK 1 1", arity}, {"k - BLOCK x 0", ms}, {"k - BLOCK 1 x", ms}, {"k - BLOCK -1 1", ms}, {"k - BLOCK 1.5 1", ms},
		{"k - BLOCK 1 -1 MAX_COUNT 0", least}, {"k x BLOCK 1 2 MAX_COUNT 1", order}, {"k - MAX_COUNT 2 BLOCK 1 2", "10 20"},
		{"k - BLOCK 9223372036854775807 1", "10 20 30 41"}, {"k $ BLOCK 9223372036854775807 1", "-ERR timeout is out of range"},
		{"none - BLOCK 9223372036854775807 1", "-ERR timeout is out of range"}, {"s - BLOCK 9223372036854775807 1", wrong},
	} {
		reply := h.do(append([]string{"TS.READ"}, strings.Fields(c[0])...)...)
		got := strings.TrimSuffix(reply, "\r\n")
		if reply[0] == '*' {
			var times []string
			for _, line := range strings.Split(reply, "\r\n") {
				if strings.HasPrefix(line, ":") {
					times = append(times, line[1:])
				}
			}
			got = strings.Join(times, " ")
		}
		if got != c[1] {
			t.Errorf("TS.READ %s: %q, Redis %q", c[0], got, c[1])
		}
	}
}

// Redis 8.12 forgets the sample at 55 here, and shows an older sample than
// the newest where a compaction was written before one it already had.
func TestTSKeepsWhatRedisLoses(t *testing.T) {
	h := newTSHarness(t)
	h.do("TS.ADD", "b", "55", "1")
	h.expect("+OK\r\n", "TS.ALTER", "b", "CHUNK_SIZE", "128")
	h.expect(":16\r\n", "TS.ADD", "b", "16", "2")
	h.expect(":57\r\n", "TS.ADD", "b", "57", "3")
	h.expect("*3\r\n*2\r\n:16\r\n+2\r\n*2\r\n:55\r\n+1\r\n*2\r\n:57\r\n+3\r\n", "TS.RANGE", "b", "-", "+")
	h.expect("*2\r\n:57\r\n+3\r\n", "TS.GET", "b")
}
