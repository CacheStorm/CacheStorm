package command

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// ZUNION, ZINTER, ZDIFF, their STORE forms and ZINTERCARD, which combine
// sorted sets and plain sets, whose members all score 1.

var errZWeightNotFloat = errors.New("ERR weight value is not a float")

// zInput is one of the sets to combine. At most one of zset and set is there;
// neither is for a missing key.
type zInput struct {
	key    string
	zset   *store.SortedSetValue
	set    *store.SetValue
	weight float64
}

func (in *zInput) value() interface {
	RLock()
	RUnlock()
} {
	switch {
	case in.zset != nil:
		return in.zset
	case in.set != nil:
		return in.set
	}
	return nil
}

func (in *zInput) card() int {
	switch {
	case in.zset != nil:
		return in.zset.Card()
	case in.set != nil:
		return in.set.Card()
	}
	return 0
}

// zInputs are the inputs of a command in the order of its keys.
type zInputs struct {
	list []zInput
	now  int64 // the time members of plain sets are judged expired at
}

// findZInputs looks the keys up without locking anything.
func findZInputs(ctx *Context, keys [][]byte) (*zInputs, error) {
	in := &zInputs{list: make([]zInput, len(keys)), now: setMemberClock(ctx)}
	for i, k := range keys {
		key := string(k)
		in.list[i] = zInput{key: key, weight: 1}
		entry, ok := ctx.Store.Get(key)
		if !ok {
			continue
		}
		switch v := entry.Value.(type) {
		case *store.SortedSetValue:
			in.list[i].zset = v
		case *store.SetValue:
			in.list[i].set = v
		default:
			return nil, store.ErrWrongType
		}
	}
	return in, nil
}

// lock locks the sets for reading, each once and in the order of their keys,
// and keeps SMOVE away, so that a member on its way from one to another is
// seen in one of them.
func (in *zInputs) lock(ctx *Context) (unlock func()) {
	order := make([]*zInput, 0, len(in.list))
	for i := range in.list {
		if in.list[i].value() != nil {
			order = append(order, &in.list[i])
		}
	}
	slices.SortFunc(order, func(a, b *zInput) int { return strings.Compare(a.key, b.key) })
	order = slices.CompactFunc(order, func(a, b *zInput) bool { return a.key == b.key })
	ctx.Store.SetOpsRLock()
	for _, one := range order {
		one.value().RLock()
	}
	return func() {
		for _, one := range order {
			one.value().RUnlock()
		}
		ctx.Store.SetOpsRUnlock()
	}
}

// score is the score of member in one of the inputs.
func (in *zInputs) score(from *zInput, member string) (float64, bool) {
	switch {
	case from.zset != nil:
		return from.zset.GetScore(member)
	case from.set != nil:
		return 1, from.set.HasLive(member, in.now)
	}
	return 0, false
}

// each calls fn for the members of one of the inputs until it returns false.
func (in *zInputs) each(of *zInput, fn func(member string, score float64) bool) {
	switch {
	case of.zset != nil:
		for member, score := range of.zset.All() {
			if !fn(member, score) {
				return
			}
		}
	case of.set != nil:
		of.set.RangeLive(in.now, func(member string) bool { return fn(member, 1) })
	}
}

// bySize returns the inputs from the smallest to the largest, equal ones in
// the order of the command. Scores are added up in this order, which shows in
// the last digits of a sum.
func (in *zInputs) bySize() []*zInput {
	out := make([]*zInput, len(in.list))
	for i := range in.list {
		out[i] = &in.list[i]
	}
	slices.SortStableFunc(out, func(a, b *zInput) int { return cmp.Compare(a.card(), b.card()) })
	return out
}

// zAggregate says how the scores of a member in several inputs become one.
type zAggregate int

const (
	zSum zAggregate = iota
	zMin
	zMax
	zCount // the weights of the inputs that have the member are added up
)

var zAggregates = map[string]zAggregate{"SUM": zSum, "MIN": zMin, "MAX": zMax, "COUNT": zCount}

// orZero is f, or 0 for what is not a number: 0 times infinity, or opposite
// infinities added up.
func orZero(f float64) float64 {
	if math.IsNaN(f) {
		return 0
	}
	return f
}

// term is what a member's score in one input brings to its total.
func (g zAggregate) term(from *zInput, score float64) float64 {
	if g == zCount {
		return from.weight
	}
	return from.weight * score
}

// add is the total after another term. One that is not a number is neither
// less nor greater than the total.
func (g zAggregate) add(total, term float64) float64 {
	switch g {
	case zMin:
		if term < total {
			return term
		}
		return total
	case zMax:
		if term > total {
			return term
		}
		return total
	}
	return orZero(total + term)
}

// zCombine is one of the three operations. It calls yield for each member of
// the result until that returns false.
type zCombine func(in *zInputs, how zAggregate, yield func(member string, score float64) bool)

func zUnite(in *zInputs, how zAggregate, yield func(string, float64) bool) {
	order := in.bySize()
	totals := make(map[string]float64, order[len(order)-1].card())
	for _, one := range order {
		in.each(one, func(member string, score float64) bool {
			term := orZero(how.term(one, score))
			if total, ok := totals[member]; ok {
				totals[member] = how.add(total, term)
			} else {
				totals[member] = term
			}
			return true
		})
	}
	for member, total := range totals {
		if !yield(member, total) {
			return
		}
	}
}

// zIntersect treats only the first term that is not a number as 0, as Redis
// does; the others make a sum 0 and leave a MIN or MAX as it is.
func zIntersect(in *zInputs, how zAggregate, yield func(string, float64) bool) {
	order := in.bySize()
	in.each(order[0], func(member string, score float64) bool {
		total := orZero(how.term(order[0], score))
		for _, one := range order[1:] {
			score, ok := in.score(one, member)
			if !ok {
				return true
			}
			total = how.add(total, how.term(one, score))
		}
		return yield(member, total)
	})
}

func zSubtract(in *zInputs, _ zAggregate, yield func(string, float64) bool) {
	first := &in.list[0]
	in.each(first, func(member string, score float64) bool {
		for i := range in.list[1:] {
			if _, ok := in.score(&in.list[i+1], member); ok {
				return true
			}
		}
		return yield(member, score)
	})
}

// zCombination is a command that combines sets. event is there for those that
// store the result.
type zCombination struct {
	combine    zCombine
	event      string
	aggregates bool // WEIGHTS and AGGREGATE
	counts     bool // LIMIT, and the reply is the number of members
}

type zCombineOptions struct {
	how        zAggregate
	withScores bool
	limit      int64 // 0 is no limit
}

// options reads what follows the keys, and gives the inputs their weights.
func (c *zCombination) options(in *zInputs, args [][]byte) (zCombineOptions, error) {
	var o zCombineOptions
	for i := 0; i < len(args); i++ {
		left := len(args) - 1 - i
		switch opt := strings.ToUpper(string(args[i])); {
		case opt == "WEIGHTS" && c.aggregates && left >= len(in.list):
			for j := range in.list {
				i++
				weight, ok := parseZScore(string(args[i]))
				if !ok {
					return o, errZWeightNotFloat
				}
				in.list[j].weight = weight
			}
		case opt == "AGGREGATE" && c.aggregates && left > 0:
			i++
			how, ok := zAggregates[strings.ToUpper(string(args[i]))]
			if !ok {
				return o, ErrSyntaxError
			}
			o.how = how
		case opt == "WITHSCORES" && c.event == "" && !c.counts:
			o.withScores = true
		case opt == "LIMIT" && c.counts && left > 0:
			i++
			limit, ok := parseRedisInt(args[i])
			if !ok || limit < 0 {
				return o, errLimitNegative
			}
			o.limit = limit
		default:
			return o, ErrSyntaxError
		}
	}
	return o, nil
}

// run is [destination] numkeys key [key ...] [options].
func (c *zCombination) run(ctx *Context) error {
	args, dst := ctx.Args, ""
	if c.event != "" && len(args) > 0 {
		dst, args = string(args[0]), args[1:]
	}
	if len(args) < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	n, ok := parseRedisInt(args[0])
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	if n < 1 {
		return ctx.WriteError(fmt.Errorf("ERR at least 1 input key is needed for '%s' command", strings.ToLower(ctx.Command)))
	}
	args = args[1:]
	if n > int64(len(args)) {
		return ctx.WriteError(ErrSyntaxError)
	}
	in, err := findZInputs(ctx, args[:n])
	if err != nil {
		return ctx.WriteError(err)
	}
	opts, err := c.options(in, args[n:])
	if err != nil {
		return ctx.WriteError(err)
	}

	unlock := in.lock(ctx)
	if c.counts {
		count := int64(0)
		c.combine(in, opts.how, func(string, float64) bool {
			count++
			return count != opts.limit
		})
		unlock()
		return ctx.WriteInteger(count)
	}
	var entries []store.SortedEntry
	c.combine(in, opts.how, func(member string, score float64) bool {
		entries = append(entries, store.SortedEntry{Member: member, Score: score})
		return true
	})
	unlock()

	if c.event != "" {
		if err := storeSortedSet(ctx, dst, entries, c.event); err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteInteger(int64(len(entries)))
	}
	slices.SortFunc(entries, func(a, b store.SortedEntry) int {
		if c := cmp.Compare(a.Score, b.Score); c != 0 {
			return c
		}
		return strings.Compare(a.Member, b.Member)
	})
	return writeZEntries(ctx, entries, opts.withScores)
}

var (
	zUnion      = zCombination{combine: zUnite, aggregates: true}
	zInter      = zCombination{combine: zIntersect, aggregates: true}
	zDiff       = zCombination{combine: zSubtract}
	zUnionStore = zCombination{combine: zUnite, aggregates: true, event: "zunionstore"}
	zInterStore = zCombination{combine: zIntersect, aggregates: true, event: "zinterstore"}
	zDiffStore  = zCombination{combine: zSubtract, event: "zdiffstore"}
	zInterCard  = zCombination{combine: zIntersect, counts: true}
)

func cmdZUNION(ctx *Context) error { return zUnion.run(ctx) }

func cmdZINTER(ctx *Context) error { return zInter.run(ctx) }

func cmdZDIFF(ctx *Context) error { return zDiff.run(ctx) }

func cmdZUNIONSTORE(ctx *Context) error { return zUnionStore.run(ctx) }

func cmdZINTERSTORE(ctx *Context) error { return zInterStore.run(ctx) }

func cmdZDIFFSTORE(ctx *Context) error { return zDiffStore.run(ctx) }

func cmdZINTERCARD(ctx *Context) error { return zInterCard.run(ctx) }
