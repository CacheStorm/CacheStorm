package server

import (
	"strconv"
	"sync"
	"testing"
)

// The expected replies are those of Redis 8.12.
func TestSortedSetStretchesAndCombinations(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	c.str("ZADD", "z", "1", "a", "2", "b", "3", "c", "4", "d")
	c.str("ZADD", "x", "0", "b", "1.5", "a", "inf", "z")
	c.str("ZADD", "y", "-1", "c", "inf", "b", "3", "a", "0.7", "q")
	c.str("SADD", "s", "a", "b")
	c.str("SET", "str", "v")
	const noLimit = "ERR:ERR syntax error, LIMIT is only supported in combination with either BYSCORE or BYLEX"
	const wrongType = "ERR:WRONGTYPE Operation against a key holding the wrong kind of value"
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"[c b]", []string{"ZRANGE", "z", "1", "2", "REV"}},
		{"[c b]", []string{"ZRANGE", "z", "4", "(1", "BYSCORE", "REV", "LIMIT", "1", "2"}},
		{"[]", []string{"ZRANGE", "z", "1", "4", "BYSCORE", "LIMIT", "-1", "2"}},
		{noLimit, []string{"ZRANGE", "z", "0", "-1", "LIMIT", "0", "2"}},
		{"[a b c d]", []string{"ZRANGE", "z", "0", "-1", "LIMIT", "2", "-1"}},
		{"ERR:ERR syntax error", []string{"ZRANGE", "z", "0", "-1", "BYSCORE", "BYLEX"}},
		{"ERR:ERR syntax error", []string{"ZREVRANGE", "z", "0", "-1", "REV"}},
		{"ERR:ERR syntax error", []string{"ZRANGESTORE", "d", "z", "0", "-1", "WITHSCORES"}},
		{"2", []string{"ZRANGESTORE", "z2", "z", "[b", "[c", "BYLEX"}},
		{"2", []string{"ZREMRANGEBYRANK", "z2", "-9", "9"}},

		// 0 times infinity is 0 for every input of ZUNION, for the first of
		// ZINTER only.
		{"[c -1e+300 b 0 q 7e+299 a 3e+300 z inf]", []string{"ZUNION", "2", "x", "y", "WEIGHTS", "inf", "1e300", "AGGREGATE", "MIN", "WITHSCORES"}},
		{"[a -inf b inf]", []string{"ZINTER", "2", "y", "x", "WEIGHTS", "1", "-inf", "AGGREGATE", "SUM", "WITHSCORES"}},
		{"2", []string{"ZINTERCARD", "3", "x", "y", "s"}},
		{"1", []string{"ZINTERCARD", "2", "x", "y", "LIMIT", "1"}},
		{"[c q]", []string{"ZDIFF", "2", "y", "x"}},
		{"[]", []string{"ZDIFF", "2", "y", "y"}},
		{wrongType, []string{"ZUNION", "2", "x", "str", "FOO"}},
		{"ERR:ERR at least 1 input key is needed for 'zinterstore' command", []string{"ZINTERSTORE", "d", "0", "x"}},
		{"3", []string{"ZUNIONSTORE", "str", "1", "x"}},
		{"0", []string{"ZDIFFSTORE", "str", "2", "x", "x"}},
		{"0", []string{"EXISTS", "str"}},

		{"ERR:ERR numkeys should be greater than 0", []string{"BZMPOP", "x", "0", "z", "MIN"}},
		{"ERR:ERR syntax error", []string{"BZMPOP", "x", "1", "z", "MID"}},
		{"ERR:ERR timeout is not a float or out of range", []string{"BZMPOP", "x", "1", "z", "MIN"}},
	} {
		if got := c.str(tc.args...); got != tc.want {
			t.Errorf("%q = %s, want %s", tc.args, got, tc.want)
		}
	}
}

// A command that reads two sets locks them in the order of their keys, so
// that others that name them the other way round, and writers, do not stop
// each other; and it sees a member that ZMOVE and SMOVE take back and forth
// exactly once.
func TestCombiningSetsWhileMembersMove(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	for _, k := range []string{"a", "b"} {
		c.str("ZADD", k, "1", k, "9", k+"9")
		c.str("SADD", "s"+k, k, k+"9")
	}
	c.str("ZADD", "a", "5", "m")
	c.str("SADD", "sa", "m")
	const rounds = 300
	var wg sync.WaitGroup
	for _, args := range [][]string{
		{"ZUNIONSTORE", "d1", "2", "a", "b"},
		{"ZUNIONSTORE", "d2", "3", "b", "a", "b"},
		{"ZUNIONSTORE", "d3", "2", "sb", "sa"},
	} {
		conn := dialRepl(t, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				if got := conn.str(args...); got != "5" {
					t.Errorf("%v = %s, want 5", args, got)
					return
				}
			}
		}()
	}
	mover := dialRepl(t, s)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range rounds {
			from, to := "a", "b"
			if i%2 == 1 {
				from, to = to, from
			}
			mover.str("ZMOVEMEMBER", from, to, "MEMBERS", "1", "m")
			mover.str("SMOVE", "s"+from, "s"+to, "m")
			mover.str("ZADD", from, strconv.Itoa(i), from)
		}
	}()
	wg.Wait()
}
