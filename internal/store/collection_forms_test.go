package store

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// What SizeOf keeps up to date is what counting from scratch gives, in every
// form and across the changes from one to another, whether or not the
// elements were counted before; and no element is lost on the way.
func TestCollectionSizeAcrossForms(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	name := func(kind int) string {
		n := rnd.IntN(200)
		switch kind {
		case 0:
			return strconv.Itoa(n)
		case 1:
			return "m" + strconv.Itoa(n)
		}
		return strconv.Itoa(n) + strings.Repeat("x", 1+n*3)
	}
	for round := range 120 {
		counted, kind := round%2 == 0, round/2%3
		long := round%10 == 9
		hash, set, zset := NewHash(0), NewIntsetSet(), NewSortedSet(0)
		fields, members, scores := map[string]string{}, map[string]bool{}, map[string]float64{}
		for step := range 400 {
			m := name(kind)
			if kind == 0 && step == 300 {
				m = "word"
			}
			val := name(1)
			if long && step == 60 {
				val = strings.Repeat("v", hashSmallBytes+1)
				m = strings.Repeat("k", max(setLpBytes, zsetSmallBytes)+1)
			}
			if rnd.IntN(3) == 0 {
				hash.DeleteField(m)
				set.RemoveMember(m)
				zset.Remove(m)
				delete(fields, m)
				delete(members, m)
				delete(scores, m)
			} else {
				score := float64(rnd.IntN(1000))
				hash.SetField(m, []byte(val))
				set.AddMember(m)
				zset.Put(m, score)
				fields[m], members[m], scores[m] = val, true, score
			}
			if rnd.IntN(40) == 0 && hash.Len() > 0 {
				for f := range fields {
					hash.SetFieldExpireAt(f, 1<<50)
					break
				}
			}
			if !counted && step%97 != 96 {
				continue
			}
			if !counted {
				hash, set, zset = hash.Clone().(*HashValue), set.Clone().(*SetValue), zset.Clone().(*SortedSetValue)
			}
			for kind, got := range map[string][2]int64{
				"hash": {hash.SizeOf(), hash.RecountSize()},
				"set":  {set.SizeOf(), set.RecountSize()},
				"zset": {zset.SizeOf(), zset.RecountSize()},
			} {
				if got[0] != got[1] {
					t.Fatalf("round %d, step %d: %s SizeOf %d, counted %d", round, step, kind, got[0], got[1])
				}
			}
		}
		if hash.Len() != len(fields) || set.Card() != len(members) || zset.Card() != len(scores) {
			t.Fatalf("round %d: %d fields of %d, %d members of %d, %d scores of %d", round,
				hash.Len(), len(fields), set.Card(), len(members), zset.Card(), len(scores))
		}
		for f, val := range fields {
			if string(hash.Field(f)) != val || !set.Has(f) || zset.Score(f) != scores[f] {
				t.Fatalf("round %d: lost %.20q", round, f)
			}
		}
	}
}

// A list is the same whichever way it was put together, from one chunk to
// many and back, and so is what it counts.
func TestListAcrossForms(t *testing.T) {
	rnd := rand.New(rand.NewPCG(3, 4))
	for round := range 40 {
		v := &ListValue{}
		var want []string
		var kept []byte
		keptText := ""
		for step := range 1500 {
			el := strings.Repeat(string(rune('a'+step%26)), []int{0, 1, 20, 127, 128, 700, 5000}[rnd.IntN(3+round%5)])
			grow := step < 900
			switch op := rnd.IntN(12); {
			case op < 4 == grow || len(want) == 0:
				if rnd.IntN(2) == 0 {
					v.PushBack([]byte(el))
					want = append(want, el)
				} else {
					v.PushFront([]byte(el), []byte("2"))
					want = append([]string{el, "2"}, want...)
				}
			case op < 9:
				if got := string(v.PopOne(op%2 == 0)); op%2 == 0 {
					if got != want[0] {
						t.Fatalf("round %d, step %d: popped %.20q, want %.20q", round, step, got, want[0])
					}
					want = want[1:]
				} else {
					if got != want[len(want)-1] {
						t.Fatalf("round %d, step %d: popped %.20q, want %.20q", round, step, got, want[len(want)-1])
					}
					want = want[:len(want)-1]
				}
			case op == 9:
				i := rnd.IntN(len(want))
				v.SetAt(i, []byte(el))
				want = slices.Clone(want)
				want[i] = el
			case op == 10:
				i := rnd.IntN(len(want))
				kept = v.At(i)
				keptText = want[i]
			default:
				v = v.Clone().(*ListValue)
			}
			if kept != nil && string(kept) != keptText {
				t.Fatalf("round %d, step %d: an element read before changed", round, step)
			}
		}
		fresh := &ListValue{}
		got := []string{}
		for _, el := range v.Elements() {
			got = append(got, string(el))
			fresh.AppendLoaded(el)
		}
		if !slices.Equal(got, want) || v.Len() != len(want) {
			t.Fatalf("round %d: %d elements, want %d", round, len(got), len(want))
		}
		if v.packedElems() != fresh.packedElems() || v.SizeOf() != fresh.SizeOf() {
			t.Fatalf("round %d: packed %d and size %d, want %d and %d", round, v.packedElems(), v.SizeOf(), fresh.packedElems(), fresh.SizeOf())
		}
	}
}

func TestListCountsPastFourGigabytes(t *testing.T) {
	v := &ListValue{}
	for _, n := range []int64{0, 1, 1<<32 - 1, 1 << 32, 1<<40 + 7} {
		if v.setPackedElems(n); v.packedElems() != n {
			t.Error(fmt.Sprint(n, " became ", v.packedElems()))
		}
	}
}
