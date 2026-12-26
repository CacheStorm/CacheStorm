package server

import (
	"strings"
	"testing"
	"time"
)

// ACL DELUSER closes the clients authenticated as the user, and a change of
// a user's channels closes the clients holding a subscription made as that
// user that the new channels refuse, as Redis does. As in Redis 8.12, a
// subscription answers to the user that made it, also after the client
// authenticated as someone else (#15468). Checked against Redis 8.12.0.
func TestACLKillsClients(t *testing.T) {
	s := startReplServer(t, nil)
	admin := dialRepl(t, s)
	setup := func() {
		t.Helper()
		admin.do("ACL", "DELUSER", "a", "b")
		admin.do("ACL", "SETUSER", "a", "on", ">pa", "&ch*", "&news", "+@all", "~*")
		admin.do("ACL", "SETUSER", "b", "on", ">pb", "&ch*", "+@all", "~*")
	}
	// alive publishes to the channels the subscriber may hold and reports
	// whether it is still there to get one.
	alive := func(c *replClient) bool {
		t.Helper()
		for _, ch := range []string{"chx", "chy", "news"} {
			admin.do("PUBLISH", ch, "m")
		}
		_, ok := c.next(2 * time.Second)
		return ok
	}
	client := func(proto3 bool, cmds ...[]string) *replClient {
		t.Helper()
		c := dialRepl(t, s)
		if proto3 {
			hello3(t, c)
		}
		c.do("AUTH", "a", "pa")
		for _, cmd := range cmds {
			c.do(cmd...)
		}
		return c
	}
	sub := []string{"SUBSCRIBE", "chx"}
	reauth := []string{"AUTH", "b", "pb"}
	for _, tc := range []struct {
		name   string
		proto3 bool
		cmds   [][]string
		change []string
		alive  bool
	}{
		{"subscriber of a deleted user", false, [][]string{sub}, []string{"DELUSER", "a"}, false},
		{"another user deleted", false, [][]string{sub}, []string{"DELUSER", "b"}, true},
		{"channels reset", false, [][]string{sub}, []string{"SETUSER", "a", "resetchannels"}, false},
		{"channel still allowed", false, [][]string{sub}, []string{"SETUSER", "a", "resetchannels", "&ch?"}, true},
		{"channels added", false, [][]string{sub}, []string{"SETUSER", "a", "&other"}, true},
		{"pattern no longer listed", false, [][]string{{"PSUBSCRIBE", "ch*"}}, []string{"SETUSER", "a", "resetchannels", "&ch?"}, false},
		{"allowed by a selector", false, [][]string{sub}, []string{"SETUSER", "a", "resetchannels", "(&chx)"}, true},
		{"re-authenticated, maker loses it", true, [][]string{sub, reauth}, []string{"SETUSER", "a", "resetchannels"}, false},
		{"re-authenticated, new user loses it", true, [][]string{sub, reauth}, []string{"SETUSER", "b", "resetchannels"}, true},
		{"re-authenticated, maker deleted", true, [][]string{sub, reauth}, []string{"DELUSER", "a"}, false},
		{"re-authenticated, current user deleted", true, [][]string{sub, reauth}, []string{"DELUSER", "b"}, false},
	} {
		setup()
		c := client(tc.proto3, tc.cmds...)
		admin.do(append([]string{"ACL"}, tc.change...)...)
		if got := alive(c); got != tc.alive {
			t.Errorf("%s: alive = %v, want %v", tc.name, got, tc.alive)
		}
	}

	// A plain client of a deleted user is closed, after its own reply when
	// it deletes itself.
	setup()
	c := client(false)
	if got := c.str("ACL", "DELUSER", "a"); got != "1" {
		t.Fatalf("ACL DELUSER a = %s", got)
	}
	_, _ = c.conn.Write(encodeArgs("PING"))
	if v, ok := c.next(2 * time.Second); ok {
		t.Fatalf("the client of a deleted user still answers: %s", str(v))
	}
	setup()
	c = client(false)
	admin.do("ACL", "DELUSER", "b")
	if got := c.str("PING"); got != "PONG" {
		t.Fatalf("PING after another user was deleted = %s", got)
	}
}

// Deleting the user whose name is empty closed every client.
func TestDeletingTheUserWithoutANameKeepsClients(t *testing.T) {
	s := startReplServer(t, nil)
	admin, other := dialRepl(t, s), dialRepl(t, s)
	other.do("PING")
	admin.do("ACL", "SETUSER", "", "on", "nopass", "+@all", "~*")
	nameless := dialRepl(t, s)
	nameless.do("AUTH", "", "x")
	if got := str(nameless.do("SET", "k", "v")); got != "OK" {
		t.Fatalf("SET as the user without a name: %v", got)
	}
	if got := admin.do("ACL", "DELUSER", ""); got.Int != 1 {
		t.Fatalf("ACL DELUSER = %v", got)
	}
	if got := str(other.do("PING")); got != "PONG" {
		t.Fatalf("another client got %v", got)
	}
	if got := str(nameless.do("GET", "k")); !strings.Contains(got, "NOPERM") {
		t.Fatalf("GET as the deleted user: %v", got)
	}
}

// Checked against Redis 8.12.0.
func TestACLRulesOverTheWire(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	defer c.do("ACL", "DELUSER", "w")
	is := func(want string, cmd ...string) {
		t.Helper()
		if got := str(c.do(cmd...)); !strings.Contains(got, want) {
			t.Errorf("%q = %v, want %s", cmd, got, want)
		}
	}
	is("does not exist", "ACL", "SETUSER", "w", "on", "<p")
	is("not found", "ACL", "DRYRUN", "w", "GET", "a")
	is("OK", "ACL", "SETUSER", "w", "on", "nopass", "+select|0", "+get|a", "~*")
	is("OK", "ACL", "DRYRUN", "w", "SELECT", "0")
	is("no permissions to run the 'select' command", "ACL", "DRYRUN", "w", "SELECT", "1")
	is("OK", "ACL", "DRYRUN", "w", "AUTH", "x")
	is("OK", "AUTH", "w", "x")
	is("<null>", "GET", "a")
	is("NOPERM", "GET", "b")
	is("OK", "SELECT", "0")
	is("NOPERM", "SELECT", "1")
	is("OK", "AUTH", "default", "")
}
