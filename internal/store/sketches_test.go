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
