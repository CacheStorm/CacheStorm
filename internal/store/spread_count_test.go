package store

import (
	"sync"
	"testing"
)

func TestSpreadCountX(t *testing.T) {
	var c SpreadCount
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 1000 {
				c.Add(uint32(g*1000+i), 2)
			}
		})
	}
	wg.Wait()
	if got := c.Load(); got != 16000 {
		t.Fatalf("sum %d, want 16000", got)
	}
	c.Reset()
	if got := c.Load(); got != 0 {
		t.Fatalf("sum %d after a reset", got)
	}
}
