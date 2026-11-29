package server

import (
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
)

// RedisJSON 8.12's json-auto-create-deep-paths: the writes create missing
// object levels. The replies are Redis 8.12.0's. RedisJSON replicates the
// command as given, so a replica with the setting off diverges; CacheStorm
// records what such a write left instead. The servers here share the
// process, and so the setting: the replica shows the stream applies, the
// master restarted from its AOF with the setting off shows it applies
// whatever the setting.
func TestJSONAutoCreateDeepPaths(t *testing.T) {
	dir := t.TempDir()
	cfg := replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.DataDir = dir
		c.Persistence.AOF = true
		c.Persistence.AOFSync = "always"
	})
	master := startReplServerCfg(t, cfg)
	replica := startReplServer(t, nil)
	rc := replicate(t, replica, master)
	c := dialRepl(t, master)
	expect := jsonExpect(t, c)

	expect("ERR:ERR new objects must be created at the root", "JSON.SET", "n", "$.a.b", "1")
	expect("OK", "CONFIG", "SET", "json-auto-create-deep-paths", "yes")
	expect("[json-auto-create-deep-paths yes]", "CONFIG", "GET", "json-auto-create-deep-paths")
	expect("[json-legacy-rdb-depth-limit no]", "CONFIG", "GET", "json-legacy-rdb-depth-limit")

	expect("OK", "JSON.SET", "n", "$.a.b", "1")
	expect("ERR:ERR new objects must be created at the root", "JSON.SET", "x", "$.a[0]", "1")
	expect("OK", "JSON.MERGE", "m", "a.b", `{"c":null}`)
	expect("OK", "JSON.SET", "d", "$", `{"users":[{},{"name":"x"}],"n":{"v":1}}`)
	expect("OK", "JSON.SET", "d", "$.users[*].settings.theme", `"dark"`)
	expect("[1]", "JSON.NUMINCRBY", "d", "$['n','users'].count", "1")
	expect("[2]", "JSON.NUMINCRBY", "d", "$.n.count", "1")
	expect("[]", "JSON.NUMMULTBY", "d", "$.n.none", "2")
	expect("[1 1]", "JSON.ARRAPPEND", "d", "$.users[*].tags", `"t"`)
	expect("[2]", "JSON.ARRINSERT", "d", "$.lists.a", "0", "1", "2")
	expect("[1]", "JSON.STRAPPEND", "d", "$.s.t", `"q"`)
	expect("OK", "JSON.SET", "v", "$", `{"a":{"v":1},"b":{}}`)
	expect("OK", "JSON.SET", "v", "..v", "7")
	// Writes that change nothing, which the setting off answers with an
	// error, are not recorded: an error would stop the AOF replay.
	expect("<null>", "JSON.SET", "v", "$.*.v", "1", "NX")
	expect("<null>", "JSON.SET", "v", "..zz", "1", "XX")
	expect("OK", "JSON.MERGE", "d", "$.n.m.o", `{"p":1}`)
	expect("OK", "JSON.MSET", "d", "$.ms.a", "1", "d", "$.ms.b.c", "2", "e", "$.x.y", "3")
	expect("<null>", "JSON.MSET", "d", "$.ms.a.z", "1", "e", "$.x.w", "4")
	expect("ERR:ERR recursion limit exceeded", "JSON.SET", "d", "$.deep"+repeatPath(".a", 128), "1")
	c.do("MULTI")
	c.do("JSON.SET", "t", "$.in.multi", "1")
	c.do("JSON.NUMINCRBY", "t", "$.in.count", "5")
	expect("[OK [5]]", "EXEC")

	want := map[string]string{
		"n": `{"a":{"b":1}}`,
		"m": `{"a":{"b":{"c":null}}}`,
		"d": `{"users":[{"settings":{"theme":"dark"},"tags":["t"]},{"name":"x","settings":{"theme":"dark"},"tags":["t"]}],` +
			`"n":{"v":1,"count":2,"m":{"o":{"p":1}}},"lists":{"a":[1,2]},"s":{"t":"q"},"ms":{"a":1,"b":{"c":2}}}`,
		"v": `{"a":{"v":7},"b":{"v":7},"v":7}`,
		"e": `{"x":{"y":3,"w":4}}`,
		"t": `{"in":{"multi":1,"count":5}}`,
	}
	check := func(conn *replClient) {
		t.Helper()
		ex := jsonExpect(t, conn)
		for k, v := range want {
			ex(v, "JSON.GET", k)
		}
		ex("0", "EXISTS", "x")
	}
	check(c)
	waitSynced(t, replica, master)
	check(rc)
	expect("OK", "CONFIG", "SET", "json-auto-create-deep-paths", "no")
	stopReplServer(master)
	restarted := dialRepl(t, startReplServerCfg(t, cfg))
	jsonExpect(t, restarted)("[json-auto-create-deep-paths no]", "CONFIG", "GET", "json-auto-create-deep-paths")
	check(restarted)
}

func repeatPath(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}
