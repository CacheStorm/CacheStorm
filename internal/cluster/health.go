package cluster

import (
	"github.com/cachestorm/cachestorm/internal/logger"
)

const (
	ticksPerProbe = 10 // a random node is pinged once a second
	probeSample   = 5
)

// tick runs every cronInterval: it opens the missing links, pings, and flags
// the nodes that stay silent.
func (c *Cluster) tick(b *bus) {
	c.sampleReplication(b.opts)
	c.mu.Lock()
	defer c.release()
	if b.stopped {
		return
	}
	now := nowMs()
	b.ticks++
	var idle []*Node
	for _, n := range c.nodes {
		if n == c.myself {
			continue
		}
		if n.Flags&FlagHandshake != 0 && now-n.ctime > max(b.timeout, minHandshakeTime.Milliseconds()) {
			c.delNodeLocked(n)
			continue
		}
		if n.link == nil && n.reachableAt() && now >= n.nextDial {
			c.connectLocked(b, n)
		}
		c.probeLocked(b, n, now)
		if n.link.up() && n.PingSent == 0 && n.Flags&FlagHandshake == 0 {
			idle = append(idle, n)
		}
	}
	if b.ticks%ticksPerProbe == 0 && len(idle) > 0 {
		oldest := idle[randN(len(idle))]
		for range probeSample - 1 {
			if n := idle[randN(len(idle))]; n.PongRecv < oldest.PongRecv {
				oldest = n
			}
		}
		c.sendPingLocked(oldest.link, msgPing)
	}
	c.handoverTickLocked(now)
	c.electionTickLocked(now)
	c.placementTickLocked(now)
	if !c.ok {
		c.updateStateLocked()
	}
}

// probeLocked pings n when its last answer is getting old, replaces a link
// that swallows pings, and flags n PFAIL once it was silent for the node
// timeout.
func (c *Cluster) probeLocked(b *bus, n *Node, now int64) {
	yielding := c.handover.writersPaused && c.handover.replica == n
	if n.link.up() && (yielding || n.PingSent == 0 && now-n.PongRecv > b.timeout/2) {
		c.sendPingLocked(n.link, msgPing)
	}
	if n.PingSent == 0 || n.Flags&FlagHandshake != 0 {
		return
	}
	silent := now - max(n.PingSent, n.dataReceived)
	if n.link.up() && silent > b.timeout/2 && now-n.link.ctime > b.timeout {
		c.closeLinkLocked(n.link)
	}
	if silent <= b.timeout || n.Flags&FlagFail != 0 {
		return
	}
	if n.Flags&FlagPFail == 0 {
		n.Flags |= FlagPFail
		logger.Info().Str("node", n.ID).Msg("cluster: node is not reachable, marking it PFAIL")
		c.updateStateLocked()
	}
	c.judgeLocked(n, now)
}

// answeredLocked notes the answer of n to a ping. That ends a PFAIL. A node
// in FAIL comes back at once when it serves no slots; a master that does is
// given time to be replaced, and comes back when nobody did.
func (c *Cluster) answeredLocked(n *Node, now int64) {
	n.PongRecv, n.PingSent = now, 0
	if !n.failing() {
		return
	}
	if n.Flags&FlagFail != 0 {
		if !n.replica() && n.numSlots > 0 && now-n.failTime <= failUndoMult*c.timeoutLocked() {
			return
		}
		logger.Info().Str("node", n.ID).Msg("cluster: clearing the FAIL state of a reachable node")
		c.after.save = true
	}
	n.Flags &^= FlagPFail | FlagFail
	c.updateStateLocked()
}

func (c *Cluster) timeoutLocked() int64 {
	if c.bus == nil {
		return 0
	}
	return c.bus.timeout
}

// votesLocked reports whether n has a say in what the masters decide.
func (c *Cluster) votesLocked(n *Node) bool {
	return !n.replica() && n.Flags&FlagHandshake == 0 && (n.numSlots > 0 || c.size == 0)
}

// majorityLocked is how many of the masters serving slots decide.
func (c *Cluster) majorityLocked() int { return c.size/2 + 1 }

// reportLocked records whether the master from finds n failing.
func (c *Cluster) reportLocked(n, from *Node, failing bool, now int64) {
	if !failing {
		delete(n.failReports, from)
		return
	}
	if n.failReports == nil {
		n.failReports = make(map[*Node]int64)
	}
	n.failReports[from] = now
	c.judgeLocked(n, now)
}

// failureReportsLocked counts the masters that lately reported n failing and
// that count returns true for.
func (c *Cluster) failureReportsLocked(n *Node, now int64, count func(*Node) bool) int {
	reports := 0
	for from, at := range n.failReports {
		if now-at <= failReportMult*c.timeoutLocked() && !from.replica() && count(from) {
			reports++
		}
	}
	return reports
}

// judgeLocked turns the PFAIL of n into FAIL, and tells every node, once a
// majority of the voting masters find it failing.
func (c *Cluster) judgeLocked(n *Node, now int64) {
	if n.Flags&FlagPFail == 0 || n.Flags&FlagFail != 0 {
		return
	}
	against := c.failureReportsLocked(n, now, c.votesLocked)
	if c.votesLocked(c.myself) {
		against++
	}
	if against < c.majorityLocked() {
		return
	}
	logger.Info().Str("node", n.ID).Msg("cluster: marking node as failing (quorum reached)")
	c.failLocked(n, now)
	m := c.headerLocked(msgFail)
	m.about = n.ID
	c.broadcastLocked(m)
}

func (c *Cluster) failLocked(n *Node, now int64) {
	n.Flags = n.Flags&^FlagPFail | FlagFail
	n.failTime = now
	c.after.save = true
	c.updateStateLocked()
}

// CountFailureReports implements CLUSTER COUNT-FAILURE-REPORTS: the number
// of masters that recently reported node id as failing.
func (c *Cluster) CountFailureReports(id string) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := c.nodes[id]
	if n == nil {
		return 0, errUnknownNode(id)
	}
	return c.failureReportsLocked(n, nowMs(), func(*Node) bool { return true }), nil
}

// updateStateLocked works out whether this node may serve: with full
// coverage required every slot needs an owner that is not in FAIL, and more
// than half of the masters serving slots must be reachable. A master that was
// cut off from them, or that has just restarted, may have been replaced
// without knowing; it waits to hear of that before it serves again.
func (c *Cluster) updateStateLocked() {
	now := nowMs()
	masters, reachable := 0, 0
	for _, n := range c.nodes {
		if n.replica() || n.numSlots == 0 {
			continue
		}
		masters++
		if !n.failing() {
			reachable++
		}
	}
	c.size = masters
	ok := reachable >= c.majorityLocked()
	if !ok && masters > 0 {
		c.minorityTime = now
	}
	if c.opts.RequireFullCoverage {
		for slot := 0; ok && slot < Slots; slot++ {
			ok = c.owner[slot] != nil && c.owner[slot].Flags&FlagFail == 0
		}
	}
	if ok && !c.ok && !c.myself.replica() {
		wait := min(max(c.timeoutLocked(), minRejoinDelay), maxRejoinDelay)
		if now-c.minorityTime < wait || len(c.nodes) > 1 && now < c.writableAt {
			return
		}
	}
	if ok != c.ok {
		c.ok = ok
		logger.Info().Bool("ok", ok).Msg("cluster: state changed")
	}
}
