package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
	"github.com/cachestorm/cachestorm/internal/persistence"
)

const (
	loadedLibrary  = "#!lua name=loaded\nredis.register_function('one', function(k, a) return 'one' end)"
	createdLibrary = "redis.register_function('two', function(k, a) return 'two' end)"
	brokenLibrary  = "local now = os.time()\nredis.register_function('three', function(k, a) return now end)"
)

func expectReplies(t *testing.T, c *replClient, want string, args ...string) {
	t.Helper()
	if got := c.str(args...); got != want {
		t.Fatalf("%v = %q, want %q", args, got, want)
	}
}

func TestSnapshotKeepsCreatedAndLoadedLibraries(t *testing.T) {
	cfg := replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.AOF = false
		c.Persistence.DataDir = t.TempDir()
		c.Persistence.SnapshotInterval = "0"
	})
	s := startReplServerCfg(t, cfg)
	c := dialRepl(t, s)
	c.do("FUNCTION", "LOAD", loadedLibrary)
	c.do("FUNCTION", "CREATE", "created", createdLibrary)
	expectReplies(t, c, "OK", "SAVE")
	stopReplServer(s)
	c = dialRepl(t, startReplServerCfg(t, cfg))
	expectReplies(t, c, "one", "FCALL", "one", "0")
	expectReplies(t, c, "two", "FCALL", "created.two", "0")
}

func TestStoredLibraryThatDoesNotLoadIsLeftOut(t *testing.T) {
	dir := t.TempDir()
	dump := persistence.EncodeLibraries([]persistence.FunctionLibrary{
		{Name: "broken", Code: brokenLibrary, Created: true},
		{Name: "loaded", Code: loadedLibrary},
	})
	aof := persistence.EncodeCommands([][]string{
		{"FUNCTION", "RESTORE", string(dump), "FLUSH"},
		{"FUNCTION", "CREATE", "broken", brokenLibrary, "REPLACE"},
		{"FUNCTION", "DELETE", "broken"},
		{"SET", "k", "v"},
	})
	if err := os.WriteFile(filepath.Join(dir, "appendonly.aof"), aof, 0o600); err != nil {
		t.Fatal(err)
	}
	c := dialRepl(t, startReplServerCfg(t, replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.AOF = true
		c.Persistence.DataDir = dir
		c.Persistence.SnapshotInterval = "0"
	})))
	expectReplies(t, c, "v", "GET", "k")
	expectReplies(t, c, "one", "FCALL", "one", "0")
	for _, args := range [][]string{
		{"FUNCTION", "CREATE", "broken", brokenLibrary},
		{"FUNCTION", "RESTORE", string(dump), "REPLACE"},
		{"FUNCTION", "DELETE", "broken"},
	} {
		if got := c.do(args...); got.Type != '-' {
			t.Errorf("%s %s from a client = %+v, want an error", args[0], args[1], got)
		}
	}
}
