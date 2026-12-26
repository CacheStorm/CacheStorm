package server

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// A command the ACL refuses inside MULTI fails the transaction, and EXEC
// checks the queued commands against the rules of that moment. Checked
// against Redis 8.12.0.
func TestACLInTransactions(t *testing.T) {
	s := startReplServer(t, nil)
	admin := dialRepl(t, s)
	defer admin.do("ACL", "DELUSER", "tx")
	const aborted = "ERR:EXECABORT Transaction discarded because of previous errors."
	login := func(rules ...string) *replClient {
		t.Helper()
		admin.do("FLUSHALL")
		admin.do("ACL", "LOG", "RESET")
		if got := str(admin.do(append([]string{"ACL", "SETUSER", "tx", "reset", "on", ">p"}, rules...)...)); got != "OK" {
			t.Fatalf("ACL SETUSER %q = %s", rules, got)
		}
		c := dialRepl(t, s)
		c.do("AUTH", "tx", "p")
		c.do("MULTI")
		return c
	}
	logged := func(want ...string) {
		t.Helper()
		entries := admin.do("ACL", "LOG").Array
		if len(entries) != 1 {
			t.Fatalf("ACL LOG has %d entries, want 1", len(entries))
		}
		fields := map[string]string{}
		for i := 0; i+1 < len(entries[0].Array); i += 2 {
			fields[str(entries[0].Array[i])] = str(entries[0].Array[i+1])
		}
		for i, name := range []string{"reason", "context", "object"} {
			if fields[name] != want[i] {
				t.Errorf("ACL LOG %s = %s, want %s", name, fields[name], want[i])
			}
		}
	}

	for _, tc := range []struct {
		refused []string
		log     []string
	}{
		{[]string{"GET", "a"}, []string{"command", "multi", "get"}},
		{[]string{"SET", "z", "1"}, []string{"key", "multi", "z"}},
		{[]string{"PUBLISH", "z", "1"}, []string{"channel", "multi", "z"}},
	} {
		c := login("~a*", "&a*", "+@all", "-get")
		if got := str(c.do(tc.refused...)); !strings.HasPrefix(got, "ERR:NOPERM") {
			t.Fatalf("%q = %s", tc.refused, got)
		}
		logged(tc.log...)
		c.do("SET", "a", "1")
		if got := str(c.do("EXEC")); got != aborted {
			t.Errorf("EXEC after %q = %s", tc.refused, got)
		}
		if got := admin.do("EXISTS", "a").Int; got != 0 {
			t.Errorf("the transaction with %q ran", tc.refused)
		}
	}

	c := login("~*", "+@all", "-exec")
	c.do("SET", "a", "1")
	if got := str(c.do("EXEC")); !strings.HasPrefix(got, "ERR:EXECABORT Transaction discarded because of: NOPERM") {
		t.Errorf("refused EXEC = %s", got)
	}
	if got := str(c.do("DISCARD")); got != "ERR:ERR DISCARD without MULTI" {
		t.Errorf("DISCARD after a refused EXEC = %s", got)
	}

	for _, tc := range []struct {
		change  []string
		allowed []string
		log     []string
	}{
		{[]string{"resetkeys", "~a*"}, []string{"SET", "a", "1"}, []string{"key", "multi", "b"}},
		{[]string{"-set"}, []string{"INCR", "a"}, []string{"command", "multi", "set"}},
	} {
		c := login("~*", "+@all")
		c.do(tc.allowed...)
		c.do("SET", "b", "2")
		admin.do(append([]string{"ACL", "SETUSER", "tx"}, tc.change...)...)
		got := c.do("EXEC").Array
		if len(got) != 2 || got[0].Type == resp.TypeError || !strings.HasPrefix(str(got[1]), "ERR:NOPERM ACLs rules changed") {
			t.Errorf("EXEC after %q = %v", tc.change, got)
		}
		logged(tc.log...)
		if a, b := admin.do("EXISTS", "a").Int, admin.do("EXISTS", "b").Int; a != 1 || b != 0 {
			t.Errorf("after %q: a exists %d, b exists %d; want 1 and 0", tc.change, a, b)
		}
	}
}
