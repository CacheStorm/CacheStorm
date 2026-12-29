package command

import (
	"crypto/sha1"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func TestPFDebugMatchesRedis(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterHyperLogLogCommands(r)
	RegisterStringCommands(r)
	runCmd(t, s, r, "PFADD", "h", "a", "b", "c", "d", "e")
	if got := runCmd(t, s, r, "PFDEBUG", "ENCODING", "h"); got != "+sparse\r\n" {
		t.Fatalf("ENCODING = %q", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "DECODE", "h"); got != "$69\r\nZ:7292 v:1,1 Z:1143 v:1,1 Z:4274 v:2,1 Z:2445 v:1,1 Z:622 v:1,1 Z:603\r\n" {
		t.Fatalf("DECODE = %q", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "GETREG", "h"); !strings.HasPrefix(got, "*16384\r\n") {
		t.Fatalf("GETREG = %.40q", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "TODENSE", "h"); got != ":0\r\n" {
		t.Fatalf("TODENSE after GETREG = %q, want 0 since GETREG converted it", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "DECODE", "h"); got != "-ERR HLL encoding is not sparse\r\n" {
		t.Fatalf("DECODE of dense = %q", got)
	}
	if got := runCmd(t, s, r, "PFCOUNT", "h"); got != ":5\r\n" {
		t.Fatalf("PFCOUNT after the conversion = %q", got)
	}
	runCmd(t, s, r, "PFADD", "h2", "x")
	if got := runCmd(t, s, r, "PFDEBUG", "TODENSE", "h2"); got != ":1\r\n" {
		t.Fatalf("TODENSE = %q", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "FOO", "h"); got != "-ERR Unknown PFDEBUG subcommand 'FOO'\r\n" {
		t.Fatalf("unknown subcommand = %q", got)
	}
	if got := runCmd(t, s, r, "PFDEBUG", "ENCODING", "nokey"); got != "-ERR The specified key does not exist\r\n" {
		t.Fatalf("missing key = %q", got)
	}
	runCmd(t, s, r, "SET", "str", "x")
	if got := runCmd(t, s, r, "PFDEBUG", "ENCODING", "str"); !strings.HasPrefix(got, "-WRONGTYPE") {
		t.Fatalf("non-HLL = %q", got)
	}
	if got := runCmd(t, s, r, "PFSELFTEST"); got != "+OK\r\n" {
		t.Fatalf("PFSELFTEST = %q", got)
	}
}

// The bytes of HyperLogLogs that Redis 8.12 makes of the same commands: they
// tell when a sparse one turns dense and which of its runs join.
func TestHyperLogLogBytesMatchRedis(t *testing.T) {
	t.Cleanup(func() { store.SetHLLSparseMaxBytes(3000) })
	s := store.NewStore()
	r := NewRouter()
	RegisterHyperLogLogCommands(r)
	RegisterStringCommands(r)
	add := func(key string, from, to int) {
		for i := from; i < to; i++ {
			runCmd(t, s, r, "PFADD", key, "e"+strconv.Itoa(i))
		}
	}
	check := func(key string, size, count int, sum string) {
		t.Helper()
		if got := runCmd(t, s, r, "PFCOUNT", key); got != ":"+strconv.Itoa(count)+"\r\n" {
			t.Errorf("PFCOUNT %s = %q, want %d", key, got, count)
		}
		entry, _ := s.Get(key)
		data, _ := stringValueOf(entry.Value())
		if got := sha1.Sum(data); len(data) != size || hex.EncodeToString(got[:]) != sum {
			t.Errorf("%s has %d bytes with SHA-1 %x, want %d with %s", key, len(data), got, size, sum)
		}
	}
	store.SetHLLSparseMaxBytes(3000)
	add("a", 0, 400)
	add("b", 300, 2000)
	runCmd(t, s, r, "PFMERGE", "m", "a", "b")
	check("a", 893, 403, "c7f5d0ead5b763654259d1a52584ebf6c1a19d8f")
	check("b", 2998, 1689, "d8b11544dc0332741576aa0542b6c3cc1dd38c77")
	check("m", 12304, 2000, "683f7fda3b42d2dbc42371094fe33dfcca528e46")

	store.SetHLLSparseMaxBytes(100)
	add("a2", 0, 20)
	add("b2", 0, 40)
	runCmd(t, s, r, "PFMERGE", "m2", "a2")
	check("a2", 77, 20, "71dce77851d3f1a91cee9e41c2b8dd8bfe35a366")
	check("b2", 12304, 40, "e2c0974584d9d2ac1db9bce3762e45a0e5a43148")
	check("m2", 77, 20, "71dce77851d3f1a91cee9e41c2b8dd8bfe35a366")

	// The limit holds for PFMERGE too, but not for a destination that is over
	// it already and does not grow.
	store.SetHLLSparseMaxBytes(20)
	runCmd(t, s, r, "PFMERGE", "a2")
	runCmd(t, s, r, "PFMERGE", "m3", "a2")
	for key, want := range map[string]string{"a2": "+sparse\r\n", "m3": "+dense\r\n"} {
		if got := runCmd(t, s, r, "PFDEBUG", "ENCODING", key); got != want {
			t.Errorf("encoding of %s = %q, want %q", key, got, want)
		}
	}
}
