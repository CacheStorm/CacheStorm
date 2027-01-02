package store

// InlineString is a string value held in the allocation of its entry, behind
// the key (entry_key.go): a key of 16 bytes set to 16 bytes takes 48 bytes less
// than with a CompactString, and one allocation less. The length of a short one
// and its encoding are in the top byte of the entry's accounted word. That of a
// longer one is in two bytes before the text, and the top byte is one of three
// places beside valueTypes, by the encoding (longText). An entry's
// Value of this type is always the entry's own string; it moves to another
// entry by a copy (newEntryFor, rehomeWith).
type InlineString struct{ e *Entry }

const (
	// inlineTextMax is the length the six bits of the accounted word hold.
	inlineTextMax = 63
	// longTextHead is the length of a longer text, lower byte first.
	longTextHead = 2
	// entryTailMax is how much an entry can have behind it, which makes 512
	// bytes. The garbage collector goes through objects with a pointer, as
	// every entry is, a page at a time up to that size; it visits larger ones
	// one by one, and a text beside its entry is never visited.
	entryTailMax = 512 - int(textKeyOffset)

	textShift = 56
	textMask  = 0xFF << textShift
	rawShift  = textShift + 6
)

// fitsEntry reports whether newEntryText takes a key and a text of these
// lengths.
func fitsEntry(key, text int) bool {
	return key <= inlineKeyMax && (text <= inlineTextMax || text <= entryTailMax-longTextHead-key)
}

// inlineText returns the bytes and encoding of a value that newEntryFor
// keeps inline under a key of that length.
func inlineText(key int, v Value) ([]byte, StringEncoding, bool) {
	text, enc, ok := StringOf(v)
	if _, changes := v.(*StringValue); changes && enc == StringEncRaw {
		return nil, 0, false
	}
	return text, enc, ok && fitsEntry(key, len(text))
}

func textHead(n int, enc StringEncoding) uint64 {
	if n > inlineTextMax {
		return (heldByPointer<<6 | longText + uint64(enc)) << textShift
	}
	return uint64(n)<<textShift | uint64(enc)<<rawShift
}

// Bytes implements FrozenString. They are a view into the entry.
func (s InlineString) Bytes() []byte {
	at := textKeyOffset + uintptr(s.e.access.Load()>>keyLenShift)
	n := int(s.e.accounted.Load() >> textShift)
	if n >= heldByPointer<<6 {
		head := s.e.bytesAt(at, longTextHead)
		return s.e.bytesAt(at+longTextHead, int(head[0])|int(head[1])<<8)
	}
	if n &= inlineTextMax; n == 0 {
		return []byte{}
	}
	return s.e.bytesAt(at, n)
}

func (s InlineString) len() int { return len(s.Bytes()) }

// Encoding implements FrozenString.
func (s InlineString) Encoding() StringEncoding {
	top := s.e.accounted.Load() >> textShift
	if top >= heldByPointer<<6 {
		return StringEncoding(top - heldByPointer<<6 - longText)
	}
	return StringEncoding(top >> 6)
}

// MarkRaw implements FrozenString.
func (s InlineString) MarkRaw() {
	old := s.e.accounted.Load()
	n := int(old >> textShift & inlineTextMax)
	if old>>rawShift == heldByPointer {
		n = inlineTextMax + 1
	}
	s.e.accounted.Store(old&^textMask | textHead(n, StringEncRaw))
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
