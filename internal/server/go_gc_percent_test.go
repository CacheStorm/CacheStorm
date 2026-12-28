package server

import (
	"runtime/debug"
	"testing"
)

func TestApplyDefaultGCPercent(t *testing.T) {
	prev := debug.SetGCPercent(100)
	defer debug.SetGCPercent(prev)

	t.Setenv("GOGC", "200")
	ApplyDefaultGCPercent()
	if got := debug.SetGCPercent(100); got != 100 {
		t.Fatalf("GOGC in the environment: percent = %d, want it left at 100", got)
	}

	t.Setenv("GOGC", "")
	ApplyDefaultGCPercent()
	if got := debug.SetGCPercent(100); got != DefaultGCPercent {
		t.Fatalf("percent = %d, want %d", got, DefaultGCPercent)
	}
}

func TestGCPercentLeavesHeadroomToASmallHeap(t *testing.T) {
	prev := debug.SetGCPercent(100)
	defer func() {
		managedGCPercent.Store(0)
		debug.SetGCPercent(prev)
	}()
	percent := func() int {
		now := debug.SetGCPercent(100)
		debug.SetGCPercent(now)
		return now
	}

	managedGCPercent.Store(0)
	fitGCPercent(4 << 20)
	if got := percent(); got != 100 {
		t.Fatalf("GOGC in the environment: percent = %d, want it left at 100", got)
	}

	t.Setenv("GOGC", "")
	ApplyDefaultGCPercent()
	for _, step := range []struct {
		live uint64
		want int
	}{{4 << 20, 800}, {4<<20 + 100<<10, 800}, {32 << 20, 100}, {1 << 30, DefaultGCPercent}, {0, 3200}, {64 << 20, DefaultGCPercent}} {
		if fitGCPercent(step.live); percent() != step.want {
			t.Fatalf("live heap of %d: percent = %d, want %d", step.live, percent(), step.want)
		}
	}
}
