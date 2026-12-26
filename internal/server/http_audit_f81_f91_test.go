package server

import (
	"testing"
	"time"
)

func TestSessionStoreValidDeletesExpiredUser(t *testing.T) {
	ss := newSessionStore()
	ss.mu.Lock()
	ss.tokens["tok"] = time.Now().Add(-time.Second)
	ss.users["tok"] = "alice"
	ss.mu.Unlock()

	if ss.Valid("tok") {
		t.Fatal("expired token reported valid")
	}
	ss.mu.RLock()
	_, hasUser := ss.users["tok"]
	ss.mu.RUnlock()
	if hasUser {
		t.Fatal("Valid() leaked s.users[tok] for expired session")
	}
}
