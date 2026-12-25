package cluster

import "github.com/cachestorm/cachestorm/internal/logger"

// effects is what a change of the state asks for outside the cluster's lock.
// Whoever holds the lock for writing adds to it; release carries it out.
type effects struct {
	save     bool // write nodes.conf
	announce bool // tell every node about this one, once saved
	role     bool // wake the role goroutine
	votes    []*Node
	publish  []*message
	lost     [][]int // slots of this master another node took over, by update
	drop     []int   // those of them whose keys have to go
}

// release unlocks the cluster and carries out the effects gathered while it
// was locked. What the other nodes may rely on is saved before they are told:
// a vote is not sent when it could not be saved, since a restarted node would
// not remember it.
func (c *Cluster) release() {
	fx := c.after
	c.after = effects{}
	b := c.bus
	c.mu.Unlock()

	saved := true
	if fx.save {
		if err := c.save(false); err != nil {
			saved = false
			logger.Error().Err(err).Str("path", c.path).Msg("cluster: saving the node config failed")
		}
	}
	if b == nil {
		return
	}
	if fx.announce || len(fx.votes) > 0 {
		c.mu.Lock()
		if saved {
			for _, n := range fx.votes {
				c.sendLocked(n.link, msgFailoverAuthAck, c.headerLocked(msgFailoverAuthAck).encode())
			}
		}
		if fx.announce {
			c.pongLocked(func(*Node) bool { return true })
		}
		c.mu.Unlock()
	}
	if fx.role {
		b.wakeRole()
	}
	if b.opts.SlotsLost != nil {
		for _, slots := range fx.lost {
			b.opts.SlotsLost(slots)
		}
	}
	if b.opts.DelKeysInSlot != nil {
		for _, slot := range fx.drop {
			if c.servedElsewhere(slot) {
				b.opts.DelKeysInSlot(slot)
			}
		}
	}
	if b.opts.Publish != nil {
		for _, m := range fx.publish {
			b.opts.Publish(string(m.channel), m.payload)
		}
	}
}

// servedElsewhere reports whether this node is a master and slot another
// node's, which it may no longer be by the time its keys are to be deleted.
func (c *Cluster) servedElsewhere(slot int) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return !c.myself.replica() && c.owner[slot] != nil && c.owner[slot] != c.myself
}
