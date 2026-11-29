package server

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// Redis 8.6 parses HSETEX and HGETEX options and the FIELDS block in any
// order. The expected replies are Redis 8.10.3's.
func TestHashFieldExpireArgsAnyOrder(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect("1", "HSETEX", "h", "FIELDS", "1", "a", "1", "EX", "100")
	expect("[100]", "HTTL", "h", "FIELDS", "1", "a")
	expect("ERR:ERR FIELDS keyword specified multiple times", "HSETEX", "h", "FIELDS", "1", "a", "1", "FIELDS", "1", "b", "2")
	expect("ERR:ERR wrong number of arguments", "HSETEX", "h", "EX", "100", "FIELDS", "2", "a", "1")
	expect("ERR:ERR unknown argument: b", "HSETEX", "h", "FIELDS", "1", "a", "1", "b", "2")
	expect("ERR:ERR Only one of EX, PX, EXAT, PXAT or KEEPTTL arguments can be specified", "HSETEX", "h", "FNX", "KEEPTTL", "EX", "10")
	expect("ERR:ERR Only one of FXX or FNX arguments can be specified", "HSETEX", "h", "KEEPTTL", "FNX", "FXX", "FIELDS", "1", "a", "1")
	expect("ERR:ERR Only one of EX, PX, EXAT, PXAT or KEEPTTL arguments can be specified", "HSETEX", "h", "FIELDS", "1", "a", "1", "KEEPTTL", "PX", "5")
	expect("ERR:ERR invalid number of fields", "HSETEX", "h", "FIELDS", "x", "a", "1")

	expect("[1]", "HGETEX", "h", "FIELDS", "1", "a", "PERSIST")
	expect("[-1]", "HTTL", "h", "FIELDS", "1", "a")
	expect("ERR:ERR Only one of EX, PX, EXAT, PXAT or PERSIST arguments can be specified", "HGETEX", "h", "FIELDS", "1", "a", "EX", "100", "PERSIST")
	expect("ERR:ERR missing expire time", "HGETEX", "h", "FIELDS", "1", "a", "EX")
	expect("ERR:ERR unknown argument: FXX", "HGETEX", "h", "FIELDS", "1", "a", "FXX")
	expect("ERR:ERR wrong number of arguments for 'hgetex' command", "HGETEX", "h", "PERSIST")
}

// The listpack keeps fields given an expiry ahead of the others, soonest
// first; HSETEX sets its fields in argument order, and a field given the
// expiry it has, or one that keeps the order, stays where it is (Redis
// 8.12; 8.10 moved it ahead of the fields expiring at the same time).
// Redis 8.12.0's order.
func TestHashFieldExpiryListpackOrder(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	at := "4000000000000"
	c.do("HSET", "h", "f1", "a", "f2", "b", "f3", "c")
	expect("1", "HSETEX", "h", "PXAT", at, "FIELDS", "2", "f3", "x", "f1", "y")
	expect("[f3 x f1 y f2 b]", "HGETALL", "h")
	expect("[1]", "HPEXPIREAT", "h", at, "FIELDS", "1", "f3")
	expect("[f3 x f1 y f2 b]", "HGETALL", "h")
	expect("[1 1 1]", "HPEXPIREAT", "h", at, "FIELDS", "3", "f1", "f2", "f3")
	expect("[f3 x f1 y f2 b]", "HGETALL", "h")
	expect("[1]", "HPEXPIREAT", "h", at, "FIELDS", "1", "f2")
	expect("[f3 x f1 y f2 b]", "HGETALL", "h")
}

// EXISTS that expires a key counts it in expired_keys, as a GET or the
// active cycle does.
func TestExistsCountsExpiredKeys(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	c.str("DEBUG", "SET-ACTIVE-EXPIRE", "0")
	expired := func() int {
		for _, line := range strings.Split(c.str("INFO", "stats"), "\r\n") {
			if v, ok := strings.CutPrefix(line, "expired_keys:"); ok {
				n, _ := strconv.Atoi(v)
				return n
			}
		}
		t.Fatal("no expired_keys in INFO stats")
		return 0
	}
	c.str("SET", "k", "v", "PX", "1")
	time.Sleep(5 * time.Millisecond)
	before := expired()
	if got := c.str("EXISTS", "k"); got != "0" {
		t.Fatalf("EXISTS k = %s", got)
	}
	if got := expired() - before; got != 1 {
		t.Fatalf("expired_keys grew by %d", got)
	}
}
