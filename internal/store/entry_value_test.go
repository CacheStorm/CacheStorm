package store

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

type firstTestValue struct{ StringValue }
type secondTestValue struct{ a, b int }

func (secondTestValue) Type() DataType { return DataTypeArray }
func (secondTestValue) SizeOf() int64  { return 16 }
func (v secondTestValue) Clone() Value { return v }
func (secondTestValue) String() string { return "" }

// An entry gives back the very value put into it, with its key beside it,
// for keys of every length and values of every shape, and a collection does
// not lose what it holds.
func TestEntryHoldsKeyAndValue(t *testing.T) {
	values := []Value{
		nil,
		&HashValue{}, &ListValue{}, &SetValue{}, NewSortedSet(0),
		&StringValue{Data: []byte("raw"), Enc: StringEncRaw},
		NewCompactString(bytes.Repeat([]byte("c"), entryTailMax+1), StringEncNoInt),
		&firstTestValue{},
		secondTestValue{a: 1, b: 2},
	}
	for n := range 130 {
		key := strings.Repeat("k", n)
		for _, v := range values {
			e := newEntryFor(key, v)
			e.setCharge(chargeMask)
			runtime.GC()
			if e.Key() != key || e.Value() != v || e.charged() != chargeMask {
				t.Fatalf("key of %d: %q holding %T, want %T", n, e.Key(), e.Value(), v)
			}
			if moved := e.rehome("other" + key); moved.Key() != "other"+key || moved.Value() != v {
				t.Fatalf("key of %d: moved to %q holding %T, want %T", n, moved.Key(), moved.Value(), v)
			}
		}
		if n%8 != 0 {
			continue
		}
		for size := range 65 {
			text := bytes.Repeat([]byte("t"), size)
			e := newEntryFor(key, &StringValue{Data: text, Enc: StringEncNoInt})
			moved := newEntryFor(key+"2", e.Value())
			for _, e := range []*Entry{e, moved} {
				got, enc, ok := StringOf(e.Value())
				if !ok || enc != StringEncNoInt || !bytes.Equal(got, text) {
					t.Fatalf("key of %d, text of %d: got %q, encoding %d", n, size, got, enc)
				}
			}
			if e.Key() != key || moved.Key() != key+"2" {
				t.Fatalf("key of %d, text of %d: keys %q and %q", n, size, e.Key(), moved.Key())
			}
		}
	}
	if e := NewEntry(InlineString{newEntryText("k", []byte("v"), StringEncAuto)}); e.Value().String() != "v" {
		t.Fatalf("NewEntry of an inline string holds %q", e.Value())
	}
}

// A key of 16 bytes and its value of 16 take 64 bytes and one allocation.
func TestShortStringTakesSixtyFourBytes(t *testing.T) {
	key, text := strings.Repeat("k", 16), bytes.Repeat([]byte("v"), 16)
	var sink *Entry
	got := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			sink = newEntryText(key, text, StringEncAuto)
		}
	})
	runtime.KeepAlive(sink)
	if got.AllocedBytesPerOp() != 64 || got.AllocsPerOp() != 1 {
		t.Fatalf("%d bytes in %d allocations, want 64 in 1", got.AllocedBytesPerOp(), got.AllocsPerOp())
	}
}

// What strings are charged is what they take, within a fifth.
func TestStringChargeIsTheirMemory(t *testing.T) {
	const keys = 200_000
	live := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, enc := range []StringEncoding{StringEncAuto, StringEncRaw} {
		for _, size := range []int{1, 16, 40, 64, 100} {
			s := NewStore()
			before := live()
			charged := s.MemUsage()
			for i := range keys / (1 + size/32) {
				if err := s.Set(fmt.Sprintf("key:%012d", i), &StringValue{Data: make([]byte, size), Enc: enc}, SetOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			took := live() - before
			charged = s.MemUsage() - charged
			t.Logf("encoding %d, %d bytes: takes %d, charged %d", enc, size, took, charged)
			if charged < took*4/5 || charged > took*6/5 {
				t.Errorf("encoding %d, %d bytes: takes %d, charged %d", enc, size, took, charged)
			}
			runtime.KeepAlive(s)
		}
	}
}
