package store

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// A hash of any size has the fields put there, in the order Redis' listpack
// would have them for as long as it would be one, and what was read from it
// stays as it was.
func TestWideHashAgainstAModel(t *testing.T) {
	type pair struct {
		field, val string
		at         int64
	}
	rnd := rand.New(rand.NewPCG(5, 6))
	for _, names := range []int{150, 300, 700, 3000} {
		v := NewHash(0)
		var model []pair
		big := false
		type kept struct {
			val  []byte
			want string
		}
		var read []kept
		place := func(p pair) {
			i := len(model)
			if p.at != 0 {
				if j := slices.IndexFunc(model, func(q pair) bool { return q.at == 0 || q.at >= p.at }); j >= 0 {
					i = j
				}
			}
			model = slices.Insert(model, i, p)
		}
		for step := range 12 * names {
			f := fmt.Sprint("f", rnd.IntN(names))
			at := slices.IndexFunc(model, func(p pair) bool { return p.field == f })
			grow := step < 5*names || step > 9*names
			switch op := rnd.IntN(20); {
			case op < 12 && (grow || op < 3):
				val := strings.Repeat("v", rnd.IntN(12)) + fmt.Sprint(step)
				if added := v.SetFieldKeepTTL(f, []byte(val)); added != (at < 0) {
					t.Fatalf("%d names, step %d: added %v", names, step, added)
				}
				if at < 0 {
					model = append(model, pair{f, val, 0})
				} else {
					model[at].val = val
				}
			case op < 17:
				if gone := v.DeleteField(f); gone != (at >= 0) {
					t.Fatalf("%d names, step %d: deleted %v", names, step, gone)
				}
				if at >= 0 {
					model = slices.Delete(model, at, at+1)
				}
			case op == 17 && at >= 0 && model[at].at == 0:
				p := model[at]
				p.at = int64(1)<<45 + int64(step)
				v.SetFieldExpireAt(f, p.at)
				model = slices.Delete(model, at, at+1)
				place(p)
			case op == 18 && at >= 0:
				val, _ := v.Get(f)
				read = append(read, kept{val, model[at].val})
			case op == 19 && step%50 == 0:
				v = v.Clone().(*HashValue)
			}
			big = big || len(model) > 512
			if step%37 != 0 {
				continue
			}
			var got, want []string
			for field, val := range v.All() {
				got = append(got, field+"="+string(val))
			}
			for _, p := range model {
				want = append(want, p.field+"="+p.val)
			}
			if big {
				slices.Sort(got)
				slices.Sort(want)
			}
			if !slices.Equal(got, want) || v.Big() != big || v.Len() != len(model) {
				t.Fatalf("%d names, step %d: big %v, %d fields\n got %v\nwant %v", names, step, v.Big(), v.Len(), got, want)
			}
			if v.SizeOf() != v.RecountSize() {
				t.Fatalf("%d names, step %d: SizeOf %d, counted %d", names, step, v.SizeOf(), v.RecountSize())
			}
		}
		for _, k := range read {
			if string(k.val) != k.want {
				t.Fatalf("%d names: a value read as %q is now %q", names, k.want, k.val)
			}
		}
	}
}

// Limits that allow a listpack of any size do not make one of a hash that is
// too large to search from end to end.
func TestWideHashWithLargeListpackLimits(t *testing.T) {
	SetHashListpackLimits(1<<40, 1<<40)
	defer SetHashListpackLimits(512, 64)
	for name, val := range map[string]string{"many": "v", "long": strings.Repeat("v", 3000)} {
		v := NewHash(0)
		items := []string{}
		for i := range 2000 {
			f := fmt.Sprint(i)
			v.SetField(f, []byte(val))
			items = append(items, f, val)
		}
		loaded, _ := NewLoadedHash(items)
		for how, h := range map[string]*HashValue{"set": v, "loaded": loaded} {
			h.SetFieldExpireAt("7", 1<<45)
			if h.Big() || h.ordered() || h.Len() != 2000 || string(h.Field("1999")) != val {
				t.Errorf("%s, %s: big %v, ordered %v, %d fields", name, how, h.Big(), h.ordered(), h.Len())
			}
			if h.SizeOf() != h.RecountSize() {
				t.Errorf("%s, %s: SizeOf %d, counted %d", name, how, h.SizeOf(), h.RecountSize())
			}
		}
	}
}

func TestFieldNodeKeepsAnyLength(t *testing.T) {
	lengths := []int{0, 1, 127, 128, 254, 255, 256, 16383, 16384, 70000}
	for _, n := range lengths {
		for _, m := range lengths {
			field, val := strings.Repeat("f", n), strings.Repeat("\x80", m)
			node := newFieldNode(field, []byte(val))
			if got := node.value(); node.string() != field || string(got) != val || got == nil || cap(got) != m {
				t.Fatalf("a field of %d and a value of %d came back as %d and %d", n, m, len(node.string()), len(got))
			}
		}
	}
}

func TestFieldChunkFitsThirtyTwoBytes(t *testing.T) {
	if n := unsafe.Sizeof(fieldChunk{}); n > 32 {
		t.Fatalf("a chunk is %d bytes, want at most 32", n)
	}
}

// Every text of a table is drawn, also of one that had many and has few.
func TestTextTableDraw(t *testing.T) {
	var table textTable
	for i := range 5000 {
		table.insert(hashKey(fmt.Sprint(i)), &newFieldNode(fmt.Sprint(i), nil).nodeText)
	}
	for i := 10; i < 5000; i++ {
		text := fmt.Sprint(i)
		table.remove(hashKey(text), text)
	}
	picked := map[string]int{}
	for range 3000 {
		picked[table.draw().string()]++
	}
	for i := range 10 {
		if n := picked[fmt.Sprint(i)]; n < 150 || n > 450 {
			t.Errorf("%d drawn %d times of 3000, want about 300", i, n)
		}
	}
}

func TestTextNodeKeepsAnyLength(t *testing.T) {
	var table textTable
	for _, n := range []int{0, 1, 7, 254, 255, 256, 70000} {
		text := strings.Repeat("t", n)
		table.insert(hashKey(text), &newFieldNode(text, nil).nodeText)
		if got := table.get(text); got == nil || got.string() != text {
			t.Errorf("a text of %d bytes did not come back", n)
		}
	}
}
