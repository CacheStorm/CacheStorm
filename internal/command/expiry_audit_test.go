package command

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func execAuditVal(r *Router, s *store.Store, name string, args ...string) *resp.Value {
	var buf bytes.Buffer
	bargs := make([][]byte, len(args))
	for i, a := range args {
		bargs[i] = []byte(a)
	}
	_ = r.Execute(NewContext(name, bargs, s, resp.NewWriter(&buf)))
	v, _ := resp.NewReader(&buf).ReadValue()
	return v
}

func TestEpochZeroExpiryDuringLoadingDoesNotPersist(t *testing.T) {
	r := NewRouter()
	RegisterHashCommands(r)
	RegisterSetCommands(r)
	s := store.NewStore()
	execAuditVal(r, s, "HSET", "h", "a", "1", "b", "2")
	execAuditVal(r, s, "SADD", "s", "a", "b")
	s.BeginLoading()
	execAuditVal(r, s, "HPEXPIREAT", "h", "0", "FIELDS", "1", "a")
	execAuditVal(r, s, "SPEXPIREAT", "s", "0", "MEMBERS", "1", "a")
	s.EndLoading()
	if got := execAuditVal(r, s, "HLEN", "h").Int; got != 1 {
		t.Fatalf("HLEN = %d, want 1", got)
	}
	if got := execAuditVal(r, s, "HTTL", "h", "FIELDS", "1", "a").Array[0].Int; got != -2 {
		t.Fatalf("HTTL a = %d, want -2", got)
	}
	if got := execAuditVal(r, s, "STTL", "s", "MEMBERS", "1", "a").Array[0].Int; got != -2 {
		t.Fatalf("STTL a = %d, want -2", got)
	}
}

func TestSAddExEnforcesMaxMemoryAndPassiveExpiry(t *testing.T) {
	r := NewRouter()
	RegisterSetCommands(r)
	s := store.NewStore()
	s.ConfigureMemory(1000, store.EvictionNoEviction, 70, 90, 5)
	v := execAuditVal(r, s, "SADDEX", "k", "EX", "100", "MEMBERS", "2", "p", strings.Repeat("x", 1200))
	if v == nil || v.Type != resp.TypeError || !strings.HasPrefix(v.Err, "OOM") {
		t.Fatalf("SADDEX over maxmemory = %+v, want OOM", v)
	}
	if s.MemUsage() != 0 {
		t.Fatalf("MemUsage = %d, want 0", s.MemUsage())
	}

	s2 := store.NewStore()
	execAuditVal(r, s2, "SADD", "s", "gone", "live")
	s2.BeginLoading()
	execAuditVal(r, s2, "SPEXPIREAT", "s", "1000", "MEMBERS", "1", "gone")
	s2.EndLoading()
	store.NewDatabases(s2, 16).SetPassiveExpiry(true)

	if got := execAuditVal(r, s2, "SADDEX", "s", "MXX", "EX", "100", "MEMBERS", "1", "gone").Int; got != 0 {
		t.Fatalf("MXX on expired = %d, want 0", got)
	}
	if got := execAuditVal(r, s2, "SADDEX", "s", "MNX", "EX", "100", "MEMBERS", "1", "gone").Int; got != 1 {
		t.Fatalf("MNX on expired = %d, want 1", got)
	}
	s3 := store.NewStore()
	execAuditVal(r, s3, "SADD", "s", "gone")
	s3.BeginLoading()
	execAuditVal(r, s3, "SPEXPIREAT", "s", "1000", "MEMBERS", "1", "gone")
	s3.EndLoading()
	store.NewDatabases(s3, 16).SetPassiveExpiry(true)
	if got := execAuditVal(r, s3, "SADDEX", "s", "KEEPTTL", "MEMBERS", "1", "gone").Int; got != 1 {
		t.Fatalf("KEEPTTL on expired = %d, want 1", got)
	}
	if got := execAuditVal(r, s3, "STTL", "s", "MEMBERS", "1", "gone").Array[0].Int; got != -1 {
		t.Fatalf("STTL after KEEPTTL = %d, want -1", got)
	}
}
