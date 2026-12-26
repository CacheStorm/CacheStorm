package store

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A key written with a tag while another client removes it is either gone or
// still found through the tag.
func TestTagIndexFollowsKeysRemovedWhileWritten(t *testing.T) {
	removers := map[string]func(s *Store){
		"delete":      func(s *Store) { s.Delete("k") },
		"expired get": func(s *Store) { s.Get("k") },
		"expired":     func(s *Store) { s.DeleteIfExpired("k") },
		"exists":      func(s *Store) { s.Exists("k") },
	}
	for name, remove := range removers {
		t.Run(name, func(t *testing.T) {
			s := NewStore()
			end := time.Now().Add(300 * time.Millisecond)
			for time.Now().Before(end) {
				ttl := time.Duration(0)
				if name != "delete" {
					ttl = time.Nanosecond
				}
				if err := s.Set("k", &StringValue{Data: []byte("1")}, SetOptions{Tags: []string{"t"}, TTL: ttl}); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				var ready atomic.Int32
				together := func(f func()) {
					defer wg.Done()
					for ready.Add(1); ready.Load() < 2; {
						continue
					}
					f()
				}
				wg.Add(2)
				go together(func() { remove(s) })
				go together(func() {
					_ = s.Set("k", &StringValue{Data: []byte("2")}, SetOptions{Tags: []string{"t"}})
				})
				wg.Wait()
				_, live := s.Get("k")
				if tagged := slices.Contains(s.GetTagIndex().GetKeys("t"), "k"); tagged != live {
					t.Fatalf("live %v, found through its tag %v", live, tagged)
				}
			}
		})
	}
}
