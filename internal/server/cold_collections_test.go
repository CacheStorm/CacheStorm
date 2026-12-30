package server

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/store"
)

func isCold(s *Server, key string) bool {
	e, ok := s.store.GetShard(key).Get(key)
	return ok && e.Cold()
}

func TestColdCollectionsBesideCommands(t *testing.T) {
	after := store.ColdAfter()
	defer store.SetColdAfter(after)
	master, replica := startReplServer(t, nil), startReplServer(t, nil)
	c, r := dialRepl(t, master), dialRepl(t, replica)
	c.do("SET", "before", "1")
	r.do("REPLICAOF", "127.0.0.1", strconv.Itoa(master.testPort()))
	waitFor(t, "the first sync", func() bool { return str(r.do("GET", "before")) == "1" })
	if got := str(c.do("DEBUG", "COLD-AFTER", "0")); got != "OK" {
		t.Fatal(got)
	}

	const writers, rounds, keys = 4, 900, 12
	var wg sync.WaitGroup
	for range writers {
		cl := dialRepl(t, master)
		wg.Go(func() {
			for i := range rounds {
				k := strconv.Itoa(i % keys)
				cl.do("HINCRBY", "h"+k, "n", "1")
				cl.do("RPUSH", "l"+k, "x")
				cl.do("LRANGE", "l"+k, "0", "-1")
				cl.do("ZINCRBY", "z"+k, "1", "m")
				if i%(rounds/9) == 0 {
					time.Sleep(120 * time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	waitFor(t, "the collections to go cold", func() bool { return isCold(master, "h0") && isCold(replica, "h0") && isCold(master, "z3") })
	for i := range keys {
		k := strconv.Itoa(i)
		want := strconv.Itoa(writers * rounds / keys)
		if h, l, z := str(c.do("HGET", "h"+k, "n")), str(c.do("LLEN", "l"+k)), str(c.do("ZSCORE", "z"+k, "m")); h != want || l != want || z != want {
			t.Errorf("key %s: %s, %s and %s, want %s", k, h, l, z, want)
		}
	}
	want := str(c.do("DEBUG", "DIGEST"))
	waitFor(t, "the replica to hold the same", func() bool { return str(r.do("DEBUG", "DIGEST")) == want })
}

func TestIndexedHashesStayWarm(t *testing.T) {
	after := store.ColdAfter()
	defer store.SetColdAfter(after)
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	c.do("HSET", "doc:0", "title", "hello")
	c.do("HSET", "other", "title", "hello")
	c.do("DEBUG", "COLD-AFTER", "0")
	waitFor(t, "both to go cold", func() bool { return isCold(s, "doc:0") && isCold(s, "other") })
	c.do("FT.CREATE", "idx", "PREFIX", "1", "doc:", "SCHEMA", "title", "TEXT")
	c.do("HSET", "doc:1", "title", "hello again")
	search := func() string { return fmt.Sprint(str(c.do("FT.SEARCH", "idx", "hello", "NOCONTENT"))) }
	waitFor(t, "the index", func() bool { return str(c.do("FT.SEARCH", "idx", "hello", "LIMIT", "0", "0")) == "[2]" })
	got := search()
	c.do("HSET", "other", "title", "bye")
	waitFor(t, "the other to go cold", func() bool { return isCold(s, "other") })
	if isCold(s, "doc:0") || isCold(s, "doc:1") {
		t.Error("an indexed hash went cold")
	}
	if again := search(); again != got {
		t.Errorf("found %s, then %s", got, again)
	}
}
