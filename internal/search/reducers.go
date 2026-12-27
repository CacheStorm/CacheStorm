package search

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
)

// tally works out a reducer's value for one group, a row at a time.
type tally interface {
	add(r *Row)
	result() cell
}

// newTally starts the reducer for a group.
func newTally(red Reducer) (tally, error) {
	of := ""
	if len(red.Args) > 0 {
		of = strings.TrimPrefix(red.Args[0], "@")
	}
	switch strings.ToUpper(red.Fn) {
	case "COUNT":
		return new(rowCount), nil
	case "SUM":
		return &total{of: of}, nil
	case "AVG":
		return &total{of: of, mean: true}, nil
	case "MIN":
		return &extreme{of: of, best: math.Inf(1), sign: -1}, nil
	case "MAX":
		return &extreme{of: of, best: math.Inf(-1), sign: 1}, nil
	case "STDDEV":
		return &deviation{of: of}, nil
	case "QUANTILE":
		return &quantile{of: of, at: red.Params[0]}, nil
	case "COUNT_DISTINCT":
		return &distinct{of: of, seen: make(map[string]struct{})}, nil
	case "COUNT_DISTINCTISH":
		return &estimate{of: of}, nil
	case "TOLIST":
		return &collection{of: of, seen: make(map[string]struct{})}, nil
	case "RANDOM_SAMPLE":
		return &sample{of: of, size: int(red.Params[0])}, nil
	case "FIRST_VALUE":
		f := &firstBy{of: of}
		if len(red.Args) > 2 {
			f.by = strings.TrimPrefix(red.Args[2], "@")
			f.sorted = true
			f.desc = len(red.Args) > 3 && strings.EqualFold(red.Args[3], "DESC")
		}
		return f, nil
	}
	return nil, CodedError("SEARCH_PARSE_ARGS ", "Bad arguments for REDUCE: unknown reducer "+red.Fn)
}

// rowCount is COUNT.
type rowCount int

func (n *rowCount) add(*Row)     { *n++ }
func (n *rowCount) result() cell { return numberCell(float64(*n)) }

// total is SUM, or AVG. Without a number it is a NaN.
type total struct {
	of   string
	mean bool
	n    int
	sum  float64
}

func (t *total) add(r *Row) {
	if f, ok := r.cell(t.of).number(); ok {
		t.number(f)
	}
}

func (t *total) number(f float64) {
	t.n++
	t.sum = settle(t.sum+f, t.sum, f)
}

func (t *total) result() cell {
	switch {
	case t.n == 0:
		return numberCell(math.NaN())
	case t.mean:
		return numberCell(t.sum / float64(t.n))
	}
	return numberCell(t.sum)
}

// extreme is MIN or MAX. A NaN takes the place of what came before it, and the
// next number the NaN's, as in Redis.
type extreme struct {
	of   string
	best float64
	sign int
}

func (e *extreme) add(r *Row) {
	if f, ok := r.cell(e.of).number(); ok {
		e.number(f)
	}
}

func (e *extreme) number(f float64) {
	if orderNumbers(f, e.best) != -e.sign {
		e.best = f
	}
}

func (e *extreme) result() cell { return numberCell(e.best) }

// deviation is STDDEV, the sample standard deviation, by Welford's method.
type deviation struct {
	of            string
	n             float64
	mean, squares float64
}

func (d *deviation) add(r *Row) {
	for _, c := range r.cell(d.of).items() {
		if f, ok := c.number(); ok {
			d.number(f)
		}
	}
}

func (d *deviation) number(f float64) {
	d.n++
	off := f - d.mean
	d.mean += off / d.n
	d.squares += off * (f - d.mean)
}

func (d *deviation) result() cell {
	if d.n < 2 {
		return numberCell(0)
	}
	return numberCell(math.Sqrt(d.squares / (d.n - 1)))
}

// quantile is QUANTILE. It keeps every number, so its answer is exact.
// NaNs do not count.
type quantile struct {
	of     string
	at     float64
	values []float64
}

func (q *quantile) add(r *Row) {
	for _, c := range r.cell(q.of).items() {
		if f, ok := c.number(); ok && !math.IsNaN(f) {
			q.number(f)
		}
	}
}

func (q *quantile) number(f float64) { q.values = append(q.values, f) }

func (q *quantile) result() cell {
	n := len(q.values)
	if n == 0 {
		return numberCell(math.NaN())
	}
	slices.Sort(q.values)
	rank := int(math.Ceil(q.at * float64(n)))
	return numberCell(q.values[min(max(rank, 1), n)-1])
}

// distinct is COUNT_DISTINCT.
type distinct struct {
	of   string
	seen map[string]struct{}
	key  []byte
}

func (d *distinct) add(r *Row) {
	c := r.cell(d.of)
	if !c.present || c.null && !c.ref {
		return
	}
	d.key = c.appendIdentity(d.key[:0])
	if _, ok := d.seen[string(d.key)]; !ok {
		d.seen[string(d.key)] = struct{}{}
	}
}

func (d *distinct) result() cell { return numberCell(float64(len(d.seen))) }

// collection is TOLIST: the distinct values, in the order they come. A JSON
// value of several matches is none of the plain values, whose reply differs.
type collection struct {
	of    string
	seen  map[string]struct{}
	key   []byte
	items []cell
}

func (l *collection) add(r *Row) {
	c := r.cell(l.of)
	if !c.present {
		return
	}
	for _, item := range c.items() {
		l.key = item.appendIdentity(l.key[:0])
		if item.pair() {
			l.key = append(l.key, 1)
		}
		if _, ok := l.seen[string(l.key)]; ok {
			continue
		}
		l.seen[string(l.key)] = struct{}{}
		l.items = append(l.items, item)
	}
}

func (l *collection) result() cell { return listCell(l.items) }

// sample is RANDOM_SAMPLE, a reservoir: each value has the same chance to be
// in it.
type sample struct {
	of   string
	size int
	met  int
	kept []cell
}

func (s *sample) add(r *Row) {
	c := r.cell(s.of)
	if !c.present {
		return
	}
	s.met++
	if len(s.kept) < s.size {
		s.kept = append(s.kept, c)
	} else if i := rand.IntN(s.met); i < s.size {
		s.kept[i] = c
	}
}

func (s *sample) result() cell { return listCell(s.kept) }

// firstBy is FIRST_VALUE: the value of the first row, or with BY of the row
// whose property is the lowest (the highest with DESC). A row without that
// property comes after all others.
type firstBy struct {
	of, by       string
	sorted, desc bool
	met          bool
	value, key   cell
}

func (f *firstBy) add(r *Row) {
	if !f.sorted {
		if !f.met {
			f.met, f.value = true, r.cell(f.of)
		}
		return
	}
	key := r.cell(f.by)
	if !f.met || f.better(key) {
		f.met, f.value, f.key = true, r.cell(f.of), key
	}
}

func (f *firstBy) better(key cell) bool {
	absent, had := !key.present || key.null, f.key.present && !f.key.null
	if absent || !had {
		return !absent
	}
	order := compareCells(key, f.key)
	if f.desc {
		return order > 0
	}
	return order < 0
}

func (f *firstBy) result() cell {
	if !f.value.present {
		return cell{present: true, null: true}
	}
	return f.value
}

// leaf is the value c is ordered by: a list goes by its first item and a JSON
// value by its first match. An empty list is a null.
func (c cell) leaf() cell {
	for c.isArr {
		if len(c.arr) == 0 {
			return cell{present: true, null: true}
		}
		c = c.arr[0]
	}
	return c.plain()
}

// compareCells orders two values: nulls first, and a number beside a string
// that reads as none by its text.
func compareCells(a, b cell) int {
	a, b = a.leaf(), b.leaf()
	if order, ok := relate(a, b); ok {
		return order
	}
	return strings.Compare(a.text(), b.text())
}

const (
	sketchBits = 8
	sketchSize = 1 << sketchBits
	sketchSeed = 0x5f61767a
)

// estimate is COUNT_DISTINCTISH, a HyperLogLog (Flajolet et al., 2007) of
// 256 registers over 32-bit hashes.
type estimate struct {
	of   string
	rank [sketchSize]uint8
}

func (e *estimate) add(r *Row) {
	c := r.cell(e.of)
	if !c.present || c.null && !c.ref {
		return
	}
	h := c.distinctHash(sketchSeed)
	hash := uint32(h>>32) ^ uint32(h)
	// The first bits choose a register, which keeps the longest run of
	// zeros the others start with.
	slot := hash >> (32 - sketchBits)
	run := uint8(min(bits.LeadingZeros32(hash<<sketchBits), 32-sketchBits)) + 1
	e.rank[slot] = max(e.rank[slot], run)
}

func (e *estimate) result() cell {
	const m = float64(sketchSize)
	sum, empty := 0.0, 0
	for _, k := range e.rank {
		sum += math.Ldexp(1, -int(k))
		if k == 0 {
			empty++
		}
	}
	n := 0.7213 / (1 + 1.079/m) * m * m / sum
	switch {
	case n <= 2.5*m && empty > 0:
		n = m * math.Log(m/float64(empty))
	case n > (1<<32)/30.0:
		n = -(1 << 32) * math.Log(1-n/(1<<32))
	}
	return numberCell(math.Floor(n))
}
