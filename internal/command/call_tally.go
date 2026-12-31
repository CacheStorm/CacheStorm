package command

import (
	"slices"
	"time"
)

// tallyQuick is how many microseconds a call may take to be counted in a
// CallTally: the histogram slots of the calls below it are kept apart.
const tallyQuick = 8

// CallTally counts calls of one command on one connection until Flush adds
// them to the shared statistics. Every core that runs commands writes the
// shared counters, and fetching their cache lines from each other costs more
// than the counting; a pipeline that counts for itself writes them once. It
// is not safe for concurrent use.
type CallTally struct {
	st    *commandStat
	calls int64
	usec  int64
	dirty int64
	quick [tallyQuick]int32
}

// add counts a call that succeeded, or reports false when the call has to be
// counted directly.
func (c *CallTally) add(st *commandStat, usec int64, dirtied bool) bool {
	if usec < 0 || usec >= tallyQuick {
		return false
	}
	if c.st != st {
		c.Flush()
		c.st = st
	}
	c.calls++
	c.usec += usec
	c.quick[usec]++
	if dirtied {
		c.dirty++
	}
	return true
}

// Flush adds what was counted to the shared statistics.
func (c *CallTally) Flush() {
	if c.calls == 0 {
		return
	}
	if c.dirty != 0 {
		dirty.Add(c.dirty)
	}
	c.st.calls.Add(c.calls)
	if c.usec != 0 {
		c.st.usec.Add(c.usec)
	}
	if commandStats.tracking.Load() {
		h := c.st.histogram()
		for usec, n := range c.quick {
			if n != 0 {
				h.recordN(int64(usec)*int64(time.Microsecond), int64(n))
			}
		}
	}
	*c = CallTally{st: c.st}
}

// plainCommands only answer: they look at no key and nothing else.
var plainCommands = []string{"PING", "ECHO"}

// PipelineCounted lists the commands whose calls may be counted once per
// pipeline: they work on the keys their arguments name, so they neither read
// the statistics nor run other commands that could. They change nothing
// about the connection either, which leaves out WATCH and the commands of
// shard channels.
func PipelineCounted() []string {
	names := slices.Clone(plainCommands)
	for name, spec := range redisCommandSpecs {
		if spec.FirstKey > 0 && !hasSubcommands(name) && !slices.Contains(spec.Categories, "pubsub") && !slices.Contains(spec.Categories, "transaction") {
			names = append(names, name)
		}
	}
	return names
}
