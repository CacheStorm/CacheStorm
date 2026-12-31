package store

import (
	"fmt"
	"sync"
	"testing"
)

// Prefetch may run beside writes that split tables, replace and delete
// entries, and takes any keys there may be.
func TestPrefetchBesideWrites(t *testing.T) {
	s := NewStore()
	keys := make([][]byte, 200)
	for i := range keys {
		keys[i] = []byte(fmt.Sprint("k", i*97))
	}
	s.Prefetch(nil)
	s.Prefetch([][]byte{nil, {}, []byte("missing")})
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 15000 {
				key := fmt.Sprint("k", (i*31+w)%20000)
				switch i % 7 {
				case 0:
					s.Delete(key)
				case 1:
					if _, _, err := s.addSetMembers(key, []string{"m"}, true); err != nil && err != ErrWrongType {
						t.Error(err)
					}
				case 2:
					if _, err := s.ApplyHashPairs(key, false, [][]byte{[]byte(fmt.Sprint("f", i%3)), []byte("v")}); err != nil && err != ErrWrongType {
						t.Error(err)
					}
				case 3:
					a := NewScoreAdd()
					a.Scores = append(a.Scores, float64(i%9))
					if err := s.AddScores(key, a, [][]byte{nil, []byte("m")}); err != nil && err != ErrWrongType {
						t.Error(err)
					}
					a.Free()
				default:
					if err := s.Set(key, NewCompactString([]byte("text"), StringEncAuto), SetOptions{}); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for i := 0; ; i++ {
		select {
		case <-done:
			if n := s.KeyCount(); n < 256*prefetchShardKeys {
				t.Fatalf("%d keys: Prefetch gave up at the first", n)
			}
			return
		default:
			s.Prefetch(keys[i%100:])
		}
	}
}
