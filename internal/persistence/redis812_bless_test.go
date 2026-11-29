package persistence

import (
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// testdata/redis812_bless.rdb was written by Redis 8.12.0 (SAVE, RDB version
// 17): "blessed", "blessedttl" (with an expiry) and the hash "h" are
// blessed NO-EVICT (opcode 241 before each), "plain" is not.
func TestLoadRedis812BlessedKeys(t *testing.T) {
	dbs := store.NewDatabases(store.NewStore(), 16)
	r := NewRDBReaderForDatabases(dbs)
	if err := r.Load("testdata/redis812_bless.rdb"); err != nil {
		t.Fatal(err)
	}
	db := dbs.DB(0)
	for key, want := range map[string]bool{"blessed": true, "blessedttl": true, "h": true, "plain": false} {
		blessed, exists := db.NoEvict(key)
		if !exists || blessed != want {
			t.Errorf("%s: blessed %v exists %v, want blessed %v", key, blessed, exists, want)
		}
	}
	if e, ok := db.Get("blessedttl"); !ok || e.ExpiresAt.Load() == 0 {
		t.Error("blessedttl lost its expiry")
	}
}
