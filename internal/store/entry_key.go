package store

import "unsafe"

// An entry in the keyspace holds its key: the bytes follow the Entry in the
// same allocation, up to inlineKeyMax of them, and a longer key is a string
// there. The key's length is in the top byte of the access word, so a key
// of 16 bytes and its entry take 64 bytes together.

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

// allocEntry returns an empty entry with room for a key of n bytes.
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
		return &new(keyedEntry[[inlineKeyMax]byte]).Entry
	}
	return &new(longKeyEntry).Entry
}

// newKeyEntry returns an entry holding key, without a value.
func newKeyEntry(key string) *Entry {
	e := allocEntry(len(key))
	if len(key) > inlineKeyMax {
		(*longKeyEntry)(unsafe.Pointer(e)).key = key
		e.access.Store(longKey << keyLenShift)
		return e
	}
	if len(key) > 0 {
		copy(unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(e), keyOffset)), len(key)), key)
	}
	e.access.Store(uint64(len(key)) << keyLenShift)
	return e
}

// newEntryFor is NewEntry of an entry to be installed under key.
func newEntryFor(key string, value Value) *Entry {
	e := newKeyEntry(key)
	e.Value = value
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
