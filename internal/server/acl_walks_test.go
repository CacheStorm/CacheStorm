package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// flatReply writes a reply out with everything nested in it.
func flatReply(v *resp.Value) string {
	if v == nil {
		return ""
	}
	if len(v.Array) == 0 {
		return str(v)
	}
	parts := make([]string, len(v.Array))
	for i, e := range v.Array {
		parts[i] = flatReply(e)
	}
	return strings.Join(parts, " ")
}

// sortedWords is flatReply without the order, which a walk of the keyspace does
// not have.
func sortedWords(v *resp.Value) string {
	words := strings.Fields(flatReply(v))
	slices.Sort(words)
	return strings.Join(words, " ")
}

// Extension commands that walk the keyspace show an ACL user the keys they may
// read, and change those they may read and write.
func TestACLOfKeyspaceWalks(t *testing.T) {
	s := startReplServer(t, nil)
	admin := dialRepl(t, s)
	users := []string{"ACL", "DELUSER"}
	defer func() { admin.do(users...) }()
	login := func(rules ...string) *replClient {
		t.Helper()
		name := "walk" + rules[0]
		users = append(users, name)
		if got := str(admin.do(append([]string{"ACL", "SETUSER", name, "reset", "on", "nopass", "+@all"}, rules...)...)); got != "OK" {
			t.Fatalf("ACL SETUSER %q = %s", rules, got)
		}
		c := dialRepl(t, s)
		c.do("AUTH", name, "x")
		return c
	}
	create := func(line string) *resp.Value {
		t.Helper()
		v := admin.do(strings.Fields(line)...)
		if strings.HasPrefix(str(v), "ERR") {
			t.Fatalf("%s = %s", line, str(v))
		}
		return v
	}
	for _, p := range []string{"a:", "b:"} {
		for _, line := range []string{
			"CONFIG.SET %scfg k v-%s", "COUNTER.SET %scnt 7", "SECRET.SET %ssec x", "FLAG.CREATE %sflag",
			"SESSION.CREATE %ssess 100000", "CIRCUIT.CREATE %scb 1 1 1",
		} {
			create(strings.ReplaceAll(line, "%s", p))
		}
	}
	apiKey := str(create("APIKEY.CREATE app"))
	sessionX := str(create("SESSIONX.CREATE user 100000"))
	create("GRANT.CREATE a:user doc read")

	lists := []string{
		"CONFIG.LIST", "COUNTER.LIST", "COUNTER.GETALL", "SECRET.LIST", "FLAG.LIST",
		"SESSION.LIST", "CIRCUIT.LIST", "APIKEY.LIST", "SESSIONX.LIST",
	}
	c := login("~a:*")
	for _, line := range lists {
		got := flatReply(c.do(line))
		if strings.HasPrefix(got, "ERR") || strings.Contains(got, "b:") || strings.Contains(got, apiKey) || strings.Contains(got, sessionX) {
			t.Errorf("%s shows a user with ~a:* %q", line, got)
		}
		if line != "APIKEY.LIST" && line != "SESSIONX.LIST" && !strings.Contains(got, "a:") {
			t.Errorf("%s = %q, want the user's own", line, got)
		}
	}
	all := login("%R~*")
	for _, line := range lists {
		if got, want := sortedWords(all.do(line)), sortedWords(admin.do(line)); got != want {
			t.Errorf("%s for %%R~* = %q, want %q", line, got, want)
		}
	}
	if got := c.do("SESSION.COUNT").Int; got != 1 {
		t.Errorf("SESSION.COUNT = %d, want 1", got)
	}
	if got := c.do("GRANT.CHECK", "a:user", "doc", "read").Int; got != 1 {
		t.Errorf("GRANT.CHECK = %d, want 1", got)
	}

	c.do("COUNTER.RESETALL")
	all.do("COUNTER.RESETALL")
	if a, b := admin.do("COUNTER.GET", "a:cnt").Int, admin.do("COUNTER.GET", "b:cnt").Int; a != 0 || b != 7 {
		t.Errorf("counters after COUNTER.RESETALL: %d %d, want 0 7", a, b)
	}

	// The pattern a* passes as a key for the rule ~a?, but matches more.
	create("MSET a1 one a22 secret b1 other")
	q := login("~a?")
	for _, cmd := range []string{"CACHE.BULKGET", "CACHE.EXPORT"} {
		if got := flatReply(q.do(cmd, "a*")); !strings.Contains(got, "one") || strings.Contains(got, "secret") {
			t.Errorf("%s a* = %q", cmd, got)
		}
	}
	for i, cmd := range []string{"CACHE.BULKDEL", "CACHE.CLEAR"} {
		create(fmt.Sprintf("SET a%d x", i))
		if got := q.do(cmd, "a*").Int; got < 1 {
			t.Errorf("%s a* = %d", cmd, got)
		}
	}
	any1 := login("~?")
	create("SET z x")
	if got := any1.do("CACHE.CLEAR", "*").Int; got != 1 {
		t.Errorf("CACHE.CLEAR * for ~? = %d, want 1", got)
	}
	if got := admin.do("EXISTS", "a22", "b1", "z").Int; got != 2 {
		t.Errorf("%d keys left, want a22 and b1", got)
	}
	if got := admin.do("CACHE.CLEAR", "*").Int; got == 0 || admin.do("DBSIZE").Int != 0 {
		t.Errorf("CACHE.CLEAR * by the default user deleted %d", got)
	}
}
