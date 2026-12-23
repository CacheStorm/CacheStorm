package store

import (
	"bytes"
	"fmt"
	"testing"
)

func roundTrip(t *testing.T, v ExtensionValue) Value {
	t.Helper()
	data, err := v.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	back, ok, err := DecodeExtension(v.ExtensionType(), data)
	if !ok || err != nil {
		t.Fatalf("decode %T: ok=%v err=%v", v, ok, err)
	}
	if _, _, err := DecodeExtension(v.ExtensionType(), data[:len(data)-1]); err == nil {
		t.Fatalf("a truncated %T decoded", v)
	}
	return back
}

func TestBloomScalesAndRoundTrips(t *testing.T) {
	b := NewBloomValue(10, 0.01, 2)
	for i := 0; i < 100; i++ {
		if _, err := b.Add([]byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	info := b.Info()
	if info.Filters < 3 || info.Capacity < 100 || info.Items < 95 {
		t.Fatalf("scaling filter info = %+v", info)
	}
	if added, _ := b.Add([]byte("5")); added {
		t.Fatal("an item already added was added again")
	}
	back := roundTrip(t, b).(*BloomValue)
	for i := 0; i < 100; i++ {
		if !back.Exists([]byte(fmt.Sprint(i))) {
			t.Fatalf("item %d lost in the round trip", i)
		}
	}
	fixed := NewBloomValue(2, 0.01, 0)
	fixed.Add([]byte("a")) //nolint:errcheck
	fixed.Add([]byte("b")) //nolint:errcheck
	if _, err := fixed.Add([]byte("c")); err != ErrBloomFull {
		t.Fatalf("a full non-scaling filter accepted an item: %v", err)
	}
}

func TestCuckooCountsDeletesAndExpands(t *testing.T) {
	c := NewCuckooValue(4, 2, 20, 0)
	c.Add([]byte("x"), false) //nolint:errcheck
	c.Add([]byte("x"), false) //nolint:errcheck
	if added, _ := c.Add([]byte("x"), true); added || c.Count([]byte("x")) != 2 {
		t.Fatal("ADDNX added a present item, or the count is off")
	}
	if !c.Delete([]byte("x")) || c.Count([]byte("x")) != 1 || c.Info().Deleted != 1 {
		t.Fatal("delete did not remove one copy")
	}
	full := false
	for i := 0; i < 64 && !full; i++ {
		_, err := c.Add([]byte(fmt.Sprint(i)), false)
		full = err == ErrCuckooFull
	}
	if !full {
		t.Fatal("a filter that cannot expand never filled")
	}
	grow := NewCuckooValue(4, 2, 20, 2)
	for i := 0; i < 64; i++ {
		if _, err := grow.Add([]byte(fmt.Sprint(i)), false); err != nil {
			t.Fatal(err)
		}
	}
	back := roundTrip(t, grow).(*CuckooValue)
	if back.Info().Filters < 2 {
		t.Fatal("an expanding filter did not add filters")
	}
	for i := 0; i < 64; i++ {
		if back.Count([]byte(fmt.Sprint(i))) == 0 {
			t.Fatalf("item %d lost", i)
		}
	}
}

func TestCMSOverflowMergeAndRoundTrip(t *testing.T) {
	m := NewCMSValue(100, 4, CMSDefaultCellSize)
	if n, err := m.IncrBy([]byte("a"), 5); n != 5 || err != nil {
		t.Fatalf("IncrBy = %d, %v", n, err)
	}
	if _, err := m.IncrBy([]byte("a"), 1<<32-5); err != ErrCMSOverflow || m.Query([]byte("a")) != 5 || m.Count != 5 {
		t.Fatalf("overflowing IncrBy = %v, left %d (count %d)", err, m.Query([]byte("a")), m.Count)
	}
	if _, err := m.IncrBy([]byte("a"), -6); err != ErrCMSUnderflow || m.Query([]byte("a")) != 5 {
		t.Fatalf("underflowing IncrBy = %v, left %d", err, m.Query([]byte("a")))
	}
	if n, err := m.IncrBy([]byte("a"), -5); n != 0 || err != nil || m.Count != 0 {
		t.Fatalf("decrement = %d, %v (count %d)", n, err, m.Count)
	}
	src := NewCMSValue(100, 4, CMSDefaultCellSize)
	src.IncrBy([]byte("b"), 3) //nolint:errcheck
	dst := NewCMSValue(100, 4, CMSDefaultCellSize)
	dst.Merge([]*CMSValue{src, src}, []int64{2, 1})
	if dst.Query([]byte("b")) != 9 || dst.Count != 9 {
		t.Fatalf("weighted merge = %d (count %d)", dst.Query([]byte("b")), dst.Count)
	}
	if roundTrip(t, dst).(*CMSValue).Query([]byte("b")) != 9 {
		t.Fatal("count lost in the round trip")
	}
}

// TestCMSCellSizes: RedisBloom 8.12's CELL_SIZE bounds each counter by its
// size (8-byte ones by INT64_MAX), a failed increment leaves every row as
// it was, and the size survives the round trip.
func TestCMSCellSizes(t *testing.T) {
	for _, size := range []uint8{1, 2, 4, 8} {
		m := NewCMSValue(50, 5, size)
		limit := int64(cmsCellMax(size))
		m.IncrBy([]byte("other"), 1) //nolint:errcheck
		if n, err := m.IncrBy([]byte("a"), limit); err != nil && size != 8 || err == nil && n != uint64(limit) {
			t.Fatalf("size %d: IncrBy to the max = %d, %v", size, n, err)
		}
		if size == 8 {
			// The total would pass INT64_MAX.
			m = NewCMSValue(50, 5, size)
			m.IncrBy([]byte("a"), limit) //nolint:errcheck
		}
		before := append([]byte(nil), m.Cells...)
		if _, err := m.IncrBy([]byte("a"), 1); err != ErrCMSOverflow || !bytes.Equal(before, m.Cells) {
			t.Fatalf("size %d: IncrBy past the max = %v, cells changed %v", size, err, !bytes.Equal(before, m.Cells))
		}
		back := roundTrip(t, m).(*CMSValue)
		if back.CellSize != size || back.Query([]byte("a")) != uint64(limit) || back.Count != m.Count {
			t.Fatalf("size %d: round trip = size %d, a %d, count %d", size, back.CellSize, back.Query([]byte("a")), back.Count)
		}
	}
}

func TestTopKKeepsHeavyItems(t *testing.T) {
	tk := NewTopKValue(2, 50, 5, 0.9)
	tk.Add([]byte("hot"), 100)
	tk.Add([]byte("warm"), 10)
	for i := 0; i < 50; i++ {
		tk.Add([]byte(fmt.Sprint("cold", i)), 1)
	}
	list := tk.List()
	if len(list) != 2 || list[0].Item != "hot" || list[1].Item != "warm" {
		t.Fatalf("top list = %+v", list)
	}
	back := roundTrip(t, tk).(*TopKValue)
	if !back.Query([]byte("hot")) || back.Count([]byte("hot")) < 100 {
		t.Fatal("top list lost in the round trip")
	}
}

func TestMurmurHashes(t *testing.T) {
	if murmur64(nil, 0) != 0 || murmur32(nil, 0) != 0 {
		t.Fatal("nothing hashes to 0")
	}
	long := []byte("0123456789abcdefg")
	seen := map[uint64]int{}
	for n := range long {
		h := murmur64(long[:n+1], 7)
		if m, ok := seen[h]; ok {
			t.Fatalf("lengths %d and %d hash alike", m, n+1)
		}
		seen[h] = n + 1
	}
}

func TestBloomChunksMoveAFilter(t *testing.T) {
	b := NewBloomValue(10, 0.01, 2)
	for i := range 100 {
		b.Add(fmt.Append(nil, i))
	}
	loaded, err := BloomFromScanDumpHeader(b.ScanDumpHeader())
	if err != nil {
		t.Fatal(err)
	}
	for at := int64(1); ; {
		next, chunk := b.ScanDumpChunk(at, 7)
		if next == 0 {
			break
		}
		if err := loaded.LoadChunk(next, chunk); err != nil {
			t.Fatal(err)
		}
		at = next
	}
	want, _ := b.MarshalBinary()
	if got, _ := loaded.MarshalBinary(); !bytes.Equal(got, want) {
		t.Fatal("the loaded filter differs")
	}
	for _, c := range []struct {
		iter int64
		size int
		want error
	}{{5, 0, ErrBloomBadData}, {3, 8, ErrBloomBadData}, {8, 8, ErrBloomNoLink}, {1 << 40, 8, ErrBloomNoLink}, {5002, 5000, ErrBloomTooBig}} {
		if err := loaded.LoadChunk(c.iter, make([]byte, c.size)); err != c.want {
			t.Errorf("LoadChunk(%d, %d bytes) = %v, want %v", c.iter, c.size, err, c.want)
		}
	}
}

func TestCuckooChunksMoveAFilter(t *testing.T) {
	c := NewCuckooValue(16, 2, 20, 3)
	for i := range 200 {
		if ok, err := c.Add(fmt.Append(nil, i), false); !ok || err != nil {
			t.Fatal(i, ok, err)
		}
	}
	header := c.ScanDumpHeader()
	loaded := CuckooFromScanDumpHeader(header)
	if loaded == nil {
		t.Fatal("the header was refused")
	}
	for at := int64(1); ; {
		next, chunk := c.ScanDumpChunk(at, 9)
		if next == 0 {
			break
		}
		if !loaded.LoadChunk(next, chunk) {
			t.Fatal("a chunk was refused at", at)
		}
		at = next
	}
	want, _ := c.MarshalBinary()
	if got, _ := loaded.MarshalBinary(); !bytes.Equal(got, want) {
		t.Fatal("the loaded filter differs")
	}
	if loaded.LoadChunk(5, nil) || loaded.LoadChunk(3, make([]byte, 8)) || loaded.LoadChunk(1<<40, make([]byte, 8)) {
		t.Fatal("a chunk outside the filter was taken")
	}
	for name, edit := range map[string]func([]byte){
		"no layers":               func(h []byte) { h[24] = 0 },
		"too many layers":         func(h []byte) { h[31] = 1 },
		"three buckets":           func(h []byte) { h[8] = 3 },
		"a huge first layer":      func(h []byte) { h[13] = 1; h[8] = 0 },
		"no slots in a bucket":    func(h []byte) { h[32] = 0 },
		"no iterations":           func(h []byte) { h[34] = 0 },
		"layers but no expansion": func(h []byte) { h[36] = 0 },
	} {
		h := bytes.Clone(header)
		if edit(h); CuckooFromScanDumpHeader(h) != nil {
			t.Error("accepted a header with", name)
		}
	}
}

func TestCuckooFullFilterStaysAsItWas(t *testing.T) {
	c := NewCuckooValue(8, 2, 5, 0)
	var added [][]byte
	for i := range 200 {
		before, _ := c.MarshalBinary()
		item := fmt.Append(nil, i)
		if _, err := c.Add(item, false); err == nil {
			added = append(added, item)
		} else if after, _ := c.MarshalBinary(); err != ErrCuckooFull || !bytes.Equal(before, after) {
			t.Fatalf("a refused item changed the filter (%v)", err)
		}
	}
	for _, item := range added {
		if !c.Exists(item) {
			t.Fatalf("%s was lost", item)
		}
	}
}

func TestCMSRefusedMergeChangesNothing(t *testing.T) {
	a, b := NewCMSValue(20, 3, 1), NewCMSValue(20, 3, 1)
	a.IncrBy([]byte("x"), 200)
	b.IncrBy([]byte("x"), 100)
	if err := a.Merge([]*CMSValue{a, b}, []int64{1, 1}); err != ErrCMSMergeOverflow || a.Query([]byte("x")) != 200 || a.Total() != 200 {
		t.Fatal(err, a.Query([]byte("x")), a.Total())
	}
	if err := a.Merge([]*CMSValue{a, b}, []int64{1, -1}); err != nil || a.Query([]byte("x")) != 100 || a.Total() != 100 {
		t.Fatal(err, a.Query([]byte("x")), a.Total())
	}
}

func TestTopKKeepsAFullHeapInOrder(t *testing.T) {
	k := NewTopKValue(3, 50, 5, 1)
	for i, item := range []string{"a", "b", "c", "a", "b", "a"} {
		if dropped, ok := k.Add([]byte(item), 5); ok {
			t.Fatal(i, "dropped", dropped)
		}
	}
	if dropped, ok := k.Add([]byte("d"), 3); ok || k.Query([]byte("d")) {
		t.Fatal("a light item entered, dropping", dropped)
	}
	if dropped, ok := k.Add([]byte("d"), 3); !ok || dropped != "c" {
		t.Fatal("d should drop c, dropped", dropped, ok)
	}
	if got := fmt.Sprint(k.List()); got != "[{a 15 true} {b 10 true} {d 6 true}]" {
		t.Fatal(got)
	}
	if k.Count([]byte("c")) != 5 || k.Count([]byte("nobody")) != 0 {
		t.Fatal(k.Count([]byte("c")), k.Count([]byte("nobody")))
	}
}
