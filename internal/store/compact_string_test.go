package store

import (
	"bytes"
	"strings"
	"testing"
)

// A CompactString returns exactly the bytes and encoding it was built from,
// across the uvarint length boundaries, and a string that is not raw is
// stored in this form while a raw one keeps its *StringValue.
func TestCompactStringRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 15, 16, 127, 128, 129, 16383, 16384, 1 << 20} {
		data := bytes.Repeat([]byte{'a' + byte(n%26)}, n)
		for _, enc := range []StringEncoding{StringEncAuto, StringEncNoInt, StringEncRaw} {
			c := NewCompactString(data, enc)
			got, gotEnc, ok := StringOf(c)
			if !ok || !bytes.Equal(got, data) || gotEnc != enc || c.Encoding() != enc {
				t.Fatalf("len %d enc %d: got %d bytes enc %d", n, enc, len(got), gotEnc)
			}
			if c.SizeOf() != (&StringValue{Data: data}).SizeOf() {
				t.Fatalf("len %d: SizeOf %d differs from *StringValue's", n, c.SizeOf())
			}
		}
	}

	c := NewCompactString([]byte("hello"), StringEncAuto)
	clone := c.Clone().(*StringValue)
	clone.Data[0] = 'j'
	if c.String() != "hello" {
		t.Fatal("changing a clone changed the CompactString")
	}
	c.MarkRaw()
	if c.Encoding() != StringEncRaw || c.String() != "hello" {
		t.Fatal("MarkRaw changed the bytes or left the encoding")
	}

	s := NewStore()
	if err := s.Set("plain", &StringValue{Data: []byte("v")}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	raw := &StringValue{Data: []byte("r"), Enc: StringEncRaw}
	if err := s.Set("raw", raw, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.Get("plain"); e == nil {
		t.Fatal("plain missing")
	} else if _, ok := e.Value().(InlineString); !ok {
		t.Fatalf("plain stored as %T, want InlineString", e.Value())
	}
	if err := s.Set("long", &StringValue{Data: make([]byte, 3000)}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.Get("long"); e == nil {
		t.Fatal("long missing")
	} else if _, ok := e.Value().(CompactString); !ok {
		t.Fatalf("long stored as %T, want CompactString", e.Value())
	}
	if e, _ := s.Get("raw"); e == nil || e.Value() != Value(raw) {
		t.Fatal("a raw string was not kept as its *StringValue")
	}
}

// A small string's value costs one allocation.
func TestCompactStringAllocations(t *testing.T) {
	data := []byte("0123456789abcdef")
	if n := testing.AllocsPerRun(100, func() {
		var v Value = NewCompactString(data, StringEncAuto)
		_ = v
	}); n != 1 {
		t.Fatalf("NewCompactString made %.0f allocations, want 1", n)
	}
}

// A string is held by its entry with its key, in every size of both up to what
// an entry can have behind it, and is copied when the entry is given another
// key.
func TestInlineStrings(t *testing.T) {
	var sizes []int
	for size := range inlineTextMax + 3 {
		sizes = append(sizes, size)
	}
	for size := inlineTextMax + 3; size < entryTailMax+3; size += 7 {
		sizes = append(sizes, size)
	}
	for n := range inlineKeyMax + 3 {
		most := entryTailMax - longTextHead - n
		for _, size := range append(sizes[:len(sizes):len(sizes)], most-1, most, most+1) {
			key, text := strings.Repeat("k", n), []byte(strings.Repeat("0123456789v", size/11+1)[:size])
			enc := StringEncoding(n % 3)
			if enc == StringEncRaw {
				enc = StringEncAuto
			}
			e := newEntryFor(key, &StringValue{Data: text, Enc: enc})
			_, inline := e.Value().(InlineString)
			if inline != (n <= inlineKeyMax && size <= most) {
				t.Fatalf("a key of %d and a value of %d bytes: inline %v", n, size, inline)
			}
			if !inline {
				continue
			}
			e.Touch()
			if e.setCharge(chargeMask|0x3FF<<chargeBits) != 0 || e.charged() != chargeMask || sizeTagOf(e.charge()) != 0x3FF {
				t.Fatal("the charge is not what was set")
			}
			v := e.Value().(FrozenString)
			if e.Key() != key || v.String() != string(text) || v.Encoding() != enc || v.SizeOf() != CompactStringSize(size) {
				t.Fatalf("a key of %d and a value of %d bytes: %q, %q, encoding %d", n, size, e.Key(), v, v.Encoding())
			}
			v.MarkRaw()
			to := strings.Repeat("m", n)
			moved := e.rehome(to)
			if m := moved.Value().(InlineString); m.e != moved || m.String() != string(text) || m.Encoding() != StringEncRaw || moved.charge() != 0 {
				t.Fatalf("moved: %q, encoding %d, charge %d", m, m.Encoding(), moved.charge())
			}
			if e.charged() != chargeMask || moved.Key() != to {
				t.Fatal("moving changed the entry or lost the key")
			}
		}
	}
}
