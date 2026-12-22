package command

import (
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// TestGetBitReleasesBitmapLockBeforeWritingTheReply covers the bitmap reader:
// GETBIT held the bitmap's read lock across its reply write, so a client that
// read slowly blocked every SETBIT on that key. The reply value is computed
// under the lock and the lock is released before the reply is written.
func TestGetBitReleasesBitmapLockBeforeWritingTheReply(t *testing.T) {
	s := store.NewStore()
	router := NewRouter()
	RegisterBitmapCommands(router)

	seed, _ := bufCtx("SETBIT", bytesArgs("scope-bitmap", "0", "1"), s)
	if err := router.Execute(seed); err != nil {
		t.Fatalf("SETBIT: %v", err)
	}

	lookup, _ := bufCtx("GETBIT", bytesArgs("scope-bitmap", "0"), s)
	bm := getBitmap(lookup, "scope-bitmap")
	if bm == nil {
		t.Fatal("getBitmap: seeded bitmap not found")
	}

	writer := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(writer.unblock)

	ctx := NewContext("GETBIT", bytesArgs("scope-bitmap", "0"), s, resp.NewWriter(writer))
	done := make(chan error, 1)
	go func() { done <- router.Execute(ctx) }()

	select {
	case <-writer.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("GETBIT never reached its reply write")
	}

	acquired := make(chan struct{})
	go func() {
		bm.mu.Lock()
		bm.mu.Unlock()
		close(acquired)
	}()

	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("the bitmap's write lock was still held while the reader wrote its reply: " +
			"the read lock must be released before the reply is written")
	}

	writer.unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("GETBIT returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GETBIT did not finish")
	}
}

// TestGetBitOutOfRangeStillRepliesZero is an unaffected control: an offset
// past the stored data must keep replying 0 after the lock-scope change.
func TestGetBitOutOfRangeStillRepliesZero(t *testing.T) {
	s := store.NewStore()
	router := NewRouter()
	RegisterBitmapCommands(router)

	seed, buf := bufCtx("SETBIT", bytesArgs("k", "0", "1"), s)
	if err := router.Execute(seed); err != nil {
		t.Fatalf("SETBIT: %v", err)
	}
	if got := runCmd(t, s, router, "GETBIT", "k", "7"); got != ":0\r\n" {
		t.Fatalf("GETBIT past stored data = %q, want :0", got)
	}
	buf.Reset()
}
