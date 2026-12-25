package cluster

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMessageRoundTrip(t *testing.T) {
	m := &message{typ: msgPing, sender: otherID, currentEpoch: 9, configEpoch: 4, replOffset: 77, flags: FlagMaster,
		port: 7000, cport: 17000, tlsPort: 7443, stateOK: true, ip: "10.0.0.1", hostname: "h1",
		shardID: strings.Repeat("a", 40), masterID: strings.Repeat("b", 40)}
	setBit(m.slots[:], 0)
	setBit(m.slots[:], 16383)
	m.gossip = []gossipEntry{{id: strings.Repeat("c", 40), ip: "10.0.0.2", port: 7001, cport: 17001, flags: FlagMaster | FlagPFail, pingSent: 5, pongRecv: 6}}
	got, err := decodeMessage(m.encode())
	if err != nil {
		t.Fatal(err)
	}
	if got.sender != m.sender || got.currentEpoch != 9 || got.configEpoch != 4 || got.replOffset != 77 || got.flags != FlagMaster ||
		got.port != 7000 || got.cport != 17000 || got.tlsPort != 7443 || !got.stateOK || got.ip != "10.0.0.1" || got.hostname != "h1" ||
		got.shardID != m.shardID || got.masterID != m.masterID || got.slots != m.slots || len(got.gossip) != 1 || got.gossip[0] != m.gossip[0] {
		t.Fatalf("round trip: %+v", got)
	}

	pub := &message{typ: msgPublish, sender: otherID, channel: []byte("ch"), payload: []byte("hello")}
	if got, err := decodeMessage(pub.encode()); err != nil || string(got.channel) != "ch" || string(got.payload) != "hello" {
		t.Fatalf("publish: %v %+v", err, got)
	}
	up := &message{typ: msgUpdate, sender: otherID, about: strings.Repeat("d", 40), updateEpoch: 3}
	setBit(up.updateSlots[:], 42)
	if got, err := decodeMessage(up.encode()); err != nil || got.about != up.about || got.updateEpoch != 3 || !testBit(got.updateSlots[:], 42) {
		t.Fatalf("update: %v %+v", err, got)
	}
}

func TestDecodeRejectsBadFrames(t *testing.T) {
	good := (&message{typ: msgPing, sender: otherID}).encode()
	for name, frame := range map[string][]byte{
		"short":     good[:prefixLen+10],
		"magic":     append([]byte("XXXX"), good[4:]...),
		"version":   func() []byte { f := bytes.Clone(good); binary.BigEndian.PutUint16(f[8:], 99); return f }(),
		"sender":    func() []byte { f := bytes.Clone(good); copy(f[prefixLen:], "not-an-id"); return f }(),
		"truncated": good[:len(good)-1],
	} {
		if _, err := decodeMessage(frame); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
	huge := bytes.Clone(good)
	binary.BigEndian.PutUint32(huge[4:], maxFrameLen+1)
	if _, err := readFrame(bufio.NewReader(bytes.NewReader(huge))); err == nil {
		t.Fatal("an oversized frame was accepted")
	}
	if f, err := readFrame(bufio.NewReader(bytes.NewReader(good))); err != nil || !bytes.Equal(f, good) {
		t.Fatalf("readFrame: %v", err)
	}
}

// testBus gives c a stopped bus, enough for the packet logic.
func testBus(c *Cluster) *bus {
	b := &bus{timeout: 1000, inbound: map[*link]struct{}{}}
	c.bus = b
	return b
}

func TestGossipBlacklistAndFailureReports(t *testing.T) {
	c := New("", Options{RequireFullCoverage: true})
	b := testBus(c)
	peer := &Node{ID: otherID, IP: "127.0.0.1", Port: 7001, CPort: 17001, Flags: FlagMaster}
	third := strings.Repeat("3", 40)
	c.mu.Lock()
	c.addNodeLocked(peer)
	c.mu.Unlock()
	in := newLink(nil, true)
	m := &message{typ: msgPing, sender: otherID, flags: FlagMaster, port: 7001, cport: 17001, ip: "127.0.0.1",
		gossip: []gossipEntry{{id: third, ip: "127.0.0.1", port: 7002, cport: 17002, flags: FlagMaster}}}

	if err := c.Forget(third); err == nil {
		t.Fatal("FORGET of an unknown node succeeded")
	}
	c.blacklist = map[string]int64{third: nowMs() + 60000}
	c.receive(b, in, m)
	if len(c.nodes) != 2 {
		t.Fatalf("a blacklisted node was added: %d nodes", len(c.nodes))
	}
	if err := c.Forget(third); err != nil {
		t.Fatalf("FORGET of a blacklisted node: %v", err)
	}
	c.blacklist[third] = nowMs() - 1
	c.receive(b, in, m)
	if c.nodes[third] == nil {
		t.Fatal("gossip did not add the node once the blacklist entry expired")
	}

	// A PFAIL node becomes FAIL once a majority of the masters report it.
	c.mu.Lock()
	c.addSlotLocked(c.myself, 0)
	c.addSlotLocked(peer, 1)
	c.addSlotLocked(c.nodes[third], 2)
	c.nodes[third].Flags |= FlagPFail
	c.updateStateLocked()
	c.mu.Unlock()
	m.gossip[0].flags |= FlagPFail
	c.receive(b, in, m)
	if n, _ := c.CountFailureReports(third); n != 1 {
		t.Fatalf("failure reports: %d", n)
	}
	if c.nodes[third].Flags&FlagFail == 0 || c.Healthy() {
		t.Fatalf("flags %s, healthy %v", c.nodes[third].Flags, c.Healthy())
	}
	c.nodes[third].failReports[peer] = nowMs() - 3000
	if n, _ := c.CountFailureReports(third); n != 0 {
		t.Fatalf("an expired failure report counted: %d", n)
	}
}

func TestClaimByEpoch(t *testing.T) {
	c := New("", Options{})
	testBus(c)
	peer := &Node{ID: otherID, Flags: FlagMaster, ConfigEpoch: 2}
	c.mu.Lock()
	c.addNodeLocked(peer)
	c.myself.ConfigEpoch = 3
	c.addSlotLocked(c.myself, 10)
	var claim [Slots / 8]byte
	setBit(claim[:], 10)
	setBit(claim[:], 11)
	c.claimLocked(peer, 2, &claim)
	if c.owner[10] != c.myself || c.owner[11] != peer {
		t.Fatalf("lower epoch: owners %v %v", c.owner[10], c.owner[11])
	}
	c.claimLocked(peer, 4, &claim)
	if c.owner[10] != peer {
		t.Fatal("a higher config epoch did not win the slot")
	}
	var none [Slots / 8]byte
	c.claimLocked(peer, 4, &none)
	if c.owner[10] != peer || !testBit(c.notClaiming[:], 10) {
		t.Fatal("a slot its owner stopped claiming must stay bound but unclaimed")
	}
	c.mu.Unlock()
}

func TestBusMeetOverTCP(t *testing.T) {
	start := func() *Cluster {
		c := New("", Options{})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := ln.Addr().(*net.TCPAddr).Port
		c.SetMyself("127.0.0.1", p-1, p, 0, "")
		if err := c.StartBus(BusOptions{Listener: ln, NodeTimeout: 300 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.StopBus)
		return c
	}
	a, b := start(), start()
	_, cport, _ := net.SplitHostPort(a.BusAddr())
	var port int
	for _, ch := range cport {
		port = port*10 + int(ch-'0')
	}
	if err := b.Meet("127.0.0.1", port-1, port); err != nil {
		t.Fatal(err)
	}
	if err := b.Meet("localhost", 1, 2); err == nil {
		t.Fatal("MEET accepted a host name")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(a.Nodes(), " connected") == 2 && strings.Count(b.Nodes(), " connected") == 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no handshake:\n%s\n%s", a.Nodes(), b.Nodes())
}

func TestBusMeetMyself(t *testing.T) {
	c := New("", Options{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	c.SetMyself("127.0.0.1", p-1, p, 0, "")
	if err := c.StartBus(BusOptions{Listener: ln, NodeTimeout: 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	defer c.StopBus()
	if err := c.Meet("127.0.0.1", p-1, p); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(c.Nodes(), "\n") != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("meeting myself left nodes behind:\n%s", c.Nodes())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNewNodeHearsOfEveryNode(t *testing.T) {
	c := New("", Options{})
	c.SetMyself("127.0.0.1", 7000, 17000, 0, "")
	c.mu.Lock()
	defer c.mu.Unlock()
	old := nowMs() - newcomerMs
	for i := 1; i <= 20; i++ {
		n := &Node{ID: NewID(), IP: "127.0.0.1", Port: 7000 + i, CPort: 17000 + i, Flags: FlagMaster, link: &link{}}
		n.link.node = n
		c.addNodeLocked(n)
		n.ctime = old
	}
	joined := &Node{ID: NewID(), IP: "127.0.0.1", Port: 8000, CPort: 18000, Flags: FlagMaster}
	joined.link, joined.inbound = &link{node: joined}, &link{node: joined, inbound: true}
	c.addNodeLocked(joined)
	for _, l := range []*link{joined.link, joined.inbound} {
		if got := len(c.gossipForLocked(l)); got < 20 {
			t.Errorf("a new node hears of %d nodes", got)
		}
	}
	joined.ctime = old
	if got := len(c.gossipForLocked(joined.link)); got != 3 {
		t.Errorf("an old node hears of %d nodes", got)
	}
}

// The tag hierarchy digest rides after the secret; a PING without one (from
// an older node) decodes with none.
func TestMessageTagDigest(t *testing.T) {
	m := &message{typ: msgPong, sender: otherID, secret: strings.Repeat("s", IDLen), tagDigest: 0xfeedface12345678, hasTagDigest: true}
	got, err := decodeMessage(m.encode())
	if err != nil || got.secret != m.secret || !got.hasTagDigest || got.tagDigest != m.tagDigest {
		t.Fatalf("with digest: %v %+v", err, got)
	}
	m.hasTagDigest = false
	got, err = decodeMessage(m.encode())
	if err != nil || got.secret != m.secret || got.hasTagDigest {
		t.Fatalf("without digest: %v %+v", err, got)
	}
}

// A slot its master let go of, and that nobody has claimed yet, is not passed
// on as that master's: with its new epoch it would be taken from the owner.
func TestReleasedSlotsAreNotPassedOn(t *testing.T) {
	c := New("", Options{})
	testBus(c)
	c.mu.Lock()
	master := &Node{ID: otherID, Flags: FlagMaster}
	third := &Node{ID: strings.Repeat("3", 40), Flags: FlagMaster}
	c.addNodeLocked(master)
	c.addNodeLocked(third)
	var before, after [Slots / 8]byte
	setBit(before[:], 10)
	setBit(before[:], 11)
	setBit(after[:], 10)
	c.claimLocked(master, 2, &before)
	c.claimLocked(master, 5, &after)
	c.followLocked(master)
	if m := c.headerLocked(msgPing); m.slots != after || m.configEpoch != 5 {
		t.Error("a replica passes on a slot its master let go of")
	}
	c.election.won = true
	c.promoteLocked()
	if c.owner[10] != c.myself || c.owner[11] == c.myself {
		t.Error("a promoted replica takes a slot its master had let go of")
	}

	// A master that became a replica gives away its own slots only.
	var thirds, told [Slots / 8]byte
	setBit(thirds[:], 20)
	c.claimLocked(third, 3, &thirds)
	setBit(told[:], 10)
	setBit(told[:], 20)
	c.isReplicaLocked(master, &message{sender: master.ID, masterID: third.ID, configEpoch: 9, slots: told})
	if c.owner[10] != c.myself || c.owner[20] != third {
		t.Error("a slot went to another node on the word of neither")
	}
	c.mu.Unlock()
	if again, err := Parse(c.Config()); err != nil || again.owner[11] != nil {
		t.Errorf("nodes.conf binds a slot nobody claims: %v", err)
	}
}

// nodes.conf is written again only when something that lasts has changed.
func TestSaveSkipsWhatIsSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.conf")
	c := New(path, Options{})
	other := &Node{ID: otherID, Flags: FlagMaster}
	c.mu.Lock()
	c.addNodeLocked(other)
	c.after.save = true
	c.release()
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	change := func(f func()) string {
		c.mu.Lock()
		f()
		c.after.save = true
		c.release()
		now, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(now)
	}
	if got := change(func() { other.PongRecv, other.PingSent = 12345, 678 }); got != string(first) {
		t.Error("written again for a pong")
	}
	last := string(first)
	for i, f := range []func(){
		func() { c.addSlotLocked(other, 7) },
		func() { c.importing[8] = other },
		func() { other.ConfigEpoch = 3 },
		func() { c.lastVoteEpoch = 9 },
		func() { other.Flags |= FlagFail },
	} {
		got := change(f)
		if got == last {
			t.Errorf("change %d was not saved", i)
		}
		last = got
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if now, err := os.ReadFile(path); err != nil || lastingConfig(string(now)) != lastingConfig(last) {
		t.Errorf("SAVECONFIG did not write the file: %v", err)
	}
}
