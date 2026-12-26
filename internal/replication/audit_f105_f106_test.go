package replication

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestCmdWAITRejectsOverflowTimeout(t *testing.T) {
	dbs := store.NewDatabases(store.NewStore(), 16)
	m := New(Config{}, nil, nil, dbs)
	var buf bytes.Buffer
	ctx := command.NewContext("WAIT", [][]byte{[]byte("1"), []byte("9223372036854775807")}, dbs.DB(0), resp.NewWriter(&buf))
	if err := m.cmdWAIT(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "out of range") {
		t.Fatalf("got %q, want out of range error", buf.String())
	}
}
