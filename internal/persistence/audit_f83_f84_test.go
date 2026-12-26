package persistence

import (
	"encoding/binary"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func TestRDBReaderResetsPendingNoEvictAcrossLoads(t *testing.T) {
	plainRDB, _, err := EncodeRedisRDB(entryList{{0, "plain", store.NewEntry(&store.StringValue{Data: []byte("v")})}}, RedisRDBInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if err := SealRDBChecksum(plainRDB); err != nil {
		t.Fatal(err)
	}
	dangling := append([]byte("REDIS0011"), 0xFA, 9)
	dangling = append(dangling, "redis-ver"...)
	dangling = append(dangling, 5)
	dangling = append(dangling, "8.0.0"...)
	dangling = append(dangling, 241, 0xFF, 0, 0, 0, 0, 0, 0, 0, 0)
	if err := SealRDBChecksum(dangling); err != nil {
		t.Fatal(err)
	}
	s := store.NewStore()
	r := NewRDBReader(s)
	if err := r.LoadBytes(dangling); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadBytes(plainRDB); err != nil {
		t.Fatal(err)
	}
	if blessed, _ := s.NoEvict("plain"); blessed {
		t.Fatal("stale pendingNoEvict leaked onto plain key")
	}
}

func TestDecodeDumpArrayRejectsEncodedTagAndInsertIdx(t *testing.T) {
	seal := func(body []byte) []byte {
		out := append([]byte(nil), body...)
		out = binary.LittleEndian.AppendUint16(out, 11)
		return binary.LittleEndian.AppendUint64(out, rdbChecksum(0, out))
	}
	if _, err := DecodeDump(seal([]byte{28, 1, 0, 0, 0xC0, 1, 'a'})); err == nil {
		t.Fatal("DecodeDump accepted 0xC0 in array element tag")
	}
	if _, err := DecodeDump(seal([]byte{28, 1, 1, 0xC0, 0, 0, 1, 'a'})); err == nil {
		t.Fatal("DecodeDump accepted 0xC0 in array InsertIdx")
	}
}
