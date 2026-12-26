package store

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
)

func TestWebhookConcurrentAccessNoRace(t *testing.T) {
	em := NewEventManager()
	wh := em.CreateWebhook("w1", "http://example.invalid", "POST", []string{"set"})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				wh.SetHeader("X-Test", "1")
				em.RecordWebhookHit("w1", true)
				_ = wh.Stats()
			}
		}()
	}
	wg.Wait()
}

func TestSubscriberOverflowHandlerRunsOnce(t *testing.T) {
	for i := 0; i < 200; i++ {
		sub := NewSubscriber(1)
		var calls atomic.Int64
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			sub.overflow()
		}()
		go func() {
			defer wg.Done()
			sub.SetOverflowHandler(func() { calls.Add(1) })
		}()
		wg.Wait()
		if got := calls.Load(); got > 1 {
			t.Fatalf("iteration %d: overflow handler called %d times", i, got)
		}
	}
}

func TestMemoryTrackerTryReserveBlessedBounds(t *testing.T) {
	mtUnlimited := NewMemoryTracker(0, 80, 95)
	if !mtUnlimited.TryReserveBlessed(1024) {
		t.Fatal("expected TryReserveBlessed to succeed when limit <= 0")
	}
	mtHuge := NewMemoryTracker(math.MaxInt64-10, 80, 95)
	if !mtHuge.TryReserveBlessed(1024) {
		t.Fatal("expected TryReserveBlessed to saturate ceiling instead of overflowing")
	}
}

func TestSlidingWindowCounterZeroWindowNoPanic(t *testing.T) {
	swc := NewSlidingWindowCounter(0, 10)
	if n, ok := swc.Increment("k"); ok || n != 0 {
		t.Fatalf("got (%d, %v), want (0, false)", n, ok)
	}
	if n := swc.Count(); n != 0 {
		t.Fatalf("got %d, want 0", n)
	}
}
