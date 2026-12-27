package store

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/hashslot"
)

// recountMemory is what memory tracking should report for s: the histogram
// of its keys' charged memory per keysizes type and each slot's sum.
func recountMemory(s *Store) (KeysizeHist, map[int]int64) {
	var h KeysizeHist
	slots := map[int]int64{}
	for _, sh := range &s.shards {
		sh.mu.RLock()
		for key, e := range sh.data.all() {
			w := e.accounted.Load()
			if t := memTypeOf(w); t >= 0 {
				h[t][memBin(w&chargeMask)]++
			}
			slots[hashslot.Key(key)] += w & chargeMask
		}
		sh.mu.RUnlock()
	}
	return h, slots
}

// Memory tracking counts what a shard holds when it starts and follows every
// write, in-place change, delete and flush after it, and when tracking goes
// off and on again it starts over from what the shards hold.
func TestMemoryTrackingMatchesRecount(t *testing.T) {
	SetMemoryTracking(false)
	defer SetMemoryTracking(false)
	s := NewStore()
	s.EnableSlotIndex()
	rng := rand.New(rand.NewSource(1))
	key := func() string { return "k" + strconv.Itoa(rng.Intn(300)) }

	check := func(step int) {
		t.Helper()
		got, ok := s.MemoryHistogram()
		if !ok {
			t.Fatalf("step %d: tracking is on but MemoryHistogram says off", step)
		}
		want, slots := recountMemory(s)
		if got != want {
			t.Fatalf("step %d: histogram %v, recount %v", step, got, want)
		}
		if !s.SyncSlotMemory() {
			t.Fatalf("step %d: SyncSlotMemory says off", step)
		}
		for slot := range hashslot.Count {
			if n := s.SlotMemory(slot); n != slots[slot] {
				t.Fatalf("step %d: slot %d memory %d, recount %d", step, slot, n, slots[slot])
			}
		}
	}

	// Keys written before tracking starts are counted when it starts.
	for i := range 50 {
		if err := s.Set("pre"+strconv.Itoa(i), &StringValue{Data: []byte(strings.Repeat("x", i*7))}, SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.MemoryHistogram(); ok {
		t.Fatal("MemoryHistogram reports while tracking is off")
	}
	SetMemoryTracking(true)
	check(-1)

	for step := range 3000 {
		k := key()
		switch op := rng.Intn(10); {
		case op < 3:
			err := s.Set(k, &StringValue{Data: []byte(strings.Repeat("v", rng.Intn(3000)))}, SetOptions{})
			if err != nil {
				t.Fatal(err)
			}
		case op == 3:
			n := rng.Intn(40) + 1
			elems := make([][]byte, n)
			for i := range elems {
				elems[i] = []byte(strings.Repeat("e", rng.Intn(50)))
			}
			if err := s.Set(k, NewListFrom(elems), SetOptions{}); err != nil {
				t.Fatal(err)
			}
		case op == 4:
			fields := map[string][]byte{}
			for i := range rng.Intn(30) + 1 {
				fields["f"+strconv.Itoa(i)] = []byte(strings.Repeat("h", rng.Intn(100)))
			}
			if err := s.Set(k, NewHashFrom(fields), SetOptions{}); err != nil {
				t.Fatal(err)
			}
		case op == 5:
			// An in-place change, charged when the key is reaccounted.
			if e, ok := s.Get(k); ok {
				switch v := e.Value.(type) {
				case *HashValue:
					v.SetField("x"+strconv.Itoa(rng.Intn(100)), []byte(strings.Repeat("y", rng.Intn(500))))
				case *ListValue:
					v.PushBack([]byte(strings.Repeat("z", rng.Intn(500))))
				}
				s.Reaccount(k)
			}
		case op < 8:
			s.Delete(k)
		case op == 8 && rng.Intn(100) == 0:
			s.Flush()
		case op == 9 && rng.Intn(150) == 0:
			// Off: shards forget at their next write or read. On again:
			// they count their keys afresh.
			SetMemoryTracking(false)
			for range 20 {
				s.Delete(key())
				s.Set(key(), &StringValue{Data: []byte("off")}, SetOptions{})
			}
			SetMemoryTracking(true)
		}
		if step%50 == 49 {
			check(step)
		}
	}
	check(3000)
}
