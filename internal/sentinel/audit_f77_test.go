package sentinel

import (
	"sync"
	"testing"
)

func TestSentinelConcurrentStartStopNoRace(t *testing.T) {
	s := New(Config{ID: "race"})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			_ = s.Start()
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			s.Stop()
		}
	}()
	wg.Wait()
	s.Stop()
}
