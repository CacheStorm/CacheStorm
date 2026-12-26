package store

import (
	"math"
	"sync/atomic"
)

type PressureLevel int

const (
	PressureNormal PressureLevel = iota
	PressureWarning
	PressureCritical
	PressureEmergency
)

type MemoryTracker struct {
	maxMemory    atomic.Int64
	currentUsage atomic.Int64
	// peak is the highest usage seen, INFO's used_memory_peak.
	peak atomic.Int64
	// peakTime is the unix second the peak was reached.
	peakTime     atomic.Int64
	warningPct   float64
	criticalPct  float64
	emergencyPct float64
	// scale (out of scaleOne) shrinks the limit the dataset is held to when
	// the process' live heap runs ahead of usage, which only estimates it:
	// see SetHeapRatio.
	scale atomic.Uint32
}

const scaleOne = 1 << 16

func NewMemoryTracker(maxMemory int64, warningPct, criticalPct int) *MemoryTracker {
	mt := &MemoryTracker{
		warningPct:   float64(warningPct) / 100,
		criticalPct:  float64(criticalPct) / 100,
		emergencyPct: 0.95,
	}
	mt.maxMemory.Store(maxMemory)
	mt.scale.Store(scaleOne)
	return mt
}

// limit is the usage the dataset is held to: maxmemory, less what the heap
// is seen to need beyond usage.
func (mt *MemoryTracker) limit() int64 {
	maxMemory := mt.maxMemory.Load()
	if maxMemory <= 0 {
		return maxMemory
	}
	return int64(float64(maxMemory) * float64(mt.scale.Load()) / scaleOne)
}

// Limit returns the usage writes and eviction hold the dataset to, which
// is maxmemory or less (0 for no limit).
func (mt *MemoryTracker) Limit() int64 { return mt.limit() }

// SetHeapRatio tells the tracker the live heap is ratio times usage. Usage
// counts the dataset at fixed rates per structure, where Redis counts what
// its allocator holds; holding usage to maxmemory/ratio holds the heap to
// maxmemory, so the runtime has the room above it that the Go memory limit
// leaves instead of collecting garbage without pause. The limit moves
// halfway at a time and never below half of maxmemory or above it.
func (mt *MemoryTracker) SetHeapRatio(ratio float64) {
	target := 1.0
	if ratio > 1 {
		target = 1 / ratio
	}
	target = max(target, 0.5)
	cur := float64(mt.scale.Load()) / scaleOne
	mt.scale.Store(uint32((cur + target) / 2 * scaleOne))
}

// SetMax changes the memory limit; 0 removes it. Usage is unaffected, so a
// lower limit is enforced by the next write that needs memory.
func (mt *MemoryTracker) SetMax(maxMemory int64) {
	mt.maxMemory.Store(maxMemory)
}

func (mt *MemoryTracker) Add(bytes int64) {
	mt.notePeak(mt.currentUsage.Add(bytes))
}

func (mt *MemoryTracker) notePeak(usage int64) {
	for {
		peak := mt.peak.Load()
		if usage <= peak {
			return
		}
		if mt.peak.CompareAndSwap(peak, usage) {
			mt.peakTime.Store(nowUnix())
			return
		}
	}
}

// Peak returns the highest usage seen since the tracker was created or the
// peak was reset.
func (mt *MemoryTracker) Peak() int64 {
	return mt.peak.Load()
}

// ResetPeak sets the peak to the current usage (CONFIG RESETSTAT).
func (mt *MemoryTracker) ResetPeak() {
	mt.peak.Store(mt.currentUsage.Load())
	mt.peakTime.Store(nowUnix())
}

// PeakTime returns the unix second the peak was reached, INFO's
// used_memory_peak_time.
func (mt *MemoryTracker) PeakTime() int64 {
	return mt.peakTime.Load()
}

func (mt *MemoryTracker) Sub(bytes int64) {
	mt.currentUsage.Add(-bytes)
}

func (mt *MemoryTracker) Usage() int64 {
	return mt.currentUsage.Load()
}

func (mt *MemoryTracker) Max() int64 {
	return mt.maxMemory.Load()
}

func (mt *MemoryTracker) Pressure() PressureLevel {
	maxMemory := mt.limit()
	if maxMemory <= 0 {
		return PressureNormal
	}

	usage := mt.currentUsage.Load()
	pct := float64(usage) / float64(maxMemory)

	switch {
	case pct >= mt.emergencyPct:
		return PressureEmergency
	case pct >= mt.criticalPct:
		return PressureCritical
	case pct >= mt.warningPct:
		return PressureWarning
	default:
		return PressureNormal
	}
}

func (mt *MemoryTracker) CanAllocate(bytes int64) bool {
	maxMemory := mt.limit()
	if maxMemory <= 0 {
		return true
	}

	current := mt.currentUsage.Load()
	newUsage := current + bytes
	if bytes > 0 && newUsage < current {
		return false
	}

	return float64(newUsage)/float64(maxMemory) < mt.emergencyPct
}

func (mt *MemoryTracker) PressurePercent() float64 {
	maxMemory := mt.maxMemory.Load()
	if maxMemory <= 0 {
		return 0
	}
	return float64(mt.currentUsage.Load()) / float64(maxMemory) * 100
}

func (mt *MemoryTracker) withinLimit(usage int64) bool {
	maxMemory := mt.limit()
	return maxMemory <= 0 || float64(usage)/float64(maxMemory) < mt.emergencyPct
}

// TryReserveBlessed reserves delta when usage stays within 1.25 times the
// limit: the overshoot Redis 8.12 tolerates when eviction could free
// nothing because every key it sampled was blessed NO-EVICT.
func (mt *MemoryTracker) TryReserveBlessed(delta int64) bool {
	if delta == 0 {
		return true
	}
	limit := mt.limit()
	ceiling := int64(math.MaxInt64)
	if limit > 0 {
		extra := limit / 4
		if limit > math.MaxInt64-extra {
			ceiling = math.MaxInt64
		} else {
			ceiling = limit + extra
		}
	}
	for {
		current := mt.currentUsage.Load()
		if delta > 0 && current > math.MaxInt64-delta {
			return false
		}
		if delta < 0 && current < math.MinInt64-delta {
			return false
		}
		next := current + delta
		if delta > 0 && limit > 0 && next > ceiling {
			return false
		}
		if mt.currentUsage.CompareAndSwap(current, next) {
			mt.notePeak(next)
			return true
		}
	}
}

func (mt *MemoryTracker) TryReserve(delta int64) bool {
	if delta == 0 {
		return true
	}
	for {
		current := mt.currentUsage.Load()
		if delta > 0 && current > math.MaxInt64-delta {
			return false
		}
		if delta < 0 && current < math.MinInt64-delta {
			return false
		}
		next := current + delta
		if delta > 0 && !mt.withinLimit(next) {
			return false
		}
		if mt.currentUsage.CompareAndSwap(current, next) {
			mt.notePeak(next)
			return true
		}
	}
}
