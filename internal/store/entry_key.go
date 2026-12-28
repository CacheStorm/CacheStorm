package store

import (
	"strings"
	"unsafe"
)

// An entry in the keyspace holds its key: the bytes follow the Entry in the
// same allocation, up to inlineKeyMax of them, and a longer key is a string
// there. The key's length is in the top byte of the access word. A short
// string value follows the key (InlineString), so a key of 16 bytes and its
// value of 16 take 80 bytes together.

const (
	inlineKeyMax = 112
	// longKey as the length says the entry is a longKeyEntry.
	longKey = 0xFF

	keyLenShift = 56
	keyLenMask  = 0xFF << keyLenShift

	keyOffset = unsafe.Sizeof(Entry{})
)

type longKeyEntry struct {
	Entry
	key string
}

type keyedEntry[T any] struct {
	Entry
	_ T
}

// allocEntry returns an empty entry with room for n bytes behind it, at
// most inlineKeyMax + inlineTextMax.
func allocEntry(n int) *Entry {
	switch (n + 15) / 16 {
	case 0:
		return new(Entry)
	case 1:
		return &new(keyedEntry[[16]byte]).Entry
	case 2:
		return &new(keyedEntry[[32]byte]).Entry
	case 3:
		return &new(keyedEntry[[48]byte]).Entry
	case 4:
		return &new(keyedEntry[[64]byte]).Entry
	case 5:
		return &new(keyedEntry[[80]byte]).Entry
	case 6:
		return &new(keyedEntry[[96]byte]).Entry
	case 7:
		return &new(keyedEntry[[112]byte]).Entry
	case 8:
		return &new(keyedEntry[[128]byte]).Entry
	case 9:
		return &new(keyedEntry[[144]byte]).Entry
	case 10:
		return &new(keyedEntry[[160]byte]).Entry
	case 11:
		return &new(keyedEntry[[176]byte]).Entry
	}
	panic("store: no entry of that size")
}

func (e *Entry) bytesAt(at, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(e), keyOffset+uintptr(at))), n)
}

// newEntryHolding returns an entry of value to be installed under key.
func newEntryHolding(key string, value Value) *Entry {
	if len(key) > inlineKeyMax {
		e := &longKeyEntry{key: strings.Clone(key)}
		e.Value = value
		e.access.Store(longKey << keyLenShift)
		return &e.Entry
	}
	text, enc, inline := inlineText(value)
	if inline {
		return newEntryText(key, text, enc)
	}
	e := allocEntry(len(key))
	if len(key) > 0 {
		copy(e.bytesAt(0, len(key)), key)
	}
	e.access.Store(uint64(len(key)) << keyLenShift)
	e.Value = value
	return e
}

// newEntryText is newEntryHolding of a string of at most inlineTextMax bytes
// under a key of at most inlineKeyMax.
func newEntryText(key string, text []byte, enc StringEncoding) *Entry {
	e := allocEntry(len(key) + len(text))
	if len(key) > 0 {
		copy(e.bytesAt(0, len(key)), key)
	}
	e.access.Store(uint64(len(key)) << keyLenShift)
	if len(text) > 0 {
		copy(e.bytesAt(len(key), len(text)), text)
	}
	e.accounted.Store(textHead(len(text), enc))
	e.Value = InlineString{e}
	return e
}

// newEntryFor is NewEntry of an entry to be installed under key.
func newEntryFor(key string, value Value) *Entry {
	e := newEntryHolding(key, value)
	e.setAccess(newAccess(nowUnix()))
	return e
}

// Key is the key the entry is stored under, "" for an entry that is not.
// The string is a view into the entry: whoever keeps it beyond the entry's
// life clones it, or it keeps the entry and its value in memory.
func (e *Entry) Key() string {
	switch n := e.access.Load() >> keyLenShift; n {
	case 0:
		return ""
	case longKey:
		return (*longKeyEntry)(unsafe.Pointer(e)).key
	default:
		return unsafe.String((*byte)(unsafe.Add(unsafe.Pointer(e), keyOffset)), int(n))
	}
}

// setAccess sets the access word of an entry nobody else sees yet.
func (e *Entry) setAccess(v uint64) {
	e.access.Store(e.access.Load()&keyLenMask | v&^keyLenMask)
}
