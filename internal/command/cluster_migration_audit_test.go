package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestNormalizeSlotRangesValidatesBeforeMerging(t *testing.T) {
	if _, err := NormalizeSlotRanges([]cluster.SlotRange{{Start: 5, End: 10}, {Start: 11, End: 8}}); err == nil {
		t.Fatal("expected error for inverted range adjacent to valid range")
	}
	if _, err := NormalizeSlotRanges([]cluster.SlotRange{{Start: 10, End: 5}, {Start: 6, End: 12}}); err == nil {
		t.Fatal("expected error for inverted leading range")
	}
	if _, err := NormalizeSlotRanges([]cluster.SlotRange{{Start: -1, End: 0}}); err == nil {
		t.Fatal("expected error for negative start slot")
	}
	if _, err := NormalizeSlotRanges([]cluster.SlotRange{{Start: 0, End: -1}}); err == nil {
		t.Fatal("expected error for negative end slot")
	}
	allSingle := make([]cluster.SlotRange, cluster.Slots)
	for i := range allSingle {
		allSingle[i] = cluster.SlotRange{Start: i, End: i}
	}
	got, err := NormalizeSlotRanges(allSingle)
	if err != nil || len(got) != 1 || got[0].Start != 0 || got[0].End != cluster.Slots-1 {
		t.Fatalf("16384 single-slot ranges: err=%v got=%+v", err, got)
	}
}

func TestMigrateNoKeyDoesNotPropagate(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterClusterCommands(r)
	recorded := 0
	r.SetPostExecute(func(string, [][]byte) { recorded++ })
	v := execAuditVal(r, s, "MIGRATE", "127.0.0.1", "6380", "missing", "0", "1000", "AUTH", "secret")
	if v == nil || v.Str != "NOKEY" || recorded != 0 {
		t.Fatalf("MIGRATE NOKEY: v=%+v recorded=%d", v, recorded)
	}
}

func TestPatternSlotStripsHashFieldSuffix(t *testing.T) {
	if got := patternSlot("hello->{b}*"); got == patternSlot("b") {
		t.Fatalf("hello->{b}* unexpectedly matched slot of b (%d)", got)
	}
	if got := patternSlot("b->*"); got != patternSlot("b") {
		t.Fatalf("b->* = %d, want slot of b (%d)", got, patternSlot("b"))
	}
	if got := patternSlot("*->{b}f"); got != -1 {
		t.Fatalf("*->{b}f = %d, want -1", got)
	}
}

func TestAskingLastsUntilExec(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterStringCommands(r)
	RegisterTransactionCommands(r)
	RegisterClusterCommands(r)

	key := "{imp}k"
	otherID := "1111111111111111111111111111111111111111"
	myID := "0000000000000000000000000000000000000001"
	conf := myID + " 127.0.0.1:7000@17000 myself,master - 0 0 1 connected\n" +
		otherID + " 127.0.0.1:7001@17001 master - 0 0 1 connected 0-16383\n"
	c, err := cluster.Parse(conf)
	if err != nil {
		t.Fatal(err)
	}
	c.UpdateOptions(func(o *cluster.Options) { o.RequireFullCoverage = false })
	if err := c.SetSlot(CommandSlot("GET", [][]byte{[]byte(key)}), "IMPORTING", otherID, func(int) int { return 0 }); err != nil {
		t.Fatal(err)
	}
	r.SetCluster(c)

	exec := func(cc *ClusterConn, tx *Transaction, name string, args ...string) string {
		ctx := NewContext(name, cmdArgs(args...), s, nil)
		ctx.ClusterConn = cc
		ctx.Transaction = tx
		var out strings.Builder
		ctx.Writer = resp.NewWriter(&out)
		_ = r.Execute(ctx)
		return out.String()
	}

	cc := &ClusterConn{}
	tx := NewTransaction()
	if got := exec(cc, tx, "MIGRATE", "127.0.0.1", "6380", key, "0", "1000"); got != "+NOKEY\r\n" {
		t.Fatalf("MIGRATE on importing slot = %q, want NOKEY", got)
	}
	exec(cc, tx, "ASKING")
	exec(cc, tx, "MULTI")
	if got := exec(cc, tx, "SET", key, "v1"); got != "+QUEUED\r\n" {
		t.Fatalf("SET inside ASKING+MULTI = %q, want +QUEUED", got)
	}
	if got := exec(cc, tx, "EXEC"); got != "*1\r\n+OK\r\n" {
		t.Fatalf("EXEC inside ASKING+MULTI = %q", got)
	}
	if got := exec(cc, tx, "GET", key); !strings.HasPrefix(got, "-MOVED ") {
		t.Fatalf("GET after EXEC = %q, want MOVED", got)
	}
}
