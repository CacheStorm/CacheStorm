package server

import (
	"strings"
	"testing"
)

// INVALIDATE deletes nothing when the user may not write a key of its tags.
func TestInvalidateUnderKeyRules(t *testing.T) {
	s := startReplServer(t, nil)
	admin, c := dialRepl(t, s), dialRepl(t, s)
	defer admin.do("ACL", "DELUSER", "inval")
	admin.do("ACL", "SETUSER", "inval", "reset", "on", "nopass", "%W~a:*", "%R~b:*", "+@all")
	c.do("AUTH", "inval", "x")
	fill := func() {
		for _, line := range []string{"SET a:1 v TAGS mine shared", "SET a:2 v TAGS mine", "SET b:1 v TAGS shared", "SET b:2 v TAGS below", "TAGLINK mine below"} {
			admin.do(strings.Fields(line)...)
		}
	}
	fill()
	const denied = "ERR:NOPERM No permissions to access a key of the tag"
	for _, line := range []string{"INVALIDATE shared", "INVALIDATE mine shared", "INVALIDATE mine CASCADE", "INVALIDATE below LOCAL"} {
		if got := c.str(strings.Fields(line)...); got != denied {
			t.Errorf("%s = %s", line, got)
		}
	}
	if got := c.str("EVAL", "return redis.pcall('INVALIDATE','shared')", "0"); got != denied {
		t.Errorf("INVALIDATE from a script = %s", got)
	}
	c.do("MULTI")
	c.do("INVALIDATE", "shared")
	c.do("INVALIDATE", "nothing")
	if got := c.str("EXEC"); !strings.Contains(got, "NOPERM") || !strings.HasSuffix(got, " 0]") {
		t.Errorf("INVALIDATE in a transaction = %s", got)
	}
	if got := admin.str("DBSIZE"); got != "4" {
		t.Fatalf("%s keys left by refused commands, want 4", got)
	}
	if got := admin.str("TAGCOUNT", "shared"); got != "2" {
		t.Errorf("TAGCOUNT shared = %s, want 2", got)
	}
	if got := admin.str("ACL", "LOG", "1"); !strings.Contains(got, "b:1") {
		t.Errorf("ACL LOG = %s", got)
	}
	if got := c.str("INVALIDATE", "mine"); got != "2" {
		t.Errorf("INVALIDATE mine = %s, want 2", got)
	}
	fill()
	if got := admin.str("INVALIDATE", "mine", "shared", "CASCADE"); got != "4" {
		t.Errorf("INVALIDATE by the default user = %s, want 4", got)
	}

	// More keys than INVALIDATE locks one by one.
	for i := range 400 {
		admin.do("SET", "a:"+strings.Repeat("x", i), "v", "TAGS", "big")
	}
	admin.do("SET", "b:1", "v", "TAGS", "big")
	if got := c.str("INVALIDATE", "big"); got != denied {
		t.Errorf("INVALIDATE big = %s", got)
	}
	admin.do("REMTAG", "b:1", "big")
	if got := c.str("INVALIDATE", "big"); got != "400" {
		t.Errorf("INVALIDATE big = %s, want 400", got)
	}
}

// The other masters do not know the user: the node asks for their keys first.
func TestClusterInvalidateUnderKeyRules(t *testing.T) {
	sc := startShardedCluster(t)
	admin := sc.masters[0].c
	defer admin.do("ACL", "DELUSER", "invalc")
	admin.do("ACL", "SETUSER", "invalc", "reset", "on", "nopass", "~a:*", "+@all")
	tagKeysPerMaster(t, sc, "a:", "mine", 2)
	tagKeysPerMaster(t, sc, "a:s", "shared", 1)
	foreign := ""
	for i := 0; foreign == ""; i++ {
		if k := "b:" + strings.Repeat("x", i); ownerOf(k) == 1 {
			foreign = k
		}
	}
	sc.masters[1].c.do("SET", foreign, "v", "TAGS", "shared")

	c := dialRepl(t, sc.masters[0].s)
	c.do("AUTH", "invalc", "x")
	want := "ERR:NOPERM No permissions to access a key of the tag on another master; 1 keys deleted on this one"
	if got := c.str("INVALIDATE", "shared"); got != want {
		t.Errorf("INVALIDATE shared = %s", got)
	}
	if got := admin.str("TAGCOUNT", "shared"); got != "3" {
		t.Errorf("TAGCOUNT shared = %s, want 3", got)
	}
	if got := c.str("INVALIDATE", "mine"); got != "6" {
		t.Errorf("INVALIDATE mine = %s, want 6", got)
	}
}
