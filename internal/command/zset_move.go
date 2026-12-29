package command

import (
	"errors"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// ZMOVE, BZMOVE and ZMOVEMEMBER take members out of one sorted set and put
// them, with their scores, into another. Each says which members it wants
// and zmove does the rest with both sets locked, so that nobody sees a
// member in neither or in both.

var (
	errMoveCount      = errors.New("ERR count should be greater than 0")
	errMoveNotCount   = errors.New("ERR Number of members must be a positive integer")
	errMoveMismatch   = errors.New("ERR The `num-members` parameter must match the number of arguments")
	errMoveConditions = errors.New("ERR XX and NX options at the same time are not compatible")
)

func registerZMoveCommands(router *Router) {
	router.Register(&CommandDef{Name: "ZMOVE", Handler: cmdZMOVE})
	router.Register(&CommandDef{Name: "BZMOVE", Handler: cmdBZMOVE})
	router.Register(&CommandDef{Name: "ZMOVEMEMBER", Handler: cmdZMOVEMEMBER})
}

// zsetPick chooses the members to move out of src into dst, which is nil
// when there is no such key. Both are locked.
type zsetPick func(src, dst *store.SortedSetValue) []store.SortedEntry

// pickEnd takes up to n members from the low end, or the high one.
func pickEnd(high bool, n int64) zsetPick {
	return func(src, _ *store.SortedSetValue) []store.SortedEntry {
		return src.RangeByRank(0, int(min(n, int64(src.Card())))-1, high)
	}
}

// pickScores takes up to n members from the lowest score of r on.
func pickScores(r zScoreRange, n int64) zsetPick {
	return func(src, _ *store.SortedSetValue) []store.SortedEntry {
		first, last := src.ScoreRanks(r.min, r.minex, r.max, r.maxex)
		if int64(last-first) >= n {
			last = first + int(n) - 1
		}
		return src.RangeByRank(first, last, false)
	}
}

// pickNamed takes the members of names, each once and in their order, that
// dst has (condXX) or has not (condNX) yet.
func pickNamed(names []string, cond expiryCond) zsetPick {
	return func(src, dst *store.SortedSetValue) []store.SortedEntry {
		var out []store.SortedEntry
		taken := make(map[string]bool, len(names))
		for _, name := range names {
			score, ok := src.GetScore(name)
			if !ok || taken[name] {
				continue
			}
			if cond != condNone {
				there := false
				if dst != nil {
					_, there = dst.GetScore(name)
				}
				if there == (cond == condNX) {
					continue
				}
			}
			taken[name] = true
			out = append(out, store.SortedEntry{Member: name, Score: score})
		}
		return out
	}
}

// zmove moves the members pick chooses from src to dst and returns them. A
// missing source moves nothing whatever dst holds, and so does a sorted set
// moved into itself. event is what the source announces.
func zmove(ctx *Context, src, dst, event string, pick zsetPick) ([]store.SortedEntry, error) {
	for {
		from, err := getSortedSet(ctx, src)
		if from == nil || err != nil {
			return nil, err
		}
		to, err := peekSortedSet(ctx, dst)
		if err != nil {
			return nil, err
		}
		if src == dst {
			return nil, nil
		}
		if to == nil {
			// The destination is created only for members that will come.
			from.RLock()
			none := len(pick(from, nil)) == 0
			from.RUnlock()
			if none {
				return nil, nil
			}
			value, _, err := ctx.Store.GetOrCreate(dst, func() store.Value { return newSortedSet() })
			if err != nil {
				return nil, err
			}
			var ok bool
			if to, ok = value.(*store.SortedSetValue); !ok {
				return nil, store.ErrWrongType
			}
		}

		first, second := from, to
		if dst < src {
			first, second = to, from
		}
		first.Lock()
		second.Lock()
		unlock := func() { second.Unlock(); first.Unlock() }
		if from.IsDead() || to.IsDead() {
			unlock()
			continue
		}
		moved := pick(from, to)
		for _, e := range moved {
			from.Remove(e.Member)
			to.Put(e.Member, e.Score)
		}
		unlock()

		if len(moved) == 0 {
			deleteIfEmpty(ctx, dst, to)
			return nil, nil
		}
		ctx.notify(store.NotifyZSet, event, src)
		deleteIfEmpty(ctx, src, from)
		ctx.notify(store.NotifyZSet, "zadd", dst)
		ctx.Store.TouchKey(src)
		ctx.Store.TouchKey(dst)
		ctx.Store.KeyNotifier().NotifyKey(dst)
		return moved, nil
	}
}

func peekSortedSet(ctx *Context, key string) (*store.SortedSetValue, error) {
	entry, ok := ctx.Store.Peek(key)
	if !ok {
		return nil, nil
	}
	set, ok := entry.Value().(*store.SortedSetValue)
	if !ok {
		return nil, store.ErrWrongType
	}
	return set, nil
}

// replyMovedEntries answers with the members and their scores, or null when nothing
// moved, which then is not recorded either.
func replyMovedEntries(ctx *Context, moved []store.SortedEntry) error {
	if len(moved) == 0 {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	pairs := make([]*resp.Value, len(moved))
	for i, e := range moved {
		pairs[i] = resp.ArrayValue([]*resp.Value{resp.BulkString(e.Member), zScoreValue(e.Score)})
	}
	return ctx.WriteArray(pairs)
}

// readEnd reads MIN or MAX: the end to take from and its event.
func readEnd(arg string) (high bool, event string, err error) {
	switch strings.ToUpper(arg) {
	case "MIN":
		return false, "zpopmin", nil
	case "MAX":
		return true, "zpopmax", nil
	}
	return false, "", ErrSyntaxError
}

// readMoveCount reads what may end ZMOVE and BZMOVE, COUNT n; without it n is
// def.
func readMoveCount(args [][]byte, def int64) (int64, error) {
	if len(args) == 0 {
		return def, nil
	}
	if len(args) != 2 || !strings.EqualFold(string(args[0]), "COUNT") {
		return 0, ErrSyntaxError
	}
	n, ok := parseRedisInt(args[1])
	if !ok || n < 1 {
		return 0, errMoveCount
	}
	return n, nil
}

// cmdZMOVE is ZMOVE source destination MIN|MAX [COUNT count], which moves one
// member by default, and ZMOVE source destination BYSCORE min max [COUNT
// count], which moves all in the range.
func cmdZMOVE(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	var pick zsetPick
	event := "zrem"
	if strings.EqualFold(ctx.ArgString(2), "BYSCORE") {
		if ctx.ArgCount() < 5 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		r, err := parseZScoreRange(ctx.ArgString(3), ctx.ArgString(4))
		if err != nil {
			return ctx.WriteError(err)
		}
		n, err := readMoveCount(ctx.Args[5:], 1<<62)
		if err != nil {
			return ctx.WriteError(err)
		}
		pick = pickScores(r, n)
	} else {
		var high bool
		var err error
		if high, event, err = readEnd(ctx.ArgString(2)); err != nil {
			return ctx.WriteError(err)
		}
		n, err := readMoveCount(ctx.Args[3:], 1)
		if err != nil {
			return ctx.WriteError(err)
		}
		pick = pickEnd(high, n)
	}
	moved, err := zmove(ctx, ctx.ArgString(0), ctx.ArgString(1), event, pick)
	if err != nil {
		return ctx.WriteError(err)
	}
	return replyMovedEntries(ctx, moved)
}

// cmdBZMOVE is BZMOVE source destination MIN|MAX timeout [COUNT count]: ZMOVE
// that waits for the source to have members. It is recorded as the ZMOVE it
// made.
func cmdBZMOVE(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	src, dst := ctx.ArgString(0), ctx.ArgString(1)
	high, event, err := readEnd(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(3))
	if err != nil {
		return ctx.WriteError(err)
	}
	n, err := readMoveCount(ctx.Args[4:], 1)
	if err != nil {
		return ctx.WriteError(err)
	}

	var moved []store.SortedEntry
	// move reports whether the wait is over: members moved, the destination
	// cannot take them, or it is the source itself.
	move := func(string) bool {
		moved, err = zmove(ctx, src, dst, event, pickEnd(high, n))
		if err != nil || len(moved) > 0 {
			return true
		}
		return src == dst && ctx.Store.Exists(src)
	}
	if !move(src) {
		blockOnKeys(ctx, []string{src}, timeout, ctx.waitForZSetKeys, func(key string) bool {
			// A source that became another type is waited out.
			if _, wrong := peekSortedSet(ctx, src); wrong != nil {
				return false
			}
			return move(key)
		})
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	if len(moved) > 0 {
		ctx.PropagateAs(ExecutedCommand{Name: "ZMOVE", DB: ctx.DB,
			Args: cmdArgs(src, dst, strings.ToUpper(ctx.ArgString(2)), "COUNT", strconv.Itoa(len(moved)))})
	}
	return replyMovedEntries(ctx, moved)
}

// cmdZMOVEMEMBER is ZMOVEMEMBER source destination [NX | XX] MEMBERS
// num-members member ... [NX | XX]: it moves the members named, only those
// the destination has not (NX) or has (XX). The others stay.
func cmdZMOVEMEMBER(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	cond, names, err := readMoveMembers(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	moved, err := zmove(ctx, ctx.ArgString(0), ctx.ArgString(1), "zrem", pickNamed(names, cond))
	if err != nil {
		return ctx.WriteError(err)
	}
	return replyMovedEntries(ctx, moved)
}

func readMoveMembers(ctx *Context) (cond expiryCond, names []string, err error) {
	clash := false
	for args := ctx.Args[2:]; len(args) > 0; {
		word := strings.ToUpper(string(args[0]))
		switch {
		case word == "NX" || word == "XX":
			c := expireConds[word]
			if cond == c {
				return cond, nil, ErrSyntaxError
			}
			clash = clash || cond != condNone
			cond, args = c, args[1:]
		case word == "MEMBERS" && names == nil:
			if len(args) < 2 {
				return cond, nil, arityError(ctx.Command)
			}
			n, ok := parseRedisInt(args[1])
			if !ok || n < 1 {
				return cond, nil, errMoveNotCount
			}
			if n > int64(len(args)-2) {
				return cond, nil, errMoveMismatch
			}
			names, args = namesOf(args[2:2+n]), args[2+n:]
		default:
			return cond, nil, ErrSyntaxError
		}
	}
	if names == nil {
		return cond, nil, ErrSyntaxError
	}
	if clash {
		return cond, nil, errMoveConditions
	}
	return cond, names, nil
}
