package store

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPlanIntegerFrozenTTL(t *testing.T) {
	s := NewStore()
	dbs := NewDatabases(s, 1)
	defer dbs.FreezeExpiry(1000)()
	for _, at := range []int64{1001, 1500} {
		if err := s.SetText("k", []byte("1"), SetOptions{ExpireAtMS: at}); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyValuePlan("k", func(Value) (ValuePlan, error) { return PlanInteger(2), nil }); err != nil {
			t.Fatal(err)
		}
		if got := s.TTLMillis("k"); got != at-1000 {
			t.Errorf("expiry %d: TTL %d, want %d", at, got, at-1000)
		}
	}
}

// An integer installed by PlanInteger is the string SET would have stored:
// same value, encoding and memory, with the key's expiry and tags kept.
func TestPlanIntegerMatchesStoredString(t *testing.T) {
	for _, key := range []string{"", "k", strings.Repeat("k", inlineKeyMax), strings.Repeat("k", inlineKeyMax+1)} {
		for _, n := range []int64{0, -1, 7, math.MaxInt64, math.MinInt64} {
			planned, set := NewStore(), NewStore()
			install := func() {
				if err := planned.ApplyValuePlan(key, func(Value) (ValuePlan, error) { return PlanInteger(n), nil }); err != nil {
					t.Fatal(err)
				}
			}
			install()
			text := strconv.FormatInt(n, 10)
			if err := set.Set(key, NewCompactString([]byte(text), StringEncAuto), SetOptions{}); err != nil {
				t.Fatal(err)
			}
			got, ok := planned.Get(key)
			want, _ := set.Get(key)
			if !ok {
				t.Fatalf("key of %d bytes: not stored", len(key))
			}
			gb, ge, _ := StringOf(got.Value())
			_, we, _ := StringOf(want.Value())
			if string(gb) != text || ge != we {
				t.Fatalf("key of %d bytes: %q enc %d, want %q enc %d", len(key), gb, ge, text, we)
			}
			if a, b := planned.MemUsage(), set.MemUsage(); a != b {
				t.Fatalf("key of %d bytes, %d: memory %d, want %d", len(key), n, a, b)
			}

			if err := planned.Set(key, NewCompactString([]byte("1"), StringEncAuto), SetOptions{TTL: time.Hour, Tags: []string{"a"}}); err != nil {
				t.Fatal(err)
			}
			before, _ := planned.Get(key)
			at := before.ExpiresAt.Load()
			install()
			after, _ := planned.Get(key)
			if after.ExpiresAt.Load() != at || len(after.TagList()) != 1 {
				t.Fatalf("key of %d bytes: expiry %d tags %v, want %d and the tag", len(key), after.ExpiresAt.Load(), after.TagList(), at)
			}
		}
	}
}
