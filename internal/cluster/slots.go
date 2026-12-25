package cluster

import (
	"errors"
	"fmt"

	"github.com/cachestorm/cachestorm/internal/logger"
)

func errUnknownNode(id string) error { return fmt.Errorf("ERR Unknown node %s", id) }

// The config epochs order the claims to a slot: the greatest one wins. Every
// node ends up with the same owner, whatever order it hears the claims in,
// as long as no two masters have the same epoch; those that do settle it
// when they meet (see rolesLocked).

// claimLocked records that master n says it serves slots since epoch. A slot
// moves to n when nobody serves it or its owner's epoch is lower. A slot this
// node is importing stays as it is until the import ends. A slot of n that is
// not among slots stays bound to n, for clients to be redirected, but is free
// for anyone to claim.
//
// A master that loses its last slot this way becomes a replica of n, as does
// a replica of such a master; one that keeps others deletes the keys of the
// slots it lost.
func (c *Cluster) claimLocked(n *Node, epoch uint64, slots *[Slots / 8]byte) {
	served := c.myself
	if master := c.masterLocked(c.myself); master != nil {
		served = master
	}
	var lost []int
	for slot := range Slots {
		owner := c.owner[slot]
		claimed := testBit(slots[:], slot)
		if owner == n {
			if claimed == testBit(c.notClaiming[:], slot) {
				c.setClaimingLocked(slot, claimed)
			}
			continue
		}
		if !claimed || c.importing[slot] != nil {
			continue
		}
		if owner != nil && owner.ConfigEpoch >= epoch && !testBit(c.notClaiming[:], slot) {
			continue
		}
		if owner == served {
			lost = append(lost, slot)
		}
		c.migrating[slot] = nil
		c.addSlotLocked(n, slot)
		c.after.save = true
	}
	if n.ConfigEpoch < epoch {
		n.ConfigEpoch = epoch
		c.after.save = true
	}
	if len(lost) == 0 || n == c.myself {
		return
	}
	if served == c.myself {
		c.after.lost = append(c.after.lost, lost)
	}
	switch {
	case served.numSlots == 0 && (c.opts.AllowReplicaMigration || n.ShardID == c.myself.ShardID):
		logger.Info().Str("master", n.ID).Msg("cluster: configuration change detected, reconfiguring this node as a replica")
		c.followLocked(n)
	case served == c.myself:
		c.after.drop = append(c.after.drop, lost...)
	}
}

// claimsLocked returns the slots n itself says it serves. Only these may be
// passed on: told with the epoch of n, one it has let go of would be taken
// from its new owner.
func (c *Cluster) claimsLocked(n *Node) [Slots / 8]byte {
	slots := n.slots
	for i, b := range &c.notClaiming {
		slots[i] &^= b
	}
	return slots
}

func (c *Cluster) setClaimingLocked(slot int, claiming bool) {
	if claiming {
		clearBit(c.notClaiming[:], slot)
	} else {
		setBit(c.notClaiming[:], slot)
	}
}

// rolesLocked takes in the role, the slots and the epoch from announces.
func (c *Cluster) rolesLocked(from *Node, m *message) {
	if m.masterID != "" {
		c.isReplicaLocked(from, m)
		return
	}
	if from.replica() {
		c.becomeMasterLocked(from)
	}
	if m.configEpoch != from.ConfigEpoch || m.slots != c.claimsLocked(from) {
		c.claimLocked(from, m.configEpoch, &m.slots)
		c.updateStateLocked()
	}
	// Of two masters with the same epoch the one with the smaller ID takes
	// a new one, so that they can be told apart.
	me := c.myself
	if !me.replica() && me.ConfigEpoch == m.configEpoch && me.ID < from.ID {
		c.newEpochLocked()
		logger.Info().Uint64("epoch", me.ConfigEpoch).Str("other", from.ID).Msg("cluster: config epoch collision resolved")
	}
}

// isReplicaLocked records that from is a replica of the master it names. A
// replica tells its master's slots: when it was a master until now, that is
// how its own slots, and only those, find their new owner.
func (c *Cluster) isReplicaLocked(from *Node, m *message) {
	master := c.nodes[m.masterID]
	wasMaster := !from.replica()
	if !wasMaster && from.MasterID == m.masterID {
		return
	}
	from.Flags = from.Flags&^FlagMaster | FlagSlave
	from.MasterID = m.masterID
	from.ConfigEpoch = 0 // only a master's means anything
	from.failReports = nil
	c.after.save = true
	if master != nil {
		master.migrateTo = true
	}
	if wasMaster {
		if master != nil && master != c.myself && !master.replica() {
			slots := c.claimsLocked(master)
			for i, b := range &m.slots {
				slots[i] |= b & from.slots[i]
			}
			c.claimLocked(master, max(m.configEpoch, master.ConfigEpoch), &slots)
		}
		for slot := range Slots {
			if c.owner[slot] == from {
				c.delSlotLocked(slot)
			}
		}
		if c.masterLocked(c.myself) == from && master != nil && master != c.myself && !master.replica() {
			logger.Info().Str("master", master.ID).Msg("cluster: this node's master became a replica, following its master")
			c.followLocked(master)
		}
	}
	c.updateStateLocked()
}

// becomeMasterLocked records that another node is a master.
func (c *Cluster) becomeMasterLocked(n *Node) {
	if n.replica() {
		n.Flags = n.Flags&^FlagSlave | FlagMaster
		n.MasterID = ""
		c.after.save = true
	}
}

// correctLocked answers a sender that claims slots which moved on: it is told
// about each node that has them with a greater epoch.
func (c *Cluster) correctLocked(l *link, from *Node, m *message) {
	speaksFor := from
	if master := c.masterLocked(from); master != nil {
		speaksFor = master
	}
	if m.slots == c.claimsLocked(speaksFor) {
		return
	}
	var told []*Node
next:
	for slot := range Slots {
		if !testBit(m.slots[:], slot) {
			continue
		}
		n := c.owner[slot]
		if n == nil || n == speaksFor || n.ConfigEpoch <= m.configEpoch || testBit(c.notClaiming[:], slot) {
			continue
		}
		for _, t := range told {
			if t == n {
				continue next
			}
		}
		told = append(told, n)
		u := c.headerLocked(msgUpdate)
		u.about, u.updateEpoch, u.updateSlots = n.ID, n.ConfigEpoch, c.claimsLocked(n)
		c.sendLocked(l, msgUpdate, u.encode())
	}
}

// newEpochLocked gives this node a config epoch greater than any known one.
func (c *Cluster) newEpochLocked() {
	c.currentEpoch = c.maxEpochLocked() + 1
	c.myself.ConfigEpoch = c.currentEpoch
	c.after.save = true
}

func (c *Cluster) maxEpochLocked() uint64 {
	greatest := c.currentEpoch
	for _, n := range c.nodes {
		greatest = max(greatest, n.ConfigEpoch)
	}
	return greatest
}

// bumpEpochLocked gives this node a new epoch unless it already has the
// greatest one, without asking the other masters.
func (c *Cluster) bumpEpochLocked() bool {
	if c.myself.ConfigEpoch != 0 && c.myself.ConfigEpoch == c.maxEpochLocked() {
		return false
	}
	c.newEpochLocked()
	return true
}

// BumpEpoch implements CLUSTER BUMPEPOCH: it reports whether the config
// epoch changed and the epoch this node now has.
func (c *Cluster) BumpEpoch() (bool, uint64) {
	c.mu.Lock()
	defer c.release()
	return c.bumpEpochLocked(), c.myself.ConfigEpoch
}

// SetConfigEpoch implements CLUSTER SET-CONFIG-EPOCH.
func (c *Cluster) SetConfigEpoch(epoch int64) error {
	c.mu.Lock()
	defer c.release()
	switch {
	case epoch < 0:
		return fmt.Errorf("ERR Invalid config epoch specified: %d", epoch)
	case len(c.nodes) > 1:
		return errors.New("ERR The user can assign a config epoch only when the node does not know any other node.") //nolint:staticcheck // Redis reply text
	case c.myself.ConfigEpoch != 0:
		return errors.New("ERR Node config epoch is already non-zero")
	}
	c.myself.ConfigEpoch = uint64(epoch)
	c.currentEpoch = max(c.currentEpoch, uint64(epoch))
	c.updateStateLocked()
	c.after.save = true
	return nil
}

// CheckSlots validates one range of an ADDSLOTS (del false) or DELSLOTS
// call, with seen holding the slots the call named before.
func (c *Cluster) CheckSlots(seen []bool, del bool, r SlotRange) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.checkSlotsLocked(seen, del, r)
}

func (c *Cluster) checkSlotsLocked(seen []bool, del bool, r SlotRange) error {
	for slot := r.Start; slot <= r.End; slot++ {
		switch {
		case del && c.owner[slot] == nil:
			return fmt.Errorf("ERR Slot %d is already unassigned", slot)
		case !del && c.owner[slot] != nil:
			return fmt.Errorf("ERR Slot %d is already busy", slot)
		case seen[slot]:
			return fmt.Errorf("ERR Slot %d specified multiple times", slot)
		}
		seen[slot] = true
	}
	return nil
}

// AddSlots assigns the slots of ranges to this node (ADDSLOTS, ADDSLOTSRANGE).
// Nothing changes when a slot is busy or given twice.
func (c *Cluster) AddSlots(ranges []SlotRange) error {
	return c.changeSlots(ranges, false, func(slot int) {
		c.importing[slot] = nil
		c.addSlotLocked(c.myself, slot)
	})
}

// DelSlots unassigns the slots of ranges (DELSLOTS, DELSLOTSRANGE).
func (c *Cluster) DelSlots(ranges []SlotRange) error {
	return c.changeSlots(ranges, true, func(slot int) {
		c.migrating[slot] = nil
		c.importing[slot] = nil
		c.delSlotLocked(slot)
	})
}

func (c *Cluster) changeSlots(ranges []SlotRange, del bool, change func(slot int)) error {
	c.mu.Lock()
	defer c.release()
	seen := make([]bool, Slots)
	for _, r := range ranges {
		if err := c.checkSlotsLocked(seen, del, r); err != nil {
			return err
		}
	}
	for slot, named := range seen {
		if named {
			change(slot)
		}
	}
	c.updateStateLocked()
	c.after.save = true
	return nil
}

// FlushSlots unassigns every slot this node serves.
func (c *Cluster) FlushSlots() {
	c.mu.Lock()
	defer c.release()
	c.flushSlotsLocked(c.myself)
	c.migrating, c.importing = [Slots]*Node{}, [Slots]*Node{}
	c.updateStateLocked()
	c.after.save = true
}

func (c *Cluster) flushSlotsLocked(n *Node) {
	for slot := range Slots {
		if c.owner[slot] == n {
			c.delSlotLocked(slot)
		}
	}
}

// ClaimSlot is told that this node holds keys of slot when it starts: the
// slot becomes this node's when nobody serves it, and is marked as importing
// from its owner otherwise. A replica holds its master's keys.
func (c *Cluster) ClaimSlot(slot int) {
	c.mu.Lock()
	defer c.release()
	owner := c.owner[slot]
	if c.myself.replica() || owner == c.myself || c.importing[slot] != nil {
		return
	}
	if owner == nil {
		logger.Warn().Int("slot", slot).Msg("cluster: I have keys for an unassigned slot, taking responsibility for it")
		c.addSlotLocked(c.myself, slot)
	} else {
		logger.Warn().Int("slot", slot).Str("owner", owner.ID).Msg("cluster: I have keys for a slot served by another node, setting it to importing")
		c.importing[slot] = owner
	}
	c.updateStateLocked()
}

// SetSlot implements CLUSTER SETSLOT slot MIGRATING|IMPORTING|NODE|STABLE.
// keysInSlot counts the keys this node holds in a slot.
//
// NODE ends a migration: a node giving away a slot must hold no keys of it,
// and a master that gives away its last one becomes a replica of the new
// owner. The node that was importing the slot takes a new config epoch, so
// its claim wins everywhere, and tells the others at once.
func (c *Cluster) SetSlot(slot int, action, nodeID string, keysInSlot func(int) int) error {
	c.mu.Lock()
	defer c.release()
	me := c.myself
	if me.replica() {
		return errors.New("ERR Please use SETSLOT only with masters.") //nolint:staticcheck // Redis reply text
	}
	mine := c.owner[slot] == me
	var n *Node
	switch action {
	case "MIGRATING":
		if !mine {
			return fmt.Errorf("ERR I'm not the owner of hash slot %d", slot)
		}
	case "IMPORTING":
		if mine {
			return fmt.Errorf("ERR I'm already the owner of hash slot %d", slot)
		}
	}
	if action != "STABLE" {
		if n = c.nodes[nodeID]; n == nil {
			if action == "NODE" {
				return errUnknownNode(nodeID)
			}
			return fmt.Errorf("ERR I don't know about node %s", nodeID)
		}
		if n.replica() {
			return errors.New("ERR Target node is not a master")
		}
	}
	switch action {
	case "MIGRATING":
		c.migrating[slot] = n
	case "IMPORTING":
		c.importing[slot] = n
	case "STABLE":
		c.migrating[slot], c.importing[slot] = nil, nil
	case "NODE":
		keys := keysInSlot(slot)
		if mine && n != me && keys != 0 {
			return fmt.Errorf("ERR Can't assign hashslot %d to a different node while I still hold keys for this hash slot.", slot) //nolint:staticcheck // Redis reply text
		}
		if keys == 0 {
			c.migrating[slot] = nil
		}
		c.addSlotLocked(n, slot)
		switch {
		case mine && me.numSlots == 0 && c.opts.AllowReplicaMigration:
			logger.Info().Str("master", n.ID).Msg("cluster: this node gave away its last slot, reconfiguring it as a replica")
			c.followLocked(n)
		case n == me && c.importing[slot] != nil:
			c.importing[slot] = nil
			c.bumpEpochLocked()
			c.after.announce = true
		}
	}
	c.updateStateLocked()
	c.after.save = true
	return nil
}

// Reset implements CLUSTER RESET: this node becomes a master serving no
// slots and forgets every other node; a hard reset also zeroes the epochs and
// takes a new node ID.
func (c *Cluster) Reset(hard bool) {
	c.mu.Lock()
	defer c.release()
	me := c.myself
	if me.replica() {
		c.leadLocked()
		me.ShardID = NewID()
	}
	c.endHandoverLocked()
	for _, n := range c.nodes {
		if n != me {
			c.delNodeLocked(n)
		}
	}
	c.flushSlotsLocked(me)
	c.migrating, c.importing = [Slots]*Node{}, [Slots]*Node{}
	c.blacklist = nil
	c.minorityTime = 0
	c.writableAt = 0
	if hard {
		c.currentEpoch, c.lastVoteEpoch, me.ConfigEpoch = 0, 0, 0
		me.ShardID = NewID()
		c.renameNodeLocked(me, NewID())
	}
	c.updateStateLocked()
	c.after.save = true
}
