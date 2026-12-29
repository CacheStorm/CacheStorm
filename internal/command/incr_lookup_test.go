package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// INCR and its kin look their key up to write it: like Redis they count
// neither a keyspace hit nor a miss, and they keep the key's expiry and tags.
func TestIncrLooksItsKeyUpToWrite(t *testing.T) {
	s := store.NewStore()
	long := strings.Repeat("k", 300)
	for _, key := range []string{"n", long} {
		if err := s.Set(key, &store.StringValue{Data: []byte("5")}, store.SetOptions{Tags: []string{"tag"}, ExpireAtMS: 1 << 50}); err != nil {
			t.Fatal(err)
		}
		hits, misses := store.GlobalMetrics.TotalHits.Load(), store.GlobalMetrics.TotalMisses.Load()
		arg := []byte(key)
		ctx := newTestContext("INCR", [][]byte{arg}, s)
		if err := cmdINCR(ctx); err != nil {
			t.Fatal(err)
		}
		if h, m := store.GlobalMetrics.TotalHits.Load(), store.GlobalMetrics.TotalMisses.Load(); h != hits || m != misses {
			t.Fatalf("counted %d hits and %d misses", h-hits, m-misses)
		}
		// The store keeps no view of the argument.
		for i := range arg {
			arg[i] = 'x'
		}
		e, ok := s.Get(key)
		if !ok {
			t.Fatal("the key is gone")
		}
		if data, _ := stringValueOf(e.Value()); string(data) != "6" || e.ExpiresAt.Load() != 1<<50 || len(e.TagList()) != 1 || e.Key() != key {
			t.Fatalf("value %q, expiry %d, tags %q, key %.20q", data, e.ExpiresAt.Load(), e.TagList(), e.Key())
		}
	}
}

func TestParseRedisIntBounds(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "7": 7, "-7": -7, "999999999999999999": 999999999999999999, "-999999999999999999": -999999999999999999,
		"9223372036854775807": 9223372036854775807, "-9223372036854775808": -9223372036854775808,
	} {
		if got, ok := parseRedisInt([]byte(in)); !ok || got != want {
			t.Errorf("%q: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "-", "-0", "00", "01", "+1", " 1", "1 ", "1a", "9223372036854775808", "-9223372036854775809", "99999999999999999999", "123456789012345678901"} {
		if got, ok := parseRedisInt([]byte(in)); ok {
			t.Errorf("%q read as %d", in, got)
		}
	}
}
