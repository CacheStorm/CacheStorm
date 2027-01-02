package store

import (
	"sync"
	"sync/atomic"
	"unsafe"
)

// What an entry holds is in the top byte of its accounted word. A text has
// its encoding in the two high bits and its length in the others
// (InlineString). heldByPointer in the high bits stands for any other value,
// whose pointer follows the Entry (entryHolder) and whose type is the other
// six bits: a place in valueTypes, 0 for no value and 1 to coldTypes for a
// collection that lies in the entry (cold.go), longText and the two after it for
// a text whose length is not in those bits.
const (
	heldByPointer = 3
	valueTypeMask = 1<<6 - 1

	longText = coldTypes + 1
	// lastOwnPlace is the last place that is not for the type of a value.
	lastOwnPlace = longText + uint64(StringEncNoInt)
)

// ifaceWords is how a Value lies in memory: the word that stands for its
// type, which never moves and is the same for all values of a type, and its
// pointer.
type ifaceWords struct {
	typ, data unsafe.Pointer
}

// valueTypes holds the type words of the values seen so far, each in the
// first free place from the one its address names. A place once taken does
// not change.
var (
	valueTypes   [valueTypeMask + 1]atomic.Pointer[byte]
	valueTypesMu sync.Mutex
)

func valueTypeIndex(typ unsafe.Pointer) uint64 {
	if typ == nil {
		return 0
	}
	for i := uintptr(typ) >> 4; ; i++ {
		at := i & valueTypeMask
		if uint64(at) <= lastOwnPlace {
			continue
		}
		switch unsafe.Pointer(valueTypes[at].Load()) {
		case typ:
			return uint64(at)
		case nil:
			return addValueType(typ, at)
		}
	}
}

func addValueType(typ unsafe.Pointer, at uintptr) uint64 {
	valueTypesMu.Lock()
	defer valueTypesMu.Unlock()
	for range valueTypeMask + 1 {
		if uint64(at) > lastOwnPlace {
			p := unsafe.Pointer(valueTypes[at].Load())
			if p == nil {
				valueTypes[at].Store((*byte)(typ))
				p = typ
			}
			if p == typ {
				return uint64(at)
			}
		}
		at = (at + 1) & valueTypeMask
	}
	panic("store: too many types of values")
}

func (e *Entry) holdsText() bool { return isText(e.accounted.Load()) }

func isText(accounted uint64) bool {
	return accounted>>rawShift != heldByPointer || accounted>>textShift&valueTypeMask-longText <= lastOwnPlace-longText
}

// pointsAtValue reports whether e is an entryHolder.
func (e *Entry) pointsAtValue() bool {
	place := int(e.accounted.Load()>>textShift) - heldByPointer<<6
	return place == 0 || place > int(lastOwnPlace)
}

// Value is what the entry holds.
func (e *Entry) Value() Value {
	word := e.accounted.Load()
	if isText(word) {
		return InlineString{e}
	}
	if place, cold := e.coldPlace(); cold {
		return e.coldValue(place)
	}
	words := ifaceWords{
		typ:  unsafe.Pointer(valueTypes[word>>textShift&valueTypeMask].Load()),
		data: (*entryHolder)(unsafe.Pointer(e)).data,
	}
	return *(*Value)(unsafe.Pointer(&words))
}

// heldPointer is where the value is that e only points at, or nil. It never
// changes in an entry others see.
func (e *Entry) heldPointer() unsafe.Pointer {
	if !e.pointsAtValue() {
		return nil
	}
	return (*entryHolder)(unsafe.Pointer(e)).data
}

// setValue puts v, not an InlineString, into an entry made with room for it
// that nobody else sees yet.
func (e *Entry) setValue(v Value) {
	if text, ok := v.(InlineString); ok {
		v = NewCompactString(text.Bytes(), text.Encoding())
	}
	words := *(*ifaceWords)(unsafe.Pointer(&v))
	(*entryHolder)(unsafe.Pointer(e)).data = words.data
	e.accounted.Store(e.accounted.Load()&^textMask | (heldByPointer<<6|valueTypeIndex(words.typ))<<textShift)
}
