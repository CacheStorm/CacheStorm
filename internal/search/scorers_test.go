package search

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

func TestClosest(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	list := func() []int {
		out := make([]int, 1+rng.Intn(6))
		for i := range out {
			out[i] = rng.Intn(60)
		}
		slices.Sort(out)
		return out
	}
	for range 20000 {
		a, b := list(), list()
		want := math.MaxInt
		for _, x := range a {
			for _, y := range b {
				want = min(want, max(x-y, y-x))
			}
		}
		if got := closest(a, b); got != want && (got != 1 || want != 0) {
			t.Fatalf("closest(%v, %v) = %d, want %d", a, b, got, want)
		}
	}
}

func TestTanh(t *testing.T) {
	for x := 1e-9; x < 1e4; x *= 1.01 {
		want := math.Tanh(x)
		if got := tanh(x); math.Abs(got-want) > 4e-16*want || tanh(-x) != -got {
			t.Fatalf("tanh(%v) = %v, want %v", x, got, want)
		}
	}
	if tanh(0) != 0 || tanh(math.Inf(1)) != 1 || tanh(math.Inf(-1)) != -1 || !math.IsNaN(tanh(math.NaN())) {
		t.Error("tanh at the edges")
	}
}

func TestNormalizeScoresWithNaN(t *testing.T) {
	hits := []Hit{{Score: math.NaN()}, {Score: 4}, {Score: 1}, {Score: -2}}
	normalizeScores(scorerBM25Norm, hits)
	if !math.IsNaN(hits[0].Score) || hits[1].Score != 1 || hits[2].Score != 0.25 || hits[3].Score != -0.5 {
		t.Errorf("%v", hits)
	}
}
