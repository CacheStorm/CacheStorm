package server

import "testing"

// Redis 8.8's AGGREGATE COUNT for ZUNION, ZINTER and their STORE forms, and
// the order Redis combines the inputs in: from the smallest to the largest,
// where only the first input's NaN product (0 * inf) becomes 0. The
// expected replies are Redis 8.10.3's.
func TestZSetAggregateCountMatchesRedis(t *testing.T) {
	s := startReplServerCfg(t, replTestConfig(t, nil))
	c := dialRepl(t, s)
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	c.do("ZADD", "za", "0", "b", "1.5", "a", "inf", "z")
	c.do("ZADD", "zb", "-1", "c", "inf", "b", "3", "a")
	c.do("SADD", "sx", "a", "b", "q")

	expect("[c 1 q 1 z 1 a 3 b 3]", "ZUNION", "3", "za", "zb", "sx", "AGGREGATE", "COUNT", "WITHSCORES")
	expect("[q 0.5 z 1 c 2 a 3.5 b 3.5]", "ZUNION", "3", "za", "zb", "sx", "WEIGHTS", "1", "2", "0.5", "AGGREGATE", "count", "WITHSCORES")
	expect("2", "ZINTERSTORE", "dst", "3", "za", "zb", "sx", "WEIGHTS", "2", "3", "4", "AGGREGATE", "COUNT")
	expect("[a 9 b 9]", "ZRANGE", "dst", "0", "-1", "WITHSCORES")
	expect("ERR:ERR syntax error", "ZUNION", "2", "za", "zb", "AGGREGATE", "AVG")
	expect("ERR:ERR syntax error", "ZDIFF", "2", "za", "zb", "AGGREGATE", "COUNT")

	// za and zb have the same size, so za comes first and its 0 * -inf
	// becomes 0 before zb's score is combined.
	expect("[a -inf b 0]", "ZINTER", "2", "za", "zb", "WEIGHTS", "-inf", "1", "AGGREGATE", "MIN", "WITHSCORES")
	expect("[a 3 b inf]", "ZINTER", "2", "za", "zb", "WEIGHTS", "-inf", "1", "AGGREGATE", "MAX", "WITHSCORES")
	expect("[a -inf b inf]", "ZINTER", "2", "za", "zb", "WEIGHTS", "-inf", "1", "WITHSCORES")

	// With za the larger input, zb comes first: za's NaN product is then
	// compared, and MIN never picks a NaN.
	c.do("ZADD", "za", "7", "extra")
	expect("[a -inf b inf]", "ZINTER", "2", "za", "zb", "WEIGHTS", "-inf", "1", "AGGREGATE", "MIN", "WITHSCORES")
	expect("[a -inf b inf]", "ZINTER", "2", "zb", "za", "WEIGHTS", "1", "-inf", "AGGREGATE", "MIN", "WITHSCORES")
}
