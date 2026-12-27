package search

// batch evaluates the expressions of the steps before a GROUPBY or a SORTBY
// for many documents at a time. It takes on only numbers, and comparisons of
// texts with a literal, that every document has: with anything else, an error
// among them, the steps are left to the rows.
type batch struct {
	t       *table
	sources map[string]Source
	made    map[string]*column
	// spare are lanes to use again.
	spare [][]float64
}

// laneSize is how many documents an expression is evaluated for at a time.
const laneSize = 1024

func (b *batch) column(name string) *column {
	if c, ok := b.made[name]; ok {
		return c
	}
	if s, ok := b.sources[name]; ok {
		return b.t.column(s)
	}
	return nil
}

// step runs a step and returns the slots it leaves, which may be the given
// ones.
func (b *batch) step(s ColumnStep, slots []uint32) ([]uint32, bool) {
	if s.Expr == nil {
		b.sources[s.Name] = s.Source
		return slots, true
	}
	if name, ok := s.Expr.CopiedProperty(); ok && !s.Filter {
		c := b.column(name)
		if c == nil {
			return nil, false
		}
		for _, slot := range slots {
			if !c.has(slot) {
				return nil, false
			}
		}
		b.made[s.Name] = c
		return slots, true
	}
	var left []uint32
	var made *column
	if s.Filter {
		left = make([]uint32, 0, len(slots))
	} else {
		left, made = slots, &column{numeric: true, nums: make([]float64, len(b.t.docs))}
	}
	lane := b.lane(laneSize)
	defer b.free(lane)
	for from := 0; from < len(slots); from += laneSize {
		part := slots[from:min(from+laneSize, len(slots))]
		values := lane[:len(part)]
		if !b.numbers(s.Expr.root, part, values) {
			return nil, false
		}
		for i, slot := range part {
			v := values[i]
			switch {
			case s.Filter && v != 0:
				left = append(left, slot)
			case s.Filter:
			case v != v:
				// A column holds no NaN but for a value there is none of.
				return nil, false
			default:
				made.nums[slot] = v
			}
		}
	}
	if made != nil {
		b.made[s.Name] = made
	}
	return left, true
}

func (b *batch) lane(n int) []float64 {
	if last := len(b.spare) - 1; last >= 0 {
		lane := b.spare[last]
		b.spare = b.spare[:last]
		return lane[:n]
	}
	return make([]float64, laneSize)[:n]
}

func (b *batch) free(lane []float64) { b.spare = append(b.spare, lane) }

// numbers puts a formula's number for each of the slots in out. It reports
// false when the formula is not one it can evaluate, or some document has no
// number for it.
func (b *batch) numbers(f formula, slots []uint32, out []float64) bool {
	switch f := f.(type) {
	case literal:
		if !f.held.isNumber() {
			return false
		}
		for i := range out {
			out[i] = f.held.f
		}
		return true
	case property:
		c := b.column(f.name)
		if c == nil || !c.numeric {
			return false
		}
		for i, s := range slots {
			v := c.nums[s]
			if v != v {
				return false
			}
			out[i] = v
		}
		return true
	case negation:
		if !b.numbers(f.of, slots, out) {
			return false
		}
		for i, v := range out {
			out[i] = float64(truth(v == 0))
		}
		return true
	case *logical:
		return b.pairs(f.l, f.r, slots, out, func(x, y float64) float64 {
			if f.or {
				return float64(truth(x != 0 || y != 0))
			}
			return float64(truth(x != 0 && y != 0))
		})
	case *operation:
		if f.op.binds() != bindsCompare {
			return b.pairs(f.l, f.r, slots, out, func(x, y float64) float64 { return calculate(f.op, x, y) })
		}
		if b.texts(f, slots, out) {
			return true
		}
		return b.pairs(f.l, f.r, slots, out, func(x, y float64) float64 { return float64(truth(f.op.accepts(orderNumbers(x, y)))) })
	case *call:
		return b.called(f, slots, out)
	}
	return false
}

// pairs combines the numbers of two formulas.
func (b *batch) pairs(l, r formula, slots []uint32, out []float64, combine func(x, y float64) float64) bool {
	if !b.numbers(l, slots, out) {
		return false
	}
	right := b.lane(len(out))
	defer b.free(right)
	if !b.numbers(r, slots, right) {
		return false
	}
	for i, x := range out {
		out[i] = combine(x, right[i])
	}
	return true
}

// accepts tells whether a comparison holds for two values in an order, which
// is below zero when the first is less.
func (l lexeme) accepts(order int) bool {
	switch l {
	case lexEqual:
		return order == 0
	case lexUnequal:
		return order != 0
	case lexLess:
		return order < 0
	case lexAtMost:
		return order <= 0
	case lexGreater:
		return order > 0
	}
	return order >= 0
}

// texts compares a property with a text of the expression.
func (b *batch) texts(f *operation, slots []uint32, out []float64) bool {
	p, isProperty := f.l.(property)
	l, isLiteral := f.r.(literal)
	side := 1
	if !isProperty || !isLiteral {
		p, isProperty = f.r.(property)
		l, isLiteral = f.l.(literal)
		side = -1
	}
	if !isProperty || !isLiteral || !l.held.isText() {
		return false
	}
	c := b.column(p.name)
	if c == nil || c.numeric {
		return false
	}
	for i, s := range slots {
		code := c.codes[s]
		if code == 0 {
			return false
		}
		order, _ := relate(cell{v: c.words[code], present: true}, l.held)
		out[i] = float64(truth(f.op.accepts(side * order)))
	}
	return true
}

// called calls a function of numbers that gives a number.
func (b *batch) called(c *call, slots []uint32, out []float64) bool {
	if c.fn.lazy != nil {
		return false
	}
	lanes := make([][]float64, len(c.args))
	for i, arg := range c.args {
		lanes[i] = b.lane(len(out))
		if !b.numbers(arg, slots, lanes[i]) {
			return false
		}
	}
	defer func() { b.spare = append(b.spare, lanes...) }()
	ev := &evaluation{row: &Row{}, state: &EvalState{}}
	args := make([]cell, len(c.args))
	for i := range out {
		for k := range args {
			args[k] = numberCell(lanes[k][i])
		}
		v, a := c.fn.run(ev, args)
		if a != found || !v.isNumber() || ev.state.Hits() > 0 {
			return false
		}
		out[i] = v.f
	}
	return true
}
