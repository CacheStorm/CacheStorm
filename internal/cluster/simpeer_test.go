package cluster

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

// simPeer is a node as the simulator drives it, without goroutines: the
// simulator is its clock, its network and the rest of its server.
type simPeer struct {
	c *Cluster
	b *bus
}

type simConn struct {
	net.Conn
	local, remote string
}

func (s simConn) LocalAddr() net.Addr  { return simAddr(s.local) }
func (s simConn) RemoteAddr() net.Addr { return simAddr(s.remote) }
func (s simConn) Close() error         { return nil }

type simAddr string

func (a simAddr) Network() string { return "sim" }
func (a simAddr) String() string  { return string(a) }

func newSimPeer(conf string, opts Options, port int, bo BusOptions, open func(l any, cport int)) *simPeer {
	c := New("", opts)
	if conf != "" {
		loaded, err := Parse(conf)
		if err != nil {
			panic(err)
		}
		c = loaded
		c.opts, c.secret = opts, NewID()
		c.writableAt = nowMs() + writableDelay
	}
	c.SetMyself("127.0.0.1", port, port+10000, 0, "")
	b := &bus{opts: bo, timeout: bo.NodeTimeout.Milliseconds(), inbound: map[*link]struct{}{}, roleWake: make(chan struct{}, 1)}
	b.open = func(l *link, addr string) {
		cport, _ := strconv.Atoi(addr[strings.LastIndexByte(addr, ':')+1:])
		open(l, cport)
	}
	for _, n := range c.nodes {
		n.PingSent, n.ctime = 0, nowMs()
		if n.PongRecv != 0 {
			n.PongRecv = nowMs()
		}
	}
	c.bus = b
	b.roleWake <- struct{}{}
	return &simPeer{c: c, b: b}
}

func (p *simPeer) Tick() { p.c.tick(p.b) }

func (p *simPeer) RoleDue() bool {
	select {
	case <-p.b.roleWake:
		return true
	default:
		return false
	}
}

func (p *simPeer) Role() { p.c.applyRole(p.b.opts) }

// Opened tells the peer that its link is up, or that it could not be opened.
func (p *simPeer) Opened(l any, up bool) bool {
	if !up {
		p.c.opened(p.b, l.(*link), nil, errors.New("no connection"))
		return false
	}
	return p.c.opened(p.b, l.(*link), simConn{local: "127.0.0.1:1", remote: "127.0.0.1:2"}, nil)
}

func (p *simPeer) Accept() any {
	l := newLink(nil, true)
	l.conn, l.connected = simConn{local: "127.0.0.1:2", remote: "127.0.0.1:1"}, true
	p.c.mu.Lock()
	p.b.inbound[l] = struct{}{}
	p.c.mu.Unlock()
	return l
}

func (p *simPeer) Closed(l any) bool   { return l.(*link).closed }
func (p *simPeer) Close(l any)         { p.c.closeLink(l.(*link)) }
func (p *simPeer) Take(l any) [][]byte { return l.(*link).take() }

func (p *simPeer) Receive(l any, frame []byte) {
	m, err := decodeMessage(frame)
	if err != nil {
		panic(err)
	}
	p.c.receive(p.b, l.(*link), m)
}

func (p *simPeer) Meet(port int) { _ = p.c.Meet("127.0.0.1", port, port+10000) }
func (p *simPeer) AddSlots(from, to int) error {
	return p.c.AddSlots([]SlotRange{{from, to}})
}
func (p *simPeer) SetEpoch(e int64) error              { return p.c.SetConfigEpoch(e) }
func (p *simPeer) Replicate(id string) error           { return p.c.Replicate(id, true) }
func (p *simPeer) Failover(force, takeover bool) error { return p.c.Failover(force, takeover) }
func (p *simPeer) SetSlot(slot int, a, node string) error {
	return p.c.SetSlot(slot, a, node, func(int) int { return 0 })
}
func (p *simPeer) TakeOver(from, to int) { p.c.TakeOverSlots([]SlotRange{{from, to}}) }
func (p *simPeer) ID() string            { return p.c.MyID() }
func (p *simPeer) Config() string        { return p.c.Config() }
func (p *simPeer) Replica() bool         { return p.c.IsReplica() }
func (p *simPeer) Info() string          { return p.c.Info() }
func (p *simPeer) Known() int            { return len(p.c.nodes) }
func (p *simPeer) MasterID() string      { return p.c.myself.MasterID }

func (p *simPeer) Serves(slot int) (mine, healthy bool, epoch uint64) {
	return p.c.owner[slot] == p.c.myself, p.c.ok, p.c.myself.ConfigEpoch
}

// View is what the node thinks of the cluster: every node's role, master and
// failure, every master's epoch, and the slots.
func (p *simPeer) View() string {
	c := p.c
	ranges := c.rangesLocked(false)
	lines := make([]string, 0, len(c.nodes))
	for _, n := range c.nodes {
		line := n.ID[:8] + " " + (n.Flags &^ FlagMyself).String()
		if n.replica() {
			line += " of " + n.MasterID[:min(8, len(n.MasterID))]
		} else {
			line += " epoch " + strconv.FormatUint(n.ConfigEpoch, 10)
		}
		for _, r := range ranges[n] {
			line += " " + strconv.Itoa(r.Start) + "-" + strconv.Itoa(r.End)
		}
		lines = append(lines, line)
	}
	sortStrings(lines)
	return strings.Join(lines, "\n") + "\nok " + strconv.FormatBool(c.ok)
}

func sortStrings(s []string) {
	for i := range s {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func simBusOptions(timeout time.Duration, setMaster func(string, int), offset func() int64, age func() time.Duration, pause func(time.Time), resume func()) BusOptions {
	return BusOptions{NodeTimeout: timeout, SetMaster: setMaster, ReplOffset: offset, ReplDataAge: age, PauseWrites: pause, UnpauseWrites: resume,
		ReplicaValidityFactor: 10, ReplPingPeriod: 10 * time.Second}
}
