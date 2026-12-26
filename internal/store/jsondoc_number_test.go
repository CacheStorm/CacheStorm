package store

import (
	"math"
	"math/rand"
	"strconv"
	"testing"
)

func TestJSONNumbersAreTheNearestDoubles(t *testing.T) {
	g := rand.New(rand.NewSource(1))
	for range 200_000 {
		want := math.Float64frombits(g.Uint64())
		if g.Intn(2) == 0 {
			want = g.Float64() * 1000
		}
		if math.IsNaN(want) || math.IsInf(want, 0) {
			continue
		}
		for _, text := range []string{FormatJSONFloat(want), strconv.FormatFloat(want, 'e', 20, 64)} {
			n, err := ParseJSON(text)
			if err != nil || n.Kind != JFloat || math.Float64bits(n.Float) != math.Float64bits(want) {
				t.Fatalf("%s read as %+v (%v), want %v", text, n, err, want)
			}
		}
	}
	for text, want := range map[string]JNode{
		"-0":                   {Kind: JFloat, Float: math.Copysign(0, -1)},
		"-9223372036854775808": {Kind: JInt, Int: math.MinInt64},
		"-9223372036854775809": {Kind: JFloat, Float: -9223372036854775808},
		"9223372036854775808":  {Kind: JUint, Uint: 1 << 63},
		"18446744073709551616": {Kind: JFloat, Float: 18446744073709551616},
		"0e99999999999":        {Kind: JFloat},
		"1e-99999999999":       {Kind: JFloat},
	} {
		n, err := ParseJSON(text)
		if err != nil || n.Kind != want.Kind || n.Int != want.Int || n.Uint != want.Uint ||
			math.Float64bits(n.Float) != math.Float64bits(want.Float) {
			t.Errorf("%s read as %+v (%v), want %+v", text, n, err, want)
		}
	}
	for _, text := range []string{"1e309", "-1.8e308", "1e99999999999"} {
		if n, err := ParseJSON(text); err == nil {
			t.Errorf("%s read as %+v, want an error", text, n)
		}
	}
}
