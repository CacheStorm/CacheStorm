package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/config"
)

// The expiry commands of hash fields and set members read their arguments
// alike: each case is run for both, with the replies of Redis 8.12.0. F is
// the word of the block and f its name in the errors.
func TestExpiryArguments(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	for _, kind := range []struct{ key, prefix, word, param string }{
		{"h", "H", "FIELDS", "Fields"},
		{"s", "S", "MEMBERS", "Members"},
	} {
		for _, tc := range []struct{ args, want string }{
			{"EXPIRE k 100 F 1 a", "[1]"},
			{"EXPIRE k 50 F 1 a gt", "[0]"},
			{"EXPIRE k 200 f 1 a GT GT", "[1]"},
			{"EXPIRE k 100 F 3 a NX XX", "[1 -2 -2]"},
			{"EXPIRE k 100 F 1 a NX", "[0]"},
			{"EXPIRE k 100 NX XX F 1 a", "ERR:ERR Multiple condition flags specified"},
			{"EXPIRE k 100 NX F 1 a XX", "ERR:ERR Multiple condition flags specified"},
			{"EXPIRE k 100 NX XX F 1 a b", "ERR:ERR unknown argument: b"},
			{"EXPIRE k 100 NX XX NX", "ERR:ERR missing F argument"},
			{"EXPIRE k 100 NX NX F", "ERR:ERR F requires at least numf and one f1 argument"},
			{"EXPIRE k 100 F 0 a", "ERR:ERR Parameter `numP` should be greater than 0"},
			{"EXPIRE k 100 F 2147483648 a", "ERR:ERR Parameter `numP` should be greater than 0"},
			{"EXPIRE k 100 F 2 a", "ERR:ERR wrong number of arguments"},
			{"EXPIRE k 100 F 1 a F 1 b", "ERR:ERR F keyword specified multiple times"},
			{"EXPIRE k +5 F 1 a", "ERR:ERR value is not an integer or out of range"},
			{"EXPIRE k -1 F 0 a", "ERR:ERR invalid expire time, must be >= 0"},
			{"PEXPIREAT k 70368744177663 F 1 b", "[1]"},
			{"PEXPIREAT k 70368744177664 F 1 b", "ERR:ERR invalid expire time in 'xpexpireat' command"},
			{"PEXPIRE k 70368744177663 F 1 b", "ERR:ERR invalid expire time in 'xpexpire' command"},
			{"EXPIRE k 0 LT F 3 b b zz", "[2 -2 -2]"},
			{"EXPIRE none 100 F 2 a b", "[-2 -2]"},
			{"EXPIRE str x FOO 1 a", "ERR:WRONGTYPE Operation against a key holding the wrong kind of value"},
			{"TTL k F 1 a b", "ERR:ERR The `numf` parameter must match the number of arguments"},
			{"TTL k F x a", "ERR:ERR Number of f must be a positive integer"},
			{"PERSIST k FOO 1 a", "ERR:ERR Mandatory argument F is missing or not at the right position"},
			{"PERSIST k F 3 a a zz", "[1 -1 -2]"},
			{"PEXPIREAT k 4000000000001 F 1 a", "[1]"},
			{"EXPIRETIME k F 2 a c", "[4000000001 -1]"},
		} {
			c.do("DEL", "none")
			c.do("SET", "str", "x")
			c.do("HSETNX", "h", "a", "1")
			c.do("HSETNX", "h", "b", "1")
			c.do("HSETNX", "h", "c", "1")
			c.do("SADD", "s", "a", "b", "c")
			args := strings.Fields(kind.prefix + tc.args)
			for i, a := range args {
				switch a {
				case "k":
					args[i] = kind.key
				case "F":
					args[i] = kind.word
				case "f":
					args[i] = strings.ToLower(kind.word)
				}
			}
			lower := strings.ToLower(kind.word)
			want := strings.NewReplacer("numf", "num"+lower, "numP", "num"+kind.param, "one f1", "one "+strings.TrimSuffix(lower, "s"),
				"of f ", "of "+lower+" ", " F ", " "+kind.word+" ", "'x", "'"+strings.ToLower(kind.prefix)).Replace(tc.want)
			if got := c.str(args...); got != want {
				t.Errorf("%v = %q, want %q", args, got, want)
			}
		}
	}
}

// An expiry option moves a hash to the encoding that keeps expiries, also
// when no field keeps one, and a small set gets it from SADDEX at once, in
// the order of the expiries (Redis 8.12.0).
func TestExpiryEncodings(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	for _, tc := range []struct{ args, encoding string }{
		{"HGETEX k FIELDS 1 a", "listpack"},
		{"HGETEX k PERSIST FIELDS 1 a", "listpackex"},
		{"HGETEX k EX 0 FIELDS 1 a", "listpackex"},
		{"HSETEX k KEEPTTL FIELDS 1 a 1", "listpack"},
		{"HSETEX k EX 0 FIELDS 1 a 1", "listpackex"},
		{"HSETEX k FNX EX 0 FIELDS 1 a 1", "listpack"},
	} {
		c.do("DEL", "k")
		c.do("HSET", "k", "a", "1", "b", "2")
		c.do(strings.Fields(tc.args)...)
		if got := c.str("OBJECT", "ENCODING", "k"); got != tc.encoding {
			t.Errorf("%s: encoding %q, want %q", tc.args, got, tc.encoding)
		}
	}
	c.do("SADDEX", "new", "PXAT", "4000000000000", "MEMBERS", "2", "a", "b")
	if got := c.str("OBJECT", "ENCODING", "new") + c.str("SMEMBERS", "new"); got != "listpackex[b a]" {
		t.Errorf("a set made by SADDEX: %s", got)
	}
}

// A write that changes nothing leaves nothing to save, alone or in a
// transaction.
func TestUnchangedWritesAreNotCounted(t *testing.T) {
	c := dialRepl(t, startReplServerCfg(t, replTestConfig(t, func(*config.Config) {})))
	c.do("SADD", "s", "a")
	c.do("HSET", "h", "a", "1")
	changes := func(f func()) int64 {
		before := command.Dirty()
		f()
		return command.Dirty() - before
	}
	for _, args := range []string{
		"SADDEX s MNX MEMBERS 1 a", "SADDEX none MXX MEMBERS 1 a", "SADD s a", "SPERSIST s MEMBERS 1 a",
		"HEXPIRE h 10 XX FIELDS 1 a", "HGETEX h FIELDS 1 a", "HSETEX h FNX FIELDS 1 a 2", "HDEL h zz",
	} {
		if n := changes(func() { c.do(strings.Fields(args)...) }); n != 0 {
			t.Errorf("%s counted %d changes", args, n)
		}
		if n := changes(func() { c.do("MULTI"); c.do(strings.Fields(args)...); c.do("EXEC") }); n != 0 {
			t.Errorf("%s in a transaction counted %d changes", args, n)
		}
	}
	if n := changes(func() { c.do("SEXPIRE", "s", "10", "MEMBERS", "1", "a") }); n != 1 {
		t.Error(fmt.Sprint("SEXPIRE counted ", n, " changes"))
	}
}
