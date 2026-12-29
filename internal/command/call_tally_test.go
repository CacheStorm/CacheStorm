package command

import (
	"testing"
	"time"
)

// Counting through a tally leaves the same statistics as counting directly,
// also for the calls too slow for it and across CONFIG RESETSTAT.
func TestCallTallyMatchesDirectX(t *testing.T) {
	resetCommandStats()
	tallied, direct := traitsOf("SET"), traitsOf("GETSET")
	var tally CallTally
	a, b := NewContext("SET", nil, nil, nil), NewContext("GETSET", nil, nil, nil)
	a.Tally = &tally
	before := Dirty()
	for i, usec := range []int64{0, 3, 7, 8, 900, 1, 1, 0} {
		tallied.recordCall(a, time.Duration(usec)*time.Microsecond, i == 5)
		direct.recordCall(b, time.Duration(usec)*time.Microsecond, i == 5)
	}
	tally.Flush()
	tally.Flush()
	x, y := tallied.stat(nil), direct.stat(nil)
	if x.calls.Load() != 8 || x.calls.Load() != y.calls.Load() || x.usec.Load() != y.usec.Load() || x.failed.Load() != 1 {
		t.Fatalf("calls %d/%d usec %d/%d failed %d", x.calls.Load(), y.calls.Load(), x.usec.Load(), y.usec.Load(), x.failed.Load())
	}
	for i := range x.histogram().slots {
		if got, want := x.histogram().slots[i].Load(), y.histogram().slots[i].Load(); got != want {
			t.Fatalf("slot %d: %d, want %d", i, got, want)
		}
	}
	if x.histogram().total.Load() != 8 {
		t.Fatalf("total %d", x.histogram().total.Load())
	}
	if got := Dirty() - before; got != 14 {
		t.Fatalf("dirty grew by %d, want 14", got)
	}

	tallied.recordCall(a, 0, false)
	resetCommandStats()
	tallied.recordCall(a, 0, false)
	tally.Flush()
	if got := tallied.stat(nil).calls.Load(); got != 1 {
		t.Fatalf("%d calls after a reset, want 1", got)
	}
}
