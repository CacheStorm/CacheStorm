package store

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// writeSome runs one random write of each kind that changes a collection where
// it is, and returns what they answered.
func writeSome(t *testing.T, s *Store, r *rand.Rand) string {
	t.Helper()
	word := func(n int) []byte { return []byte(fmt.Sprintf("%0*d", 1+r.IntN(30), r.IntN(n))) }
	added, err := s.ApplyHashPairs("h", r.IntN(4) == 0, [][]byte{word(200), word(1000)})
	out := fmt.Sprint(added, err)
	more, err := s.ApplyHashPairs("h", false, [][]byte{word(200), word(1000), word(200), word(10)})
	out += fmt.Sprint(more, err)
	err = s.ApplyHashField("h", string(word(200)), func(old []byte, ok bool, buf []byte) ([]byte, error) {
		if len(old)%5 == 4 {
			return nil, errors.New("refused")
		}
		return append(append(buf, old...), 'x')[:min(len(old)+1, 9)], nil
	})
	out += fmt.Sprint(err)
	n, _, err := s.addSetMembers("s", []string{string(word(300)), string(word(300))}, true)
	out += fmt.Sprint(n, err)
	a := NewScoreAdd()
	a.Scores = append(a.Scores, float64(r.IntN(9)))
	err = s.AddScores("z", a, [][]byte{nil, word(300)})
	out += fmt.Sprint(a.Added, a.Updated, err)
	a.Free()
	n, err = s.PushList("l", [][]byte{word(300), word(9)}, r.IntN(2) == 0)
	out += fmt.Sprint(n, err)
	_, err = s.PushList("h", [][]byte{word(9)}, false)
	return out + fmt.Sprint(err)
}

// A key without an expiry takes the short way of applyCollectionOp and one
// with an expiry the long way. Both leave the same behind.
func TestCollectionOpWaysAgree(t *testing.T) {
	short, long := NewStore(), NewStore()
	short.ConfigureMemory(1<<30, EvictionNoEviction, 70, 85, 5)
	long.ConfigureMemory(1<<30, EvictionNoEviction, 70, 85, 5)
	for seed := range uint64(3) {
		a, b := rand.New(rand.NewPCG(seed, 1)), rand.New(rand.NewPCG(seed, 1))
		for i := range 300 {
			if got, want := writeSome(t, short, a), writeSome(t, long, b); got != want {
				t.Fatalf("write %d: %s, the long way %s", i, got, want)
			}
			for _, key := range []string{"h", "s", "z", "l"} {
				e, _ := long.GetShard(key).Get(key)
				e.SetExpiresAt(time.Now().Add(time.Hour).UnixMilli())
				x, _ := short.GetShard(key).Get(key)
				if got, want := describe(x.Value()), describe(e.Value()); got != want {
					t.Fatalf("write %d, %s:\n got %s\nwant %s", i, key, got, want)
				}
				if x.charge() != e.charge() {
					t.Fatalf("write %d, %s: charged %x, the long way %x", i, key, x.charge(), e.charge())
				}
				if e.LFUCount() == 0 || x.LFUCount() == 0 {
					t.Fatal("not counted as an access")
				}
			}
			if shardsUsage(short) != shardsUsage(long) || short.MemoryTracker().Usage() != shardsUsage(short) {
				t.Fatalf("write %d: shards %d and %d, tracker %d", i, shardsUsage(short), shardsUsage(long), short.MemoryTracker().Usage())
			}
		}
		short.Flush()
		long.Flush()
	}
}

// At the limit the short way does nothing itself: the write is refused, or
// another key is evicted for it.
func TestCollectionOpAtMemoryLimit(t *testing.T) {
	for _, policy := range []EvictionPolicy{EvictionNoEviction, EvictionAllKeysLRU} {
		s := NewStore()
		s.ConfigureMemory(200_000, policy, 70, 85, 5)
		refused := 0
		for i := range 3000 {
			key := fmt.Sprint("h", i%20)
			_, err := s.ApplyHashPairs(key, false, [][]byte{[]byte(fmt.Sprint("f", i)), make([]byte, 100)})
			if errors.Is(err, ErrMemoryLimit) {
				refused++
			} else if err != nil {
				t.Fatal(err)
			}
			if got := s.MemoryTracker().Usage(); got > 200_000 || got != shardsUsage(s) {
				t.Fatalf("write %d: %d bytes in use, shards %d", i, got, shardsUsage(s))
			}
		}
		if (refused > 0) != (policy == EvictionNoEviction) {
			t.Errorf("policy %v: %d writes refused", policy, refused)
		}
	}
}
