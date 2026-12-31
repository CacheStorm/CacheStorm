package server

import (
	"sync"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/store"
)

// batchTally counts the commands of a connection's pipeline and adds them to
// the server's statistics once, before their replies go out: a client that
// has its replies finds them counted. A command that could read the
// statistics has the ones before it counted first. A connection has one only
// while something is counted in it.
type batchTally struct {
	entries [16]tallyEntry
	used    int
}

type tallyEntry struct {
	name  string
	write bool
	slot  store.CommandSlot
	runs  store.CommandTally
	calls command.CallTally
}

var batchTallies = sync.Pool{New: func() any { return new(batchTally) }}

// tallyOf returns the entry that counts cmd, emptying the tally when other
// commands hold all of them.
func (c *Connection) tallyOf(cmd string, write bool) *tallyEntry {
	t := c.tally
	if t != nil {
		for i := range t.entries[:t.used] {
			if t.entries[i].name == cmd {
				return &t.entries[i]
			}
		}
		if t.used == len(t.entries) {
			c.flushTally()
			t = nil
		}
	}
	if t == nil {
		t = batchTallies.Get().(*batchTally)
		c.tally = t
	}
	e := &t.entries[t.used]
	t.used++
	e.name, e.write = cmd, write
	return e
}

func (c *Connection) flushTally() {
	t := c.tally
	if t == nil {
		return
	}
	for i := range t.entries[:t.used] {
		e := &t.entries[i]
		e.calls.Flush()
		n := store.GlobalMetrics.RecordTally(&e.slot, e.name, e.write, &e.runs)
		if n != 0 && c.plugins != nil {
			c.plugins.RunCountHooks(e.name, n)
		}
	}
	t.used = 0
	// Another connection may have the tally next.
	c.tally, c.run.tally, c.ctx.Tally = nil, nil, nil
	batchTallies.Put(t)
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
