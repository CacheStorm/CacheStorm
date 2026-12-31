package server

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync/atomic"
	"time"
)

// ManageGoMemoryLimit lets the server derive the Go runtime's soft memory
// limit from maxmemory. The binary turns it on; embedders and tests keep the
// runtime's own settings. A GOMEMLIMIT in the environment always wins.
var ManageGoMemoryLimit atomic.Bool

// DefaultGCPercent is the binary's GOGC unless the environment sets one.
// Go's 100 lets the heap reach twice the live data between collections; a
// dataset is long-lived, so collecting at one and a half times costs little
// CPU and keeps RSS closer to used_memory.
const DefaultGCPercent = 50

// memProfileRate is how many bytes are allocated between two samples of the
// heap profile. At Go's 512 KB every 25th value of 20 KB is one, and sampling
// takes a twentieth of the time of storing them.
const memProfileRate = 4 << 20

// ApplyMemProfileRate makes the heap profile sample less often than Go does. It
// is to be called before anything else.
func ApplyMemProfileRate() { runtime.MemProfileRate = memProfileRate }

// ApplyDefaultGCPercent sets DefaultGCPercent when GOGC is not in the
// environment.
func ApplyDefaultGCPercent() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(DefaultGCPercent)
		managedGCPercent.Store(DefaultGCPercent)
	}
}

// managedGCPercent is the percentage the server set, 0 when the environment
// did.
var managedGCPercent atomic.Int64

// gcHeadroom is how much the heap may grow at least between collections. Half
// of a dataset of a few megabytes is less than one large request allocates,
// and the server would collect for each.
const gcHeadroom = 32 << 20

// gcPercentFor is the percentage for a live heap of that size: the default
// one, or what leaves gcHeadroom.
func gcPercentFor(live uint64) int64 {
	return max(DefaultGCPercent, int64(gcHeadroom*100/max(live, 1<<20)))
}

// fitGCPercent follows a change of the live heap. Setting the percentage stops
// the world for a moment, so a small difference is left.
func fitGCPercent(live uint64) {
	now := managedGCPercent.Load()
	want := gcPercentFor(live)
	if now == 0 || want == now || want != DefaultGCPercent && want*10 > now*9 && want*10 < now*11 {
		return
	}
	managedGCPercent.Store(want)
	debug.SetGCPercent(int(want))
}

// applyGoMemoryLimit makes the garbage collector work harder as the heap
// nears maxmemory instead of letting it grow to twice the live data, which
// is GOGC's default and what made RSS several times used_memory. The limit
// leaves room for buffers and the runtime above the dataset.
func applyGoMemoryLimit(maxMemory int64) {
	if !ManageGoMemoryLimit.Load() || os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	if maxMemory <= 0 {
		debug.SetMemoryLimit(math.MaxInt64)
		return
	}
	debug.SetMemoryLimit(maxMemory + maxMemory/4 + 64<<20)
}

// heapFeedbackInterval is how often the server compares the live heap with
// used_memory; the heap's live size changes only once a collection ends.
const heapFeedbackInterval = 250 * time.Millisecond

// startHeapFeedback fits the GC percentage to the live heap and holds the
// live heap, not only used_memory, to maxmemory. used_memory counts each structure at fixed rates and the heap
// runs above it by what those miss; under a limit the gap left the runtime
// so little room below the Go memory limit that it collected without pause
// and throughput fell several times over.
func (s *Server) startHeapFeedback() {
	if !ManageGoMemoryLimit.Load() {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(heapFeedbackInterval)
		defer ticker.Stop()
		samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}}
		var lastCycle uint64
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
			}
			metrics.Read(samples)
			if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
				return
			}
			cycle := samples[0].Value.Uint64()
			if cycle == lastCycle {
				continue
			}
			lastCycle = cycle
			fitGCPercent(samples[1].Value.Uint64())
			mt := s.store.MemoryTracker()
			if mt == nil || mt.Max() <= 0 {
				continue
			}
			if usage := mt.Usage(); usage >= 1<<20 {
				mt.SetHeapRatio(float64(samples[1].Value.Uint64()) / float64(usage))
			}
		}
	}()
}

// idleTrimInterval is how often the server looks for memory to return.
const idleTrimInterval = 5 * time.Second

// shouldTrim reports whether to hand free heap pages back to the system:
// the heap holds a good deal more free memory than it is likely to need
// soon (an eighth of the live heap, at least 16MB), and allocation over the
// last interval was quiet (under a sixteenth of the live heap, at least
// 8MB), so the pages would not be faulted straight back in.
func shouldTrim(allocated, free, live uint64) bool {
	return free > max(16<<20, live/8) && allocated < max(8<<20, live/16)
}

// startIdleTrim returns free heap memory to the system once writes calm
// down. The runtime keeps the pages a burst of writes left behind, up to the
// next collection's goal, so after a bulk load RSS stayed a third or more
// above the live heap however long the server sat idle.
func (s *Server) startIdleTrim() {
	if !ManageGoMemoryLimit.Load() {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(idleTrimInterval)
		defer ticker.Stop()
		samples := []metrics.Sample{
			{Name: "/gc/heap/allocs:bytes"},
			{Name: "/memory/classes/heap/free:bytes"},
			{Name: "/gc/heap/live:bytes"},
		}
		var last uint64
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
			}
			metrics.Read(samples)
			for _, sm := range samples {
				if sm.Value.Kind() != metrics.KindUint64 {
					return
				}
			}
			allocs := samples[0].Value.Uint64()
			if last != 0 && shouldTrim(allocs-last, samples[1].Value.Uint64(), samples[2].Value.Uint64()) {
				debug.FreeOSMemory()
				metrics.Read(samples)
				allocs = samples[0].Value.Uint64()
			}
			last = allocs
		}
	}()
}
