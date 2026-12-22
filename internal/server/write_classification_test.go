package server

import (
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/store"
)

// A command that changes the keyspace without being in writeCommands is
// acknowledged and then lost: neither the AOF nor a replica gets it. BATCH.*,
// KEY.* and WARM.INVALIDATE were such commands. This runs every registered
// command that is not persisted with many argument shapes over keys of every
// type, and fails when one of them changes the dataset.
func TestUnpersistedCommandsLeaveTheKeyspaceAlone(t *testing.T) {
	cfg := aofTxConfig(t)
	cfg.Persistence.AOF = false
	cfg.Server.ExtensionCommands = "all"
	s := startToggleServer(t, cfg)
	defer stopReplServer(s)

	// Commands that act on the process or the connection, or wait.
	skip := map[string]bool{
		"SHUTDOWN": true, "REPLICAOF": true, "SLAVEOF": true, "PSYNC": true, "SYNC": true, "REPLCONF": true,
		"FAILOVER": true, "CLUSTER": true, "DEBUG": true, "MONITOR": true, "BACKUP": true,
		"SAVE": true, "BGSAVE": true, "BGREWRITEAOF": true, "CONFIG": true, "ACL": true, "MODULE": true,
		"CLIENT": true, "SENTINEL": true, "WAIT": true, "WAITAOF": true, "EXEC": true,
		"CONNECTION.KILL": true, "HEAP.GC": true, "MEMORY.TRIM": true, "MEMORY.PURGE": true,
	}
	run := func(name string, args ...string) {
		raw := make([][]byte, len(args))
		for i, a := range args {
			raw[i] = []byte(a)
		}
		ctx := command.NewContext(name, raw, s.dbs.DB(0), nil)
		ctx.DBs, ctx.InExec = s.dbs, true
		_ = s.router.ExecuteSilent(ctx)
	}
	seed := func() {
		s.dbs.ForEach(func(_ int, st *store.Store) { st.Flush() })
		run("SET", "str", "v")
		run("SET", "num", "1")
		run("RPUSH", "list", "a", "b")
		run("HSET", "hash", "a", "1", "b", "2")
		run("SADD", "set", "a", "b")
		run("ZADD", "zset", "1", "a", "2", "b")
		run("XADD", "stream", "1-1", "a", "1")
		run("SETTAG", "tagged", "v", "a")
	}
	c := dialRepl(t, s)
	digest := func() string { return c.do("DEBUG", "DIGEST").Str }

	names := []string{}
	for name := range s.router.Commands() {
		if !skip[name] && !writeCommands[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) < 400 {
		t.Fatalf("only %d unpersisted commands are registered", len(names))
	}

	keys := []string{"str", "num", "list", "hash", "set", "zset", "stream", "tagged", "new"}
	var shapes [][]string
	shapes = append(shapes, nil)
	for _, k := range keys {
		shapes = append(shapes, []string{k}, []string{k, "new"}, []string{k, "str"}, []string{k, "1"},
			[]string{k, "a", "1"}, []string{k, "1", "a"}, []string{k, "str", "REPLACE"}, []string{k, "a", "1", "b", "2"},
			[]string{"SET", k, "x"}, []string{"DEL", k}, []string{"1", k}, []string{"1", k, "1"})
	}
	seed()
	want := digest()
	if want == "" || strings.Trim(want, "0") == "" {
		t.Fatalf("DEBUG DIGEST of the seeded dataset: %q", want)
	}
	for _, name := range names {
		for _, args := range shapes {
			raw := make([][]byte, len(args))
			for i, a := range args {
				raw[i] = []byte(a)
			}
			if persistedCommand(name, raw) {
				continue
			}
			run(name, args...)
		}
		if digest() == want {
			continue
		}
		// Find the call that did it.
		for _, args := range shapes {
			seed()
			run(name, args...)
			if digest() != want {
				t.Errorf("%s %v changes the keyspace but is not in writeCommands", name, args)
				break
			}
		}
		seed()
	}
}

// batchAndKeyWrites are the calls of BATCH.*, KEY.*, PIPELINE.EXEC and
// WARM.INVALIDATE that change keys, including one that fails.
var batchAndKeyWrites = [][]string{
	{"SET", "src", "v"}, {"EXPIRE", "src", "1000"}, {"RPUSH", "srclist", "a", "b"},
	{"SET", "r1", "1"}, {"SET", "r2", "2"}, {"SET", "m", "3"},
	{"SET", "d1", "v"}, {"SET", "d2", "v"}, {"SET", "d3", "v"}, {"SET", "d4", "v"},
	{"BATCH.SET", "b1", "1", "b2", "2"}, {"BATCH.MSET", "b3", "3"},
	{"BATCH.DEL", "d1", "absent"}, {"BATCH.MDEL", "d2"}, {"WARM.INVALIDATE", "d3"},
	{"BATCH.EXEC", "SET", "e1", "1", "GET", "e1", "DEL", "d4", "DEL", "absent"},
	{"PIPELINE.EXEC", "SET", "e2", "2"},
	{"KEY.COPY", "src", "copy"}, {"KEY.COPY", "srclist", "b3", "REPLACE"}, {"KEY.COPY", "src", "b1"},
	{"KEY.RENAME", "r1", "r1new"}, {"KEY.RENAMENX", "r2", "r2new"}, {"KEY.MOVE", "m", "ns"},
	{"SELECT", "3"}, {"BATCH.SET", "db3", "x"}, {"SELECT", "0"},
	{"MULTI"}, {"BATCH.SET", "tx1", "1"}, {"KEY.COPY", "src", "tx2"}, {"BATCH.EXEC", "SET", "tx3", "3", "DEL", "tx1"}, {"EXEC"},
	{"EVAL", "return redis.call('BATCH.SET', 'lua', 'x')", "0"},
}

func checkBatchAndKeyWrites(t *testing.T, c *replClient) {
	t.Helper()
	for _, k := range []string{"src", "srclist", "r1new", "r2new", "ns:m", "b1", "b2", "b3", "e1", "e2", "copy", "tx2", "tx3", "lua"} {
		if got := c.do("EXISTS", k); got.Int != 1 {
			t.Errorf("%s is missing", k)
		}
	}
	for _, k := range []string{"r1", "r2", "m", "d1", "d2", "d3", "d4", "tx1"} {
		if got := c.do("EXISTS", k); got.Int != 0 {
			t.Errorf("%s came back", k)
		}
	}
	if got := c.do("TTL", "copy"); got.Int != -1 {
		t.Errorf("TTL copy = %v, want -1", got)
	}
	if got := c.do("LLEN", "b3"); got.Int != 2 {
		t.Errorf("LLEN b3 = %v, want 2", got)
	}
	if got := string(c.do("GET", "b1").Bulk); got != "1" {
		t.Errorf("b1 = %q: KEY.COPY without REPLACE replaced it", got)
	}
}

func runBatchAndKeyWrites(t *testing.T, c *replClient) {
	t.Helper()
	for _, args := range batchAndKeyWrites {
		if got := c.do(args...); got.Type == '-' {
			t.Fatalf("%v: %v", args, got.Err)
		}
	}
	long := strings.Repeat("k", store.MaxKeySize+1)
	for _, args := range [][]string{
		{"BATCH.SET", "partial1", "1", long, "2"},
		{"BATCH.EXEC", "SET", "partial2", "1", "SET", long, "2"},
		{"BATCH.EXEC", "SET", "partial3", "1", "NOPE"},
	} {
		if got := c.do(args...); got.Type != '-' {
			t.Fatalf("%s with a bad pair: %v", args[0], got)
		}
	}
	if got := c.do("EXISTS", "partial1", "partial2", "partial3"); got.Int != 0 {
		t.Fatalf("a refused batch wrote %d keys", got.Int)
	}
	checkBatchAndKeyWrites(t, c)
}

// The AOF loads without the extension commands: they are recorded as Redis'.
func TestBatchAndKeyWritesSurviveARestart(t *testing.T) {
	cfg := aofTxConfig(t)
	s := startToggleServer(t, cfg)
	c := dialRepl(t, s)
	runBatchAndKeyWrites(t, c)
	want := c.do("DEBUG", "DIGEST").Str
	stopReplServer(s)

	cfg.Server.ExtensionCommands = "none"
	s = startToggleServer(t, cfg)
	defer stopReplServer(s)
	c = dialRepl(t, s)
	checkBatchAndKeyWrites(t, c)
	if got := c.do("DEBUG", "DIGEST").Str; got != want {
		t.Fatalf("digest after restart %s, want %s", got, want)
	}
}

func TestBatchAndKeyWritesReachAReplica(t *testing.T) {
	master := startReplServer(t, nil)
	replica := startReplServer(t, nil)
	mc, rc := dialRepl(t, master), dialRepl(t, replica)
	rc.do("REPLICAOF", "127.0.0.1", strconv.Itoa(master.testPort()))
	waitLinkUp(t, rc)
	runBatchAndKeyWrites(t, mc)
	waitSynced(t, replica, master)
	checkBatchAndKeyWrites(t, rc)
	if m, r := mc.do("DEBUG", "DIGEST").Str, rc.do("DEBUG", "DIGEST").Str; m != r {
		t.Fatalf("replica digest %s, master %s", r, m)
	}
	if got := rc.do("BATCH.SET", "x", "1"); got.Type != '-' || !strings.HasPrefix(got.Err, "READONLY") {
		t.Fatalf("BATCH.SET on a replica: %v", got)
	}
	if got := rc.do("BATCH.EXEC", "GET", "src"); got.Type == '-' {
		t.Fatalf("a reading BATCH.EXEC on a replica: %v", got.Err)
	}
}
