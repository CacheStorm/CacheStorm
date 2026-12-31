package store

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync/atomic"
	"testing"
)

func setsField(val []byte) func([]byte, bool, []byte) ([]byte, error) {
	return func([]byte, bool, []byte) ([]byte, error) { return val, nil }
}

func TestHashPlanPreservesIdentityAndMetadata(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(2048, EvictionNoEviction, 70, 90, 5)
	hash := NewHashFrom(map[string][]byte{"a": make([]byte, 600), "b": make([]byte, 600)})
	if err := s.Set("h", hash, SetOptions{Tags: []string{"tag"}, ExpireAtMS: 4102444800000}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get("h")
	usage := s.MemUsage()
	err := s.ApplyHashField("h", "b", setsField(nil))
	if err == nil {
		err = s.ApplyHashField("h", "a", setsField(make([]byte, 1200)))
	}
	after, _ := s.Get("h")
	if err != nil || after != before || after.Value() != hash || s.MemUsage() != usage || after.ExpiresAt.Load() != 4102444800000 || len(after.TagList()) != 1 {
		t.Fatalf("replacement changed identity/metadata/budget: %v", err)
	}
	requireBatchAccountingX(t, s)
}

func TestHashPlanUnlocksOnEveryExit(t *testing.T) {
	for _, mode := range []string{"error", "oom", "wrongtype", "longkey"} {
		t.Run(mode, func(t *testing.T) {
			s := NewStore()
			s.ConfigureMemory(1024, EvictionNoEviction, 70, 90, 5)
			hash := NewHashFrom(map[string][]byte{"f": []byte("kept")})
			key := "h"
			if mode == "wrongtype" {
				if err := s.Set(key, &StringValue{Data: []byte("kept")}, SetOptions{}); err != nil {
					t.Fatal(err)
				}
			} else if err := s.Set(key, hash, SetOptions{}); err != nil {
				t.Fatal(err)
			}
			if mode == "longkey" {
				key = string(make([]byte, MaxKeySize+1))
			}
			err := s.ApplyHashField(key, "g", func([]byte, bool, []byte) ([]byte, error) {
				if mode == "error" {
					return nil, ErrKeyNotFound
				}
				n := 1
				if mode == "oom" {
					n = 2048
				}
				return make([]byte, n), nil
			})
			if err == nil {
				t.Fatalf("mode %s: %v", mode, err)
			}
			if !hash.mu.TryLock() {
				t.Fatal("hash lock leaked")
			}
			hash.mu.Unlock()
			if _, ok := s.Get("h"); !ok {
				t.Fatal("source changed")
			}
			requireBatchAccountingX(t, s)
		})
	}
}

func TestHashPlanHoldsValueLockThroughAdmission(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(1024, EvictionNoEviction, 70, 90, 5)
	hash := NewHashFrom(map[string][]byte{"f": []byte("old")})
	if err := s.Set("h", hash, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.ApplyHashField("h", "f", func(old []byte, _ bool, buf []byte) ([]byte, error) {
			close(entered)
			<-release
			return append(append(buf, old...), " new"...), nil
		})
	}()
	<-entered
	if hash.mu.TryLock() {
		hash.mu.Unlock()
		t.Error("other writer entered during preparation")
	}
	shard := s.shards[s.shardIndex("h")]
	if shard.mu.TryRLock() {
		shard.mu.RUnlock()
		t.Error("entry could be replaced during preparation")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	entry, _ := s.Get("h")
	if entry.Value() != hash || string(hash.Field("f")) != "old new" {
		t.Fatal("identity/data changed")
	}
	if !hash.mu.TryLock() {
		t.Fatal("lock retained after commit")
	}
	hash.mu.Unlock()
	requireBatchAccountingX(t, s)
}

func TestHashPlanReservesSharedBudgetAcrossDatabases(t *testing.T) {
	s := NewStore()
	// A hash of one 600-byte field costs about 860 bytes: two fit.
	s.ConfigureMemory(2000, EvictionNoEviction, 70, 90, 5)
	dbs := NewDatabases(s, 2)
	start := make(chan struct{})
	results := make(chan error, 16)
	var applied atomic.Int64
	for i := 0; i < 16; i++ {
		go func(i int) {
			<-start
			results <- dbs.DB(i%2).ApplyHashField(fmt.Sprintf("h%d", i), "f", func([]byte, bool, []byte) ([]byte, error) {
				applied.Add(1)
				return make([]byte, 600), nil
			})
		}(i)
	}
	close(start)
	wins := 0
	for i := 0; i < 16; i++ {
		if err := <-results; err == nil {
			wins++
		} else if !errors.Is(err, ErrMemoryLimit) {
			t.Fatal(err)
		}
	}
	if wins != 2 || applied.Load() != 16 {
		t.Fatalf("wins=%d preparations=%d", wins, applied.Load())
	}
	total := dbs.DB(0).MemUsage() + dbs.DB(1).MemUsage()
	if total != s.MemoryTracker().Usage() || !s.MemoryTracker().withinLimit(total) {
		t.Fatalf("total=%d tracker=%d", total, s.MemoryTracker().Usage())
	}
}

func TestHashPlanEvictionReentersAndReselects(t *testing.T) {
	s := NewStore()
	victimKey := keyApart(s, "h")
	// The hash and the victim fit; a 400-byte field does not without
	// evicting the victim.
	s.ConfigureMemory(1060, EvictionAllKeysLRU, 70, 90, 128)
	if err := s.Set("h", NewHashFrom(map[string][]byte{"f": []byte("old")}), SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(victimKey, &StringValue{Data: make([]byte, 400)}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	victim, _ := s.Get(victimKey)
	victim.SetIdleSeconds(1 << 30)
	callbacks := 0
	s.SetHooks(StoreHooks{OnEvict: func(key string, _ interface{}) {
		callbacks++
		if key != victimKey {
			t.Errorf("victim=%s", key)
		}
		if err := s.ApplyHashField("h", "f", setsField([]byte("callback"))); err != nil {
			t.Error(err)
		}
	}})
	preparations := 0
	err := s.ApplyHashField("h", "g", func([]byte, bool, []byte) ([]byte, error) {
		preparations++
		return make([]byte, 400), nil
	})
	if entry, ok := s.Get("h"); !ok || string(entry.Value().(*HashValue).Field("f")) != "callback" {
		t.Error("stale hash after callback")
	}
	if err != nil || callbacks != 1 || preparations < 2 || s.Exists(victimKey) {
		t.Fatalf("err=%v callbacks=%d prepare=%d", err, callbacks, preparations)
	}
	requireBatchAccountingX(t, s)
}

func TestApplyHashPairsLastValueWinsAndCountsNewFields(t *testing.T) {
	s := NewStore()
	args := [][]byte{[]byte("f"), []byte("1"), []byte("g"), []byte("2"), []byte("f"), []byte("3")}
	if added, err := s.ApplyHashPairs("h", false, args); err != nil || added != 2 {
		t.Fatalf("added = %d, %v; want 2", added, err)
	}
	var many [][]byte
	for i := 0; i < 20; i++ {
		many = append(many, []byte("k"+string(rune('a'+i%5))), []byte{byte('0' + i%10)})
	}
	if added, err := s.ApplyHashPairs("h", false, many); err != nil || added != 5 {
		t.Fatalf("added with 20 pairs over 5 fields = %d, %v; want 5", added, err)
	}
	e, _ := s.Get("h")
	h := e.Value().(*HashValue)
	h.RLock()
	f, ka := string(h.Field("f")), string(h.Field("ka"))
	h.RUnlock()
	if f != "3" || ka != "5" {
		t.Fatalf("f=%q ka=%q, want the last values 3 and 5", f, ka)
	}
	if added, _ := s.ApplyHashPairs("h", true, [][]byte{[]byte("f"), []byte("x")}); added != 0 {
		t.Fatal("NX overwrote an existing field")
	}
	h.RLock()
	want := h.RecountSize()
	h.RUnlock()
	if _, ok := h.size.load(); !ok || h.SizeOf() != want {
		t.Fatalf("tracked size %d, recomputed %d", h.SizeOf(), want)
	}
}

func TestHashFieldWritesInEveryForm(t *testing.T) {
	for _, fields := range []int{20, 100, 300, 2000} {
		t.Run(strconv.Itoa(fields), func(t *testing.T) {
			s, model := NewStore(), map[string]string{}
			rng := rand.New(rand.NewPCG(7, uint64(fields)))
			seen := map[hashForm]bool{}
			for step := range 6000 {
				field := fmt.Sprintf("f%d", rng.IntN(fields))
				val := bytes.Repeat([]byte{byte('a' + step%26)}, rng.IntN(30))
				if step > 5000 && rng.IntN(100) == 0 {
					val = bytes.Repeat(val, 60)
				}
				if rng.IntN(2) == 0 {
					was, set := model[field]
					err := s.ApplyHashField("h", field, func(old []byte, ok bool, buf []byte) ([]byte, error) {
						if ok != set || string(old) != was {
							t.Fatalf("step %d: %s was %q %v, want %q %v", step, field, old, ok, was, set)
						}
						return append(buf, val...), nil
					})
					if err != nil {
						t.Fatal(err)
					}
				} else if _, err := s.ApplyHashPairs("h", false, [][]byte{[]byte(field), val}); err != nil {
					t.Fatal(err)
				}
				model[field] = string(val)
				e, _ := s.Get("h")
				h := e.Value().(*HashValue)
				seen[h.form()] = true
				if got, ok := h.Get(field); !ok || string(got) != model[field] {
					t.Fatalf("step %d: %s = %q, want %q", step, field, got, model[field])
				}
				if step%500 != 499 {
					continue
				}
				if h.Len() != len(model) || h.SizeOf() != h.RecountSize() {
					t.Fatalf("step %d: %d fields of %d, size %d of %d", step, h.Len(), len(model), h.SizeOf(), h.RecountSize())
				}
				for f, want := range model {
					if string(h.Field(f)) != want {
						t.Fatalf("step %d: %s = %q, want %q", step, f, h.Field(f), want)
					}
				}
			}
			if fields == 300 && len(seen) != 3 {
				t.Fatalf("went through the forms %v, want all three", seen)
			}
			requireBatchAccountingX(t, s)
		})
	}
}

func TestHashFieldKeepsAnExpiryAndDropsAPassedOne(t *testing.T) {
	s := NewStore()
	if err := s.ApplyHashField("h", "f", setsField([]byte("1"))); err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get("h")
	h := e.Value().(*HashValue)
	h.Lock()
	h.SetFieldExpireAt("f", 4102444800000)
	h.Unlock()
	if err := s.ApplyHashField("h", "f", setsField([]byte("22"))); err != nil {
		t.Fatal(err)
	}
	if at := h.FieldExpireAt("f"); at != 4102444800000 || h.SizeOf() != h.RecountSize() {
		t.Fatalf("expiry %d, size %d of %d", at, h.SizeOf(), h.RecountSize())
	}
	s.passiveExpiry.Store(true)
	h.Lock()
	h.SetFieldExpireAt("f", 1)
	h.Unlock()
	err := s.ApplyHashField("h", "f", func(_ []byte, ok bool, _ []byte) ([]byte, error) {
		if ok {
			t.Error("an expired value was handed on")
		}
		return []byte("3"), nil
	})
	if err != nil || h.FieldExpireAt("f") != 0 || string(h.Field("f")) != "3" || h.SizeOf() != h.RecountSize() {
		t.Fatalf("%v: expiry %d, value %q, size %d of %d", err, h.FieldExpireAt("f"), h.Field("f"), h.SizeOf(), h.RecountSize())
	}
}
