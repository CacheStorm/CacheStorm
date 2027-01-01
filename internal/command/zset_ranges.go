package command

import (
	"errors"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The commands that take a stretch of a sorted set: ZRANGE and the older
// commands it replaces, ZRANGESTORE, ZREMRANGEBY* and ZRANK.

var (
	errZLimitRank     = errors.New("ERR syntax error, LIMIT is only supported in combination with either BYSCORE or BYLEX")
	errZWithScoresLex = errors.New("ERR syntax error, WITHSCORES not supported in combination with BYLEX")
)

// zOrder is what the two ends of a stretch are.
type zOrder int

const (
	zByRank zOrder = iota
	zByScore
	zByLex
)

// zStretch is the part of a sorted set that a command asks for. reverse
// counts ranks from the highest member and lists from there.
type zStretch struct {
	by      zOrder
	reverse bool

	start, stop int64 // zByRank
	scores      zScoreRange
	lex         zLexRange

	// The members left out and the most taken, for all but zByRank. A
	// negative count takes all, a negative offset none.
	offset, count int64
}

// newZStretch reads the ends of a stretch as they are written, the one to
// start listing from first.
func newZStretch(by zOrder, reverse bool, from, to string) (zStretch, error) {
	s := zStretch{by: by, reverse: reverse, count: -1}
	if by == zByRank {
		var ok bool
		if s.start, ok = parseRedisInt([]byte(from)); !ok {
			return s, ErrNotInteger
		}
		if s.stop, ok = parseRedisInt([]byte(to)); !ok {
			return s, ErrNotInteger
		}
		return s, nil
	}
	if reverse {
		from, to = to, from
	}
	var err error
	if by == zByScore {
		s.scores, err = parseZScoreRange(from, to)
	} else {
		s.lex, err = parseZLexRange(from, to)
	}
	return s, err
}

// of returns the members of the stretch in z, which the caller has locked.
func (s *zStretch) of(z *store.SortedSetValue) []store.SortedEntry {
	if s.by == zByLex {
		card := int64(z.Card())
		if s.offset < 0 || s.offset >= card || s.count == 0 {
			return nil
		}
		count := s.count
		if count > card {
			count = -1
		}
		return z.LexRange(s.lex.min.store(), s.lex.max.store(), s.reverse, int(s.offset), int(max(count, -1)))
	}
	first, last := s.ranks(z)
	if first > last {
		return nil
	}
	return z.RangeByRank(first, last, s.reverse)
}

// ranks is where in z, which the caller has locked, a stretch by rank or score
// begins and ends, with reverse counted from the highest member. It has no
// members when it begins after it ends.
func (s *zStretch) ranks(z *store.SortedSetValue) (first, last int) {
	card := int64(z.Card())
	if s.by == zByRank {
		start, stop := s.start, s.stop
		if start < 0 {
			start = max(start+card, 0)
		}
		if stop < 0 {
			stop += card
		}
		stop = min(stop, card-1)
		if start > stop {
			return 0, -1
		}
		return int(start), int(stop)
	}
	if s.offset < 0 || s.offset >= card || s.count == 0 {
		return 0, -1
	}
	first, last = z.ScoreRanks(s.scores.min, s.scores.minex, s.scores.max, s.scores.maxex)
	if s.reverse {
		first, last = int(card)-1-last, int(card)-1-first
	}
	first += int(s.offset)
	if s.count > 0 && s.count <= int64(last-first) {
		last = first + int(s.count) - 1
	}
	return first, last
}

// zRangeForm is one of the commands that list a stretch. The older ones have
// their order in their name; free ones take it as options.
type zRangeForm struct {
	free    bool
	store   bool
	by      zOrder
	reverse bool
}

// read reads the arguments from the first end on.
func (f zRangeForm) read(args [][]byte) (s zStretch, withScores bool, err error) {
	by, reverse := f.by, f.reverse
	named := !f.free
	offset, count := int64(0), int64(-1)
	for i := 2; i < len(args); i++ {
		switch opt := strings.ToUpper(string(args[i])); {
		case opt == "WITHSCORES" && !f.store:
			withScores = true
		case opt == "LIMIT" && i+2 < len(args):
			var ok, ok2 bool
			offset, ok = parseRedisInt(args[i+1])
			count, ok2 = parseRedisInt(args[i+2])
			if !ok || !ok2 {
				return s, false, ErrNotInteger
			}
			i += 2
		case opt == "REV" && f.free && !reverse:
			reverse = true
		case opt == "BYSCORE" && !named:
			by, named = zByScore, true
		case opt == "BYLEX" && !named:
			by, named = zByLex, true
		default:
			return s, false, ErrSyntaxError
		}
	}
	if count != -1 && by == zByRank {
		return s, false, errZLimitRank
	}
	if withScores && by == zByLex {
		return s, false, errZWithScoresLex
	}
	s, err = newZStretch(by, reverse, string(args[0]), string(args[1]))
	s.offset, s.count = offset, count
	return s, withScores, err
}

// run lists the stretch of the sorted set at the first argument, or puts it
// at the first one from the set at the second.
func (f zRangeForm) run(ctx *Context) error {
	args, dst := ctx.Args, ""
	if f.store && len(args) > 0 {
		dst, args = string(args[0]), args[1:]
	}
	if len(args) < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	stretch, withScores, err := f.read(args[1:])
	if err != nil {
		return ctx.WriteError(err)
	}
	z, err := getSortedSet(ctx, string(args[0]))
	if err != nil {
		return ctx.WriteError(err)
	}
	if z != nil && !f.store && stretch.by != zByLex {
		// Written as the set is walked, under its lock.
		z.RLock()
		defer z.RUnlock()
		first, last := stretch.ranks(z)
		out := newZEntryWriter(ctx.Writer, max(last-first+1, 0), withScores)
		z.EachByRank(first, last, stretch.reverse, out.write)
		return out.items.Flush()
	}
	var entries []store.SortedEntry
	result := &store.SortedSetValue{}
	if z != nil {
		z.RLock()
		entries = stretch.of(z)
		if f.store {
			result = z.Subset(entries)
		}
		z.RUnlock()
	}
	if !f.store {
		return writeZEntries(ctx, entries, withScores)
	}
	if err := storeSortedSet(ctx, dst, result, "zrangestore"); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteInteger(int64(len(entries)))
}

func cmdZRANGE(ctx *Context) error { return zRangeForm{free: true}.run(ctx) }

func cmdZRANGESTORE(ctx *Context) error { return zRangeForm{free: true, store: true}.run(ctx) }

func cmdZREVRANGE(ctx *Context) error { return zRangeForm{reverse: true}.run(ctx) }

func cmdZRANGEBYSCORE(ctx *Context) error { return zRangeForm{by: zByScore}.run(ctx) }

func cmdZREVRANGEBYSCORE(ctx *Context) error {
	return zRangeForm{by: zByScore, reverse: true}.run(ctx)
}

func cmdZRANGEBYLEX(ctx *Context) error { return zRangeForm{by: zByLex}.run(ctx) }

func cmdZREVRANGEBYLEX(ctx *Context) error {
	return zRangeForm{by: zByLex, reverse: true}.run(ctx)
}

// removeStretch is ZREMRANGEBYRANK, ZREMRANGEBYSCORE and ZREMRANGEBYLEX.
func removeStretch(ctx *Context, by zOrder, event string) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	stretch, err := newZStretch(by, false, ctx.ArgString(1), ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}
	return zremRange(ctx, ctx.ArgString(0), event, func(z *store.SortedSetValue) []store.SortedEntry {
		if by == zByLex {
			return z.LexRange(stretch.lex.min.store(), stretch.lex.max.store(), false, 0, -1)
		}
		return stretch.of(z)
	})
}

func cmdZREMRANGEBYRANK(ctx *Context) error { return removeStretch(ctx, zByRank, "zremrangebyrank") }

func cmdZREMRANGEBYSCORE(ctx *Context) error { return removeStretch(ctx, zByScore, "zremrangebyscore") }

func cmdZREMRANGEBYLEX(ctx *Context) error { return removeStretch(ctx, zByLex, "zremrangebylex") }

// replyRank is ZRANK and ZREVRANK key member [WITHSCORE].
func replyRank(ctx *Context, reverse bool) error {
	n := ctx.ArgCount()
	if n < 2 || n > 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	withScore := n == 3
	if withScore && !strings.EqualFold(ctx.ArgString(2), "WITHSCORE") {
		return ctx.WriteError(ErrSyntaxError)
	}
	z, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	rank, score := -1, 0.0
	if z != nil {
		z.RLock()
		if rank = z.Rank(ctx.ArgString(1), reverse); rank >= 0 && withScore {
			score, _ = z.GetScore(ctx.ArgString(1))
		}
		z.RUnlock()
	}
	switch {
	case rank < 0 && withScore:
		return ctx.WriteNullArray()
	case rank < 0:
		return ctx.WriteNull()
	case withScore:
		return ctx.WriteArray([]*resp.Value{resp.IntegerValue(int64(rank)), zScoreValue(score)})
	}
	return ctx.WriteInteger(int64(rank))
}

func cmdZRANK(ctx *Context) error { return replyRank(ctx, false) }

func cmdZREVRANK(ctx *Context) error { return replyRank(ctx, true) }
