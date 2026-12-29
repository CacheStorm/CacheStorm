package store

import "unsafe"

// InlineString is a short string value held in the allocation of its entry,
// behind the key (entry_key.go): a key of 16 bytes set to 16 bytes takes 48
// bytes less than with a CompactString, and one allocation less. Its length and its
// encoding are in the top byte of the entry's accounted word. An entry's
// Value of this type is always the entry's own string; it moves to another
// entry by a copy (newEntryFor, rehomeWith).
type InlineString struct{ e *Entry }

const (
	// inlineTextMax is the length the six bits of the accounted word hold.
	inlineTextMax = 63

	textShift = 56
	textMask  = 0xFF << textShift
	rawShift  = textShift + 6
)

// inlineText returns the bytes and encoding of a value that newEntryFor
// keeps inline.
func inlineText(v Value) ([]byte, StringEncoding, bool) {
	text, enc, ok := StringOf(v)
	if _, changes := v.(*StringValue); changes && enc == StringEncRaw {
		return nil, 0, false
	}
	return text, enc, ok && len(text) <= inlineTextMax
}

func textHead(n int, enc StringEncoding) uint64 {
	return uint64(n)<<textShift | uint64(enc)<<rawShift
}

// Bytes implements FrozenString. They are a view into the entry.
func (s InlineString) Bytes() []byte {
	n := s.len()
	if n == 0 {
		return []byte{}
	}
	at := textKeyOffset + uintptr(s.e.access.Load()>>keyLenShift)
	return unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(s.e), at)), n)
}

func (s InlineString) len() int {
	return int(s.e.accounted.Load() >> textShift & inlineTextMax)
}

// Encoding implements FrozenString.
func (s InlineString) Encoding() StringEncoding {
	return StringEncoding(s.e.accounted.Load() >> rawShift)
}

// MarkRaw implements FrozenString.
func (s InlineString) MarkRaw() {
	old := s.e.accounted.Load()
	s.e.accounted.Store(old&^(3<<rawShift) | uint64(StringEncRaw)<<rawShift)
}

func (s InlineString) Type() DataType { return DataTypeString }

// SizeOf is a CompactString's for the same bytes, so a string is charged
// the same in every form.
func (s InlineString) SizeOf() int64  { return CompactStringSize(s.len()) }
func (s InlineString) String() string { return string(s.Bytes()) }

// Clone returns a *StringValue copy, which the caller may change.
func (s InlineString) Clone() Value {
	return &StringValue{Data: append([]byte(nil), s.Bytes()...), Enc: s.Encoding()}
}
