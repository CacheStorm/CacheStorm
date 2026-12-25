package cluster

import (
	"github.com/cachestorm/cachestorm/internal/logger"
)

// mflagForceAck asks for a vote although the master is up, for a manual
// failover.
const mflagForceAck = 1 << 1

const (
	electionDelay  = 500  // for the FAIL to reach every master
	electionJitter = 500  // so replicas rarely ask at the same time
	rankDelay      = 1000 // for each replica with more of the master's data
	minElection    = 2000
	refusalLogGap  = 10000
)

// election is a replica's attempt to take its master's place.
type election struct {
	startAt int64 // when to ask for votes, 0 without an attempt
	rank    int
	epoch   uint64 // the epoch votes were asked in, 0 before
	votes   map[string]struct{}
	// won is set when this replica is to become a master: by a majority,
	// or by CLUSTER FAILOVER TAKEOVER. The role goroutine then ends the
	// replication and calls promoteLocked.
	won       bool
	refusedAt int64 // when a reason not to start was last logged
}

// electionTickLocked moves the election along: a replica whose master is in
// FAIL, or whose master stands ready to hand over, waits its turn, asks every
// master for its vote in a new epoch, and wins with a majority.
func (c *Cluster) electionTickLocked(now int64) {
	e := &c.election
	master := c.masterLocked(c.myself)
	manual := c.handover.ready
	failed := master != nil && master.Flags&FlagFail != 0 && c.myself.Flags&FlagNoFailover == 0
	if e.won {
		return
	}
	if master == nil || master.numSlots == 0 || !manual && !failed {
		*e = election{refusedAt: e.refusedAt}
		return
	}
	if !manual && !c.dataFreshLocked() {
		if now-e.refusedAt > refusalLogGap {
			e.refusedAt = now
			logger.Info().Int64("age_ms", c.dataAge.Load()).Msg("cluster: not starting a failover, this replica's data is too old")
		}
		return
	}
	expiry := max(2*c.timeoutLocked(), minElection)
	if e.startAt == 0 || now > e.startAt+2*expiry {
		*e = election{startAt: now, refusedAt: e.refusedAt}
		if !manual {
			e.rank = c.rankLocked()
			e.startAt += electionDelay + int64(randN(electionJitter)) + int64(e.rank)*rankDelay
			logger.Info().Int64("delay_ms", e.startAt-now).Int("rank", e.rank).Int64("offset", c.myOffset.Load()).Msg("cluster: start of election delayed")
			// The other replicas rank themselves by the offsets they know.
			c.pongLocked(c.siblingLocked)
		}
	}
	if e.epoch != 0 || now < e.startAt || now > e.startAt+expiry {
		return
	}
	if rank := c.rankLocked(); !manual && rank > e.rank {
		logger.Info().Int("rank", rank).Msg("cluster: another replica has more data, election delayed")
		e.startAt += int64(rank-e.rank) * rankDelay
		e.rank = rank
		return
	}
	c.currentEpoch++
	c.after.save = true
	e.epoch, e.votes = c.currentEpoch, make(map[string]struct{})
	logger.Info().Uint64("epoch", e.epoch).Msg("cluster: starting a failover election")
	m := c.headerLocked(msgFailoverAuthRequest)
	if manual {
		m.mflags |= mflagForceAck
	}
	c.broadcastLocked(m)
}

// dataFreshLocked reports whether this replica heard from its master late
// enough before the failure to replace it.
func (c *Cluster) dataFreshLocked() bool {
	if c.bus == nil || c.bus.opts.ReplicaValidityFactor == 0 {
		return true
	}
	limit := c.bus.opts.ReplPingPeriod.Milliseconds() + c.bus.timeout*int64(c.bus.opts.ReplicaValidityFactor)
	return c.dataAge.Load()-c.bus.timeout <= limit
}

// siblingLocked reports whether n replicates the same master as this node.
func (c *Cluster) siblingLocked(n *Node) bool {
	return n != c.myself && n.replica() && c.myself.replica() && n.MasterID == c.myself.MasterID
}

// rankLocked is this replica's place in line: how many working replicas of
// its master have more data, or as much and a smaller ID.
func (c *Cluster) rankLocked() int {
	mine, rank := c.myOffset.Load(), 0
	for _, n := range c.nodes {
		if !c.siblingLocked(n) || n.failing() || n.Flags&FlagNoFailover != 0 {
			continue
		}
		if n.replOffset > mine || n.replOffset == mine && n.ID < c.myself.ID {
			rank++
		}
	}
	return rank
}

// voteLocked answers a replica that asks for this master's vote. A master
// votes once an epoch, so only one replica can win it, and once in two node
// timeouts for the place of the same master, so the winner has the time to
// tell everyone. It turns down a replica that does not know the newest owner
// of a slot it wants.
func (c *Cluster) voteLocked(from *Node, m *message, now int64) {
	if c.myself.replica() || c.myself.numSlots == 0 {
		return
	}
	master := c.masterLocked(from)
	refusal := ""
	switch {
	case m.currentEpoch < c.currentEpoch:
		refusal = "the request is of an old epoch"
	case c.lastVoteEpoch >= m.currentEpoch:
		refusal = "already voted in this epoch"
	case !from.replica():
		refusal = "it is not a replica"
	case master == nil:
		refusal = "its master is not known"
	case master.Flags&FlagFail == 0 && m.mflags&mflagForceAck == 0:
		refusal = "its master is up"
	case master.votedTime != 0 && now-master.votedTime < 2*c.timeoutLocked():
		refusal = "voted for the place of the same master a moment ago"
	default:
		for slot := range Slots {
			if owner := c.owner[slot]; testBit(m.slots[:], slot) && owner != nil && owner.ConfigEpoch > m.configEpoch {
				refusal = "a slot it claims has a newer owner"
				break
			}
		}
	}
	if refusal != "" {
		logger.Info().Str("node", from.ID).Uint64("epoch", m.currentEpoch).Str("reason", refusal).Msg("cluster: failover auth denied")
		return
	}
	c.lastVoteEpoch = m.currentEpoch
	master.votedTime = now
	c.after.save = true
	c.after.votes = append(c.after.votes, from)
	logger.Info().Str("node", from.ID).Uint64("epoch", m.currentEpoch).Msg("cluster: failover auth granted")
}

// countVoteLocked takes the vote of a master; with a majority this replica
// has won.
func (c *Cluster) countVoteLocked(from *Node, m *message, now int64) {
	e := &c.election
	if e.won || e.epoch == 0 || m.currentEpoch < e.epoch || from.replica() || from.numSlots == 0 {
		return
	}
	if now > e.startAt+max(2*c.timeoutLocked(), minElection) {
		return
	}
	e.votes[from.ID] = struct{}{}
	if len(e.votes) < c.majorityLocked() {
		return
	}
	logger.Info().Uint64("epoch", e.epoch).Msg("cluster: failover election won, this node is the new master")
	c.myself.ConfigEpoch = max(c.myself.ConfigEpoch, e.epoch)
	e.won = true
	c.after.save, c.after.role = true, true
}

// promoteLocked makes this replica, its replication ended, the master of the
// slots its master served.
func (c *Cluster) promoteLocked() {
	old := c.masterLocked(c.myself)
	c.leadLocked()
	if old != nil {
		slots := c.claimsLocked(old)
		for slot := range Slots {
			if testBit(slots[:], slot) {
				c.addSlotLocked(c.myself, slot)
			}
		}
	}
	c.updateStateLocked()
	c.after.save, c.after.announce = true, true
	logger.Info().Uint64("epoch", c.myself.ConfigEpoch).Msg("cluster: failover done, this node is now a master")
}

// leadLocked makes this node a master without slots.
func (c *Cluster) leadLocked() {
	c.myself.Flags = c.myself.Flags&^FlagSlave | FlagMaster
	c.myself.MasterID = ""
	c.election = election{}
	c.endHandoverLocked()
	c.after.role = true
}

// followLocked makes this node a replica of master n. The replication link
// is the role goroutine's to change.
func (c *Cluster) followLocked(n *Node) {
	me := c.myself
	if !me.replica() {
		c.flushSlotsLocked(me)
		c.migrating, c.importing = [Slots]*Node{}, [Slots]*Node{}
	}
	me.Flags = me.Flags&^FlagMaster | FlagSlave
	me.MasterID, me.ShardID = n.ID, n.ShardID
	n.migrateTo = true
	c.election = election{}
	c.endHandoverLocked()
	c.after.save, c.after.announce, c.after.role = true, true, true
	logger.Info().Str("master", n.ID).Msg("cluster: this node is now a replica")
}
