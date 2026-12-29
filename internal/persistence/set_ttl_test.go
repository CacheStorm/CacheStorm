package persistence

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/store"
)

// DUMP payloads of Redis 8.12.0, made by SADD and SPEXPIREAT as for
// TestRedis812SetTTLFile: a listpackex {b, 3, a} where b
// expires at 4102444800000 and 3 a second later, a hash table {a, b,
// "x"*70} where a and the long member expire, and a listpackex {q} whose
// member's expiry was removed.
const (
	far             = int64(4102444800000)
	redis812DumpLp  = "\x22\x00\xd8\xc3\x2c\xbb\x03\x00\x00\x25\x25\x00\x00\x00\x06\x00\x81\x62\x02\xf4\x00\xd8\xc3\x2c\xbb\x03\x00\x00\x09\x03\x01\xf4\xe8\xdb\xc3\x2c\xbb\x03\x00\x00\x09\x81\x61\x02\x00\x01\xff\x11\x00\x8b\xe7\x36\x92\xb0\xbc\x59\x31"
	redis812DumpHT  = "\x23\x00\xd8\xc3\x2c\xbb\x03\x00\x00\x03\x01\x01\x61\x06\xc3\x09\x40\x46\x01\x78\x78\xe0\x39\x00\x01\x78\x78\x00\x01\x62\x11\x00\xaf\x46\x29\xf3\xf8\x25\xed\xb0"
	redis812DumpNoX = "\x22\x00\x00\x00\x00\x00\x00\x00\x00\x0c\x0c\x00\x00\x00\x02\x00\x81\x71\x02\x00\x01\xff\x11\x00\x7e\x03\x64\x0b\x71\x83\x3a\xef"
)

func setTTLs(v *store.SetValue) string {
	v.RLock()
	defer v.RUnlock()
	var parts []string
	v.Range(func(m string) bool {
		parts = append(parts, fmt.Sprintf("%s:%d", m, v.MemberExpireAt(m)))
		return true
	})
	if v.Encoding() == "hashtable" {
		sortStrings(parts)
	}
	return v.Encoding() + " " + strings.Join(parts, " ")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestRedis812SetTTLDump(t *testing.T) {
	long := strings.Repeat("x", 70)
	for _, tc := range []struct {
		payload, want string
		same          bool
	}{
		{redis812DumpLp, fmt.Sprintf("listpackex b:%d 3:%d a:0", far, far+1000), true},
		{redis812DumpNoX, "listpackex q:0", true},
		{redis812DumpHT, fmt.Sprintf("hashtable a:%d b:0 %s:%d", far, long, far+5), false},
	} {
		v, err := DecodeDump([]byte(tc.payload))
		if err != nil {
			t.Fatal(err)
		}
		set := v.(*store.SetValue)
		if got := setTTLs(set); got != tc.want {
			t.Fatalf("decoded %s, want %s", got, tc.want)
		}
		out, err := EncodeDump(set)
		if err != nil {
			t.Fatal(err)
		}
		// A listpackex comes out byte for byte; a hash table's members in
		// another order than Redis' dict.
		if tc.same && !bytes.Equal(out, []byte(tc.payload)) {
			t.Fatalf("encoded %q\nwant    %q", out, tc.payload)
		}
		again, err := DecodeDump(out)
		if err != nil || setTTLs(again.(*store.SetValue)) != tc.want {
			t.Fatalf("round trip: %v %v", err, again)
		}
	}
	// A hash table without member expiries is a plain set.
	plain := store.NewLoadedSetWithTTLs([]string{"a", long}, []int64{0, 0}, false)
	if out, _ := EncodeDump(plain); out[0] != 2 || out[len(out)-10] != 11 {
		t.Fatalf("plain set encoded as type %d version %d", out[0], out[len(out)-10])
	}
}

// testdata/redis812-set-ttl.rdb is what Redis 8.12.0 sent a replica (SYNC)
// after: SADD lpex a b 3, SPEXPIREAT lpex 4102444800000 MEMBERS 1 b,
// SPEXPIREAT lpex 4102444801000 MEMBERS 1 3; SADD ht x*70 a b, SPEXPIREAT ht
// 4102444800000 MEMBERS 1 a, SPEXPIREAT ht 4102444800005 MEMBERS 1 x*70;
// SADD noexp q, SEXPIRE then SPERSIST of q; SADD past p keep, SPEXPIREAT
// past 1 MEMBERS 1 p (deleted); SADD old m n and m expiring 50ms later, the
// file made after that with active expiry off. The member past its expiry is
// loaded, as Redis does, for active expiry to remove.
func TestRedis812SetTTLFile(t *testing.T) {
	s := store.NewStore()
	r := NewRDBReader(s)
	if err := r.Load(filepath.Join("testdata", "redis812-set-ttl.rdb")); err != nil {
		t.Fatal(err)
	}
	get := func(key string) *store.SetValue {
		t.Helper()
		e, ok := s.Get(key)
		if !ok {
			t.Fatalf("%s missing", key)
		}
		return e.Value().(*store.SetValue)
	}
	long := strings.Repeat("x", 70)
	for key, want := range map[string]string{
		"lpex":  fmt.Sprintf("listpackex b:%d 3:%d a:0", far, far+1000),
		"ht":    fmt.Sprintf("hashtable a:%d b:0 %s:%d", far, long, far+5),
		"noexp": "listpackex q:0",
		"past":  "listpack keep:0",
	} {
		if got := setTTLs(get(key)); got != want {
			t.Fatalf("%s: %s, want %s", key, got, want)
		}
	}
	old := get("old")
	old.RLock()
	defer old.RUnlock()
	at := old.MemberExpireAt("m")
	if old.Card() != 2 || at == 0 || at > time.Now().UnixMilli() || old.HasLive("m", time.Now().UnixMilli()) || !old.HasLive("n", time.Now().UnixMilli()) {
		t.Fatalf("old: card %d, m expires at %d", old.Card(), at)
	}
}

// CacheStorm's own snapshot keeps the expiries and a listpackex's order.
func TestSnapshotKeepsSetTTLs(t *testing.T) {
	src := store.NewStore()
	lp, _ := DecodeDump([]byte(redis812DumpLp))
	ht, _ := DecodeDump([]byte(redis812DumpHT))
	if err := src.Set("lp", lp, store.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := src.Set("ht", ht, store.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "dump.rdb")
	if err := NewRDBWriter(src, RDBConfig{Version: RDBVersion11, Checksum: true}).Save(path); err != nil {
		t.Fatal(err)
	}
	dst := store.NewStore()
	if err := NewRDBReader(dst).Load(path); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lp", "ht"} {
		a, _ := src.Get(key)
		b, ok := dst.Get(key)
		if !ok || setTTLs(a.Value().(*store.SetValue)) != setTTLs(b.Value().(*store.SetValue)) {
			t.Fatalf("%s: %v", key, b)
		}
	}
}
