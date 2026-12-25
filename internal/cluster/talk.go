package cluster

import (
	"math/rand/v2"
	"net"

	"github.com/cachestorm/cachestorm/internal/logger"
)

const (
	// newcomerMs is how long a node counts as new, and newcomerGossip how
	// many nodes one message tells it about.
	newcomerMs     = 10000
	newcomerGossip = 100
	minGossip      = 3
)

// randN picks a number below n; the simulator replaces it.
var randN = rand.IntN

// headerLocked returns a message of type typ describing this node. A replica
// tells its master's slots and config epoch.
func (c *Cluster) headerLocked(typ msgType) *message {
	me, claims := c.myself, c.myself
	m := &message{typ: typ, sender: me.ID, currentEpoch: c.currentEpoch, flags: me.Flags &^ FlagMyself,
		port: me.Port, cport: me.CPort, tlsPort: me.TLSPort, stateOK: c.ok, hostname: me.Hostname, shardID: me.ShardID,
		replOffset: uint64(c.myOffset.Load())}
	if !c.ipLearnable {
		m.ip = me.IP
	}
	if me.replica() {
		m.masterID = me.MasterID
		if master := c.masterLocked(me); master != nil {
			claims = master
		}
	}
	m.configEpoch, m.slots = claims.ConfigEpoch, c.claimsLocked(claims)
	if c.handover.writersPaused {
		m.mflags |= mflagPaused
	}
	return m
}

func gossipOf(n *Node) gossipEntry {
	return gossipEntry{id: n.ID, ip: n.IP, port: n.Port, cport: n.CPort, tlsPort: n.TLSPort, flags: n.Flags &^ FlagMyself,
		pingSent: n.PingSent, pongRecv: n.PongRecv}
}

// newcomer reports whether the node on l joined a moment ago.
func newcomer(l *link) bool {
	return l.node != nil && nowMs()-l.node.ctime < newcomerMs
}

// gossipForLocked chooses the nodes a message on l tells about: every one in
// PFAIL and a few others at random. A node that has just joined hears of all,
// so a CLUSTER REPLICATE or SETSLOT sent to it finds the node it names.
func (c *Cluster) gossipForLocked(l *link) []gossipEntry {
	var out []gossipEntry
	var others []*Node
	for _, n := range c.nodes {
		switch {
		case n == c.myself || n == l.node || n.Flags&FlagHandshake != 0 || !n.reachableAt():
		case n.Flags&FlagPFail != 0 && len(out) < maxGossip:
			out = append(out, gossipOf(n))
		default:
			others = append(others, n)
		}
	}
	want := max(minGossip, len(c.nodes)/10)
	if newcomer(l) {
		want = newcomerGossip
	}
	want = min(want, len(others), maxGossip-len(out))
	for i := range want {
		j := i + randN(len(others)-i)
		others[i], others[j] = others[j], others[i]
		out = append(out, gossipOf(others[i]))
	}
	return out
}

// sendPingLocked sends a PING, PONG or MEET on l. The first ping without an
// answer starts the clock of the failure detection.
func (c *Cluster) sendPingLocked(l *link, typ msgType) {
	if !l.up() {
		return
	}
	m := c.headerLocked(typ)
	m.gossip = c.gossipForLocked(l)
	m.secret = c.secret
	if c.tagDigest != nil {
		m.tagDigest, m.hasTagDigest = c.tagDigest(), true
	}
	if typ != msgPong && !l.inbound && l.node.PingSent == 0 {
		l.node.PingSent = nowMs()
	}
	c.sendLocked(l, typ, m.encode())
}

// pongLocked sends an unasked PONG to the nodes that to picks, so they learn
// at once what changed here.
func (c *Cluster) pongLocked(to func(*Node) bool) {
	for _, n := range c.nodes {
		if n != c.myself && n.Flags&FlagHandshake == 0 && to(n) {
			c.sendPingLocked(n.link, msgPong)
		}
	}
}

func (c *Cluster) broadcastLocked(m *message) {
	frame := m.encode()
	for _, n := range c.nodes {
		if n != c.myself && n.Flags&FlagHandshake == 0 {
			c.sendLocked(n.link, m.typ, frame)
		}
	}
}

// Publish broadcasts a PUBLISH to every other node, which delivers it to its
// own subscribers and does not forward it.
func (c *Cluster) Publish(channel string, message []byte) {
	c.mu.Lock()
	defer c.release()
	if c.bus == nil || len(c.nodes) == 1 {
		return
	}
	m := c.headerLocked(msgPublish)
	if size := len(channel) + len(message); size > maxFrameLen-(len(m.encode())+1024) {
		logger.Warn().Int("bytes", size).Msg("cluster bus: PUBLISH message too large to broadcast")
		return
	}
	m.channel, m.payload = []byte(channel), message
	c.broadcastLocked(m)
}

// receive handles one message that arrived on l.
func (c *Cluster) receive(b *bus, l *link, m *message) {
	c.mu.Lock()
	defer c.release()
	if b.stopped || l.closed {
		return
	}
	if m.typ < msgTypeCount {
		c.stats.recv[m.typ]++
	}
	now := nowMs()
	switch m.typ {
	case msgPing, msgPong, msgMeet:
		c.receivePingLocked(l, m, now)
		return
	}
	from := c.nodes[m.sender]
	if from == nil || from == c.myself {
		return
	}
	c.heardLocked(from, m, now)
	switch m.typ {
	case msgFail:
		if n := c.nodes[m.about]; n != nil && n != c.myself && n.Flags&FlagFail == 0 {
			logger.Info().Str("node", n.ID).Str("reporter", from.ID).Msg("cluster: FAIL message received")
			c.failLocked(n, now)
		}
	case msgUpdate:
		if n := c.nodes[m.about]; n != nil && n != c.myself && n.ConfigEpoch < m.updateEpoch {
			c.becomeMasterLocked(n)
			c.claimLocked(n, m.updateEpoch, &m.updateSlots)
			c.updateStateLocked()
		}
	case msgPublish, msgPublishShard:
		c.after.publish = append(c.after.publish, m)
	case msgFailoverAuthRequest:
		c.voteLocked(from, m, now)
	case msgFailoverAuthAck:
		c.countVoteLocked(from, m, now)
	case msgMFStart:
		c.yieldToLocked(from, now)
	}
}

// heardLocked takes in what every message of a known node tells.
func (c *Cluster) heardLocked(from *Node, m *message, now int64) {
	from.dataReceived = now
	from.replOffset = int64(m.replOffset)
	if m.currentEpoch > c.currentEpoch {
		c.currentEpoch = m.currentEpoch
		c.after.save = true
	}
	if m.mflags&mflagPaused != 0 {
		c.masterPausedLocked(from, now)
	}
}

func (c *Cluster) receivePingLocked(l *link, m *message, now int64) {
	if m.typ != msgPong {
		c.learnMyIPLocked(l, m)
	}
	from := c.nodes[m.sender]
	switch {
	case !l.inbound && l.node.Flags&FlagHandshake != 0:
		if from = c.completeHandshakeLocked(l, m); from == nil {
			return
		}
	case !l.inbound && l.node.ID != m.sender:
		c.loseAddressLocked(l.node, m.sender)
		return
	case from == nil && m.typ == msgMeet:
		if ip := peerIP(l, m.ip); ip != "" && m.port > 0 && m.cport > 0 && m.sender != c.myself.ID {
			c.handshakeLocked(ip, m.port, m.cport, m.tlsPort, false)
		}
	}
	if from == c.myself {
		from = nil
	}
	if from != nil {
		if l.inbound && from.inbound != l {
			c.closeLinkLocked(from.inbound)
			from.inbound, l.node = l, from
		}
		if m.typ != msgPong {
			c.moveNodeLocked(from, peerIP(l, m.ip), m.port, m.cport, m.tlsPort)
		}
		if l == from.link {
			c.answeredLocked(from, now)
		}
		c.describedLocked(from, m)
		c.heardLocked(from, m, now)
		c.rolesLocked(from, m)
		c.correctLocked(l, from, m)
		c.gossipLocked(from, m, now)
	}
	if m.typ != msgPong {
		c.sendPingLocked(l, msgPong)
	}
}

// learnMyIPLocked takes the address another node reached this one at, when
// none is configured.
func (c *Cluster) learnMyIPLocked(l *link, m *message) {
	if !c.ipLearnable || !l.inbound || l.conn == nil || m.typ != msgMeet && c.myself.IP != "" {
		return
	}
	host, _, err := net.SplitHostPort(l.conn.LocalAddr().String())
	if err != nil || host == c.myself.IP {
		return
	}
	c.myself.IP = host
	c.after.save = true
	logger.Info().Str("ip", host).Msg("cluster: learned this node's IP address")
}

// describedLocked records what from says about itself beside its slots.
func (c *Cluster) describedLocked(from *Node, m *message) {
	if from.Hostname != m.hostname || m.shardID != "" && from.ShardID != m.shardID {
		from.Hostname = m.hostname
		if m.shardID != "" {
			from.ShardID = m.shardID
		}
		c.after.save = true
	}
	if c.masterLocked(c.myself) == from && c.myself.ShardID != from.ShardID {
		c.myself.ShardID = from.ShardID
		c.after.save = true
	}
	from.Flags = from.Flags&^FlagNoFailover | m.flags&FlagNoFailover
	if m.secret != "" && m.secret < c.secret {
		c.secret = m.secret
	}
	if m.hasTagDigest && c.tagDigest != nil && c.tagDigestDiffers != nil && c.tagDigest() != m.tagDigest {
		c.tagDigestDiffers(from.ID)
	}
}

// gossipLocked takes in what from tells about other nodes: a master's word
// counts for the failure detection, and nodes not known yet are added.
func (c *Cluster) gossipLocked(from *Node, m *message, now int64) {
	for i := range m.gossip {
		e := &m.gossip[i]
		failing := e.flags&(FlagPFail|FlagFail) != 0
		n := c.nodes[e.id]
		if n == c.myself || n == from {
			continue
		}
		if n == nil {
			if e.flags&(FlagHandshake|FlagNoAddr) == 0 && e.ip != "" && e.cport != 0 && !c.forgottenLocked(e.id, now) {
				c.addNodeLocked(&Node{ID: e.id, IP: e.ip, Port: e.port, CPort: e.cport, TLSPort: e.tlsPort,
					Flags: e.flags & (FlagMaster | FlagSlave | FlagNoFailover)})
				c.after.save = true
				logger.Info().Str("node", e.id).Str("from", from.ID).Msg("cluster: node learned through gossip")
			}
			continue
		}
		if !from.replica() {
			c.reportLocked(n, from, failing, now)
		}
		if failing {
			continue
		}
		if n.failing() || n.Flags&FlagNoAddr != 0 {
			if e.flags&FlagNoAddr == 0 && (n.IP != e.ip || n.CPort != e.cport) {
				c.moveNodeLocked(n, e.ip, e.port, e.cport, e.tlsPort)
			}
			continue
		}
		// Another node heard from it more recently: no need to ask again.
		if n.PingSent == 0 && len(n.failReports) == 0 && e.pongRecv > n.PongRecv && e.pongRecv <= now+pongClockSkewMs {
			n.PongRecv = e.pongRecv
		}
	}
}
