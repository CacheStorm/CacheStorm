package store

import (
	"math"
	"slices"
	"unsafe"
)

// tsBlock is a chunk of a series: how many of its samples are in it, the
// bytes it was made for, and the bits its samples take when saved.
type tsBlock struct {
	count int
	room  int64
	bits  uint64
	// rough is set when bits is an estimate, after a write or a deletion
	// amid the chunk.
	rough bool
}

// tsBlocks divides the samples of a series into chunks. A chunk takes
// appended samples until it is full. One that late samples have made longer
// by a fifth is split in two at the next.
type tsBlocks struct {
	list  []tsBlock
	total int // samples in all of them
	// tail measures the last chunk, to tell when it is full.
	tail *TSPacked
}

const (
	tsPlainBits = 128 // a sample not compressed
	// tsLateBits is a generous estimate of what a late sample adds, with
	// what changes in those after it.
	tsLateBits = 512
)

func (b *tsBlocks) sizeOf() int64 {
	size := int64(cap(b.list)) * int64(unsafe.Sizeof(tsBlock{}))
	if b.tail != nil {
		size += int64(unsafe.Sizeof(*b.tail))
	}
	return size
}

func (b *tsBlocks) clone() tsBlocks {
	return tsBlocks{list: slices.Clone(b.list), total: b.total}
}

func (v *TimeSeriesValue) chunkSize() int64 {
	if v.ChunkSize <= 0 {
		return TSDefaultChunkSize
	}
	return v.ChunkSize
}

// divided returns the chunks of the series, or makes them if the samples
// were not written one by one. It does not change the series.
func (v *TimeSeriesValue) divided() tsBlocks {
	if len(v.blocks.list) > 0 && v.blocks.total == len(v.Samples) {
		return v.blocks
	}
	b := tsBlocks{list: []tsBlock{{room: v.chunkSize()}}}
	for i := range v.Samples {
		if !v.fits(&b, v.Samples[:i], v.Samples[i]) {
			b.open(v.chunkSize())
			v.fits(&b, nil, v.Samples[i])
		}
	}
	return b
}

func (b *tsBlocks) open(room int64) {
	b.list, b.tail = append(b.list, tsBlock{room: room}), nil
}

// fits puts a sample into the last chunk if there is room for it. An empty
// chunk always takes one.
func (v *TimeSeriesValue) fits(b *tsBlocks, before []TimeSeriesSample, s TimeSeriesSample) bool {
	last := &b.list[len(b.list)-1]
	limit := uint64(last.room) * 8
	if v.Uncompressed {
		if last.count > 0 && last.bits+tsPlainBits > limit {
			return false
		}
		last.bits += tsPlainBits
	} else {
		if b.tail == nil {
			b.tail = tsPack(before[len(before)-last.count:], true)
			last.rough = false
		}
		if !b.tail.Add(s, limit) {
			last.bits = b.tail.Bits
			return false
		}
		last.bits = b.tail.Bits
	}
	last.count++
	b.total++
	return true
}

// tsPack packs samples, however long that gets.
func tsPack(samples []TimeSeriesSample, measure bool) *TSPacked {
	p := &TSPacked{Measure: measure, Lead: tsNoWindow, Trail: tsNoWindow}
	for _, s := range samples {
		p.Add(s, math.MaxUint64)
	}
	return p
}

// measure is what the samples of a chunk take when saved, in bits.
func (v *TimeSeriesValue) measure(samples []TimeSeriesSample) uint64 {
	if v.Uncompressed {
		return tsPlainBits * uint64(len(samples))
	}
	return tsPack(samples, true).Bits
}

// appendSample adds a sample newer than all. When that takes a new chunk,
// the chunks with nothing left in the retention period are dropped.
func (v *TimeSeriesValue) appendSample(s TimeSeriesSample) {
	v.blocks = v.divided()
	if !v.fits(&v.blocks, v.Samples, s) {
		v.dropOld()
		v.blocks.open(v.chunkSize())
		v.fits(&v.blocks, nil, s)
	}
	v.Samples = append(v.Samples, s)
}

func (v *TimeSeriesValue) dropOld() {
	from, chunks, samples := v.oldest(), 0, 0
	for _, b := range v.blocks.list {
		if b.count > 0 && v.Samples[samples+b.count-1].Timestamp >= from {
			break
		}
		samples += b.count
		chunks++
	}
	v.blocks.list = slices.Delete(v.blocks.list, 0, chunks)
	v.blocks.total -= samples
	// The samples in front go when the slice is next made longer.
	v.Samples = v.Samples[samples:]
}

// chunkOf is the chunk a late sample belongs in, the last that starts at or
// before it or else the first, and the index of that chunk's first sample.
func (v *TimeSeriesValue) chunkOf(ts int64) (chunk, start int) {
	for next := v.blocks.list[0].count; chunk+1 < len(v.blocks.list); next += v.blocks.list[chunk].count {
		if next >= len(v.Samples) || v.Samples[next].Timestamp > ts {
			break
		}
		chunk, start = chunk+1, next
	}
	return chunk, start
}

// writeSample writes a sample that is not newer than all.
func (v *TimeSeriesValue) writeSample(s TimeSeriesSample) {
	v.blocks = v.divided()
	b := &v.blocks
	c, start := v.chunkOf(s.Timestamp)
	if v.overgrown(c, start) {
		v.split(c, start)
		if second := start + b.list[c].count; v.Samples[second].Timestamp <= s.Timestamp {
			c++
		}
	}
	chunk := &b.list[c]
	if c == len(b.list)-1 {
		b.tail = nil
	}

	i := v.search(s.Timestamp)
	if v.Samples[i].Timestamp == s.Timestamp {
		v.Samples[i] = s
	} else {
		v.Samples = slices.Insert(v.Samples, i, s)
		chunk.count++
		b.total++
	}
	if v.Uncompressed {
		chunk.bits = tsPlainBits * uint64(chunk.count)
		return
	}
	chunk.bits += tsLateBits
	chunk.rough = true
}

// overgrown reports whether a chunk is over a fifth longer than chunks are
// to be. It is measured only once its estimate says so.
func (v *TimeSeriesValue) overgrown(c, start int) bool {
	b := &v.blocks.list[c]
	limit := uint64(v.chunkSize()) * 8 * 6
	if b.count < 2 || b.bits*5 <= limit {
		return false
	}
	if b.rough {
		b.bits, b.rough = v.measure(v.Samples[start:start+b.count]), false
	}
	return b.bits*5 > limit
}

// split halves a chunk; the first half is the larger.
func (v *TimeSeriesValue) split(c, start int) {
	n := v.blocks.list[c].count
	half := (n + 1) / 2
	middle := start + half
	first := tsBlock{count: half, room: v.chunkSize(), bits: v.measure(v.Samples[start:middle])}
	second := tsBlock{count: n - half, room: v.chunkSize(), bits: v.measure(v.Samples[middle : start+n])}
	v.blocks.list[c] = first
	v.blocks.list = slices.Insert(v.blocks.list, c+1, second)
	v.blocks.tail = nil
}

// cut takes the samples from i up to j out. A chunk without samples goes,
// but for the last of all.
func (b *tsBlocks) cut(i, j int) {
	b.total -= j - i
	b.tail = nil
	kept, start := b.list[:0], 0
	for _, chunk := range b.list {
		end := start + chunk.count
		if gone := min(end, j) - max(start, i); gone > 0 {
			chunk.count -= gone
			chunk.rough = true
		}
		start = end
		if chunk.count > 0 {
			kept = append(kept, chunk)
		}
	}
	if len(kept) == 0 {
		kept = append(kept, tsBlock{room: b.list[0].room})
	}
	b.list = kept
}

// TSChunk is a chunk as it is saved and as TS.INFO DEBUG shows it.
type TSChunk struct {
	Samples []TimeSeriesSample
	Size    int64 // in bytes
	// Packed has the samples of a compressed chunk.
	Packed *TSPacked
}

// Chunks returns the chunks of the series. A chunk has the size it was made
// for, or more in whole words if its samples need it. The caller holds the
// lock.
func (v *TimeSeriesValue) Chunks() []TSChunk {
	blocks := v.divided()
	chunks, start := make([]TSChunk, len(blocks.list)), 0
	for i, b := range blocks.list {
		c := TSChunk{Samples: v.Samples[start : start+b.count]}
		start += b.count
		need := tsPlainBits * uint64(b.count)
		if !v.Uncompressed {
			c.Packed = tsPack(c.Samples, false)
			need = c.Packed.Bits
		}
		c.Size = max(b.room, int64((need+63)/64*8))
		chunks[i] = c
	}
	return chunks
}

// AddChunk gives a series being loaded its next chunk: samples, the size of
// the chunk in bytes, and the bits in use.
func (v *TimeSeriesValue) AddChunk(samples []TimeSeriesSample, size int64, used uint64) {
	last, ok := v.Last()
	for _, s := range samples {
		if ok && s.Timestamp <= last.Timestamp {
			// Not in order: they go in one by one.
			for _, s := range samples {
				v.UpsertSample(s.Timestamp, s.Value)
			}
			return
		}
		last, ok = s, true
	}
	if len(samples) == 0 {
		return
	}
	if len(v.Samples) == 0 {
		v.blocks = tsBlocks{}
	}
	v.Samples = append(v.Samples, samples...)
	v.blocks.list = append(v.blocks.list, tsBlock{count: len(samples), room: size, bits: used})
	v.blocks.total += len(samples)
	v.blocks.tail = nil
}
