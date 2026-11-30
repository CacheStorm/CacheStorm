package cmath

import (
	"math"
	"testing"
)

// The expected values are what Redis 8.2's exp() (glibc, x86-64) returns.
func TestExpMatchesGlibc(t *testing.T) {
	cases := []struct {
		x    float64
		want uint64
	}{
		{42, math.Float64bits(1739274941520500992)},
		{0, math.Float64bits(1)},
		{math.Inf(-1), 0},
		{-1000, 0},
		{1000, math.Float64bits(math.Inf(1))},
	}
	for _, c := range cases {
		if got := math.Float64bits(Exp(c.x)); got != c.want {
			t.Errorf("Exp(%v) = %v, want %v", c.x, math.Float64frombits(got), math.Float64frombits(c.want))
		}
	}
	if !math.IsNaN(Exp(math.NaN())) {
		t.Error("Exp(NaN) is not NaN")
	}
}
