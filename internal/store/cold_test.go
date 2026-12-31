package store

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func coldSample(kind string, n int) Value {
	switch kind {
	case "list":
		v := &ListValue{}
		for i := range n {
			v.PushBack(fmt.Appendf(nil, "element-%d", i))
		}
		return v
	case "hash":
		v := &HashValue{}
		for i := range n {
			v.SetField(fmt.Sprintf("f%d", i), fmt.Appendf(nil, "element-%d", i))
		}
		return v
	case "set":
		v := &SetValue{}
		for i := range n {
			v.AddMember(fmt.Sprintf("element-%d", i))
		}
		return v
	case "intset":
		v := &SetValue{}
		for i := range n {
			v.AddMember(fmt.Sprint(i*7 - 20))
		}
		return v
	case "zset":
		v := NewSortedSet(0)
		for i := range n {
			v.Add(fmt.Sprintf("element-%d", i), float64(i)/4)
		}
		return v
	case "json":
		text := `{"n":[1.5,-0.0,1e300],"i":[1,300],"u":18446744073709551615,"s":"é\"\n","o":{}`
		for i := range n {
			text += fmt.Sprintf(`,"k%d":{"a":%d}`, i, i)
		}
		return MustParseJSONValue(text + "}")
	}
	panic(kind)
}

var coldSamples = []string{"list", "hash", "set", "intset", "zset", "json"}

func describe(v Value) string {
	var b strings.Builder
	switch v := v.(type) {
	case *JSONValue:
		fmt.Fprint(&b, v.String(), v.Root.MemorySize(), v.Root.Vals()[0].form, v.Root.Vals()[1].form, v.Root.Vals()[2].Kind)
	case *ListValue:
		fmt.Fprint(&b, v.Encoding(), v.packedElems())
		for _, el := range v.Elements() {
			fmt.Fprintf(&b, " %q", el)
		}
	case *HashValue:
		fmt.Fprint(&b, v.big, v.Len())
		v.Range(func(f string, val []byte) bool { fmt.Fprintf(&b, " %q=%q", f, val); return true })
	case *SetValue:
		fmt.Fprint(&b, v.Encoding(), v.Card())
		v.Range(func(m string) bool { fmt.Fprintf(&b, " %q", m); return true })
	case *SortedSetValue:
		fmt.Fprint(&b, v.big, v.Card())
		for _, e := range v.GetSortedRange(0, -1, true, false) {
			fmt.Fprintf(&b, " %q=%v", e.Member, e.Score)
		}
	}
	return b.String()
}

func recounted(v Value) int64 {
	switch v := v.(type) {
	case *HashValue:
		return v.RecountSize()
	case *SetValue:
		return v.RecountSize()
	case *SortedSetValue:
		return v.RecountSize()
	}
	return v.SizeOf()
}

func shardsUsage(s *Store) (n int64) {
	for _, sh := range &s.shards {
		n += sh.MemUsage()
	}
	return n
}

func TestColdCollectionsComeBackAsTheyWere(t *testing.T) {
	for _, kind := range coldSamples {
		for _, n := range []int{1, 3, 10, 20} {
			for _, key := range []string{"", "k", strings.Repeat("long", 28)} {
				s := NewStore()
				if err := s.Set(key, coldSample(kind, n), SetOptions{Tags: []string{"t"}, TTL: time.Hour}); err != nil {
					t.Fatal(err)
				}
				shard := s.GetShard(key)
				before, _ := shard.Get(key)
				held := before.Value()
				want, size, deadline, access := describe(held), shard.MemUsage(), before.ExpiresAt.Load(), before.LastAccess()
				if s.CoolNow(60) != 0 {
					t.Fatalf("%s: cooled a key just used", kind)
				}
				if got := s.CoolNow(0); got != 1 {
					t.Fatalf("%s of %d under a key of %d: cooled %d keys", kind, n, len(key), got)
				}
				cold, _ := shard.Get(key)
				if !cold.Cold() || cold.Key() != key {
					t.Fatalf("%s: entry %q, cold %v", kind, cold.Key(), cold.Cold())
				}
				if got := describe(cold.Value()); got != want {
					t.Fatalf("%s cold:\n got %s\nwant %s", kind, got, want)
				}
				if got := shard.MemUsage(); got >= size {
					t.Errorf("%s of %d: charged %d cold, %d before", kind, n, got, size)
				}
				if c, ok := held.(interface{ IsDead() bool }); ok && !c.IsDead() {
					t.Errorf("%s: the value a writer may hold is not dead", kind)
				}
				if timed := shard.vol.get(key); timed != cold {
					t.Errorf("%s: the table of expiries has another entry", kind)
				}
				warm, ok := s.Get(key)
				if !ok || warm.Cold() || warm.Value() != warm.Value() {
					t.Fatalf("%s: Get returned a cold entry", kind)
				}
				if got := describe(warm.Value()); got != want {
					t.Fatalf("%s warm:\n got %s\nwant %s", kind, got, want)
				}
				// The Get above counts as an access, maybe in the next second.
				if since := warm.LastAccess() - access; since < 0 || since > 5 {
					t.Errorf("%s: last access moved by %d seconds", kind, since)
				}
				if warm.ExpiresAt.Load() != deadline || !slices.Equal(warm.TagList(), []string{"t"}) {
					t.Errorf("%s: expiry or tags changed", kind)
				}
				if got := shard.MemUsage(); got != size && kind != "json" { // it may share its keys now
					t.Errorf("%s of %d: charged %d warm again, %d before", kind, n, got, size)
				}
				if got, want := warm.Value().SizeOf(), recounted(warm.Value()); got != want {
					t.Errorf("%s: SizeOf %d, counted %d", kind, got, want)
				}
				if timed := shard.vol.get(key); timed != warm {
					t.Errorf("%s: the table of expiries has another entry", kind)
				}
			}
		}
	}
}

func TestWhatDoesNotGoCold(t *testing.T) {
	s := NewStore()
	set := func(key string, v Value) {
		if err := s.Set(key, v, SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	set("text", &StringValue{Data: []byte("v")})
	for _, kind := range coldSamples {
		set("big "+kind, coldSample(kind, 300))
	}
	set(strings.Repeat("k", inlineKeyMax+1), coldSample("list", 3))
	timed := coldSample("hash", 3).(*HashValue)
	timed.SetFieldExpireAt("f1", time.Now().Add(time.Hour).UnixMilli())
	set("timed", timed)
	busy := coldSample("zset", 3).(*SortedSetValue)
	set("busy", busy)
	busy.RLock()
	if n := s.CoolNow(0); n != 0 {
		t.Errorf("cooled %d keys", n)
	}
	busy.RUnlock()
	if n := s.CoolNow(0); n != 1 {
		t.Errorf("cooled %d keys once the reader was done, want 1", n)
	}
}

func TestColdStoreAnswersAsAWarmOne(t *testing.T) {
	for seed := range int64(6) {
		r := rand.New(rand.NewSource(seed))
		a, b := NewStore(), NewStore()
		both := func(fn func(s *Store) string) {
			t.Helper()
			if x, y := fn(a), fn(b); x != y {
				t.Fatalf("seed %d:\n cold %s\n warm %s", seed, x, y)
			}
		}
		for range 6000 {
			kind := coldSamples[r.Intn(len(coldSamples))]
			key := fmt.Sprint(kind, r.Intn(4))
			m := fmt.Sprint(r.Intn(40) - 10)
			if kind != "intset" {
				m = strings.Repeat("m", r.Intn(12)) + m
			}
			op, score := r.Intn(10), float64(r.Intn(50))/2
			switch {
			case op == 0:
				a.CoolNow(0)
			case op == 1:
				both(func(s *Store) string { return fmt.Sprint(s.Delete(key)) })
			case op == 2:
				other := fmt.Sprint(kind, r.Intn(4))
				replace := r.Intn(2) == 0
				both(func(s *Store) string {
					return fmt.Sprint(s.Transfer(key, s, other, TransferOptions{Copy: score > 10, Replace: replace}))
				})
			case op == 3 && kind != "list" && kind != "hash" && kind != "zset":
				both(func(s *Store) string { return fmt.Sprint(s.moveSetMember(key, fmt.Sprint(kind, 0), m)) })
			case op < 7:
				both(func(s *Store) string {
					v, _, err := s.GetOrCreate(key, func() Value {
						switch kind {
						case "list":
							return &ListValue{}
						case "hash":
							return &HashValue{}
						case "zset":
							return &SortedSetValue{}
						}
						return &SetValue{}
					})
					if err != nil {
						return err.Error()
					}
					switch v := v.(type) {
					case *ListValue:
						v.PushFront([]byte(m))
						v.PushBack([]byte(m))
					case *HashValue:
						v.SetField(m, []byte(key))
					case *SetValue:
						v.AddMember(m)
					case *SortedSetValue:
						v.Add(m, score)
					}
					s.Reaccount(key)
					return describe(v)
				})
			default:
				both(func(s *Store) string {
					e, ok := s.GetForWrite(key)
					if !ok {
						return "none"
					}
					switch v := e.Value().(type) {
					case *ListValue:
						if v.Len() > 0 {
							v.pop(1, true)
						}
					case *HashValue:
						v.DeleteField(m)
					case *SetValue:
						v.RemoveMember(m)
					case *SortedSetValue:
						v.Remove(m)
					}
					s.Reaccount(key)
					s.DeleteIfEmpty(key, e.Value())
					return describe(e.Value())
				})
			}
		}
		for _, kind := range coldSamples {
			for i := range 4 {
				both(func(s *Store) string {
					if e, ok := s.Get(fmt.Sprint(kind, i)); ok {
						return describe(e.Value())
					}
					return "none"
				})
			}
		}
		if x, y := shardsUsage(a), shardsUsage(b); x != y {
			t.Errorf("seed %d: charged %d, without cooling %d", seed, x, y)
		}
	}
}

func TestCoolingLosesNoWrite(t *testing.T) {
	s := NewStore()
	var stop atomic.Bool
	var writers, others sync.WaitGroup
	const each = 3000
	for w := range 4 {
		writers.Go(func() {
			for i := range each {
				key := fmt.Sprint("n", i%8)
				if _, err := s.AddSetMembers(key, []string{fmt.Sprint(w, "-", i)}); err != nil {
					t.Error(err)
				}
				if i%200 == 0 {
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	others.Go(func() {
		for !stop.Load() {
			s.CoolNow(0)
		}
	})
	others.Go(func() {
		for !stop.Load() {
			s.ForEachLive(func(_ string, e *Entry) error { //nolint:errcheck // the callback never fails
				if v, ok := e.Value().(*SetValue); ok {
					v.RLock()
					v.Range(func(m string) bool { return m != "" })
					v.RUnlock()
				}
				return nil
			})
		}
	})
	writers.Wait()
	stop.Store(true)
	others.Wait()
	total := 0
	for i := range 8 {
		e, _ := s.Get(fmt.Sprint("n", i))
		total += e.Value().(*SetValue).Card()
	}
	if total != 4*each {
		t.Errorf("%d members, want %d", total, 4*each)
	}
}
