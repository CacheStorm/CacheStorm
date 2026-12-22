package sparsearray

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
)

type model map[uint64]string

func (m model) sortedKeys() []uint64 {
	keys := make([]uint64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (m model) length() uint64 {
	var n uint64
	for k := range m {
		if k+1 > n {
			n = k + 1
		}
	}
	return n
}

// checkShape verifies the trie's invariants and that the byte count kept
// along the way is the sum over the nodes.
func checkShape(t *testing.T, a *Array) {
	t.Helper()
	var size int64
	var count uint64
	var walk func(n *node)
	walk = func(n *node) {
		size += n.footprint()
		slots := len(n.vals)
		if n.shift() == 0 {
			count += uint64(len(n.vals))
			for _, v := range n.vals {
				size += int64(len(v))
			}
			if slots == 0 || n.kids != nil {
				t.Fatalf("leaf %#x: %d values, %d kids", n.key, slots, len(n.kids))
			}
		} else {
			slots = len(n.kids)
			if slots < 2 || n.vals != nil || n.shift()%fanBits != 0 {
				t.Fatalf("branch %#x: %d kids, %d values", n.key, slots, len(n.vals))
			}
			for i, kid := range n.kids {
				if _, pos := n.slot(kid.base()); !n.covers(kid.base()) || pos != i || kid.shift() >= n.shift() {
					t.Fatalf("kid %#x misplaced under %#x", kid.key, n.key)
				}
				walk(kid)
			}
		}
		if bits.OnesCount64(n.used) != slots || n.base()&span(n.shift()) != 0 {
			t.Fatalf("node %#x: map %#x, %d slots", n.key, n.used, slots)
		}
	}
	if a.root != nil {
		walk(a.root)
	}
	if size != a.bytes || count != a.count {
		t.Fatalf("kept %d bytes %d elements, actual %d and %d", a.bytes, a.count, size, count)
	}
}

func checkScan(t *testing.T, a *Array, m model, keys []uint64, start, end uint64, limit int) {
	t.Helper()
	lo, hi := min(start, end), max(start, end)
	var want []uint64
	for _, k := range keys {
		if k >= lo && k <= hi {
			want = append(want, k)
		}
	}
	if start > end {
		slices.Reverse(want)
	}
	if limit > 0 && len(want) > limit {
		want = want[:limit]
	}
	var got []uint64
	a.Scan(start, end, func(idx uint64, v string) bool {
		if mv, ok := m[idx]; !ok || mv != v {
			t.Fatalf("scan yielded %d=%q, model has %q (%v)", idx, v, mv, ok)
		}
		got = append(got, idx)
		return limit <= 0 || len(got) < limit
	})
	if !slices.Equal(got, want) {
		t.Fatalf("scan %d..%d limit %d: got %d items %v, want %d items %v", start, end, limit, len(got), head(got), len(want), head(want))
	}
}

func head(s []uint64) []uint64 {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func checkAll(t *testing.T, a *Array, m model, r *rand.Rand, pick func() uint64) {
	t.Helper()
	if a.Count() != uint64(len(m)) {
		t.Fatalf("count %d, model %d", a.Count(), len(m))
	}
	if a.Len() != m.length() {
		t.Fatalf("len %d, model %d", a.Len(), m.length())
	}
	for k, v := range m {
		got, ok := a.Get(k)
		if !ok || got != v {
			t.Fatalf("get %d = %q,%v want %q", k, got, ok, v)
		}
	}
	for range 50 {
		k := pick()
		got, ok := a.Get(k)
		mv, mok := m[k]
		if ok != mok || got != mv {
			t.Fatalf("get %d = %q,%v want %q,%v", k, got, ok, mv, mok)
		}
	}
	keys := m.sortedKeys()
	checkScan(t, a, m, keys, 0, math.MaxUint64, 0)
	checkScan(t, a, m, keys, math.MaxUint64, 0, 0)
	for range 6 {
		s, e := pick(), pick()
		checkScan(t, a, m, keys, s, e, r.IntN(4)*r.IntN(30))
	}
	checkShape(t, a)
}

func randValue(r *rand.Rand) string {
	n := r.IntN(4)
	switch n {
	case 0:
		return ""
	case 1:
		return string([]byte{byte(r.IntN(256)), 0, byte(r.IntN(256))})
	}
	b := make([]byte, r.IntN(40))
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	return string(b)
}

func TestModelRandom(t *testing.T) {
	for seed := range uint64(5) {
		t.Run("", func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed+7, 99))
			a := newArray()
			m := model{}
			anchors := []uint64{0, 1 << 20, 1 << 33, math.MaxUint64 - 1, math.MaxUint64 / 3}
			pick := func() uint64 {
				switch r.IntN(6) {
				case 0:
					return r.Uint64N(1 << 12)
				case 1:
					return r.Uint64N(1 << 16)
				case 2:
					return r.Uint64N(1 << 24)
				case 3:
					a := anchors[r.IntN(len(anchors))]
					d := r.Uint64N(1 << 14)
					if a > math.MaxUint64-1-d {
						return a - d
					}
					return a + d
				case 4:
					return math.MaxUint64 - 1 - r.Uint64N(1<<13)
				default:
					if r.IntN(20) == 0 {
						return r.Uint64N(math.MaxUint64)
					}
					return r.Uint64N(1 << 14)
				}
			}
			for step := 0; step < 25000; step++ {
				if len(m) > 12000 {
					a.DeleteRange(0, math.MaxUint64)
					clear(m)
				}
				switch op := r.IntN(100); {
				case op < 50:
					k, v := pick(), randValue(r)
					a.Set(k, v)
					m[k] = v
				case op < 75:
					k := pick()
					_, had := m[k]
					if a.Del(k) != had {
						t.Fatalf("del %d returned %v", k, !had)
					}
					delete(m, k)
				case op < 80:
					lo := pick()
					hi := lo + r.Uint64N(1<<uint(r.IntN(30)))
					if hi < lo {
						hi = math.MaxUint64
					}
					if r.IntN(10) == 0 {
						lo, hi = hi, lo
					}
					var n uint64
					for k := range m {
						if k >= lo && k <= hi {
							delete(m, k)
							n++
						}
					}
					if got := a.DeleteRange(lo, hi); got != n {
						t.Fatalf("deleteRange %d..%d = %d, want %d", lo, hi, got, n)
					}
				case op < 82:
					limit := m.length()
					if r.IntN(2) == 0 {
						limit -= min(limit, r.Uint64N(1<<16))
					} else if limit < math.MaxUint64 {
						limit = r.Uint64N(limit + 1)
					}
					a.Truncate(limit)
					for k := range m {
						if k >= limit {
							delete(m, k)
						}
					}
				case op < 90:
					lo := pick()
					n := 1 + r.Uint64N(uint64(1+r.IntN(1200)))
					if lo > math.MaxUint64-1-n {
						lo = math.MaxUint64 - 1 - n
					}
					for i := range n {
						v := randValue(r)
						a.Set(lo+i, v)
						m[lo+i] = v
					}
				case op < 91:
					d := a.Dup()
					if d.InsertIdx != a.InsertIdx {
						t.Fatal("dup lost InsertIdx")
					}
					checkShape(t, d)
					a.Set(pick(), "mutated-original")
					a = d
				default:
					k := pick()
					got, ok := a.Get(k)
					mv, mok := m[k]
					if ok != mok || got != mv {
						t.Fatalf("get %d = %q,%v want %q,%v", k, got, ok, mv, mok)
					}
				}
				if step%997 == 0 {
					checkAll(t, a, m, r, pick)
				}
			}
			checkAll(t, a, m, r, pick)
			a.DeleteRange(0, math.MaxUint64)
			if a.Count() != 0 || a.Len() != 0 || a.root != nil || a.bytes != 0 {
				t.Fatalf("not empty after full delete: %+v", a)
			}
			checkShape(t, a)
		})
	}
}

func TestInfoGroupsByWindow(t *testing.T) {
	a := New(256)
	for i := range uint64(20) {
		a.Set(i*3, "x")
	}
	a.Set(256, "x")
	a.Set(511, "x")
	a.Set(1<<40, "x")
	in := a.Info(10)
	if in.Slices != 3 || in.DenseSlices != 1 || in.DenseElements != 20 || in.SparseSlices != 2 || in.SparseSlots != 3 || in.SliceSize != 256 {
		t.Fatalf("%+v", in)
	}
	if in = a.Info(20); in.DenseSlices != 0 || in.SparseSlices != 3 {
		t.Fatalf("threshold is exclusive: %+v", in)
	}
	if in = newArray().Info(0); in != (Info{SliceSize: SliceSizeDefault}) {
		t.Fatalf("empty: %+v", in)
	}
}

func TestLoneElementNeedsOneNode(t *testing.T) {
	a := newArray()
	a.Set(math.MaxUint64-1, "x")
	if a.root.shift() != 0 || a.Len() != math.MaxUint64 {
		t.Fatalf("root shift %d, len %d", a.root.shift(), a.Len())
	}
	a.Set(0, "y")
	if a.root.shift() != 60 || len(a.root.kids) != 2 {
		t.Fatalf("root %+v", a.root)
	}
	a.Del(0)
	if a.root.shift() != 0 {
		t.Fatal("a branch with one kid left must give way to it")
	}
	checkShape(t, a)
}

func TestByteExactValuesAndDup(t *testing.T) {
	a := newArray()
	vals := []string{"", "\x00", "\xff\xfe", "12345678901234567890", "1.0", "-0", "héllo"}
	for i, v := range vals {
		a.Set(uint64(i)*3, v)
	}
	a.InsertIdx = 42
	d := a.Dup()
	a.Set(0, "changed")
	a.Del(3)
	for i, v := range vals {
		got, ok := d.Get(uint64(i) * 3)
		if !ok || got != v {
			t.Fatalf("dup %d: %q,%v want %q", i, got, ok, v)
		}
	}
	if d.InsertIdx != 42 {
		t.Fatal("dup lost fields")
	}
	if v, ok := a.Get(0); !ok || v != "changed" {
		t.Fatal("original not updated")
	}
	if _, ok := d.Get(1); ok {
		t.Fatal("unexpected element")
	}
	if newArray().InsertIdx != InsertIdxNone {
		t.Fatal("InsertIdx default")
	}
}

func TestSizeOf(t *testing.T) {
	a := newArray()
	base := a.SizeOf()
	for i := range uint64(5000) {
		a.Set(i, "0123456789")
	}
	if a.SizeOf() < base+5000*10 {
		t.Fatalf("size %d too small", a.SizeOf())
	}
	a.DeleteRange(0, 4999)
	a.Set(7, "x")
	a.Del(7)
	if a.bytes != 0 {
		t.Fatalf("leftover %d", a.bytes)
	}
}

func TestEmptyAndBounds(t *testing.T) {
	a := newArray()
	if a.Len() != 0 || a.Count() != 0 || a.Del(5) || a.DeleteRange(0, math.MaxUint64) != 0 {
		t.Fatal("empty array misbehaves")
	}
	a.Scan(0, math.MaxUint64, func(uint64, string) bool { t.Fatal("scan on empty"); return false })
	a.Truncate(0)
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for UINT64_MAX")
		}
	}()
	a.Set(math.MaxUint64, "x")
}

func TestScanHugeSpanIsCheap(t *testing.T) {
	a := newArray()
	for i := range uint64(64) {
		a.Set(i<<56|i, "v")
	}
	n := 0
	a.Scan(0, math.MaxUint64-1, func(uint64, string) bool { n++; return true })
	if n != 64 {
		t.Fatalf("scanned %d", n)
	}
	if got := a.DeleteRange(1, math.MaxUint64-1); got != 63 {
		t.Fatalf("deleted %d", got)
	}
}
