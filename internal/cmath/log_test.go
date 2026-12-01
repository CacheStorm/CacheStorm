package cmath

import (
	"math"
	"testing"
)

// The expected values are glibc's log (the FMA build x86-64 runs). It is
// not correctly rounded: the inputs after the first few are ones where it
// gives the other neighbour of the exact value, as in RediSearch's BM25
// IDF of 13 documents out of 66 (log 4.962963104248047).
func TestLogMatchesGlibc(t *testing.T) {
	for _, c := range []struct{ x, want float64 }{
		{float64(float32(3.4285715)), 1.2321436912267398},
		{4.962963104248047, 1.6020029624144718},
		{1.0714092254638672, 0.06897481509021174},
		{1.703059434890747, 0.5324263011835629},
		{1.7108054161071777, 0.5369642631986529},
		{1.0692925453186035, 0.06699725720338423},
		{1.0933032035827637, 0.08920357564953056},
		{1.6623132228851318, 0.508210140099697},
		{1.3129310607910156, 0.272262088832557},
		{1.3581191301345825, 0.3061007499830145},
		{5e-324, -744.4400719213812},
		{math.MaxFloat64, 709.782712893384},
		{0.9375, -0.06453852113757118},
		{1, 0},
		{2, math.Ln2},
		{10, 2.302585092994046},
		{0.5, -math.Ln2},
		{1e-300, -690.7755278982137},
	} {
		if got := Log(c.x); got != c.want {
			t.Errorf("Log(%v) = %v, want %v", c.x, got, c.want)
		}
	}
	if !math.IsNaN(Log(-1)) || !math.IsInf(Log(0), -1) {
		t.Error("Log of a non-positive number")
	}
}
