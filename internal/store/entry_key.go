package store

import (
	"strings"
	"unsafe"
)

// An entry in the keyspace holds its key and its value in one allocation.
// A string of up to some 450 bytes lies there itself (InlineString): the Entry, the key and
// the text, 64 bytes for a key of 16 and a value of 16. Any other value is a
// pointer behind the Entry, and the key follows that (entryHolder). A key
// past inlineKeyMax is a string in its place. The key's length is in the top
// byte of the access word.

const (
	inlineKeyMax = 112
	// longKey as the length says the entry is a longKeyEntry.
	longKey = 0xFF

	keyLenShift = 56
	keyLenMask  = 0xFF << keyLenShift

	textKeyOffset   = unsafe.Sizeof(Entry{})
	holderKeyOffset = unsafe.Sizeof(entryHolder{})
)

// entryHolder is an entry whose value is not an InlineString: data is the
// second word of the value's interface (see setValue).
type entryHolder struct {
	Entry
	data unsafe.Pointer
}

type longKeyEntry struct {
	entryHolder
	key string
}

type keyedText[T any] struct {
	Entry
	_ T
}

type keyedHolder[T any] struct {
	entryHolder
	_ T
}

// allocText returns an empty entry with room for n bytes behind it, at most
// entryTailMax. The sizes fill the allocator's classes.
func allocText(n int) *Entry {
	if n > 176 {
		switch (n + 31) / 32 {
		case 6:
			return &new(keyedText[[192]byte]).Entry
		case 7:
			return &new(keyedText[[224]byte]).Entry
		case 8:
			return &new(keyedText[[256]byte]).Entry
		case 9:
			return &new(keyedText[[288]byte]).Entry
		case 10:
			return &new(keyedText[[320]byte]).Entry
		case 11:
			return &new(keyedText[[352]byte]).Entry
		case 12:
			return &new(keyedText[[384]byte]).Entry
		case 13:
			return &new(keyedText[[416]byte]).Entry
		case 14:
			return &new(keyedText[[448]byte]).Entry
		case 15:
			return &new(keyedText[[480]byte]).Entry
		}
	}
	switch (n + 15) / 16 {
	case 0:
		return new(Entry)
	case 1:
		return &new(keyedText[[16]byte]).Entry
	case 2:
		return &new(keyedText[[32]byte]).Entry
	case 3:
		return &new(keyedText[[48]byte]).Entry
	case 4:
		return &new(keyedText[[64]byte]).Entry
	case 5:
		return &new(keyedText[[80]byte]).Entry
	case 6:
		return &new(keyedText[[96]byte]).Entry
	case 7:
		return &new(keyedText[[112]byte]).Entry
	case 8:
		return &new(keyedText[[128]byte]).Entry
	case 9:
		return &new(keyedText[[144]byte]).Entry
	case 10:
		return &new(keyedText[[160]byte]).Entry
	case 11:
		return &new(keyedText[[176]byte]).Entry
	}
	panic("store: no entry of that size")
}

// allocHolder returns an empty holder with room for a key of n bytes, at
// most inlineKeyMax. The sizes fill the allocator's classes, 48 bytes and
// every 16 from there.
func allocHolder(n int) *entryHolder {
	switch (n + 7) / 16 {
	case 0:
		return &new(keyedHolder[[8]byte]).entryHolder
	case 1:
		return &new(keyedHolder[[24]byte]).entryHolder
	case 2:
		return &new(keyedHolder[[40]byte]).entryHolder
	case 3:
		return &new(keyedHolder[[56]byte]).entryHolder
	case 4:
		return &new(keyedHolder[[72]byte]).entryHolder
	case 5:
		return &new(keyedHolder[[88]byte]).entryHolder
	case 6:
		return &new(keyedHolder[[104]byte]).entryHolder
	case 7:
		return &new(keyedHolder[[120]byte]).entryHolder
	}
	panic("store: no entry of that size")
}

func (e *Entry) keyOffset() uintptr {
	if e.pointsAtValue() {
		return holderKeyOffset
	}
	return textKeyOffset
}

func (e *Entry) bytesAt(at uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(e), at)), n)
}

// newEntryHolding returns an entry of value to be installed under key.
func newEntryHolding(key string, value Value) *Entry {
	if len(key) > inlineKeyMax {
		e := &longKeyEntry{key: strings.Clone(key)}
		e.setValue(value)
		e.access.Store(longKey << keyLenShift)
		return &e.Entry
	}
	text, enc, inline := inlineText(len(key), value)
	if inline {
		return newEntryText(key, text, enc)
	}
	e := &allocHolder(len(key)).Entry
	if len(key) > 0 {
		copy(e.bytesAt(holderKeyOffset, len(key)), key)
	}
	e.access.Store(uint64(len(key)) << keyLenShift)
	e.setValue(value)
	return e
}

// newEntryText is newEntryHolding of a string that fitsEntry.
func newEntryText(key string, text []byte, enc StringEncoding) *Entry {
	at, head := textKeyOffset+uintptr(len(key)), 0
	if len(text) > inlineTextMax {
		head = longTextHead
	}
	e := allocText(len(key) + head + len(text))
	if len(key) > 0 {
		copy(e.bytesAt(textKeyOffset, len(key)), key)
	}
	e.access.Store(uint64(len(key)) << keyLenShift)
	if head > 0 {
		b := e.bytesAt(at, head)
		b[0], b[1] = byte(len(text)), byte(len(text)>>8)
	}
	if len(text) > 0 {
		copy(e.bytesAt(at+uintptr(head), len(text)), text)
	}
	e.accounted.Store(textHead(len(text), enc))
	return e
}

// newStringEntry is newEntryHolding of a string with these bytes.
func newStringEntry(key string, text []byte) *Entry {
	if fitsEntry(len(key), len(text)) {
		return newEntryText(key, text, StringEncAuto)
	}
	return newEntryHolding(key, NewCompactString(text, StringEncAuto))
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
		return unsafe.String((*byte)(unsafe.Add(unsafe.Pointer(e), e.keyOffset())), int(n))
	}
}

// setAccess sets the access word of an entry nobody else sees yet.
func (e *Entry) setAccess(v uint64) {
	e.access.Store(e.access.Load()&keyLenMask | v&^keyLenMask)
}
