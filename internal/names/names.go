// Package names finds what a server keeps for each command name faster than
// a map does. The reader gives every known command name as one shared string,
// so a Table looks for the string's address instead of its bytes.
package names

import (
	"encoding/binary"
	"math/bits"
	"unsafe"
)

const (
	mixA = 0x9E3779B97F4A7C15
	mixB = 0xD6E8FEB86659FD93
)

// Table holds a value for each of a set of strings. It does not change, so
// any number of goroutines may read it.
type Table[T any] struct {
	slots []slot[T]
	shift uint8
}

type slot[T any] struct {
	name  string
	value T
}

// New returns the table of what values holds.
func New[T any](values map[string]T) *Table[T] {
	slots, shift := sized[slot[T]](len(values))
	t := &Table[T]{slots: slots, shift: shift}
	for name, v := range values {
		if name == "" {
			continue
		}
		i := t.home(name)
		for t.slots[i].name != "" {
			i = (i + 1) & (len(t.slots) - 1)
		}
		t.slots[i] = slot[T]{name, v}
	}
	return t
}

// sized returns room for n entries, at most a quarter of it used, and what a
// hash is shifted by to be a place in it.
func sized[S any](n int) ([]S, uint8) {
	size := bits.Len(uint(max(n, 1)*4 - 1))
	return make([]S, 1<<size), uint8(64 - size)
}

func (t *Table[T]) home(name string) int {
	return int(uint64(uintptr(unsafe.Pointer(unsafe.StringData(name)))) * mixA >> t.shift)
}

// Get returns the value of name. It finds only the very strings the table was
// made of: false may also mean that name is a copy of one of them.
func (t *Table[T]) Get(name string) (v T, ok bool) {
	if t == nil || name == "" {
		return v, false
	}
	p := unsafe.StringData(name)
	for i := t.home(name); ; i = (i + 1) & (len(t.slots) - 1) {
		s := &t.slots[i]
		if s.name == "" {
			return v, false
		}
		if unsafe.StringData(s.name) == p && len(s.name) == len(name) {
			return s.value, true
		}
	}
}

// Spelled holds a value for each of a set of strings and finds them by their
// bytes. It does not change either.
type Spelled[T any] struct {
	slots []int32
	shift uint8
	list  []slot[T]
}

// NewSpelled returns the table of what values holds.
func NewSpelled[T any](values map[string]T) *Spelled[T] {
	slots, shift := sized[int32](len(values))
	t := &Spelled[T]{slots: slots, shift: shift}
	for name, v := range values {
		t.list = append(t.list, slot[T]{name, v})
		i := int(sum([]byte(name)) >> t.shift)
		for t.slots[i] != 0 {
			i = (i + 1) & (len(t.slots) - 1)
		}
		t.slots[i] = int32(len(t.list))
	}
	return t
}

// Get returns the value of name, nil when there is none.
func (t *Spelled[T]) Get(name []byte) *T {
	for i := int(sum(name) >> t.shift); ; i = (i + 1) & (len(t.slots) - 1) {
		at := t.slots[i]
		if at == 0 {
			return nil
		}
		if e := &t.list[at-1]; e.name == string(name) {
			return &e.value
		}
	}
}

// sum hashes the length and up to 16 bytes from the ends of b, which tell
// command names apart well enough.
func sum(b []byte) uint64 {
	var from, to uint64
	switch n := len(b); {
	case n >= 8:
		from, to = binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[n-8:])
	case n >= 4:
		from, to = uint64(binary.LittleEndian.Uint32(b)), uint64(binary.LittleEndian.Uint32(b[n-4:]))
	case n > 0:
		from, to = uint64(b[0])|uint64(b[n/2])<<8, uint64(b[n-1])
	}
	hi, lo := bits.Mul64(from^mixA, to+uint64(len(b))^mixB)
	return (hi ^ lo) * mixA
}
