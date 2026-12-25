package cluster

import (
	"github.com/cachestorm/cachestorm/internal/logger"
)

// orphanDelay is how long a master is without a working replica before one of
// another master moves over: its own may come back.
const orphanDelay = 5000

// placementTickLocked moves this replica to a master that has lost all of its
// own, if it is the one to go: of the replicas of the masters that have the
// most working ones, and more than the migration barrier, the one with the
// smallest ID. The master orphaned for longest comes first.
func (c *Cluster) placementTickLocked(now int64) {
	if !c.opts.AllowReplicaMigration || !c.myself.replica() {
		return
	}
	working := make(map[string]int)
	for _, n := range c.nodes {
		if n.replica() && !n.failing() {
			working[n.MasterID]++
		}
	}
	var orphan *Node
	most := 0
	for _, n := range c.nodes {
		if n.replica() || n.numSlots == 0 || n.failing() || !n.migrateTo || working[n.ID] > 0 {
			n.orphanedTime = 0
			if !n.replica() && !n.failing() {
				most = max(most, working[n.ID])
			}
			continue
		}
		if n.orphanedTime == 0 {
			n.orphanedTime = now
		}
		if now-n.orphanedTime > orphanDelay && (orphan == nil || n.orphanedTime < orphan.orphanedTime) {
			orphan = n
		}
	}
	if orphan == nil || most <= c.opts.MigrationBarrier {
		return
	}
	for _, n := range c.nodes {
		master := c.masterLocked(n)
		donor := master != nil && !master.failing() && !n.failing() && working[master.ID] == most
		if n == c.myself && !donor || donor && n.ID < c.myself.ID {
			return
		}
	}
	logger.Info().Str("master", orphan.ID).Msg("cluster: migrating to an orphaned master")
	c.followLocked(orphan)
	c.updateStateLocked()
}
