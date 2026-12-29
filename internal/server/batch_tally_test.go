package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func pipelineX(t *testing.T, c *replClient, cmds ...[]string) []*resp.Value {
	t.Helper()
	var out []byte
	for _, cmd := range cmds {
		out = append(out, encodeArgs(cmd...)...)
	}
	_ = c.conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.conn.Write(out); err != nil {
		t.Fatal(err)
	}
	replies := make([]*resp.Value, len(cmds))
	for i := range cmds {
		v, err := c.rd.ReadValue()
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		replies[i] = v
	}
	return replies
}

func callsX(info, cmd string) (calls, failed int64) {
	for _, line := range strings.Split(info, "\r\n") {
		if rest, ok := strings.CutPrefix(line, "cmdstat_"+cmd+":"); ok {
			for _, f := range strings.Split(rest, ",") {
				_, _ = fmt.Sscanf(f, "calls=%d", &calls)
				_, _ = fmt.Sscanf(f, "failed_calls=%d", &failed)
			}
		}
	}
	return calls, failed
}

func valueTextX(v *resp.Value) string {
	if len(v.Bulk) > 0 {
		return string(v.Bulk)
	}
	return v.Str
}

// A command that reads the statistics finds the ones before it in its own
// pipeline counted, and none of those after it.
func TestTallyCountedBeforeReaderX(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	c.do("CONFIG", "RESETSTAT")
	var cmds [][]string
	for i := 0; i < 20; i++ {
		cmds = append(cmds, []string{"SET", "k", "v"}, []string{"GET", "k"}, []string{"STRLEN", "k"})
	}
	cmds = append(cmds, []string{"LPUSH", "k", "x"}, []string{"INFO", "commandstats"}, []string{"GET", "k"}, []string{"INFO", "commandstats"})
	replies := pipelineX(t, c, cmds...)
	first, second := valueTextX(replies[len(cmds)-3]), valueTextX(replies[len(cmds)-1])
	for _, tc := range []struct {
		info, cmd     string
		calls, failed int64
	}{
		{first, "set", 20, 0}, {first, "get", 20, 0}, {first, "strlen", 20, 0}, {first, "lpush", 1, 1},
		{first, "info", 0, 0}, {second, "get", 21, 0}, {second, "info", 1, 0},
	} {
		if calls, failed := callsX(tc.info, tc.cmd); calls != tc.calls || failed != tc.failed {
			t.Errorf("%s: %d calls, %d failed, want %d and %d", tc.cmd, calls, failed, tc.calls, tc.failed)
		}
	}
}

// Whoever has a reply finds the command counted on every surface, also when
// the holder of a busy stripe ran it.
func TestTallyCountedBeforeReplyX(t *testing.T) {
	srv := startReplServer(t, nil)
	admin := dialRepl(t, srv)
	admin.do("CONFIG", "RESETSTAT")
	const clients, rounds, depth = 12, 30, 32
	dirty := command.Dirty()
	writes, reads := store.GlobalMetrics.TotalWrites.Load(), store.GlobalMetrics.TotalReads.Load()
	var cmds [][]string
	for i := 0; i < depth/2; i++ {
		cmds = append(cmds, []string{"INCR", "hot"}, []string{"GET", "hot"})
	}
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		c := dialRepl(t, srv)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				var out []byte
				for _, cmd := range cmds {
					out = append(out, encodeArgs(cmd...)...)
				}
				_ = c.conn.SetDeadline(time.Now().Add(20 * time.Second))
				if _, err := c.conn.Write(out); err != nil {
					t.Error(err)
					return
				}
				for range cmds {
					if _, err := c.rd.ReadValue(); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	const want = clients * rounds * depth / 2
	stats := admin.str("INFO", "commandstats")
	for _, cmd := range []string{"incr", "get"} {
		if calls, _ := callsX(stats, cmd); calls != want {
			t.Errorf("%s: %d calls, want %d", cmd, calls, want)
		}
		if got := store.GlobalMetrics.GetCommandStats(strings.ToUpper(cmd)); got == nil || got["count"].(int64) < want {
			t.Errorf("%s metrics %v, want at least %d", cmd, got, want)
		}
	}
	if got := command.Dirty() - dirty; got != want {
		t.Errorf("dirty grew by %d, want %d", got, want)
	}
	if got := store.GlobalMetrics.TotalWrites.Load() - writes; got != want {
		t.Errorf("writes grew by %d, want %d", got, want)
	}
	if got := store.GlobalMetrics.TotalReads.Load() - reads; got < want {
		t.Errorf("reads grew by %d, want at least %d", got, want)
	}
}
