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

func TestTextsReplaceEachOtherAsTheFullPathDoes(t *testing.T) {
	fast, full := NewStore(), NewStore()
	for i, text := range []string{"1", "abc", "", "12345678901234567890", strings.Repeat("x", 60), strings.Repeat("y", 64), strings.Repeat("z", 1024), strings.Repeat("z", 5000), strings.Repeat("y", 300), "7"} {
		opts := SetOptions{}
		if i%2 == 1 {
			opts.ExpireAtMS = 4102444800000
		}
		if done := fast.replaceText("k", []byte(text), &opts); done != (i > 0) {
			t.Fatalf("text %d: replaced %v", i, done)
		}
		if i == 0 {
			if err := fast.SetText("k", []byte(text), opts); err != nil {
				t.Fatal(err)
			}
		}
		slow := opts
		slow.KeepTags = true
		if err := full.SetText("k", []byte(text), slow); err != nil {
			t.Fatal(err)
		}
		a, _ := fast.Get("k")
		b, _ := full.Get("k")
		got, gotEnc, _ := StringOf(a.Value())
		want, wantEnc, _ := StringOf(b.Value())
		if string(got) != text || string(want) != text || gotEnc != wantEnc || a.ExpiresAt.Load() != b.ExpiresAt.Load() || a.Key() != "k" {
			t.Fatalf("text %d: %q %v %d, want %q %v %d", i, got, gotEnc, a.ExpiresAt.Load(), want, wantEnc, b.ExpiresAt.Load())
		}
		if fast.MemUsage() != full.MemUsage() || fast.MemoryTracker() != nil && fast.MemoryTracker().Usage() != full.MemoryTracker().Usage() {
			t.Fatalf("text %d: %d bytes, want %d", i, fast.MemUsage(), full.MemUsage())
		}
	}
	if err := fast.SetText("tagged", []byte("1"), SetOptions{Tags: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := fast.SetText("tagged", []byte("2"), SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if keys := fast.GetTagIndex().GetKeys("a"); len(keys) != 0 {
		t.Fatalf("a SET without tags left the key under its tag: %v", keys)
	}
	if err := fast.Set("l", &ListValue{}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if fast.replaceText("l", []byte("1"), &SetOptions{}) || fast.replaceText("new", []byte("1"), &SetOptions{}) {
		t.Fatal("replaced what is no text")
	}
}

func TestRewriteTextKeepsExpiryAndLeavesTheRest(t *testing.T) {
	s := NewStore()
	add := func(old, buf []byte) ([]byte, bool) { return append(append(buf, old...), '+'), len(old) < 3 }
	if s.RewriteText("k", add) {
		t.Fatal("rewrote an absent key")
	}
	if err := s.SetText("k", []byte("1"), SetOptions{ExpireAtMS: 4102444800000}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1+", "1++", "1++"} {
		done := s.RewriteText("k", add)
		e, _ := s.Get("k")
		if got, _, _ := StringOf(e.Value()); string(got) != want || e.ExpiresAt.Load() != 4102444800000 {
			t.Fatalf("%q %v at %d, want %q", got, done, e.ExpiresAt.Load(), want)
		}
	}
	if err := s.SetText("gone", []byte("1"), SetOptions{ExpireAtMS: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetText("tagged", []byte("1"), SetOptions{Tags: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("l", &ListValue{}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"gone", "tagged", "l"} {
		if s.RewriteText(key, add) {
			t.Errorf("rewrote %s", key)
		}
	}
}
