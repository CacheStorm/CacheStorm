package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func newCacheWarmRouter() *Router {
	router := NewRouter()
	RegisterCacheWarmingCommands(router)
	return router
}

func TestCacheWarmWritesReportStoreErrors(t *testing.T) {
	s := store.NewStore()
	router := newCacheWarmRouter()
	longKey := strings.Repeat("k", store.MaxKeySize+1)

	t.Run("BATCH.SET", func(t *testing.T) {
		got := runCmd(t, s, router, "BATCH.SET", longKey, "v")
		if !strings.Contains(got, "ERR string length limit") {
			t.Fatalf("BATCH.SET with an oversized key returned %q, want the store's error", got)
		}
		if s.Exists(longKey) {
			t.Fatal("BATCH.SET stored an oversized key that Store.Set rejected")
		}
	})

	t.Run("BATCH.EXEC SET", func(t *testing.T) {
		got := runCmd(t, s, router, "BATCH.EXEC", "SET", longKey, "v")
		if !strings.Contains(got, "ERR string length limit") {
			t.Fatalf("BATCH.EXEC SET with an oversized key returned %q, want the store's error", got)
		}
		if s.Exists(longKey) {
			t.Fatal("BATCH.EXEC stored an oversized key that Store.Set rejected")
		}
	})

	t.Run("KEY.COPY", func(t *testing.T) {
		if err := s.Set("source", &store.StringValue{Data: []byte("data")}, store.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		got := runCmd(t, s, router, "KEY.COPY", "source", longKey)
		if !strings.Contains(got, "ERR string length limit") {
			t.Fatalf("KEY.COPY to an oversized key returned %q, want the store's error", got)
		}
		if s.Exists(longKey) {
			t.Fatal("KEY.COPY stored an oversized key that Store.Set rejected")
		}
	})

	t.Run("valid writes still succeed", func(t *testing.T) {
		if got := runCmd(t, s, router, "BATCH.SET", "ok", "one"); got != "+OK\r\n" {
			t.Fatalf("valid BATCH.SET returned %q", got)
		}
		if got := runCmd(t, s, router, "KEY.COPY", "ok", "copy"); got != ":1\r\n" {
			t.Fatalf("valid KEY.COPY returned %q", got)
		}
	})
}
