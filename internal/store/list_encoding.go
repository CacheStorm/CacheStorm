package store

import (
	"math"
	"sync/atomic"
)

// OBJECT ENCODING calls a list a listpack while it is small and a quicklist
// once it is not. Here both are held the same way (see listChunks); a list only
// remembers which of the two it is, and how large it would be packed into one
// block. It becomes a quicklist when it outgrows list-max-listpack-size, and a
// listpack again when it has shrunk to half of that, so that a list around the
// limit does not go back and forth.

// listMaxListpackSize is the setting: a number of elements, or -1 to -5 for 4,
// 8, 16, 32 or 64 kB.
var listMaxListpackSize atomic.Int64

// listCountedBytes is the limit in bytes under a setting that counts elements.
const listCountedBytes = 8 << 10

func init() { listMaxListpackSize.Store(-2) }

// SetListMaxListpackSize sets list-max-listpack-size.
func SetListMaxListpackSize(n int64) { listMaxListpackSize.Store(n) }

// listpackLimit is the most bytes and elements a listpack may have.
func listpackLimit() (size, count int64) {
	n := listMaxListpackSize.Load()
	if n >= 0 {
		return listCountedBytes, max(n, 1)
	}
	return 4 << 10 << (min(-n, 5) - 1), math.MaxInt64
}

// makeRoom is called before n elements of so many bytes are added.
func (v *ListValue) makeRoom(bytes, n int) {
	if v.quick {
		return
	}
	size, count := listpackLimit()
	v.quick = v.packedSize()+int64(bytes) > size || int64(v.l.len()+n) > count
}

// packedElems is what the elements take packed into one block.
func (v *ListValue) packedElems() int64 {
	return int64(v.packedHigh)<<32 | int64(v.packedLow)
}

func (v *ListValue) setPackedElems(n int64) {
	v.packedLow, v.packedHigh = uint32(n), uint16(n>>32)
}

func (v *ListValue) packedSize() int64 { return packedHeader + v.packedElems() }

// noteAdded counts elements that were added.
func (v *ListValue) noteAdded(els ...[]byte) {
	n := v.packedElems()
	for _, el := range els {
		n += int64(packedElemSize(el))
		v.size.add(listElemSize(el))
	}
	v.setPackedElems(n)
}

func (v *ListValue) noteRemoved(el []byte) {
	v.setPackedElems(v.packedElems() - int64(packedElemSize(el)))
	v.size.add(-listElemSize(el))
}

// settle is called after elements were taken out or replaced.
func (v *ListValue) settle() {
	if !v.quick {
		return
	}
	size, count := listpackLimit()
	v.quick = v.packedSize() > size/2 || int64(v.l.len()) > count/2
}

// Encoding is the list's OBJECT ENCODING. The caller holds the value's lock, at
// least for reading.
func (v *ListValue) Encoding() string {
	if v.quick {
		return "quicklist"
	}
	return "listpack"
}

// TryGrow is called before LSET or LINSERT writes el, also when they then find
// that there is no place for it. The caller holds the write lock.
func (v *ListValue) TryGrow(el []byte) { v.makeRoom(len(el), 1) }

// PushMoved pushes el, an element popped from a list by LMOVE and its kin. The
// caller holds the write lock.
func (v *ListValue) PushMoved(el []byte, front bool) {
	if front {
		v.PushFront(el)
	} else {
		v.PushBack(el)
	}
}

// Rotate moves one element from one end of the list to an end and returns it.
// The list must not be empty. The caller holds the write lock.
func (v *ListValue) Rotate(fromFront, toFront bool) []byte {
	el := v.pop(1, fromFront)[0]
	v.PushMoved(el, toFront)
	return el
}

// DeleteAt removes the elements at the ascending indexes idx. The caller holds
// the write lock.
func (v *ListValue) DeleteAt(idx []int) {
	if len(idx) == 0 {
		return
	}
	next := 0
	v.l.each(idx[0], false, func(i int, el []byte) bool {
		if i == idx[next] {
			v.noteRemoved(el)
			next++
		}
		return next < len(idx)
	})
	v.l.removeAt(idx)
	v.settle()
}

// InsertAt inserts el before or after element i. The caller holds the write
// lock and has called TryGrow.
func (v *ListValue) InsertAt(i int, el []byte, after bool) {
	if after {
		i++
	}
	v.l.insertAt(i, el)
	v.noteAdded(el)
}
