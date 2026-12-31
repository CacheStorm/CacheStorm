package store

import (
	"errors"
	"math"
	"sync"
)

// ErrScoreNaN is an increment whose sum is not a number.
var ErrScoreNaN = errors.New("resulting score is not a number (NaN)")

// ScoreRule is what ZADD's flags allow of a member and its new score.
type ScoreRule struct{ NX, XX, GT, LT, Incr bool }

// next is the score a member given score gets, and false when the rule leaves
// the member alone. cur is the score of one that exists.
func (r ScoreRule) next(cur, score float64, exists bool) (float64, bool) {
	if !exists {
		return score, !r.XX
	}
	if r.NX {
		return 0, false
	}
	if r.Incr {
		score += cur
	}
	return score, !(r.LT && score >= cur || r.GT && score <= cur)
}

// ScoreAdd is a ZADD: the caller sets Rule and appends to Scores, and
// AddScores fills in the rest. It comes from NewScoreAdd and goes back with
// Free, so that ZADD allocates nothing but what the set grows by.
type ScoreAdd struct {
	Rule   ScoreRule
	Scores []float64
	// Added and Updated count the members that were new and those whose score
	// changed. Processed also counts those given the score they had, and Last
	// is the score of the last of these.
	Added, Updated, Processed int
	Last                      float64

	set   *SortedSetValue
	pairs [][]byte
	// first is the first pair that changes the set, at its member's place and
	// score its new score.
	first int
	at    memberSpot
	score float64
}

var scoreAdds = sync.Pool{New: func() any { return new(ScoreAdd) }}

// NewScoreAdd returns an empty ScoreAdd.
func NewScoreAdd() *ScoreAdd { return scoreAdds.Get().(*ScoreAdd) }

// Free gives a back. The caller must not use it after.
func (a *ScoreAdd) Free() {
	scores := a.Scores[:0]
	if cap(scores) > maxPooledMembers {
		scores = nil
	}
	*a = ScoreAdd{Scores: scores}
	scoreAdds.Put(a)
}

// AddScores gives the members of pairs, a score and a member in turn, the
// scores of a, all under one lock. Memory must have been checked before: like
// Redis' ZADD it may take memory past the limit. The pairs may change once it
// returns.
func (s *Store) AddScores(key string, a *ScoreAdd, pairs [][]byte) error {
	a.pairs = pairs
	converted := false
	err := s.applyCollectionOp(key, func(value Value) (ValuePlan, error) {
		a.Added, a.Updated, a.Processed = 0, 0, 0
		set, ok := value.(*SortedSetValue)
		if value == nil {
			if a.Rule.XX {
				return ValuePlan{}, nil
			}
			set = &SortedSetValue{}
		} else if !ok {
			return ValuePlan{}, ErrWrongType
		}
		set.SizeOf()
		set.Lock()
		a.set = set
		big, longest := set.big, 0
		if set.Card() == 0 {
			// Redis looks at the first member alone too, which shows in what
			// becomes of a -0 before a longer one.
			longest = len(pairs[1])
		}
		set.NoteAdd(len(a.Scores), longest)
		converted = value != nil && set.big != big
		for a.first = range a.Scores {
			changes, err := a.look(a.first)
			if err != nil {
				a.release()
				return ValuePlan{}, err
			}
			if changes {
				return ValuePlan{Size: set.SizeOf(), op: a, admitted: true}, nil
			}
		}
		a.release()
		return ValuePlan{}, nil
	})
	if err == nil && converted && a.Added+a.Updated == 0 {
		s.Reaccount(key)
	}
	return err
}

// look finds pair i's member and the score it gets, and reports whether that
// changes the set.
func (a *ScoreAdd) look(i int) (bool, error) {
	a.at = a.set.locate(viewOf(a.pairs[2*i+1]))
	score, ok := a.Rule.next(a.at.score, a.Scores[i], a.at.found)
	if !ok {
		return false, nil
	}
	if math.IsNaN(score) {
		return false, ErrScoreNaN
	}
	a.score, a.Last = score, score
	a.Processed++
	return !a.at.found || score != a.at.score, nil
}

func (a *ScoreAdd) apply() Value {
	for i, changes := a.first, true; ; {
		if changes {
			member := viewOf(a.pairs[2*i+1])
			if a.at.found {
				a.Updated++
			} else {
				a.Added++
			}
			a.set.addAt(a.at, member, a.score)
		}
		if i++; i == len(a.Scores) {
			return a.set
		}
		// Only an increment can fail to give a number, and it comes alone.
		changes, _ = a.look(i) //nolint:errcheck // see above
	}
}

func (a *ScoreAdd) release() {
	a.set.Unlock()
	a.set, a.pairs = nil, nil
}
