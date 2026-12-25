package command

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

var (
	errTSReadBlockMs    = errors.New("TSDB: BLOCK milliseconds must be a non-negative integer")
	errTSReadMinCount   = errors.New("TSDB: BLOCK min_count must be a positive integer")
	errTSReadMaxCount   = errors.New("TSDB: MAX_COUNT must be a positive integer")
	errTSReadMinOverMax = errors.New("TSDB: BLOCK min_count must be <= MAX_COUNT")
	errTSReadTimestamp  = errors.New("TSDB: invalid timestamp")
	errTSReadNoBlock    = errors.New("TSDB: blocking TS.READ (with BLOCK) is not allowed inside MULTI, EVAL, or a deny-blocking context")
)

// tsRead is a TS.READ command.
type tsRead struct {
	key  string
	from string // where to begin, as given: a time, -, + or $
	// atLeast is how many samples BLOCK waits for, 0 without it, and wait
	// how long, 0 for ever.
	atLeast int64
	wait    time.Duration
	atMost  int64
}

// parseTSRead reads the arguments. The options come in either order, each
// once and whole; what they hold is looked at after that.
func parseTSRead(ctx *Context) (tsRead, error) {
	if ctx.ArgCount() < 2 {
		return tsRead{}, arityError(ctx.Command)
	}
	c := tsRead{key: ctx.ArgString(0), from: ctx.ArgString(1), atMost: math.MaxInt64}
	block, most := 0, 0
	for i := 2; i < ctx.ArgCount(); {
		at, values := &most, 1
		if tsReadOption(ctx.ArgString(i)) == "BLOCK" {
			at, values = &block, 2
		} else if tsReadOption(ctx.ArgString(i)) == "" {
			return c, arityError(ctx.Command)
		}
		if *at != 0 || i+values >= ctx.ArgCount() {
			return c, arityError(ctx.Command)
		}
		for v := range values {
			if tsReadOption(ctx.ArgString(i+1+v)) != "" {
				return c, arityError(ctx.Command)
			}
		}
		*at = i + 1
		i += 1 + values
	}

	if block != 0 {
		ms, ok := parseRedisInt(ctx.Arg(block))
		least, whole := parseRedisInt(ctx.Arg(block + 1))
		if !ok || !whole || ms < 0 {
			return c, errTSReadBlockMs
		}
		if c.atLeast = least; least < 1 {
			return c, errTSReadMinCount
		}
		c.wait = -1
		if ms <= maxTSReadWait {
			c.wait = time.Duration(ms) * time.Millisecond
		}
	}
	if most != 0 {
		var ok bool
		if c.atMost, ok = parseRedisInt(ctx.Arg(most)); !ok || c.atMost < 1 {
			return c, errTSReadMaxCount
		}
		if c.atLeast > c.atMost {
			return c, errTSReadMinOverMax
		}
	}
	return c, nil
}

// maxTSReadWait is the longest BLOCK, in milliseconds, a duration holds.
const maxTSReadWait = math.MaxInt64 / int64(time.Millisecond)

func tsReadOption(arg string) string {
	for _, name := range []string{"BLOCK", "MAX_COUNT"} {
		if strings.EqualFold(arg, name) {
			return name
		}
	}
	return ""
}

// begin is the first time the command reads. What + and $ mean is settled by
// the newest sample there is when it starts.
func (c *tsRead) begin(ts *store.TimeSeriesValue) (int64, error) {
	switch c.from {
	case "-":
		return 0, nil
	case "+", "$":
		if ts == nil {
			return 0, nil
		}
		ts.RLock()
		defer ts.RUnlock()
		last, ok := ts.Last()
		if ok && c.from == "$" {
			if last.Timestamp == math.MaxInt64 {
				return -1, nil
			}
			return last.Timestamp + 1, nil
		}
		return last.Timestamp, nil
	}
	at, ok := parseRedisInt([]byte(c.from))
	if !ok || at < 0 {
		return 0, errTSReadTimestamp
	}
	return at, nil
}

// cmdTSREAD replies with the samples from a time on. With BLOCK it first
// waits until there are enough; when the time is up it replies with those
// there are. A series deleted meanwhile ends the wait.
func cmdTSREAD(ctx *Context) error {
	c, err := parseTSRead(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	if _, err = c.begin(nil); err != nil {
		return ctx.WriteError(err)
	}
	ts, err := getTimeSeries(ctx, c.key, store.ErrWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	from, err := c.begin(ts)
	if err != nil {
		return ctx.WriteError(err)
	}

	existed := ts != nil
	enough := func(string) bool {
		now, err := getTimeSeries(ctx, c.key, store.ErrWrongType)
		if now == nil {
			return err != nil || existed
		}
		existed = true
		return int64(len(c.samples(now, from))) >= c.atLeast
	}
	if c.atLeast > 0 && !enough(c.key) {
		if ctx.InExec || ctx.InScript {
			return ctx.WriteError(errTSReadNoBlock)
		}
		if c.wait < 0 {
			return ctx.WriteError(errTimeoutOutOfRange)
		}
		limit := c.wait
		if limit == 0 {
			limit = math.MaxInt64
		}
		// A wake-up without enough samples goes on with the time left.
		start := time.Now()
		for left := limit; left > 0; left = limit - time.Since(start) {
			if _, woken := ctx.waitForStreamKeys([]string{c.key}, left, enough); !woken || enough(c.key) {
				break
			}
		}
	}

	ts, err = getTimeSeries(ctx, c.key, store.ErrWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteValue(resp.ArrayValue([]*resp.Value{}))
	}
	return ctx.WriteValue(tsSamplesReply(ctx.Writer.IsRESP3(), c.samples(ts, from)))
}

// samples are those to reply with; from is -1 when no time is left to read.
func (c *tsRead) samples(ts *store.TimeSeriesValue, from int64) []store.TimeSeriesSample {
	if from < 0 {
		return nil
	}
	ts.RLock()
	defer ts.RUnlock()
	samples := ts.ValidSamples()
	samples = samples[sort.Search(len(samples), func(i int) bool { return samples[i].Timestamp >= from }):]
	return slices.Clone(samples[:min(int64(len(samples)), c.atMost)])
}
