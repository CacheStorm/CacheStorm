package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
)

// A sample added at the current time has that time on the replica and after a
// restart from the AOF too, where many commands run in one millisecond and a
// second sample at a time is an error.
func TestSamplesAddedNowKeepTheirTime(t *testing.T) {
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
	c.str("TS.CREATE", "m")
	keys := []string{"a", "m", "i", "d", "s"}
	for range 5 {
		time.Sleep(3 * time.Millisecond)
		for _, cmd := range [][]string{
			{"TS.ADD", "a", "*", "1", "LABELS", "k", "v"},
			{"TS.MADD", "m", "*", "1", "none", "*", "2"},
			{"TS.INCRBY", "i", "2", "LABELS", "k", "v"},
			{"TS.DECRBY", "d", "2", "TIMESTAMP", "*"},
			{"EVAL", "return redis.call('TS.ADD', 's', '*', '3')", "0"},
		} {
			if got := c.str(cmd...); len(got) > 3 && got[:3] == "ERR" {
				t.Fatalf("%v = %s", cmd, got)
			}
		}
	}
	want := map[string]string{}
	for _, k := range keys {
		want[k] = c.str("TS.RANGE", k, "-", "+")
	}
	waitSynced(t, replica, master)
	check := func(where string, c *replClient) {
		t.Helper()
		for _, k := range keys {
			if got := c.str("TS.RANGE", k, "-", "+"); got != want[k] {
				t.Errorf("%s: %s = %s, want %s", where, k, got, want[k])
			}
		}
	}
	check("replica", rc)
	stopReplServer(master)
	check("restarted", dialRepl(t, startReplServerCfg(t, cfg)))
}

// Version 0.5.1 recorded * itself. Its AOF loads, with a time of its own for
// every sample.
func TestSamplesRecordedWithoutTheirTimeLoad(t *testing.T) {
	var aof strings.Builder
	for range 50 {
		for _, cmd := range []string{"TS.ADD a * 1", "TS.INCRBY a 1", "TS.MADD a * 5"} {
			args := strings.Fields(cmd)
			aof.WriteString("*" + strconv.Itoa(len(args)) + "\r\n")
			for _, a := range args {
				aof.WriteString("$" + strconv.Itoa(len(a)) + "\r\n" + a + "\r\n")
			}
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "appendonly.aof"), []byte("#CACHESTORM.AOF 2\r\n"+aof.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	c := dialRepl(t, startReplServerCfg(t, replTestConfig(t, func(c *config.Config) {
		c.Persistence.Enabled = true
		c.Persistence.DataDir = dir
		c.Persistence.AOF = true
	})))
	if got := strings.Count(c.str("TS.RANGE", "a", "-", "+"), "[") - 1; got != 150 {
		t.Errorf("%d samples loaded, want 150", got)
	}
}
