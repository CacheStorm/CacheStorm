package store

import (
	"sync"
	"sync/atomic"
	"time"
)

// Redis 8.10 reports, with each slow log entry, an upper bound on the CPU
// time its command used: the CPU the server used since a checkpoint taken
// before the command began, but no more than the command took. Commands
// shorter than 10 ms are not measured (0), nor are commands that blocked.
// Here the checkpoints are process CPU samples the server takes ten times
// a second, so a command is measured against the newest one taken before
// it began; without one it is charged its whole duration.

// minOffCPU is Redis' CPU_STARVATION_MIN_OFFCPU_US: shorter commands are
// not measured, and less off-CPU time is not an event.
const minOffCPU = 10 * time.Millisecond

type cpuSample struct {
	wall time.Time
	cpu  time.Duration
}

type cpuSamples struct {
	mu        sync.Mutex
	ring      [64]cpuSample
	n         int
	offEvents atomic.Int64
}

func (c *cpuSamples) sample() {
	cpu, ok := processCPUTime()
	if !ok {
		return
	}
	c.mu.Lock()
	c.ring[c.n%len(c.ring)] = cpuSample{wall: time.Now(), cpu: cpu}
	c.n++
	c.mu.Unlock()
}

// measure returns the CPU time charged to a command that has just run for
// d, counting it as an off-CPU event when it must have spent at least
// 10 ms off the CPU.
func (c *cpuSamples) measure(d time.Duration) time.Duration {
	if d < minOffCPU {
		return 0
	}
	now := time.Now()
	start := now.Add(-d)
	c.mu.Lock()
	var from cpuSample
	found := false
	for i := 1; i <= len(c.ring) && i <= c.n; i++ {
		s := c.ring[(c.n-i)%len(c.ring)]
		if !s.wall.After(start) {
			from, found = s, true
			break
		}
	}
	c.mu.Unlock()
	if !found {
		return d
	}
	cpuNow, ok := processCPUTime()
	if !ok {
		return d
	}
	window, windowCPU := now.Sub(from.wall), cpuNow-from.cpu
	gap := max(window-windowCPU, 0)
	cpu := min(windowCPU, d)
	offMax := min(gap, d)
	offMin := min(d-cpu, offMax)
	if offMin >= minOffCPU {
		c.offEvents.Add(1)
	}
	return d - offMin
}
