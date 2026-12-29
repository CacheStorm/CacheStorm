package command

import (
	"math/bits"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// A latencyHistogram counts durations in slots that keep eight binary digits
// of the nanoseconds: every value below 256 has a slot of its own, and every
// doubling above is divided into 128, so a slot is off by less than 1%.
// Durations are counted from 1 ns to 1 s, and those outside at the ends. The
// slots, and so the numbers reported, are those of the histograms Redis keeps.
const (
	latencyStepBits  = 7
	latencySteps     = 1 << latencyStepBits
	latencyLongest   = 1_000_000_000
	latencyDoublings = 30 - latencyStepBits // 1 s is a number of 30 bits.
	latencySlots     = (latencyDoublings + 1) * latencySteps
)

type latencyHistogram struct {
	total atomic.Int64
	slots [latencySlots]atomic.Int64
}

// latencySlot is the slot that counts ns: the doublings above 255 it is in,
// and its first eight digits.
func latencySlot(ns int64) int {
	above := max(bits.Len64(uint64(ns))-latencyStepBits-1, 0)
	return above*latencySteps + int(ns>>above)
}

// latencySlotEnd is the longest duration a slot counts.
func latencySlotEnd(slot int) int64 {
	above := max(slot/latencySteps-1, 0)
	return int64(slot-above*latencySteps+1)<<above - 1
}

func (h *latencyHistogram) record(ns int64) { h.recordN(ns, 1) }

func (h *latencyHistogram) recordN(ns, n int64) {
	h.slots[latencySlot(min(max(ns, 1), latencyLongest))].Add(n)
	h.total.Add(n)
}

// percentile is a duration that p percent of those counted do not exceed, 0
// when there are none. For 0 percent it is one that none falls below.
func (h *latencyHistogram) percentile(p float64) int64 {
	wanted := max(int64(p/100*float64(h.total.Load())+0.5), 1)
	for i := range h.slots {
		if wanted -= h.slots[i].Load(); wanted <= 0 {
			if p == 0 && i > 0 {
				return latencySlotEnd(i-1) + 1
			}
			return latencySlotEnd(i)
		}
	}
	return 0
}

// cdf is the reply LATENCY HISTOGRAM gives for a command: how many calls there
// were, and how many took no longer than about 1, 2, 4, 8... microseconds,
// without the steps that add none.
func (h *latencyHistogram) cdf() *resp.Value {
	var (
		calls  = h.total.Load()
		points []*resp.Value
		slot   int
		seen   int64
		shown  int64
	)
	for step := int64(1024); seen < calls && slot < latencySlots; step *= 2 {
		end := min(latencySlot(step), latencySlots-1)
		for ; slot <= end; slot++ {
			seen += h.slots[slot].Load()
		}
		if seen > shown {
			points = append(points, resp.IntegerValue(latencySlotEnd(end)/1000), resp.IntegerValue(seen))
			shown = seen
		}
	}
	return resp.PairsValue([]*resp.Value{
		resp.BulkString("calls"), resp.IntegerValue(calls),
		resp.BulkString("histogram_usec"), resp.PairsValue(points),
	})
}
