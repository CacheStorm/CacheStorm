package command

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// RedisTimeSeries 8.10's TS.READ errors.
var (
	errTSReadBlockMs    = errors.New("TSDB: BLOCK milliseconds must be a non-negative integer")
	errTSReadMinCount   = errors.New("TSDB: BLOCK min_count must be a positive integer")
	errTSReadMaxCount   = errors.New("TSDB: MAX_COUNT must be a positive integer")
	errTSReadMinOverMax = errors.New("TSDB: BLOCK min_count must be <= MAX_COUNT")
	errTSReadTimestamp  = errors.New("TSDB: invalid timestamp")
	errTSReadNoBlock    = errors.New("TSDB: blocking TS.READ (with BLOCK) is not allowed inside MULTI, EVAL, or a deny-blocking context")
)

// tsReadArgs are TS.READ's arguments once parsed and the cursor resolved.
type tsReadArgs struct {
	key      string
	cursor   uint64 // samples at or after it qualify
	minCount int64  // with BLOCK, wait for this many
	maxCount int64  // reply cap, -1 for none
	block    bool
	timeout  int64 // BLOCK milliseconds, 0 for no limit
}

// tsReadOptionAfter returns the index after the first argument from 2 on
// equal (any case) to name, or -1.
func tsReadOptionAfter(ctx *Context, name string) int {
	for i := 2; i < ctx.ArgCount(); i++ {
		if strings.EqualFold(ctx.ArgString(i), name) {
			return i + 1
		}
	}
	return -1
}

func parseTSReadArgs(ctx *Context) (tsReadArgs, error) {
	a := tsReadArgs{key: ctx.ArgString(0), minCount: 1, maxCount: -1}
	blockAt, maxAt := tsReadOptionAfter(ctx, "BLOCK"), tsReadOptionAfter(ctx, "MAX_COUNT")
	want := 2
	if blockAt > 0 {
		want += 3
	}
	if maxAt > 0 {
		want += 2
	}
	if ctx.ArgCount() != want {
		return a, arityError(ctx.Command)
	}
	if blockAt > 0 {
		a.block = true
		if blockAt+1 >= ctx.ArgCount() {
			return a, errTSReadBlockMs
		}
		ms, err1 := strictInt64(ctx.ArgString(blockAt))
		min, err2 := strictInt64(ctx.ArgString(blockAt + 1))
		if err1 != nil || err2 != nil || ms < 0 {
			return a, errTSReadBlockMs
		}
		if min <= 0 {
			return a, errTSReadMinCount
		}
		a.timeout, a.minCount = ms, min
	}
	if maxAt > 0 {
		if maxAt >= ctx.ArgCount() {
			return a, errTSReadMaxCount
		}
		n, err := strictInt64(ctx.ArgString(maxAt))
		if err != nil || n <= 0 {
			return a, errTSReadMaxCount
		}
		a.maxCount = n
	}
	if a.maxCount >= 0 && a.minCount > a.maxCount {
		return a, errTSReadMinOverMax
	}
	switch at := ctx.ArgString(1); at {
	case "-":
	case "+", "$":
		// The newest sample now, inclusive for +, after it for $, resolved
		// once so the cursor stays put while the client waits.
		ts, err := getTimeSeries(ctx, a.key, store.ErrWrongType)
		if err != nil {
			return a, err
		}
		if ts != nil {
			ts.RLock()
			last, ok := ts.Last()
			ts.RUnlock()
			if ok {
				a.cursor = uint64(last.Timestamp)
				if at == "$" && a.cursor < math.MaxUint64 {
					a.cursor++
				}
			}
		}
	default:
		n, err := strictInt64(at)
		if err != nil || n < 0 {
			return a, errTSReadTimestamp
		}
		a.cursor = uint64(n)
	}
	return a, nil
}

// strictInt64 reads an integer as Redis' string2ll does: no sign but '-',
// no leading zeros or spaces.
func strictInt64(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return 0, strconv.ErrSyntax
	}
	return n, nil
}

// tsReadReply is RedisTimeSeries' TSDB_read_try_reply: the samples at or
// after the cursor (at most maxCount), or nil when strict and fewer than
// minCount qualify (the caller keeps waiting).
func tsReadReply(ctx *Context, a tsReadArgs, strict bool) (*resp.Value, error) {
	ts, err := getTimeSeries(ctx, a.key, store.ErrWrongType)
	if err != nil {
		return nil, err
	}
	empty := resp.ArrayValue([]*resp.Value{})
	if ts == nil {
		if strict {
			return nil, nil
		}
		return empty, nil
	}
	ts.RLock()
	var samples []store.TimeSeriesSample
	// As RedisTimeSeries, nothing qualifies when the series' last timestamp
	// is before the cursor, even if a sample written to a compaction's
	// destination lies later.
	last, _ := ts.Last()
	if a.cursor <= math.MaxInt64 && last.Timestamp >= int64(a.cursor) {
		samples = ts.Range(int64(a.cursor), math.MaxInt64)
	}
	ts.RUnlock()
	if a.maxCount >= 0 && int64(len(samples)) > a.maxCount {
		samples = samples[:a.maxCount]
	}
	if strict && int64(len(samples)) < a.minCount {
		return nil, nil
	}
	return tsSamplesReply(ctx.Writer.IsRESP3(), samples), nil
}

// cmdTSREAD is RedisTimeSeries 8.10's TS.READ key timestamp [BLOCK
// milliseconds min_count] [MAX_COUNT max_count]: the samples from timestamp
// on (- for all, + from the newest, $ after it), waiting with BLOCK until
// min_count of them exist. Appending a sample wakes the waiters; a deleted
// series ends the wait with what is left (nothing).
func cmdTSREAD(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	a, err := parseTSReadArgs(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	reply, err := tsReadReply(ctx, a, a.block)
	if err != nil {
		return ctx.WriteError(err)
	}
	if reply != nil {
		return ctx.WriteValue(reply)
	}
	if ctx.InExec || ctx.InScript {
		return ctx.WriteError(errTSReadNoBlock)
	}
	_, existed := ctx.Store.Get(a.key)
	ready := func(string) bool {
		r, err := tsReadReply(ctx, a, true)
		return err != nil || r != nil
	}
	// A deletion sends no wakeup, so the wait looks again now and then.
	const recheck = 100 * time.Millisecond
	deadline := time.Now().Add(time.Duration(a.timeout) * time.Millisecond)
	for {
		wait := recheck
		if a.timeout > 0 {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				reply, err := tsReadReply(ctx, a, false)
				if err != nil {
					return ctx.WriteError(err)
				}
				return ctx.WriteValue(reply)
			}
			wait = min(wait, remaining)
		}
		ctx.waitForStreamKeys([]string{a.key}, wait, ready)
		if streamClientGone(ctx) {
			return ctx.WriteNullArray()
		}
		_, exists := ctx.Store.Get(a.key)
		gone := existed && !exists
		existed = exists
		reply, err := tsReadReply(ctx, a, !gone)
		if err != nil {
			return ctx.WriteError(err)
		}
		if reply != nil {
			return ctx.WriteValue(reply)
		}
	}
}
