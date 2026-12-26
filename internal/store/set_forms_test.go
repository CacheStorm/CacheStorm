package store

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func withSetLimits(t *testing.T, intset, entries, value int64) {
	t.Helper()
	SetSetEncodingLimits(intset, entries, value)
	t.Cleanup(func() { SetSetEncodingLimits(512, 128, 64) })
}

func TestSetInteger(t *testing.T) {
	for _, s := range []string{"0", "7", "-7", "10", "9223372036854775807", "-9223372036854775808"} {
		if n, ok := setInteger(s); !ok || strconv.FormatInt(n, 10) != s {
			t.Errorf("setInteger(%q) = %d, %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "-", "-0", "00", "007", "+1", " 1", "1 ", "1_0", "0x1", "1e3", "9223372036854775808", "-9223372036854775809", "123456789012345678901"} {
		if _, ok := setInteger(s); ok {
			t.Errorf("setInteger(%q) is ok", s)
		}
	}
}

// The encodings Redis 8.12 moves a set through.
func TestSetEncodingSteps(t *testing.T) {
	const min64, long = "-9223372036854775808", "sixty-five bytes"
	for _, c := range []struct {
		limits [3]int64
		have   []string
		add    string
		want   string
	}{
		{[3]int64{512, 128, 64}, nil, "1", "intset"},
		{[3]int64{512, 128, 64}, nil, "01", "listpack"},
		{[3]int64{512, 128, 64}, nil, strings.Repeat("x", 65), "hashtable"},
		{[3]int64{2, 128, 64}, []string{"1", "2"}, "3", "hashtable"},
		{[3]int64{512, 128, 64}, []string{"1", "2"}, "a", "listpack"},
		{[3]int64{512, 2, 64}, []string{"1", "2"}, "a", "hashtable"},
		{[3]int64{512, 2, 64}, []string{"a", "b"}, "3", "hashtable"},
		{[3]int64{512, 128, 19}, []string{min64}, "a", "hashtable"},
		{[3]int64{512, 128, 20}, []string{min64}, "a", "listpack"},
		{[3]int64{0, 128, 64}, nil, "1", "listpack"},
		{[3]int64{0, 0, 64}, nil, "1", "hashtable"},
	} {
		withSetLimits(t, c.limits[0], c.limits[1], c.limits[2])
		v := &SetValue{}
		for _, m := range c.have {
			v.AddMember(m)
		}
		v.AddMember(c.add)
		if got := v.Encoding(); got != c.want {
			t.Errorf("limits %v: %v and %.20q make a %s, want %s", c.limits, c.have, c.add, got, c.want)
		}
	}

	withSetLimits(t, 512, 128, 3)
	loaded := &SetValue{}
	loaded.SetListpackOrder([]string{"b", long, "a"})
	if got := loaded.Encoding(); got != "listpack" || !slices.Equal(loaded.SaveOrder(), []string{"b", long, "a"}) {
		t.Errorf("a saved listpack with a long member loads as %s %v", got, loaded.SaveOrder())
	}
	result := NewIntsetSet()
	result.PrepareAdd("x", 600)
	for i := range 200 {
		result.AddMember(strconv.Itoa(i))
	}
	if result.Encoding() != "hashtable" {
		t.Fatalf("600 members announced make a %s", result.Encoding())
	}
	if result.MaybeConvertToIntset(); result.Encoding() != "intset" || result.SaveOrder()[199] != "199" {
		t.Errorf("a hash table of integers stays a %s", result.Encoding())
	}
}

// Every form holds what a plain list of members would, in the order the
// encoding has, with its size kept.
func TestSetFormsAgreeWithList(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for round := range 200 {
		withSetLimits(t, []int64{5, 512, 2000}[r.Intn(3)], []int64{4, 128, 600}[r.Intn(3)], 64)
		word := func() string {
			if round%2 == 0 || r.Intn(20) > 0 {
				return strconv.Itoa(r.Intn(1500) - 300)
			}
			return fmt.Sprint("m", r.Intn(40))
		}
		v := &SetValue{}
		var list []string
		for range 700 {
			m := word()
			i := slices.Index(list, m)
			if r.Intn(3) == 0 && len(list) > 1 {
				if v.RemoveMember(m) != (i >= 0) {
					t.Fatalf("removing %s: in the list at %d", m, i)
				}
				if i >= 0 {
					list = slices.Delete(list, i, i+1)
				}
				continue
			}
			before := v.Encoding()
			if v.AddMember(m) != (i < 0) {
				t.Fatalf("adding %s: in the list at %d", m, i)
			}
			if i < 0 {
				if before == "intset" && v.Encoding() == "listpack" {
					list = sortedIntegers(list)
				}
				list = append(list, m)
			}
		}
		want := slices.Clone(list)
		switch v.Encoding() {
		case "intset":
			want = sortedIntegers(want)
		case "hashtable":
			slices.Sort(want)
		}
		if got := v.SaveOrder(); !slices.Equal(got, want) || v.Card() != len(want) {
			t.Fatalf("%s holds %d members %.200q, want %d %.200q", v.Encoding(), v.Card(), got, len(want), want)
		}
		if v.SizeOf() != v.RecountSize() {
			t.Fatalf("%s: size %d kept, %d counted", v.Encoding(), v.SizeOf(), v.RecountSize())
		}
	}
}

func sortedIntegers(list []string) []string {
	return slices.SortedFunc(slices.Values(list), func(a, b string) int {
		x, _ := setInteger(a)
		y, _ := setInteger(b)
		return int(x - y)
	})
}
