package store

import "sync/atomic"

const spreadCells = 64

// SpreadCount is a counter many cores add to at once. Each addition goes to
// the cell its caller picks, on a cache line of its own, so that cores
// working on different keys do not fetch one line from each other.
type SpreadCount struct {
	cells [spreadCells]struct {
		n atomic.Int64
		_ [56]byte
	}
}

// Add adds n to the cell at picks.
func (c *SpreadCount) Add(at uint32, n int64) { c.cells[at%spreadCells].n.Add(n) }

// Load returns the sum of the cells.
func (c *SpreadCount) Load() int64 {
	var sum int64
	for i := range c.cells {
		sum += c.cells[i].n.Load()
	}
	return sum
}

// Reset sets the counter to zero.
func (c *SpreadCount) Reset() {
	for i := range c.cells {
		c.cells[i].n.Store(0)
	}
}
