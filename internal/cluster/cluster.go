// Package cluster holds the Redis Cluster state of a node: its identity, the
// known nodes, the owner of each of the 16384 hash slots with the slots being
// migrated or imported, the epochs, and the nodes.conf file they persist to.
package cluster

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/hashslot"
	"github.com/cachestorm/cachestorm/internal/persistence"
)

// Slots is the number of hash slots.
const Slots = hashslot.Count

// IDLen is the length of a node or shard ID: 40 hex characters.
const IDLen = 40

// Flags are the node flags CLUSTER NODES reports.
type Flags uint16

const (
	FlagMyself Flags = 1 << iota
	FlagMaster
	FlagSlave
	FlagPFail
	FlagFail
	FlagHandshake
	FlagNoAddr
	FlagNoFailover
)

var flagNames = []struct {
	flag Flags
	name string
}{
	{FlagMyself, "myself"},
	{FlagMaster, "master"},
	{FlagSlave, "slave"},
	{FlagPFail, "fail?"},
	{FlagFail, "fail"},
	{FlagHandshake, "handshake"},
	{FlagNoAddr, "noaddr"},
	{FlagNoFailover, "nofailover"},
}

func (f Flags) String() string {
	var parts []string
	for _, fn := range flagNames {
		if f&fn.flag != 0 {
			parts = append(parts, fn.name)
		}
	}
	if len(parts) == 0 {
		return "noflags"
	}
	return strings.Join(parts, ",")
}

// Node is a cluster node as this node knows it.
type Node struct {
	ID          string
	IP          string
	Port        int
	CPort       int
	TLSPort     int
	Hostname    string
	ShardID     string
	Flags       Flags
	MasterID    string
	PingSent    int64
	PongRecv    int64
	ConfigEpoch uint64
	numSlots    int
	slots       [Slots / 8]byte

	link         *link
	inbound      *link
	failReports  map[*Node]int64
	failTime     int64
	dataReceived int64
	ctime        int64
	nextDial     int64
	dialBackoff  time.Duration
	meet         bool
	replOffset   int64
	votedTime    int64
	// migrateTo is set for a master that has had replicas,
	// so a replica may migrate to it once it has none. orphanedTime is
	// when it was first seen without a working replica.
	migrateTo    bool
	orphanedTime int64
}

func (n *Node) failing() bool { return n.Flags&(FlagFail|FlagPFail) != 0 }
func (n *Node) replica() bool { return n.Flags&FlagSlave != 0 }

// Addr is the client-facing address of a node.
type Addr struct {
	ID   string
	IP   string
	Port int
}

// Endpoint is the host:port a redirection names.
func (a Addr) Endpoint() string {
	return a.IP + ":" + strconv.Itoa(a.Port)
}

func (n *Node) addr() Addr { return Addr{ID: n.ID, IP: n.IP, Port: n.Port} }

// Options are the cluster settings of the node.
type Options struct {
	RequireFullCoverage bool
	AllowReadsWhenDown  bool
	// ReplicaNoFailover, AllowReplicaMigration and MigrationBarrier are
	// cluster-replica-no-failover, cluster-allow-replica-migration and
	// cluster-migration-barrier.
	ReplicaNoFailover     bool
	AllowReplicaMigration bool
	MigrationBarrier      int
}

// Cluster is the cluster state of this node.
type Cluster struct {
	mu          sync.RWMutex
	saveMu      sync.Mutex
	saved       string // lastingConfig of what nodes.conf holds
	path        string
	opts        Options
	myself      *Node
	nodes       map[string]*Node
	owner       [Slots]*Node
	migrating   [Slots]*Node
	importing   [Slots]*Node
	notClaiming [Slots / 8]byte
	// usage holds the counters of CLUSTER SLOT-STATS; a slot's start
	// from zero whenever it changes owner.
	usage         [Slots]slotUsage
	currentEpoch  uint64
	lastVoteEpoch uint64
	ok            bool
	size          int
	// minorityTime is when this node last saw fewer than a majority of the
	// masters reachable; writableAt is when a master restarted from
	// nodes.conf may first serve writes.
	minorityTime int64
	writableAt   int64

	ipLearnable bool
	blacklist   map[string]int64
	after       effects
	bus         *bus
	stats       msgStats

	election election
	handover handover
	role     role
	// myOffset is this node's replication offset and dataAge the
	// milliseconds since it last heard from its master, sampled by the cron.
	myOffset atomic.Int64
	dataAge  atomic.Int64
	// secret is the internal secret: random at start, then the smallest
	// one the nodes gossip, so every node of the cluster ends up with the
	// same. "AUTH internal connection <secret>" opens an internal
	// connection, as atomic slot migration uses between nodes.
	secret string
	// tagDigest and tagDigestDiffers are set by SetTagDigest.
	tagDigest        func() uint64
	tagDigestDiffers func(node string)
}

// NewID returns a random 40-character hex node ID.
func NewID() string {
	var b [IDLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ValidID reports whether id has the node ID format.
func ValidID(id string) bool {
	if len(id) != IDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// New returns the state of a fresh node: a new identity, no slots, no
// other nodes. path is where Save writes nodes.conf; empty disables saving.
func New(path string, opts Options) *Cluster {
	c := &Cluster{path: path, opts: opts, nodes: make(map[string]*Node), secret: NewID()}
	c.myself = &Node{ID: NewID(), ShardID: NewID(), Flags: FlagMyself | FlagMaster}
	c.nodes[c.myself.ID] = c.myself
	c.updateMyselfFlagsLocked()
	c.updateStateLocked()
	return c
}

// Open loads the nodes.conf at path, or creates a fresh node and saves it
// there when the file does not exist. created reports the latter.
func Open(path string, opts Options) (c *Cluster, created bool, err error) {
	data, err := readFile(path)
	if err != nil {
		return nil, false, err
	}
	if data == nil {
		c = New(path, opts)
		err = c.Save()
		return c, true, err
	}
	c, err = Parse(string(data))
	if err != nil {
		return nil, false, fmt.Errorf("cluster config %s: %w", path, err)
	}
	c.path, c.opts = path, opts
	c.secret = NewID()
	c.writableAt = nowMs() + writableDelay
	c.mu.Lock()
	c.updateMyselfFlagsLocked()
	c.updateStateLocked()
	c.mu.Unlock()
	return c, false, nil
}

// updateMyselfFlagsLocked keeps the flags in line with the settings: nofailover
// follows cluster-replica-no-failover.
func (c *Cluster) updateMyselfFlagsLocked() {
	f := c.myself.Flags &^ FlagNoFailover
	if c.opts.ReplicaNoFailover {
		f |= FlagNoFailover
	}
	if f != c.myself.Flags {
		c.myself.Flags = f
		c.after.save = true
	}
}

// Options returns the cluster settings in effect.
func (c *Cluster) Options() Options {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.opts
}

// UpdateOptions changes the cluster settings at run time, as CONFIG SET
// does.
func (c *Cluster) UpdateOptions(update func(*Options)) {
	c.mu.Lock()
	defer c.release()
	update(&c.opts)
	c.updateMyselfFlagsLocked()
	c.updateStateLocked()
}

// Path returns the nodes.conf path.
func (c *Cluster) Path() string { return c.path }

// MyID returns this node's ID.
func (c *Cluster) MyID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.myself.ID
}

// MyShardID returns the shard ID of this node.
func (c *Cluster) MyShardID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.myself.ShardID
}

// SetMyself sets the address this node announces. An empty ip keeps the one
// already known.
func (c *Cluster) SetMyself(ip string, port, cport, tlsPort int, hostname string) {
	c.mu.Lock()
	if ip != "" {
		c.myself.IP = ip
	}
	c.ipLearnable = ip == ""
	c.myself.Port, c.myself.CPort, c.myself.TLSPort = port, cport, tlsPort
	c.myself.Hostname = hostname
	c.mu.Unlock()
}

// SlotState is what routing needs to know about one slot.
type SlotState struct {
	// Assigned reports that some node serves the slot; Owner is that node.
	Assigned bool
	Owner    Addr
	// Mine reports that this node serves the slot.
	Mine bool
	// Migrating is the target the slot is migrating to, when MigratingSet.
	MigratingSet bool
	Migrating    Addr
	// Importing reports that this node imports the slot.
	Importing bool
	// Healthy reports that the cluster state is ok.
	Healthy bool
	// AllowReadsWhenDown mirrors the option of the same name.
	AllowReadsWhenDown bool
	// OwnerIsMyMaster reports that this node is a replica of the slot's
	// owner, so it may serve reads of the slot to READONLY clients.
	OwnerIsMyMaster bool
}

// Slot returns the routing state of slot.
func (c *Cluster) Slot(slot int) SlotState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st := SlotState{Healthy: c.ok, AllowReadsWhenDown: c.opts.AllowReadsWhenDown}
	if n := c.owner[slot]; n != nil {
		st.Assigned, st.Owner, st.Mine = true, n.addr(), n == c.myself
		st.OwnerIsMyMaster = c.myself.replica() && c.myself.MasterID == n.ID
	}
	if n := c.migrating[slot]; n != nil && st.Mine {
		st.MigratingSet, st.Migrating = true, n.addr()
	}
	st.Importing = c.importing[slot] != nil
	return st
}

// Healthy reports whether the cluster state is ok.
func (c *Cluster) Healthy() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ok
}

func (c *Cluster) addSlotLocked(n *Node, slot int) {
	c.delSlotLocked(slot)
	c.owner[slot] = n
	n.numSlots++
	setBit(n.slots[:], slot)
	c.usage[slot].reset()
}

func (c *Cluster) delSlotLocked(slot int) {
	if n := c.owner[slot]; n != nil {
		n.numSlots--
		clearBit(n.slots[:], slot)
		c.owner[slot] = nil
		c.usage[slot].reset()
	}
	clearBit(c.notClaiming[:], slot)
}

func setBit(b []byte, i int)       { b[i>>3] |= 1 << (i & 7) }
func clearBit(b []byte, i int)     { b[i>>3] &^= 1 << (i & 7) }
func testBit(b []byte, i int) bool { return b[i>>3]&(1<<(i&7)) != 0 }

// SlotRange is an inclusive range of slots.
type SlotRange struct{ Start, End int }

// IsReplica reports whether this node is a replica.
func (c *Cluster) IsReplica() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.myself.replica()
}

// Info is the CLUSTER INFO text.
func (c *Cluster) Info() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	assigned, okSlots, pfail, fail := 0, 0, 0, 0
	for _, n := range &c.owner {
		if n == nil {
			continue
		}
		assigned++
		switch {
		case n.Flags&FlagFail != 0:
			fail++
		case n.Flags&FlagPFail != 0:
			pfail++
		default:
			okSlots++
		}
	}
	state := "ok"
	if !c.ok {
		state = "fail"
	}
	myEpoch := c.myself.ConfigEpoch
	if m := c.nodes[c.myself.MasterID]; c.myself.replica() && m != nil {
		myEpoch = m.ConfigEpoch
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cluster_state:%s\r\n", state)
	fmt.Fprintf(&b, "cluster_slots_assigned:%d\r\n", assigned)
	fmt.Fprintf(&b, "cluster_slots_ok:%d\r\n", okSlots)
	fmt.Fprintf(&b, "cluster_slots_pfail:%d\r\n", pfail)
	fmt.Fprintf(&b, "cluster_slots_fail:%d\r\n", fail)
	fmt.Fprintf(&b, "cluster_known_nodes:%d\r\n", len(c.nodes))
	fmt.Fprintf(&b, "cluster_size:%d\r\n", c.size)
	fmt.Fprintf(&b, "cluster_current_epoch:%d\r\n", c.currentEpoch)
	fmt.Fprintf(&b, "cluster_my_epoch:%d\r\n", myEpoch)
	c.stats.write(&b)
	return b.String()
}

// sortedNodesLocked returns myself first, then the other nodes by ID.
func (c *Cluster) sortedNodesLocked() []*Node {
	out := make([]*Node, 0, len(c.nodes))
	for _, n := range c.nodes {
		if n != c.myself {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return append([]*Node{c.myself}, out...)
}

// rangesLocked returns the slot ranges each node serves; claimed leaves out
// those the node has let go of and nobody has claimed yet.
func (c *Cluster) rangesLocked(claimed bool) map[*Node][]SlotRange {
	out := make(map[*Node][]SlotRange)
	owner := func(slot int) *Node {
		if claimed && testBit(c.notClaiming[:], slot) {
			return nil
		}
		return c.owner[slot]
	}
	for slot := 0; slot < Slots; {
		n := owner(slot)
		if n == nil {
			slot++
			continue
		}
		end := slot
		for end+1 < Slots && owner(end+1) == n {
			end++
		}
		out[n] = append(out[n], SlotRange{slot, end})
		slot = end + 1
	}
	return out
}

// nodeLineLocked is one line of CLUSTER NODES, or of nodes.conf when
// forConfig is set (with the aux fields and without the trailing newline).
func (c *Cluster) nodeLineLocked(n *Node, ranges []SlotRange, forConfig bool) string {
	var b strings.Builder
	b.WriteString(n.ID)
	fmt.Fprintf(&b, " %s:%d@%d", n.IP, n.Port, n.CPort)
	if n.Hostname != "" {
		b.WriteString("," + n.Hostname)
	}
	if forConfig {
		if n.Hostname == "" {
			b.WriteString(",")
		}
		if n.TLSPort != 0 {
			fmt.Fprintf(&b, ",tls-port=%d", n.TLSPort)
		}
		b.WriteString(",shard-id=" + n.ShardID)
	}
	b.WriteString(" " + n.Flags.String() + " ")
	if n.MasterID != "" {
		b.WriteString(n.MasterID)
	} else {
		b.WriteString("-")
	}
	epoch := n.ConfigEpoch
	if m := c.nodes[n.MasterID]; n.replica() && m != nil {
		epoch = m.ConfigEpoch
	}
	link := "disconnected"
	if n == c.myself || n.link.up() {
		link = "connected"
	}
	fmt.Fprintf(&b, " %d %d %d %s", n.PingSent, n.PongRecv, epoch, link)
	for _, r := range ranges {
		if r.Start == r.End {
			fmt.Fprintf(&b, " %d", r.Start)
		} else {
			fmt.Fprintf(&b, " %d-%d", r.Start, r.End)
		}
	}
	if n == c.myself {
		for slot := 0; slot < Slots; slot++ {
			if m := c.migrating[slot]; m != nil {
				fmt.Fprintf(&b, " [%d->-%s]", slot, m.ID)
			} else if m := c.importing[slot]; m != nil {
				fmt.Fprintf(&b, " [%d-<-%s]", slot, m.ID)
			}
		}
	}
	return b.String()
}

// Nodes is the CLUSTER NODES text.
func (c *Cluster) Nodes() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ranges := c.rangesLocked(false)
	var b strings.Builder
	for _, n := range c.sortedNodesLocked() {
		b.WriteString(c.nodeLineLocked(n, ranges[n], false))
		b.WriteString("\n")
	}
	return b.String()
}

// Replicas returns the CLUSTER NODES lines of the replicas of node id.
func (c *Cluster) Replicas(id string) ([]string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := c.nodes[id]
	if m == nil {
		return nil, fmt.Errorf("ERR Unknown node %s", id)
	}
	if m.replica() {
		return nil, errors.New("ERR The specified node is not a master")
	}
	ranges := c.rangesLocked(false)
	var out []string
	for _, n := range c.sortedNodesLocked() {
		if n.replica() && n.MasterID == id {
			out = append(out, c.nodeLineLocked(n, ranges[n], false))
		}
	}
	return out, nil
}

// NodeView is what CLUSTER SLOTS and CLUSTER SHARDS report of a node.
type NodeView struct {
	ID       string
	IP       string
	Hostname string
	Port     int
	TLSPort  int
	Replica  bool
	Failing  bool
	Myself   bool
	// ReplOffset is the replication offset the node last announced.
	ReplOffset int64
}

func (c *Cluster) viewLocked(n *Node) NodeView {
	return NodeView{ID: n.ID, IP: n.IP, Hostname: n.Hostname, Port: n.Port, TLSPort: n.TLSPort,
		Replica: n.replica(), Failing: n.Flags&FlagFail != 0, Myself: n == c.myself, ReplOffset: c.offsetOfLocked(n)}
}

func (c *Cluster) offsetOfLocked(n *Node) int64 {
	if n == c.myself {
		return c.myOffset.Load()
	}
	return n.replOffset
}

// replicaAvailableLocked reports whether a replica can serve reads: it is not
// failing and has received data.
func (c *Cluster) replicaAvailableLocked(n *Node) bool {
	return n.Flags&FlagFail == 0 && c.offsetOfLocked(n) != 0
}

// SlotsEntry is one entry of CLUSTER SLOTS.
type SlotsEntry struct {
	Start, End int
	Nodes      []NodeView
}

// SlotMap returns the CLUSTER SLOTS entries: each range of slots with its
// master and the master's available replicas, by start slot.
func (c *Cluster) SlotMap() []SlotsEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []SlotsEntry
	nodes := c.sortedNodesLocked()
	for n, ranges := range c.rangesLocked(false) {
		views := []NodeView{c.viewLocked(n)}
		for _, r := range nodes {
			if r.replica() && r.MasterID == n.ID && c.replicaAvailableLocked(r) {
				views = append(views, c.viewLocked(r))
			}
		}
		for _, r := range ranges {
			out = append(out, SlotsEntry{Start: r.Start, End: r.End, Nodes: views})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// Shard is one entry of CLUSTER SHARDS.
type Shard struct {
	Slots []SlotRange
	Nodes []NodeView
}

// Shards returns the CLUSTER SHARDS entries: every shard with the slots its
// master serves and its nodes, master first.
func (c *Cluster) Shards() []Shard {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ranges := c.rangesLocked(false)
	byID := make(map[string]*Shard)
	var order []string
	for _, n := range c.sortedNodesLocked() {
		sid := n.ShardID
		if m := c.nodes[n.MasterID]; n.replica() && m != nil {
			sid = m.ShardID
		}
		sh := byID[sid]
		if sh == nil {
			sh = &Shard{}
			byID[sid] = sh
			order = append(order, sid)
		}
		if n.replica() {
			sh.Nodes = append(sh.Nodes, c.viewLocked(n))
		} else {
			sh.Slots = ranges[n]
			sh.Nodes = append([]NodeView{c.viewLocked(n)}, sh.Nodes...)
		}
	}
	out := make([]Shard, 0, len(order))
	for _, sid := range order {
		out = append(out, *byID[sid])
	}
	return out
}

// SetTagDigest installs the tag hierarchy hooks: digest is this node's
// hierarchy digest, sent with every PING and PONG, and differs is told when
// another node sent one that differs, so this node can fetch that node's
// hierarchy and merge it. Both are called with the cluster's lock held and
// must not block. Call it before StartBus.
func (c *Cluster) SetTagDigest(digest func() uint64, differs func(node string)) {
	c.mu.Lock()
	c.tagDigest, c.tagDigestDiffers = digest, differs
	c.mu.Unlock()
}

// Config returns the nodes.conf text.
func (c *Cluster) Config() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ranges := c.rangesLocked(true)
	var b strings.Builder
	for _, n := range c.sortedNodesLocked() {
		if n.Flags&FlagHandshake != 0 {
			continue
		}
		b.WriteString(c.nodeLineLocked(n, ranges[n], true))
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "vars currentEpoch %d lastVoteEpoch %d\n", c.currentEpoch, c.lastVoteEpoch)
	return b.String()
}

// Save writes nodes.conf atomically. Saves are serialized, so the file
// always ends up with the latest state.
func (c *Cluster) Save() error {
	return c.save(true)
}

// save writes nodes.conf, unless always is false and the file already says
// the same: nodes are often told of a slot's move by its new owner just before
// the operator tells them.
func (c *Cluster) save(always bool) error {
	if c.path == "" {
		return nil
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	conf := c.Config()
	lasting := lastingConfig(conf)
	if !always && lasting == c.saved {
		return nil
	}
	c.saved = ""
	if err := persistence.WriteFileAtomic(c.path, []byte(conf)); err != nil {
		return err
	}
	c.saved = lasting
	return nil
}

// lastingConfig is conf without what changes all the time and means nothing
// after a restart: the ping and pong times and the state of the links.
func lastingConfig(conf string) string {
	var b strings.Builder
	for line := range strings.Lines(conf) {
		fields := strings.SplitN(line, " ", 9)
		for i, f := range fields {
			if len(fields) >= 8 && (i == 4 || i == 5 || i == 7) {
				continue
			}
			b.WriteString(f)
			b.WriteByte(' ')
		}
	}
	return b.String()
}
