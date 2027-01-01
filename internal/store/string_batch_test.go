package store

import (
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
)

func requireBatchAccountingX(t *testing.T, s *Store) {
	t.Helper()
	if s.memTracker != nil && s.memTracker.Usage() != s.MemUsage() {
		t.Fatalf("tracker=%d store=%d", s.memTracker.Usage(), s.MemUsage())
	}
}

func TestStringBatchFinalFootprintX(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(2048, EvictionNoEviction, 70, 90, 5)
	for _, key := range []string{"a", "b"} {
		if err := s.Set(key, &StringValue{Data: make([]byte, 600)}, SetOptions{Tags: []string{"old"}, ExpireAtMS: 4102444800000}); err != nil {
			t.Fatal(err)
		}
	}
	before := s.MemUsage()
	if ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, 1200)}, {"b", nil}}, false); !ok || err != nil {
		t.Fatalf("neutral batch: %v %v", ok, err)
	}
	if s.MemUsage() >= before || len(s.GetTagIndex().GetKeys("old")) != 0 {
		t.Fatalf("tags/accounting not cleared: %d -> %d", before, s.MemUsage())
	}
	for _, key := range []string{"a", "b"} {
		e, ok := s.Get(key)
		if !ok || e.ExpiresAt.Load() != 0 || len(e.TagList()) != 0 {
			t.Fatalf("replacement metadata: %s %+v", key, e)
		}
	}
	requireBatchAccountingX(t, s)
}

func TestStringBatchBudgetBoundaryAndFailureX(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(1024, EvictionNoEviction, 70, 90, 5)
	fit := 972 - (footprintOf("a", &StringValue{Data: make([]byte, 500)}) - 500) - footprintOf("b", &StringValue{})
	if ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, fit)}, {"b", nil}}, false); !ok || err != nil {
		t.Fatalf("972-byte control: %v %v", ok, err)
	}
	version := s.WatchKey("a")
	defer s.UnwatchKey("a")
	before, _ := s.Get("a")
	for i := 0; i < 3; i++ {
		if ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, fit+1)}, {"b", nil}}, false); ok || !errors.Is(err, ErrMemoryLimit) {
			t.Fatalf("973-byte rejection: %v %v", ok, err)
		}
		entry, _ := s.Get("a")
		if entry != before || s.MemUsage() != 972 || s.GetVersion("a") != version {
			t.Fatal("failed batch changed source or WATCH")
		}
	}
	requireBatchAccountingX(t, s)
}

func TestStringBatchDuplicatesValidationAndNX(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(1024, EvictionNoEviction, 70, 90, 5)
	if ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, 2048)}, {"a", []byte("last")}}, true); !ok || err != nil {
		t.Fatalf("last duplicate controls final footprint: %v %v", ok, err)
	}
	e, _ := s.Get("a")
	if e.Value().String() != "last" || s.MemUsage() != footprintOf("a", &StringValue{Data: []byte("last")}) {
		t.Fatalf("duplicate result: %v usage=%d", e.Value(), s.MemUsage())
	}
	version := s.WatchKey("a")
	defer s.UnwatchKey("a")
	if ok, err := s.SetStringBatch([]StringPair{{"b", []byte("new")}, {"a", []byte("overwrite")}}, true); ok || err != nil || s.Exists("b") || s.GetVersion("a") != version {
		t.Fatalf("NX no-op: %v %v", ok, err)
	}
	for _, key := range []string{strings.Repeat("x", MaxKeySize+1)} {
		if ok, err := s.SetStringBatch([]StringPair{{"b", []byte("new")}, {key, nil}}, false); ok || err == nil || s.Exists("b") {
			t.Fatalf("late invalid key: %v %v", ok, err)
		}
	}
	if ok, err := s.SetStringBatch(nil, false); ok || err != nil {
		t.Fatalf("empty batch: %v %v", ok, err)
	}
	requireBatchAccountingX(t, s)
}

func TestStringBatchExpiredAndLoadingX(t *testing.T) {
	for _, loading := range []bool{false, true} {
		s := NewStore()
		s.ConfigureMemory(1024, EvictionNoEviction, 70, 90, 5)
		if err := s.Set("a", &StringValue{Data: []byte("old")}, SetOptions{ExpireAtMS: 1, Tags: []string{"expired"}}); err != nil {
			t.Fatal(err)
		}
		if loading {
			s.BeginLoading()
		}
		ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, 1200)}, {"b", nil}}, false)
		if loading {
			s.EndLoading()
			if !ok || err != nil || s.MemUsage() != footprintOf("a", &StringValue{Data: make([]byte, 1200)})+footprintOf("b", &StringValue{}) || len(s.GetTagIndex().GetKeys("expired")) != 0 {
				t.Fatalf("historical load: %v %v usage=%d", ok, err, s.MemUsage())
			}
		} else if ok || !errors.Is(err, ErrMemoryLimit) || s.Exists("a") || s.Exists("b") {
			t.Fatalf("expired cleanup and rejection: %v %v", ok, err)
		}
		requireBatchAccountingX(t, s)
	}
}

func TestStringBatchConcurrentAdmissionX(t *testing.T) {
	for _, nx := range []bool{false, true} {
		s := NewStore()
		s.ConfigureMemory(2048, EvictionNoEviction, 70, 90, 5)
		start := make(chan struct{})
		type result struct {
			ok  bool
			err error
		}
		results := make(chan result, 2)
		for _, prefix := range []string{"a", "b"} {
			go func(prefix string) {
				<-start
				if nx {
					prefix = "a"
				}
				ok, err := s.SetStringBatch([]StringPair{{prefix + "1", make([]byte, 600)}, {prefix + "2", make([]byte, 600)}}, nx)
				results <- result{ok, err}
			}(prefix)
		}
		close(start)
		wins := 0
		for i := 0; i < 2; i++ {
			r := <-results
			if r.ok {
				wins++
			} else if nx && r.err != nil || !nx && !errors.Is(r.err, ErrMemoryLimit) {
				t.Fatalf("loser: %+v", r)
			}
		}
		if wins != 1 || s.KeyCount() != 2 || s.MemUsage() != 2*footprintOf("a1", &StringValue{Data: make([]byte, 600)}) {
			t.Fatalf("wins=%d keys=%d usage=%d", wins, s.KeyCount(), s.MemUsage())
		}
		requireBatchAccountingX(t, s)
	}
}

func TestStringBatchEvictionRechecksNX(t *testing.T) {
	s := NewStore()
	s.ConfigureMemory(1024, EvictionAllKeysLRU, 70, 90, 128)
	if err := s.Set("victim", &StringValue{Data: make([]byte, 600)}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	evictions := 0
	s.SetHooks(StoreHooks{OnEvict: func(key string, _ interface{}) {
		evictions++
		if key != "victim" {
			t.Errorf("victim=%s", key)
		}
		if err := s.Set("a", &StringValue{Data: []byte("from callback")}, SetOptions{}); err != nil {
			t.Error(err)
		}
	}})
	if ok, err := s.SetStringBatch([]StringPair{{"a", make([]byte, 300)}, {"b", make([]byte, 300)}}, true); ok || err != nil || evictions != 1 || s.Exists("b") {
		t.Fatalf("retry: ok=%v err=%v evictions=%d", ok, err, evictions)
	}
	e, _ := s.Get("a")
	if e.Value().String() != "from callback" {
		t.Fatal("overwrote concurrent NX destination")
	}
	requireBatchAccountingX(t, s)
}

// A batch does what setting the pairs one after the other does, whatever their
// number and however often a key is named.
func TestStringBatchIsItsPairsInTurn(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	s, want := NewStore(), map[string]string{}
	s.ConfigureMemory(1<<30, EvictionNoEviction, 70, 90, 5)
	for range 400 {
		pairs := make([]StringPair, 1+r.IntN([]int{3, 9, 40, 2000}[r.IntN(4)]))
		for i := range pairs {
			key := "k" + strconv.Itoa(r.IntN(3000))
			if r.IntN(20) == 0 {
				key += strings.Repeat("-", 120)
			}
			data := []byte(strings.Repeat(strconv.Itoa(r.IntN(10)), []int{0, 5, 60, 64, 65, 300}[r.IntN(6)]))
			pairs[i] = StringPair{key, data}
		}
		nx, xx := r.IntN(8) == 0, false
		if !nx {
			xx = r.IntN(8) == 0
		}
		stops := false
		for _, p := range pairs {
			_, there := want[p.Key]
			stops = stops || nx && there || xx && !there
		}
		ok, err := s.SetStringBatchOpts(pairs, BatchSetOptions{NX: nx, XX: xx})
		if err != nil || ok == stops {
			t.Fatalf("batch of %d, NX %v, XX %v: %v %v", len(pairs), nx, xx, ok, err)
		}
		if ok {
			for _, p := range pairs {
				want[p.Key] = string(p.Data)
			}
		}
		for _, p := range pairs {
			for i := range p.Data {
				p.Data[i] = '#'
			}
		}
		if r.IntN(10) == 0 {
			gone := "k" + strconv.Itoa(r.IntN(3000))
			s.Delete(gone)
			delete(want, gone)
		}
	}
	for k, v := range want {
		if e, ok := s.Get(k); !ok || e.Value().String() != v {
			t.Fatalf("%q is not what was last set", k)
		}
	}
	if int(s.KeyCount()) != len(want) {
		t.Fatalf("%d keys, want %d", s.KeyCount(), len(want))
	}
	requireBatchAccountingX(t, s)
}

func TestStringBatchOfVeryManyPairs(t *testing.T) {
	s := NewStore()
	pairs := make([]StringPair, 70000)
	for i := range pairs {
		pairs[i] = StringPair{"k" + strconv.Itoa(i%69000), []byte(strconv.Itoa(i))}
	}
	if ok, err := s.SetStringBatch(pairs, false); !ok || err != nil || s.KeyCount() != 69000 {
		t.Fatalf("%v %v, %d keys", ok, err, s.KeyCount())
	}
	for key, want := range map[string]string{"k0": "69000", "k999": "69999", "k1000": "1000"} {
		if e, ok := s.Get(key); !ok || e.Value().String() != want {
			t.Fatalf("%s is not %s", key, want)
		}
	}
}
