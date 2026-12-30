package command

import (
	"errors"
	"math"

	"github.com/cachestorm/cachestorm/internal/search"
)

// flow carries a request's rows from the documents found to the reply. It
// is a chain of stages, each of which asks the one before it for a row when
// it needs one: nothing is read before the reply asks for its first row, a
// full page reads no further, and a cursor goes on where its last read
// stopped. The reply's total, the error it sends and what FT.PROFILE says of
// each stage are read off what the stages did.
type flow struct {
	out    rowSource
	stages []*stage
	// total is what the reply counts: the documents read, or the groups
	// made, less the rows a FILTER dropped since.
	total int
	// want is how many rows the reader still takes. A stage that reads
	// ahead reads no more than that.
	want int
	// gone, when set, tells the rows whose document was written or deleted
	// after the flow read it: a cursor's later reads load no such row.
	gone func(r *search.Row) bool
	// release, when set, takes back a row that no later stage gets.
	release func(r *search.Row)
	// state holds the error the expressions left.
	state search.EvalState
	// most, while the flow is laid out, is set after a loader whose rows come
	// one for one to where the flow ends: how many of them can be of use, for
	// a page to say.
	most *int
}

// rowSource gives the next row, nil once there are none.
type rowSource func() (*search.Row, error)

// stage is what a stage of a flow did. One without a name is not one of
// the request's own, and FT.PROFILE leaves it out.
type stage struct {
	name string
	// fields are those a loader names, loaded how many rows it loaded.
	fields []string
	loaded int
	// asked counts the times the next stage, or the reply, asked for a row.
	asked int
}

// givenRows are the rows each stage gave, as FT.PROFILE counts them: all it
// was asked for but the last, which ended the asking. What a Counter
// answers with counts for the last stage.
func givenRows(stages []*stage) []int {
	given := make([]int, len(stages))
	counters, last := 0, 0
	for i, s := range stages {
		given[i] = max(s.asked-1, 0)
		if s.name == counterStage {
			counters++
		}
		if s.name != "" {
			last = i
		}
	}
	given[last] += counters
	return given
}

const (
	loaderStage  = "Loader"
	counterStage = "Counter"
)

// errNotEvaluated is the error of a row an expression failed on; the flow's
// state says why.
var errNotEvaluated = errors.New("Generic error evaluating expression") //nolint:staticcheck // Redis' reply text

// add puts a stage at the end of the flow. build makes it of the source of
// its rows.
func (f *flow) add(name string, build func(in rowSource) rowSource) *stage {
	s := &stage{name: name}
	next := build(f.out)
	f.out = func() (*search.Row, error) {
		s.asked++
		return next()
	}
	f.stages = append(f.stages, s)
	f.most = nil
	return s
}

// from starts the flow with a source.
func (f *flow) from(name string, src rowSource) {
	f.add(name, func(rowSource) rowSource { return src })
}

// each runs a function on every row that passes.
func (f *flow) each(name string, run func(r *search.Row) error) *stage {
	defer func(most *int) { f.most = most }(f.most)
	return f.add(name, func(in rowSource) rowSource {
		return func() (*search.Row, error) {
			r, err := in()
			if r == nil || err != nil {
				return nil, err
			}
			if err := run(r); err != nil {
				return nil, err
			}
			return r, nil
		}
	})
}

// prepare runs the functions a step needs run on a row before it.
func (f *flow) prepare(run []func(r *search.Row)) {
	if len(run) == 0 {
		return
	}
	f.each("", func(r *search.Row) error {
		for _, fn := range run {
			fn(r)
		}
		return nil
	})
}

// apply writes an expression's value under a name.
func (f *flow) apply(expr *search.Expr, name string) {
	f.each("Projector - "+search.ProfileExprType(expr), func(r *search.Row) error {
		if !expr.Apply(r, name, &f.state) {
			return errNotEvaluated
		}
		return nil
	})
}

// filter drops the rows an expression is false for, off the total too.
func (f *flow) filter(expr *search.Expr) {
	f.add("Filter - "+search.ProfileExprType(expr), func(in rowSource) rowSource {
		return func() (*search.Row, error) {
			for {
				r, err := in()
				if r == nil || err != nil {
					return nil, err
				}
				keep, ok := expr.Keep(r, &f.state)
				switch {
				case !ok:
					return nil, errNotEvaluated
				case keep:
					return r, nil
				}
				f.drop()
				f.free(r)
			}
		}
	})
}

// free gives back a row that is done with.
func (f *flow) free(r *search.Row) {
	if f.release != nil && r != nil {
		f.release(r)
	}
}

// load reads fields into the rows. With search-workers on a query's own
// loader takes as many rows as the reader wants before it loads them, so
// that the workers hold the data once for all of them: the stages before it
// have then run on rows the reply may not come to. Rows past those that a page
// after it lets by are read and counted, but nothing is loaded into them, unless
// the loader names no fields: what a LOAD * comes across, the reply lists.
func (f *flow) load(fields []string, ahead bool, run func(r *search.Row)) {
	var s *stage
	most, given := math.MaxInt, 0
	load := func(r *search.Row) bool {
		if f.gone != nil && f.gone(r) {
			f.drop()
			return false
		}
		s.loaded++
		if given == most {
			f.free(r)
			return false
		}
		given++
		run(r)
		return true
	}
	s = f.add(loaderStage, func(in rowSource) rowSource {
		atOnce := func() int { return 1 }
		if ahead {
			atOnce = func() int { return f.want }
		}
		return f.batched(in, atOnce, load)
	})
	s.fields = fields
	if len(fields) > 0 {
		f.most = &most
	}
}

// drop takes a row off the total. A cursor's later read counts from
// nothing, and rows gathered before it do not count below that.
func (f *flow) drop() { f.total = max(f.total-1, 0) }

// batched takes as many rows as size says at a time, runs a function on each
// and gives those it returns true for one by one.
func (f *flow) batched(in rowSource, size func() int, run func(r *search.Row) bool) rowSource {
	var held []*search.Row
	ended := false
	return func() (*search.Row, error) {
		wanted := f.want
		defer func() { f.want = wanted }()
		for len(held) == 0 && !ended {
			f.want = wanted
			for n, taken := size(), 0; taken < n; taken++ {
				if n > 1 {
					f.want = n - taken
				}
				r, err := in()
				if err != nil {
					return nil, err
				}
				if r == nil {
					ended = true
					break
				}
				if run(r) {
					held = append(held, r)
				}
			}
		}
		if len(held) == 0 {
			return nil, nil
		}
		r := held[0]
		held = held[1:]
		return r, nil
	}
}

// gather takes every row there is before it gives those that arrange makes
// of them.
func (f *flow) gather(name string, arrange func(rows []*search.Row) ([]*search.Row, error)) {
	var all []*search.Row
	f.digest(name, func(r *search.Row) error {
		all = append(all, r)
		return nil
	}, func() ([]*search.Row, error) { return arrange(all) })
}

// digest has take see every row there is, then gives those that make returns.
// It holds none itself.
func (f *flow) digest(name string, take func(r *search.Row) error, make func() ([]*search.Row, error)) {
	f.add(name, func(in rowSource) rowSource {
		var rows []*search.Row
		gathered := false
		return func() (*search.Row, error) {
			if !gathered {
				err := f.all(in, take)
				if err != nil {
					return nil, err
				}
				if rows, err = make(); err != nil {
					return nil, err
				}
				gathered = true
			}
			if len(rows) == 0 {
				return nil, nil
			}
			r := rows[0]
			rows = rows[1:]
			return r, nil
		}
	})
}

// all runs take on every row a source has.
func (f *flow) all(in rowSource, take func(r *search.Row) error) error {
	defer func(want int) { f.want = want }(f.want)
	f.want = math.MaxInt
	for {
		r, err := in()
		if r == nil || err != nil {
			return err
		}
		if err := take(r); err != nil {
			return err
		}
	}
}

// page skips offset rows and lets limit through, every one with a limit
// of 0. While it skips it wants the whole page, whatever the reader does.
func (f *flow) page(offset, limit int) {
	if limit <= 0 {
		limit = math.MaxInt
	}
	if f.most != nil && limit <= math.MaxInt-offset {
		*f.most = offset + limit
	}
	f.add("Pager/Limiter", func(in rowSource) rowSource {
		skip := func() (*search.Row, error) {
			defer func(want int) { f.want = want }(f.want)
			f.want = min(limit, f.want)
			if f.want <= math.MaxInt-offset {
				f.want += offset
			}
			return in()
		}
		return func() (*search.Row, error) {
			for ; offset > 0; offset-- {
				if r, err := skip(); r == nil || err != nil {
					return nil, err
				}
			}
			if limit == 0 {
				return nil, nil
			}
			r, err := in()
			if r != nil {
				limit--
			}
			return r, err
		}
	})
}

// count reads every row for the total and gives none.
func (f *flow) count() {
	f.add(counterStage, func(in rowSource) rowSource {
		return func() (*search.Row, error) {
			return nil, f.all(in, func(r *search.Row) error {
				f.free(r)
				return nil
			})
		}
	})
}

// read gives up to n rows, or those that came before an error. An error the
// expressions left in the state is the caller's to look at: it stands for a
// value that some row lacked, though the row came.
func (f *flow) read(n int) ([]*search.Row, error) {
	f.state = search.EvalState{}
	var rows []*search.Row
	for len(rows) < n {
		f.want = n - len(rows)
		r, err := f.out()
		if err != nil {
			return rows, f.reason(err)
		}
		if r == nil {
			break
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// reason is the error to reply for one a stage gave.
func (f *flow) reason(err error) error {
	if standing := f.state.Err(); errors.Is(err, errNotEvaluated) && standing != nil {
		return standing
	}
	return err
}
