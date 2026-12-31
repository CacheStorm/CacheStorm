package server

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/cachestorm/cachestorm/internal/config"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// BenchmarkWideKeyspace is BenchmarkCommandCost over random keys of small and
// big keyspaces, where a lookup waits for the memory.
func BenchmarkWideKeyspace(b *testing.B) {
	defer func(check func(*Connection)) { checkFollowed = check }(checkFollowed)
	checkFollowed, resp.SpoilReturnedArgs = nil, false
	defer func() { resp.SpoilReturnedArgs = true }()
	for _, size := range []int{2_000, 200_000} {
		cfg := &config.Config{}
		cfg.Server.Bind = "127.0.0.1"
		srv, err := New(cfg)
		if err != nil {
			b.Fatal(err)
		}
		if err := srv.Start(context.Background()); err != nil {
			b.Fatal(err)
		}
		name := func(i int) string { return fmt.Sprintf("key:%012d", i) }
		for i := range size {
			if err := srv.store.Set(name(i), store.NewCompactString([]byte("xxxxxxxxxxxxxxxx"), store.StringEncAuto), store.SetOptions{}); err != nil {
				b.Fatal(err)
			}
		}
		const depth, batches = 16, 20_000
		for _, cmd := range []string{"GET", "SET"} {
			feed := make([][]byte, batches)
			for i := range feed {
				for range depth {
					args := []string{cmd, name(rand.IntN(size))}
					if cmd == "SET" {
						args = append(args, "yyyyyyyyyyyyyyyy")
					}
					feed[i] = append(feed[i], encodeArgs(args...)...)
				}
			}
			b.Run(fmt.Sprint(cmd, size), func(b *testing.B) {
				conn := &feedConn{batches: feed, left: (b.N + depth - 1) / depth}
				newConnection(1<<40, conn, srv.store, srv.router, srv.pluginMgr, connectionOptions{}).Handle()
				if conn.failed != "" {
					b.Fatalf("%.200s", conn.failed)
				}
			})
		}
		_ = srv.Stop(context.Background())
	}
}
