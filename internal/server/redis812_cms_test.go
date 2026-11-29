package server

import (
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
)

// RedisBloom 8.12's CMS CELL_SIZE: the cell size reaches a replica (by the
// command stream and by a full sync) and survives an AOF restart, an AOF
// rewrite and a snapshot restart. The replies are Redis 8.12.0's, except
// that CMS.INFO leaves out cell_size for the default size.
func TestCMSCellSize(t *testing.T) {
	dir := t.TempDir()
	cfg := replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.DataDir = dir
		c.Persistence.AOF = true
		c.Persistence.AOFSync = "always"
		c.Persistence.SnapshotInterval = "0"
	})
	master := startReplServerCfg(t, cfg)
	replica := startReplServer(t, nil)
	rc := replicate(t, replica, master)
	c := dialRepl(t, master)
	expect := func(conn *replClient, want string, args ...string) {
		t.Helper()
		if got := conn.str(args...); got != want {
			t.Fatalf("%v = %q, want %q", args, got, want)
		}
	}
	expect(c, "OK", "CMS.INITBYDIM", "c1", "10", "3", "CELL_SIZE", "1")
	expect(c, "[200 100]", "CMS.INCRBY", "c1", "a", "200", "b", "100")
	expect(c, "[ERR:CMS: INCRBY overflow 201 ERR:CMS: INCRBY underflow 0]", "CMS.INCRBY", "c1", "a", "56", "a", "1", "b", "-101", "b", "-100")
	expect(c, "OK", "CMS.INITBYPROB", "c8", "0.01", "0.01", "CELL_SIZE", "8")
	expect(c, "[9223372036854775807 ERR:CMS: INCRBY overflow]", "CMS.INCRBY", "c8", "a", "9223372036854775807", "b", "1")
	expect(c, "OK", "CMS.INITBYDIM", "c4", "10", "3")
	expect(c, "[7]", "CMS.INCRBY", "c4", "a", "7")

	check := func(conn *replClient) {
		t.Helper()
		expect(conn, "[width 10 depth 3 count 201 cell_size 1]", "CMS.INFO", "c1")
		expect(conn, "[201 0]", "CMS.QUERY", "c1", "a", "b")
		expect(conn, "[width 200 depth 7 count 9223372036854775807 cell_size 8]", "CMS.INFO", "c8")
		expect(conn, "[9223372036854775807]", "CMS.QUERY", "c8", "a")
		expect(conn, "[width 10 depth 3 count 7]", "CMS.INFO", "c4")
	}
	check(c)
	waitSynced(t, replica, master)
	check(rc)
	check(replicate(t, startReplServer(t, nil), master))

	stopReplServer(master)
	master = startReplServerCfg(t, cfg)
	c = dialRepl(t, master)
	check(c)
	c.do("BGREWRITEAOF")
	waitAOFRewrites(t, master, 1)
	stopReplServer(master)
	master = startReplServerCfg(t, cfg)
	c = dialRepl(t, master)
	check(c)
	expect(c, "OK", "SAVE")
	stopReplServer(master)
	cfg.Persistence.AOF = false
	check(dialRepl(t, startReplServerCfg(t, cfg)))
}
