package store

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// AddScores does what a ZADD done member by member on a map does, in every
// form of the set, and keeps the size it is charged exact.
func TestAddScoresAgainstMap(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	rules := []ScoreRule{{}, {}, {}, {NX: true}, {XX: true}, {GT: true}, {LT: true}, {XX: true, GT: true}, {XX: true, LT: true}}
	for _, members := range []int{6, 120, 700} {
		s := NewStore()
		model := map[string]float64{}
		for step := range 3000 {
			a := NewScoreAdd()
			a.Rule = rules[r.IntN(len(rules))]
			n := 1 + r.IntN(4)
			if a.Rule.Incr = r.IntN(4) == 0; a.Rule.Incr {
				n = 1
			}
			var pairs [][]byte
			added, updated, processed := 0, 0, 0
			for range n {
				m, score := fmt.Sprint("m", r.IntN(members)), float64(r.IntN(9)-4)/2
				a.Scores = append(a.Scores, score)
				pairs = append(pairs, nil, []byte(m))
				cur, ok := model[m]
				next, takes := a.Rule.next(cur, score, ok)
				if !takes {
					continue
				}
				processed++
				if model[m] = next; !ok {
					added++
				} else if next != cur {
					updated++
				}
			}
			if err := s.AddScores("z", a, pairs); err != nil {
				t.Fatal(err)
			}
			if a.Added != added || a.Updated != updated || a.Processed != processed {
				t.Fatalf("%d members, step %d %+v: %d added %d updated %d processed, want %d %d %d",
					members, step, a.Rule, a.Added, a.Updated, a.Processed, added, updated, processed)
			}
			a.Free()
			if len(model) == 0 {
				if s.Exists("z") {
					t.Fatal("an empty set was stored")
				}
				continue
			}
			if step%50 != 0 {
				continue
			}
			e, _ := s.Get("z")
			z := e.Value().(*SortedSetValue)
			if z.Card() != len(model) {
				t.Fatalf("%d members, want %d", z.Card(), len(model))
			}
			for m, want := range model {
				if got, ok := z.GetScore(m); !ok || got != want {
					t.Fatalf("%s has %v %v, want %v", m, got, ok, want)
				}
			}
			if got, want := s.MemUsage(), footprintOf("z", z); got != want {
				t.Fatalf("charged %d, want %d", got, want)
			}
		}
	}
}

// Adding nothing leaves the version of the key, a NaN sum the set, and a
// repeated member counts once as added.
func TestAddScoresEdges(t *testing.T) {
	s := NewStore()
	add := func(rule ScoreRule, scores []float64, members ...string) (ScoreAdd, error) {
		a := NewScoreAdd()
		defer a.Free()
		a.Rule, a.Scores = rule, append(a.Scores, scores...)
		var pairs [][]byte
		for _, m := range members {
			pairs = append(pairs, nil, []byte(m))
		}
		err := s.AddScores("z", a, pairs)
		return ScoreAdd{Added: a.Added, Updated: a.Updated, Processed: a.Processed, Last: a.Last}, err
	}
	if a, err := add(ScoreRule{}, []float64{1, 2, 2}, "a", "a", "b"); err != nil || a.Added != 2 || a.Updated != 1 {
		t.Fatalf("%+v %v", a, err)
	}
	inf := math.Inf(1)
	if _, err := add(ScoreRule{}, []float64{inf}, "c"); err != nil {
		t.Fatal(err)
	}
	if _, err := add(ScoreRule{Incr: true}, []float64{-inf}, "c"); !errors.Is(err, ErrScoreNaN) {
		t.Fatalf("inf + -inf: %v", err)
	}
	if a, err := add(ScoreRule{Incr: true}, []float64{0}, "a"); err != nil || a.Updated != 0 || a.Last != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	if err := s.Set("z", &ListValue{}, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := add(ScoreRule{}, []float64{1}, "a"); !errors.Is(err, ErrWrongType) {
		t.Fatalf("on a list: %v", err)
	}
}

// Writing a small hash's field with the value it has keeps the buffer.
func TestHashSetSameValueKeepsBuffer(t *testing.T) {
	s := NewStore()
	args := [][]byte{[]byte("f"), []byte("value")}
	for _, want := range []int{1, 0} {
		if n, err := s.ApplyHashPairs("h", false, args); n != want || err != nil {
			t.Fatal(n, err)
		}
	}
	e, _ := s.Get("h")
	h := e.Value().(*HashValue)
	before := &h.lp()[0]
	if _, err := s.ApplyHashPairs("h", false, args); err != nil || &h.lp()[0] != before {
		t.Fatal("the buffer was copied", err)
	}
	old := slices.Clone(h.lp())
	kept := h.lp()
	if _, err := s.ApplyHashPairs("h", false, [][]byte{[]byte("f"), []byte("other")}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(old, kept) {
		t.Fatal("a buffer readers may hold was changed")
	}
	if got, want := s.MemUsage(), footprintOf("h", h); got != want {
		t.Fatalf("charged %d, want %d", got, want)
	}
}

// A member too long for a listpack is added to the skiplist, which keeps the
// sign of -0.
func TestAddScoresLongMemberKeepsNegativeZero(t *testing.T) {
	s := NewStore()
	for _, m := range []string{"a", strings.Repeat("x", 100)} {
		a := NewScoreAdd()
		a.Scores = append(a.Scores, math.Copysign(0, -1))
		if err := s.AddScores("z", a, [][]byte{nil, []byte(m)}); err != nil {
			t.Fatal(err)
		}
		a.Free()
		e, _ := s.Get("z")
		if got, _ := e.Value().(*SortedSetValue).GetScore(m); math.Signbit(got) != (len(m) > 64) {
			t.Fatalf("%.3s... has %v", m, got)
		}
	}
}
