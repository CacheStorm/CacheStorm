package command

import (
	"strings"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/store"
)

// A command that computes an expiry from the time and then checks whether
// it passed reads the clock once, as Redis' commandTimeSnapshot: read
// twice, a millisecond could tick between and SET k v PX 1 would store
// nothing ("already expired"). A clock that ticks on every read shows it.
func TestShortExpiryUsesOneCommandTime(t *testing.T) {
	// A minute ahead, so the store's own clock sees the keys live.
	base := time.Now().UnixMilli() + 60000
	reads := int64(0)
	clockMS = func() int64 { reads++; return base + reads }
	defer func() { clockMS = func() int64 { return time.Now().UnixMilli() } }()

	r := newMemAcctRouter()
	s := store.NewStore()
	run := func(args ...string) string { return memAcctRun(r, s, nil, args...) }
	for _, tc := range []struct {
		setup []string
		cmd   []string
	}{
		{nil, []string{"SET", "k", "v", "PX", "1"}},
		{nil, []string{"PSETEX", "k", "1", "v"}},
		{nil, []string{"MSETEX", "1", "k", "v", "PX", "1"}},
		{[]string{"SET", "k", "v"}, []string{"GETEX", "k", "PX", "1"}},
		{[]string{"SET", "k", "v"}, []string{"PEXPIRE", "k", "1"}},
		{[]string{"SET", "k", "1"}, []string{"INCREX", "k", "PX", "1"}},
	} {
		run("DEL", "k")
		if tc.setup != nil {
			run(tc.setup...)
		}
		run(tc.cmd...)
		entry, ok := s.Get("k")
		if !ok || entry.ExpiresAt.Load() == 0 {
			t.Errorf("%v: the key was not kept with its 1 ms expiry (present %v)", tc.cmd, ok)
		}
		if strings.HasPrefix(run("PTTL", "k"), "-") {
			t.Errorf("%v: PTTL %q", tc.cmd, run("PTTL", "k"))
		}
	}
}
