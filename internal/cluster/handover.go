package cluster

import (
	"errors"
	"fmt"
	"time"

	"github.com/cachestorm/cachestorm/internal/logger"
)

// mflagPaused marks the messages of a master that holds its writers back;
// their replication offset is the one its replica has to reach.
const mflagPaused = 1 << 0

const (
	handoverTime = 5000             // a manual failover not done by then is given up
	pauseTime    = 2 * handoverTime // the writers resume on their own after this
)

// handover is a manual failover under way, on the replica that is to take
// over or on its master.
type handover struct {
	until int64 // 0 without one

	// On the replica: the final offset of the master, once told, and
	// whether the election may start.
	target      int64
	targetKnown bool
	ready       bool

	// On the master: the replica to yield to, until when the writers are
	// to pause, and whether the role goroutine has paused them.
	replica       *Node
	pauseUntil    int64
	writersPaused bool
}

// role is the part of the node's role the role goroutine has carried out,
// and only it uses these fields.
type role struct {
	known       bool
	master      string // the address replicated from, empty for none
	pausedUntil int64
}

// Failover implements CLUSTER FAILOVER [FORCE|TAKEOVER] on a replica. The
// plain form asks the master to hold its writers back until this replica has
// all of its data; FORCE goes to the election at once and TAKEOVER needs no
// votes either.
func (c *Cluster) Failover(force, takeover bool) error {
	c.mu.Lock()
	defer c.release()
	master := c.masterLocked(c.myself)
	switch {
	case !c.myself.replica():
		return errors.New("ERR You should send CLUSTER FAILOVER to a replica")
	case master == nil:
		return errors.New("ERR I'm a replica but my master is unknown to me")
	case !force && !takeover && (master.Flags&FlagFail != 0 || !master.link.up()):
		return errors.New("ERR Master is down or failed, please use CLUSTER FAILOVER FORCE")
	}
	c.endHandoverLocked()
	c.election = election{}
	switch {
	case takeover:
		c.newEpochLocked()
		c.election.won = true
		c.after.role = true
	case force:
		c.handover = handover{until: nowMs() + handoverTime, ready: true}
	default:
		c.handover = handover{until: nowMs() + handoverTime}
		c.sendLocked(master.link, msgMFStart, c.headerLocked(msgMFStart).encode())
	}
	logger.Info().Bool("force", force).Bool("takeover", takeover).Msg("cluster: manual failover requested")
	return nil
}

// Replicate implements CLUSTER REPLICATE: this node becomes a replica of
// node id. empty reports that this node holds no keys.
func (c *Cluster) Replicate(id string, empty bool) error {
	c.mu.Lock()
	defer c.release()
	n := c.nodes[id]
	switch {
	case n == nil:
		return errUnknownNode(id)
	case n == c.myself:
		return errors.New("ERR Can't replicate myself")
	case n.replica():
		return errors.New("ERR I can only replicate a master, not a replica.") //nolint:staticcheck // Redis reply text
	case !c.myself.replica() && (c.myself.numSlots > 0 || !empty):
		return errors.New("ERR To set a master the node must be empty and without assigned slots.") //nolint:staticcheck // Redis reply text
	}
	c.followLocked(n)
	c.updateStateLocked()
	return nil
}

// yieldToLocked is the master's side: from, one of its replicas, asks for
// its place.
func (c *Cluster) yieldToLocked(from *Node, now int64) {
	if c.myself.replica() || c.masterLocked(from) != c.myself {
		return
	}
	c.handover = handover{until: now + handoverTime, replica: from, pauseUntil: now + pauseTime}
	c.after.role = true
	logger.Info().Str("replica", from.ID).Msg("cluster: manual failover requested by a replica, pausing the writers")
}

// masterPausedLocked is the replica's side: its master holds the writers
// back, at the offset it just told.
func (c *Cluster) masterPausedLocked(from *Node, now int64) {
	h := &c.handover
	if h.until == 0 || h.targetKnown || h.ready || c.masterLocked(c.myself) != from {
		return
	}
	h.target, h.targetKnown = from.replOffset, true
	logger.Info().Int64("offset", h.target).Msg("cluster: received the replication offset of the paused master for the manual failover")
	c.handoverTickLocked(now)
}

// handoverTickLocked lets the election start once this replica has all the
// data of its paused master, and gives up what takes too long.
func (c *Cluster) handoverTickLocked(now int64) {
	h := &c.handover
	if h.until == 0 {
		return
	}
	if now > h.until {
		logger.Warn().Msg("cluster: manual failover timed out")
		c.endHandoverLocked()
		return
	}
	if h.targetKnown && !h.ready && c.myOffset.Load() >= h.target {
		h.ready = true
		logger.Info().Msg("cluster: all of the master's replication stream processed, manual failover can start")
	}
}

// endHandoverLocked ends a manual failover, done or not; a master resumes
// its writers.
func (c *Cluster) endHandoverLocked() {
	if c.handover.replica != nil {
		c.after.role = true
	}
	c.handover = handover{}
}

func (b *bus) wakeRole() {
	select {
	case b.roleWake <- struct{}{}:
	default:
	}
}

// roleLoop carries out what the node's role asks of the rest of the server,
// when woken and once a second: these calls may take long and need the
// cluster unlocked.
func (c *Cluster) roleLoop(b *bus) {
	defer b.wg.Done()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-b.roleWake:
		case <-t.C:
		}
		c.applyRole(b.opts)
	}
}

func (c *Cluster) applyRole(opts BusOptions) {
	c.applyPause(opts)
	if opts.SetMaster == nil {
		return
	}
	c.mu.RLock()
	won := c.election.won
	c.mu.RUnlock()
	if won {
		// The replication ends before the slots change hands: a node never
		// serves them as a read-only replica.
		opts.SetMaster("", 0)
		c.role.known, c.role.master = true, ""
		c.mu.Lock()
		if c.election.won {
			c.promoteLocked()
		}
		c.release()
	}
	c.mu.RLock()
	ip, port, target := "", 0, ""
	replica, master := c.myself.replica(), c.masterLocked(c.myself)
	if master != nil && master.IP != "" {
		ip, port = master.IP, master.Port
		target = fmt.Sprintf("%s %d", ip, port)
	}
	c.mu.RUnlock()
	if replica && target == "" {
		return // not known where the master is, yet
	}
	if !c.role.known && !replica || c.role.known && c.role.master == target {
		c.role.known = true
		return
	}
	opts.SetMaster(ip, port)
	c.role.known, c.role.master = true, target
}

// applyPause pauses or resumes the writers of a master that hands over.
func (c *Cluster) applyPause(opts BusOptions) {
	c.mu.RLock()
	until := c.handover.pauseUntil
	c.mu.RUnlock()
	if until == c.role.pausedUntil {
		return
	}
	c.role.pausedUntil = until
	if until == 0 {
		if opts.UnpauseWrites != nil {
			opts.UnpauseWrites()
		}
		return
	}
	if opts.PauseWrites != nil {
		opts.PauseWrites(time.UnixMilli(until))
	}
	// No write is under way now, so the offset read here is final.
	c.sampleReplication(opts)
	c.mu.Lock()
	if c.handover.pauseUntil == until {
		c.handover.writersPaused = true
		c.sendPingLocked(c.handover.replica.link, msgPing)
	}
	c.release()
}

// sampleReplication records this node's replication offset and data age for
// the messages and the failover checks.
func (c *Cluster) sampleReplication(opts BusOptions) {
	if opts.ReplOffset != nil {
		c.myOffset.Store(opts.ReplOffset())
	}
	if opts.ReplDataAge != nil {
		c.dataAge.Store(opts.ReplDataAge().Milliseconds())
	}
}
