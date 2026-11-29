package command

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Redis 8.12's ZMOVE, BZMOVE and ZMOVEMEMBER move members, with their
// scores, from one sorted set to another, as t_zset.c's zmoveBegin,
// zmoveAdd and zmoveEnd do.

var (
	errZMoveCount       = errors.New("ERR count should be greater than 0")
	errZMoveNumMembers  = errors.New("ERR Number of members must be a positive integer")
	errZMoveMembersArgs = errors.New("ERR The `num-members` parameter must match the number of arguments")
	errZMoveNoMembers   = errors.New("ERR Mandatory argument MEMBERS is missing")
	errZMoveNXXX        = errors.New("ERR XX and NX options at the same time are not compatible")
)

func registerZMoveCommands(router *Router) {
	router.Register(&CommandDef{Name: "ZMOVE", Handler: cmdZMOVE})
	router.Register(&CommandDef{Name: "BZMOVE", Handler: cmdBZMOVE})
	router.Register(&CommandDef{Name: "ZMOVEMEMBER", Handler: cmdZMOVEMEMBER})
}

// zmoveCond is ZMOVEMEMBER's NX or XX on the destination.
type zmoveCond uint8

const (
	zmoveAny zmoveCond = iota
	zmoveNX            // only members the destination lacks
	zmoveXX            // only members the destination has
)

// zmoveTarget looks the source and destination up. ok is false when
// nothing can move: a missing or empty source, or a sorted set moved into
// itself; err is a WRONGTYPE of either key.
func zmoveTarget(ctx *Context, src, dst string) (ok bool, err error) {
	sz, err := getSortedSet(ctx, src)
	if err != nil || sz == nil {
		return false, err
	}
	dz, err := getSortedSet(ctx, dst)
	if err != nil {
		return false, err
	}
	if src == dst || dz == sz {
		return false, nil
	}
	sz.RLock()
	n := sz.Card()
	sz.RUnlock()
	return n > 0, nil
}

// zmoveApply puts entries into dst (created when missing, unless cond is
// XX) and takes the ones it accepted out of src, announcing srcEvent on the
// source and zadd on the destination as Redis does. It returns the moved
// entries, in the order given.
func zmoveApply(ctx *Context, src, dst string, entries []store.SortedEntry, cond zmoveCond, srcEvent string) []store.SortedEntry {
	var dz *store.SortedSetValue
	var err error
	if cond == zmoveXX {
		dz, err = lockSortedSet(ctx, dst)
	} else {
		dz, err = lockOrCreateSortedSet(ctx, dst)
	}
	if err != nil || dz == nil {
		return nil
	}
	moved := make([]store.SortedEntry, 0, len(entries))
	changed := false
	for _, e := range entries {
		old, had := dz.GetScore(e.Member)
		if (cond == zmoveNX && had) || (cond == zmoveXX && !had) {
			continue
		}
		if !had || old != e.Score {
			dz.Add(e.Member, e.Score)
			changed = true
		}
		moved = append(moved, e)
	}
	dz.Unlock()
	if len(moved) == 0 {
		// Only NX or XX leave every member out, and then the destination
		// existed: nothing changed.
		return nil
	}

	sz, err := lockSortedSet(ctx, src)
	if err == nil && sz != nil {
		for _, e := range moved {
			sz.Remove(e.Member)
		}
		empty := sz.Card() == 0
		sz.Unlock()
		ctx.notify(store.NotifyZSet, srcEvent, src)
		if empty {
			deleteIfEmpty(ctx, src, sz)
		}
	}
	if changed {
		ctx.notify(store.NotifyZSet, "zadd", dst)
		ctx.Store.KeyNotifier().NotifyKey(dst)
	}
	return moved
}

// zmoveRange moves up to count members from the low (or, max, the high) end
// of src, or with byScore the lowest ones scored within the range.
func zmoveRange(ctx *Context, src, dst string, max bool, rng *zmoveScoreRange, count int64) ([]store.SortedEntry, error) {
	ok, err := zmoveTarget(ctx, src, dst)
	if err != nil || !ok {
		return nil, err
	}
	sz, err := getSortedSet(ctx, src)
	if err != nil || sz == nil {
		return nil, err
	}
	sz.RLock()
	var entries []store.SortedEntry
	event := "zpopmin"
	switch {
	case rng != nil:
		event = "zrem"
		first, last := sz.ScoreRanks(rng.min, rng.minEx, rng.max, rng.maxEx)
		if first <= last {
			n := int64(last - first + 1)
			if count < n {
				last = first + int(count) - 1
			}
			entries = sz.RangeByRank(first, last, false)
		}
	default:
		if max {
			event = "zpopmax"
		}
		n := min(count, int64(sz.Card()))
		entries = sz.RangeByRank(0, int(n)-1, max)
	}
	sz.RUnlock()
	if len(entries) == 0 {
		return nil, nil
	}
	return zmoveApply(ctx, src, dst, entries, zmoveAny, event), nil
}

type zmoveScoreRange struct {
	min, max     float64
	minEx, maxEx bool
}

// zmoveCountArg reads the "[COUNT count]" tail of ZMOVE and BZMOVE at at.
func zmoveCountArg(ctx *Context, at int, count *int64) error {
	n := ctx.ArgCount()
	if at == n {
		return nil
	}
	if at+2 != n || !strings.EqualFold(ctx.ArgString(at), "COUNT") {
		return ErrSyntaxError
	}
	v, err := strconv.ParseInt(ctx.ArgString(at+1), 10, 64)
	if err != nil || v < 1 || strconv.FormatInt(v, 10) != ctx.ArgString(at+1) {
		return errZMoveCount
	}
	*count = v
	return nil
}

// zmoveWhere reads MIN or MAX.
func zmoveWhere(arg string) (bool, error) {
	switch {
	case strings.EqualFold(arg, "MIN"):
		return false, nil
	case strings.EqualFold(arg, "MAX"):
		return true, nil
	}
	return false, ErrSyntaxError
}

func writeZMoved(ctx *Context, moved []store.SortedEntry) error {
	if len(moved) == 0 {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteValue(resp.ArrayValue(zPairsReply(moved)))
}

// cmdZMOVE is ZMOVE source destination MIN|MAX|BYSCORE min max [COUNT count].
func cmdZMOVE(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	src, dst := ctx.ArgString(0), ctx.ArgString(1)
	var rng *zmoveScoreRange
	max := false
	var count int64 = 1
	if strings.EqualFold(ctx.ArgString(2), "BYSCORE") {
		if ctx.ArgCount() < 5 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		lo, loEx, hi, hiEx, err := parseScoreRange(ctx.ArgString(3), ctx.ArgString(4))
		if err != nil {
			return ctx.WriteError(errZScoreRange)
		}
		rng = &zmoveScoreRange{min: lo, minEx: loEx, max: hi, maxEx: hiEx}
		count = math.MaxInt64
	} else {
		var err error
		if max, err = zmoveWhere(ctx.ArgString(2)); err != nil {
			return ctx.WriteError(err)
		}
	}
	at := 3
	if rng != nil {
		at = 5
	}
	if err := zmoveCountArg(ctx, at, &count); err != nil {
		return ctx.WriteError(err)
	}
	moved, err := zmoveRange(ctx, src, dst, max, rng, count)
	if err != nil {
		return ctx.WriteError(err)
	}
	return writeZMoved(ctx, moved)
}

// cmdBZMOVE is BZMOVE source destination MIN|MAX timeout [COUNT count]: ZMOVE
// that waits for the source to have members. It is recorded as the ZMOVE it
// made.
func cmdBZMOVE(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	src, dst := ctx.ArgString(0), ctx.ArgString(1)
	max, err := zmoveWhere(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(3))
	if err != nil {
		return ctx.WriteError(err)
	}
	var count int64 = 1
	if err := zmoveCountArg(ctx, 4, &count); err != nil {
		return ctx.WriteError(err)
	}
	propagate := func() {
		args := [][]byte{[]byte(src), []byte(dst), []byte(ctx.ArgString(2))}
		if ctx.ArgCount() == 6 {
			args = append(args, []byte(ctx.ArgString(4)), []byte(ctx.ArgString(5)))
		}
		ctx.PropagateAs(ExecutedCommand{Name: "ZMOVE", Args: args, DB: ctx.DB})
	}
	sz, err := getSortedSet(ctx, src)
	if err != nil {
		return ctx.WriteError(err)
	}
	if sz != nil {
		sz.RLock()
		n := sz.Card()
		sz.RUnlock()
		if n > 0 {
			moved, err := zmoveRange(ctx, src, dst, max, nil, count)
			if err != nil {
				return ctx.WriteError(err)
			}
			if len(moved) > 0 {
				propagate()
			}
			return writeZMoved(ctx, moved)
		}
	}
	// Nothing ever moves from a key to itself, so never wait for it.
	if ctx.InExec || src == dst {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	var reply *resp.Value
	var replyErr error
	done := blockOnKeys(ctx, []string{src}, timeout, ctx.waitForZSetKeys, func(string) bool {
		moved, err := zmoveRange(ctx, src, dst, max, nil, count)
		if err != nil {
			if errors.Is(err, store.ErrWrongType) && zsetHolds(ctx, src) {
				// The destination's type: the wait ends with the error.
				replyErr = err
				return true
			}
			return false
		}
		if len(moved) == 0 {
			return false
		}
		propagate()
		reply = resp.ArrayValue(zPairsReply(moved))
		return true
	})
	switch {
	case replyErr != nil:
		ctx.PropagateAs()
		return ctx.WriteError(replyErr)
	case !done:
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteValue(reply)
}

// zsetHolds reports whether key holds a sorted set.
func zsetHolds(ctx *Context, key string) bool {
	z, err := getSortedSet(ctx, key)
	return err == nil && z != nil
}

// cmdZMOVEMEMBER is ZMOVEMEMBER source destination [NX|XX] MEMBERS
// num-members member [member ...]: the members given, in that order, each
// once; a member the condition keeps out stays in the source.
func cmdZMOVEMEMBER(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	nx, xx := false, false
	first, num := 0, 0
	for j := 2; j < n; j++ {
		opt := ctx.ArgString(j)
		switch {
		case strings.EqualFold(opt, "NX") && !nx:
			nx = true
		case strings.EqualFold(opt, "XX") && !xx:
			xx = true
		case strings.EqualFold(opt, "MEMBERS") && first == 0 && j+1 < n:
			v, err := strconv.ParseInt(ctx.ArgString(j+1), 10, 64)
			if err != nil || v < 1 || strconv.FormatInt(v, 10) != ctx.ArgString(j+1) {
				return ctx.WriteError(errZMoveNumMembers)
			}
			first = j + 2
			if v > int64(n-first) {
				return ctx.WriteError(errZMoveMembersArgs)
			}
			num = int(v)
			j += num + 1
		default:
			return ctx.WriteError(ErrSyntaxError)
		}
	}
	if first == 0 {
		return ctx.WriteError(errZMoveNoMembers)
	}
	if nx && xx {
		return ctx.WriteError(errZMoveNXXX)
	}
	src, dst := ctx.ArgString(0), ctx.ArgString(1)
	ok, err := zmoveTarget(ctx, src, dst)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !ok {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	sz, err := getSortedSet(ctx, src)
	if err != nil || sz == nil {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	sz.RLock()
	seen := make(map[string]bool, num)
	entries := make([]store.SortedEntry, 0, num)
	for j := first; j < first+num; j++ {
		m := ctx.ArgString(j)
		if seen[m] {
			continue
		}
		if score, ok := sz.GetScore(m); ok {
			seen[m] = true
			entries = append(entries, store.SortedEntry{Member: m, Score: score})
		}
	}
	sz.RUnlock()
	cond := zmoveAny
	switch {
	case nx:
		cond = zmoveNX
	case xx:
		cond = zmoveXX
	}
	if len(entries) == 0 {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return writeZMoved(ctx, zmoveApply(ctx, src, dst, entries, cond, "zrem"))
}
