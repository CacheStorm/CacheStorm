package server

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
)

// What a cluster node answers for keys it cannot serve, to clients and to
// scripts. The node has slots 0-8191 ("b" 3300, "hello" 866); no node has
// the slot of "foo" (12182).
func TestSlotRoutingErrors(t *testing.T) {
	_, c := startClusterServer(t, t.TempDir(), func(cfg *config.Config) { cfg.Cluster.RequireFullCoverage = false })
	if got := c.str("CLUSTER", "ADDSLOTSRANGE", "0", "8191"); got != "OK" {
		t.Fatal(got)
	}
	const (
		crossSlot = "ERR:CROSSSLOT Keys in request don't hash to the same slot"
		unserved  = "ERR:CLUSTERDOWN Hash slot not served"
	)
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"OK", []string{"SET", "b", "1"}},
		{unserved, []string{"GET", "foo"}},
		{crossSlot, []string{"MGET", "foo", "b"}},
		{crossSlot, []string{"MGET", "b", "foo"}},
		{crossSlot, []string{"SORT", "b", "STORE", "hello"}},
		{unserved, []string{"HIMPORT", "SET", "foo", "t", "v"}},
		{unserved, []string{"XGROUP", "CREATE", "foo", "g", "0"}},
		{unserved, []string{"OBJECT", "ENCODING", "foo"}},
		{unserved, []string{"SPUBLISH", "foo", "m"}},
		{"1", []string{"EVAL", "return redis.call('GET', 'b')", "0"}},
		{"ERR:ERR Script attempted to access a slot not served", []string{"EVAL", "return redis.pcall('GET', 'foo')", "0"}},
		{"ERR:ERR Command 'mget' in script attempted to access keys that don't hash to the same slot", []string{"EVAL", "return redis.pcall('MGET', 'b', 'hello')", "0"}},
		{"ERR:ERR Script attempted to access keys that do not hash to the same slot", []string{"EVAL", "#!lua\nreturn redis.pcall('GET', 'hello')", "1", "b"}},
		{"<null>", []string{"EVAL", "#!lua flags=allow-cross-slot-keys\nreturn redis.pcall('GET', 'hello')", "1", "b"}},
		{"ERR:ERR Can not run script on cluster, 'no-cluster' flag is set.", []string{"EVAL_RO", "#!lua flags=no-cluster\nreturn 1", "0"}},
	} {
		if got := c.str(tc.args...); got != tc.want {
			t.Errorf("%q = %s, want %s", tc.args, got, tc.want)
		}
	}
	for _, tc := range [][2]string{{"foo", unserved}, {"hello", crossSlot}} {
		c.str("MULTI")
		c.str("GET", "b")
		if tc[0] == "foo" {
			if got := c.str("GET", "foo"); got != unserved {
				t.Errorf("GET foo in MULTI = %s", got)
			}
			if got := c.str("EXEC"); !strings.HasPrefix(got, "ERR:EXECABORT") {
				t.Errorf("EXEC = %s", got)
			}
			continue
		}
		c.str("GET", tc[0])
		if got := c.str("EXEC"); got != tc[1] {
			t.Errorf("EXEC over b and %s = %s, want %s", tc[0], got, tc[1])
		}
	}
}

// A script that does not promise to write nothing is a write to a read-only
// replica and to the _RO commands; one that does cannot call commands that
// reach the replicas.
func TestScriptsDeclareTheirWrites(t *testing.T) {
	master := startReplServer(t, nil)
	replica := startReplServer(t, nil)
	mc := dialRepl(t, master)
	rc := replicate(t, replica, master)
	mc.str("SET", "k", "v")
	mc.str("FUNCTION", "LOAD", "#!lua name=l\nredis.register_function('w', function() return 1 end)\nredis.register_function{function_name='r', callback=function() return 1 end, flags={'no-writes'}}")
	sha := mc.str("SCRIPT", "LOAD", "#!lua\nreturn 1")
	rc.str("SCRIPT", "LOAD", "#!lua\nreturn 1")
	waitSynced(t, replica, master)

	const (
		readonly = "ERR:READONLY You can't write against a read only replica."
		notRO    = "ERR:ERR Can not execute a script with write flag using *_ro command."
		noWrites = "ERR:ERR Write commands are not allowed from read-only scripts."
	)
	for _, tc := range []struct {
		onMaster, onReplica string
		args                []string
	}{
		{"v", "v", []string{"EVAL", "return redis.call('GET', 'k')", "0"}},
		{"v", "v", []string{"EVAL_RO", "return redis.call('GET', 'k')", "0"}},
		{"v", "v", []string{"EVAL", "#!lua flags=no-writes\nreturn redis.call('GET', 'k')", "0"}},
		{"v", readonly, []string{"EVAL", "#!lua\nreturn redis.call('GET', 'k')", "0"}},
		{notRO, readonly, []string{"EVAL_RO", "#!lua\nreturn redis.call('GET', 'k')", "0"}},
		{"1", readonly, []string{"EVALSHA", sha, "0"}},
		{notRO, readonly, []string{"EVALSHA_RO", sha, "0"}},
		{"1", readonly, []string{"FCALL", "w", "0"}},
		{"1", "1", []string{"FCALL", "r", "0"}},
		{"ERR:ERR Function not found", "ERR:ERR Function not found", []string{"FCALL", "none", "x"}},
		{noWrites, noWrites, []string{"EVAL_RO", "return redis.pcall('PUBLISH', 'a', 'b')", "0"}},
		{noWrites, noWrites, []string{"EVAL", "#!lua flags=no-writes\nreturn redis.pcall('PFCOUNT', 'h')", "0"}},
		{"0", "0", []string{"EVAL", "return redis.pcall('PFCOUNT', 'h')", "0"}},
	} {
		if got := mc.str(tc.args...); got != tc.onMaster {
			t.Errorf("master: %q = %s, want %s", tc.args, got, tc.onMaster)
		}
		if got := rc.str(tc.args...); got != tc.onReplica {
			t.Errorf("replica: %q = %s, want %s", tc.args, got, tc.onReplica)
		}
	}
	if got := rc.str("XGROUP", "HELP"); strings.HasPrefix(got, "ERR") {
		t.Errorf("replica: XGROUP HELP = %s", got)
	}
}
