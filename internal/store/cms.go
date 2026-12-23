package store

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
)

// CMSValue is a count-min sketch (Cormode and Muthukrishnan): Depth rows of
// Width counters, each CellSize bytes (1, 2, 4 or 8), kept little-endian in
// Cells. An item's count is the least of its counters, one a row. Hashing
// and layout are those of Redis' sketches.
type CMSValue struct {
	mu       sync.RWMutex
	Width    uint32
	Depth    uint32
	CellSize uint8
	Cells    []byte
	Count    uint64
}

// CMSDefaultCellSize is the size of a counter unless CELL_SIZE is given.
const CMSDefaultCellSize = 4

var (
	// ErrCMSOverflow refuses an increment past what a counter holds.
	ErrCMSOverflow = errors.New("CMS: INCRBY overflow")
	// ErrCMSUnderflow refuses a decrement below zero.
	ErrCMSUnderflow = errors.New("CMS: INCRBY underflow")
	// ErrCMSMergeOverflow refuses a merge with a counter out of range.
	ErrCMSMergeOverflow = errors.New("CMS: MERGE overflow")
)

// CMSValidCellSize reports whether counters can have n bytes.
func CMSValidCellSize(n int64) bool { return n == 1 || n == 2 || n == 4 || n == 8 }

// cmsCellMax is the largest count of a counter; an 8-byte one is signed.
func cmsCellMax(cellSize uint8) uint64 {
	if cellSize == 8 {
		return math.MaxInt64
	}
	return 1<<(8*uint(cellSize)) - 1
}

func NewCMSValue(width, depth uint32, cellSize uint8) *CMSValue {
	return &CMSValue{Width: width, Depth: depth, CellSize: cellSize, Cells: make([]byte, uint64(width)*uint64(depth)*uint64(cellSize))}
}

// Len is the number of counters.
func (m *CMSValue) Len() int { return int(m.Width) * int(m.Depth) }

// Cell returns counter i, counting row by row.
func (m *CMSValue) Cell(i int) uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.get(i)
}

func (m *CMSValue) get(i int) uint64 {
	switch m.CellSize {
	case 1:
		return uint64(m.Cells[i])
	case 2:
		return uint64(binary.LittleEndian.Uint16(m.Cells[i*2:]))
	case 4:
		return uint64(binary.LittleEndian.Uint32(m.Cells[i*4:]))
	}
	return binary.LittleEndian.Uint64(m.Cells[i*8:])
}

func (m *CMSValue) set(i int, v uint64) {
	switch m.CellSize {
	case 1:
		m.Cells[i] = byte(v)
	case 2:
		binary.LittleEndian.PutUint16(m.Cells[i*2:], uint16(v)) //nolint:gosec // checked against cmsCellMax
	case 4:
		binary.LittleEndian.PutUint32(m.Cells[i*4:], uint32(v)) //nolint:gosec // checked against cmsCellMax
	default:
		binary.LittleEndian.PutUint64(m.Cells[i*8:], v)
	}
}

// cell is the index of the item's counter in a row.
func (m *CMSValue) cell(row uint32, item []byte) int {
	return int(row)*int(m.Width) + int(murmur32(item, row)%m.Width)
}

// Query returns the item's count, the least of its counters, which is never
// too low.
func (m *CMSValue) Query(item []byte) uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	least := uint64(math.MaxUint64)
	for row := range m.Depth {
		least = min(least, m.get(m.cell(row, item)))
	}
	return least
}

// IncrBy adds incr to the item's count and returns it. Nothing changes when
// a counter or the total cannot take it.
func (m *CMSValue) IncrBy(item []byte, incr int64) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var room [16]int
	cells := room[:0]
	least, most := uint64(math.MaxUint64), uint64(0)
	for row := range m.Depth {
		i := m.cell(row, item)
		cells = append(cells, i)
		n := m.get(i)
		least, most = min(least, n), max(most, n)
	}
	if incr < 0 {
		if less := -uint64(incr); less > least || less > m.Count {
			return 0, ErrCMSUnderflow
		}
	} else if limit := cmsCellMax(m.CellSize); uint64(incr) > limit-most || uint64(incr) > math.MaxInt64-m.Count {
		return 0, ErrCMSOverflow
	}
	for _, i := range cells {
		m.set(i, m.get(i)+uint64(incr))
	}
	m.Count += uint64(incr)
	return least + uint64(incr), nil
}

// Merge replaces the sketch by the weighted sum of others of the same
// dimensions, itself perhaps among them. Nothing changes when a counter or
// the total falls out of range.
func (m *CMSValue) Merge(srcs []*CMSValue, weights []int64) error {
	sources := make([]*CMSValue, len(srcs))
	for i, src := range srcs {
		sources[i] = src.Clone().(*CMSValue)
	}
	weighted := func(limit uint64, count func(*CMSValue) uint64) (uint64, bool) {
		var sum int64
		for i, src := range sources {
			n, ok := mulInt64(int64(count(src)), weights[i]) //nolint:gosec // at most MaxInt64
			if ok {
				sum, ok = addInt64(sum, n)
			}
			if !ok {
				return 0, false
			}
		}
		return uint64(sum), sum >= 0 && uint64(sum) <= limit
	}
	merged := NewCMSValue(m.Width, m.Depth, m.CellSize)
	limit := cmsCellMax(m.CellSize)
	for i := range merged.Len() {
		n, ok := weighted(limit, func(src *CMSValue) uint64 { return src.get(i) })
		if !ok {
			return ErrCMSMergeOverflow
		}
		merged.set(i, n)
	}
	total, ok := weighted(math.MaxInt64, func(src *CMSValue) uint64 { return src.Count })
	if !ok {
		return ErrCMSMergeOverflow
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Cells, m.Count = merged.Cells, total
	return nil
}

// Valid reports whether the fields agree with each other.
func (m *CMSValue) Valid() bool {
	if !CMSValidCellSize(int64(m.CellSize)) || m.Width == 0 || m.Depth == 0 ||
		uint64(len(m.Cells)) != uint64(m.Width)*uint64(m.Depth)*uint64(m.CellSize) || m.Count > math.MaxInt64 {
		return false
	}
	if m.CellSize == 8 {
		for i := range m.Len() {
			if m.get(i) > math.MaxInt64 {
				return false
			}
		}
	}
	return true
}

func mulInt64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if (a == -1 && b == math.MinInt64) || (b == -1 && a == math.MinInt64) {
		return 0, false
	}
	c := a * b
	return c, c/b == a
}

func addInt64(a, b int64) (int64, bool) {
	c := a + b
	return c, (c > a) == (b > 0)
}

// Total returns the sum of every increment, CMS.INFO's count.
func (m *CMSValue) Total() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.Count
}

func (m *CMSValue) Type() DataType { return DataTypeCMS }
func (m *CMSValue) String() string { return "cms" }
func (m *CMSValue) SizeOf() int64  { return int64(len(m.Cells)) + 48 }
func (m *CMSValue) ExtensionType() byte {
	return ExtensionCMS
}

func (m *CMSValue) Clone() Value {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return &CMSValue{Width: m.Width, Depth: m.Depth, CellSize: m.CellSize, Cells: append([]byte(nil), m.Cells...), Count: m.Count}
}

// MarshalBinary writes width, depth, count and the counters; a cell size
// other than 4 follows them as one byte, so 4-byte sketches keep the
// format they had before CELL_SIZE.
func (m *CMSValue) MarshalBinary() ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	w := &binWriter{b: make([]byte, 0, 17+len(m.Cells))}
	w.u32(m.Width)
	w.u32(m.Depth)
	w.u64(m.Count)
	w.b = append(w.b, m.Cells...)
	if m.CellSize != CMSDefaultCellSize {
		w.b = append(w.b, m.CellSize)
	}
	return w.b, nil
}

func decodeCMS(data []byte) (Value, error) {
	r := &binReader{b: data}
	m := &CMSValue{Width: r.u32(), Depth: r.u32(), Count: r.u64(), CellSize: CMSDefaultCellSize}
	cells := uint64(m.Width) * uint64(m.Depth)
	if r.err != nil || cells == 0 {
		return nil, ErrExtensionFormat
	}
	rest := r.b
	if cells*CMSDefaultCellSize != uint64(len(rest)) {
		// cells*size+1 never equals cells*4 for the other sizes.
		if len(rest) == 0 {
			return nil, ErrExtensionFormat
		}
		m.CellSize = rest[len(rest)-1]
		rest = rest[:len(rest)-1]
	}
	m.Cells = append([]byte(nil), rest...)
	// Before 8.12's checks a total could pass INT64_MAX; keep such a sketch.
	m.Count = min(m.Count, math.MaxInt64)
	if !m.Valid() {
		return nil, ErrExtensionFormat
	}
	return m, nil
}
