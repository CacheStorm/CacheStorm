package replication

import (
	"bytes"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestCmdPSYNCFailoverRejectedInsideExec(t *testing.T) {
	dbs := store.NewDatabases(store.NewStore(), 16)
	m := New(Config{}, nil, nil, dbs)
	m.mu.Lock()
	m.role = RoleReplica
	m.replid = "0123456789abcdef0123456789abcdef01234567"
	m.mu.Unlock()

	var buf bytes.Buffer
	ctx := command.NewContext("PSYNC", [][]byte{[]byte(m.replid), []byte("1"), []byte("FAILOVER")}, dbs.DB(0), resp.NewWriter(&buf))
	ctx.InExec = true
	if err := m.cmdPSYNC(ctx); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "-ERR Command is not allowed inside a transaction\r\n" {
		t.Fatalf("got %q", buf.String())
	}
}
