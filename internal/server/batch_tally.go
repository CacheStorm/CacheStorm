package server

import (
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/store"
)

// batchTally counts the commands of a connection's pipeline and adds them to
// the server's statistics once, before their replies go out: a client that
// has its replies finds them counted. A command that could read the
// statistics has the ones before it counted first. Two entries serve a
// pipeline that alternates between two commands.
type batchTally struct {
	entries [2]tallyEntry
	used    int
}

type tallyEntry struct {
	name  string
	write bool
	slot  store.CommandSlot
	runs  store.CommandTally
	calls command.CallTally
}

// tallyOf returns the entry that counts cmd, emptying the tally when other
// commands hold all of them.
func (c *Connection) tallyOf(cmd string, write bool) *tallyEntry {
	t := &c.tally
	for i := range t.entries[:t.used] {
		if t.entries[i].name == cmd {
			return &t.entries[i]
		}
	}
	if t.used == len(t.entries) {
		c.flushTally()
	}
	e := &t.entries[t.used]
	t.used++
	e.name, e.write = cmd, write
	return e
}

func (c *Connection) flushTally() {
	t := &c.tally
	for i := range t.entries[:t.used] {
		e := &t.entries[i]
		e.calls.Flush()
		n := store.GlobalMetrics.RecordTally(&e.slot, e.name, e.write, &e.runs)
		if n != 0 && c.plugins != nil {
			c.plugins.RunCountHooks(e.name, n)
		}
	}
	t.used = 0
}

// countRun counts a run of cmd that is not tallied.
func (c *Connection) countRun(cmd string, elapsed time.Duration) {
	store.GlobalMetrics.RecordCommandIn(&c.metricSlot, cmd, elapsed.Nanoseconds())
	if c.traits(cmd).has(ntWrite) {
		store.GlobalMetrics.RecordWrite()
	} else {
		store.GlobalMetrics.RecordRead()
	}
	if c.plugins != nil {
		c.plugins.RunCountHooks(cmd, 1)
	}
}
