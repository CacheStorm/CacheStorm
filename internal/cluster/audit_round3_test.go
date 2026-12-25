package cluster

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDelSlotsAndFlushSlotsClearOpenState(t *testing.T) {
	myID := "0000000000000000000000000000000000000001"
	text := myID + " 127.0.0.1:7000@17000 myself,master - 0 0 0 connected 200 201 300\n" +
		otherID + " 127.0.0.1:7001@17001 master - 0 0 0 connected 400\n"
	c, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	noKeys := func(int) int { return 0 }

	if err := c.SetSlot(200, "MIGRATING", otherID, noKeys); err != nil {
		t.Fatal(err)
	}
	if err := c.SetSlot(201, "MIGRATING", otherID, noKeys); err != nil {
		t.Fatal(err)
	}
	if err := c.DelSlots([]SlotRange{{Start: 200, End: 200}}); err != nil {
		t.Fatal(err)
	}
	if !c.Slot(201).MigratingSet {
		t.Fatal("unrelated migrating slot 201 was cleared")
	}
	if err := c.AddSlots([]SlotRange{{Start: 200, End: 200}}); err != nil {
		t.Fatal(err)
	}
	if c.Slot(200).MigratingSet {
		t.Fatal("re-added slot retained stale migrating state")
	}
	if err := c.SetSlot(300, "MIGRATING", otherID, noKeys); err != nil {
		t.Fatal(err)
	}
	if err := c.SetSlot(400, "IMPORTING", otherID, noKeys); err != nil {
		t.Fatal(err)
	}
	c.FlushSlots()
	if c.AnySlotOpen() {
		t.Fatal("FlushSlots left migrating or importing state open")
	}
}

func TestResetClearsTransientStateAndHardRotatesShardID(t *testing.T) {
	myID := "0000000000000000000000000000000000000001"
	peer2ID := "2222222222222222222222222222222222222222"
	confPath := filepath.Join(t.TempDir(), "nodes.conf")
	conf := myID + " 127.0.0.1:7000@17000,,shard-id=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa myself,master - 0 0 1 connected 0-5460\n" +
		otherID + " 127.0.0.1:7001@17001,,shard-id=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb master,fail? - 0 0 2 connected 5461-10922\n" +
		peer2ID + " 127.0.0.1:7002@17002,,shard-id=cccccccccccccccccccccccccccccccccccccccc master,fail? - 0 0 3 connected 10923-16383\n" +
		"vars currentEpoch 3 lastVoteEpoch 0\n"
	if err := os.WriteFile(confPath, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	c, _, err := Open(confPath, Options{RequireFullCoverage: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Forget(otherID); err != nil {
		t.Fatal(err)
	}
	oldShard := c.MyShardID()
	c.Reset(true)
	if c.MyShardID() == oldShard || !ValidID(c.MyShardID()) {
		t.Fatalf("hard reset did not rotate master ShardID: %s", c.MyShardID())
	}
	if err := c.Forget(otherID); err == nil {
		t.Fatal("Reset did not clear Forget blacklist")
	}
	if err := c.AddSlots([]SlotRange{{Start: 0, End: Slots - 1}}); err != nil {
		t.Fatal(err)
	}
	if !c.Healthy() {
		t.Fatal("standalone cluster stayed unhealthy after Reset and AddSlots")
	}
}

func TestDecodeRejectsInvalidIDFields(t *testing.T) {
	badID := strings.Repeat("z", IDLen)
	cases := []struct {
		name string
		msg  *message
	}{
		{"bad shardID", &message{typ: msgPing, sender: otherID, shardID: badID}},
		{"bad masterID", &message{typ: msgPing, sender: otherID, masterID: badID}},
		{"bad fail about", &message{typ: msgFail, sender: otherID, about: badID}},
		{"bad update about", &message{typ: msgUpdate, sender: otherID, about: badID}},
		{"bad gossip id", &message{typ: msgPing, sender: otherID, gossip: []gossipEntry{{id: badID}}}},
		{"empty gossip id", &message{typ: msgPing, sender: otherID, gossip: []gossipEntry{{id: ""}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeMessage(tc.msg.encode()); err == nil {
				t.Fatalf("decodeMessage accepted %s", tc.name)
			}
		})
	}
}
