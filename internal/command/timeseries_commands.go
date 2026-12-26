package command

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The time series commands follow RedisTimeSeries, the module built into
// Redis 8: replies and error texts were checked against Redis 8.2. A series
// is a key of type TSDB-TYPE; sample values reply as simple strings in
// RedisTimeSeries' number format.

//nolint:staticcheck // RedisTimeSeries' reply texts
var (
	errTSKeyExists        = errors.New("ERR TSDB: key already exists")
	errTSKeyMissing       = errors.New("ERR TSDB: the key does not exist")
	errTSGetLatest        = errors.New("ERR TSDB: wrong 3rd argument")
	errTSNotTSDB          = errors.New("ERR TSDB: the key is not a TSDB key")
	errTSWrongType        = errors.New("ERR WRONGTYPE Operation against a key holding the wrong kind of value")
	errTSMatcher          = errors.New("ERR TSDB: please provide at least one matcher")
	errTSNotAllowed       = errors.New("NOPERM TSDB: current user doesn't have read permission to one or more keys that match the specified filter") //nolint:staticcheck // RedisTimeSeries' reply text
	errTSFilter           = errors.New("ERR TSDB: failed parsing labels")
	errTSRetention        = errors.New("ERR TSDB: Couldn't parse RETENTION")
	errTSRetentionValue   = errors.New("TSDB: Couldn't parse RETENTION")
	errTSChunkParse       = errors.New("ERR TSDB: Couldn't parse CHUNK_SIZE")
	errTSChunkSize        = errors.New("ERR TSDB: CHUNK_SIZE value must be a multiple of 8 in the range [48 .. 1048576]")
	errTSEncoding         = errors.New("ERR TSDB: unknown ENCODING parameter")
	errTSPolicy           = errors.New("ERR TSDB: Unknown DUPLICATE_POLICY")
	errTSIgnore           = errors.New("ERR TSDB: Couldn't parse IGNORE")
	errTSTimestamp        = errors.New("ERR TSDB: invalid timestamp")
	errTSNegativeTS       = errors.New("ERR TSDB: invalid timestamp, must be a nonnegative integer")
	errTSValue            = errors.New("ERR TSDB: invalid value")
	errTSIncrNaN          = errors.New("ERR TSDB: cannot increment/decrement NaN value")
	errTSIncrValue        = errors.New("ERR TSDB: invalid increase/decrease value")
	errTSIncrOlder        = errors.New("TSDB: timestamp must be equal to or higher than the maximum existing timestamp")
	errTSFrom             = errors.New("ERR TSDB: wrong fromTimestamp")
	errTSTo               = errors.New("ERR TSDB: wrong toTimestamp")
	errTSCount            = errors.New("ERR TSDB: Invalid COUNT value")
	errTSFilterByTS       = errors.New("ERR TSDB: FILTER_BY_TS one or more arguments are missing")
	errTSFilterMin        = errors.New("ERR TSDB: Couldn't parse MIN")
	errTSFilterMax        = errors.New("ERR TSDB: Couldn't parse MAX")
	errTSAggregation      = errors.New("ERR TSDB: Unknown aggregation type")
	errTSAggEmpty         = errors.New("ERR TSDB: Empty aggregation type in list")
	errTSAggTooMany       = errors.New("ERR TSDB: Too many aggregation types")
	errTSGroupByMulti     = errors.New("ERR TSDB: GROUPBY is not allowed when multiple aggregators are specified")
	errTSRuleOneAgg       = errors.New("ERR TSDB: CREATERULE requires exactly one aggregation type")
	errTSNumKeys          = errors.New("ERR TSDB: numkeys must be a positive integer")
	errTSParseAggregation = errors.New("ERR TSDB: Couldn't parse AGGREGATION")
	errTSNAggCount        = errors.New("ERR TSDB: the number of AGGREGATION arguments must be equal to numkeys")
	errTSBucket           = errors.New("ERR TSDB: bucketDuration must be greater than zero")
	errTSBucketTimestamp  = errors.New("ERR TSDB: unknown BUCKETTIMESTAMP parameter")
	errTSAlignStart       = errors.New("ERR TSDB: start alignment can only be used with explicit start timestamp")
	errTSAlignEnd         = errors.New("ERR TSDB: end alignment can only be used with explicit end timestamp")
	errTSAlign            = errors.New("ERR TSDB: unknown ALIGN parameter")
	errTSSameKey          = errors.New("ERR TSDB: the source key and destination key should be different")
	errTSDestHasSource    = errors.New("ERR TSDB: the destination key already has a src rule")
	errTSRuleMissing      = errors.New("ERR TSDB: compaction rule does not exist")
	errTSGroupByReducer   = errors.New("ERR TSDB: Invalid reducer type")
	errTSSelectedWithBoth = errors.New("ERR TSDB: cannot accept WITHLABELS and SELECT_LABELS together")
	errTSSrcHasSource     = errors.New("ERR TSDB: the source key already has a source rule")
	errTSDestHasDest      = errors.New("ERR TSDB: the destination key already has a dst rule")
	errTSMissingFilter    = errors.New("ERR TSDB: missing FILTER argument")
	errTSFilterNoLabels   = errors.New("ERR TSDB: missing labels for filter argument")
	errTSDelRetention     = errors.New("ERR TSDB: When a series has compactions, deleting samples or compaction buckets beyond the series retention period is not possible")
	errTSGroupByOrder     = errors.New("ERR TSDB: GROUPBY should always come after filter")
)

func RegisterTSCommands(router *Router) {
	for name, handler := range map[string]func(*Context) error{
		"TS.CREATE": cmdTSCREATE, "TS.ALTER": cmdTSALTER, "TS.ADD": cmdTSADD, "TS.MADD": cmdTSMADD,
		"TS.INCRBY": cmdTSINCRBY, "TS.DECRBY": cmdTSDECRBY, "TS.DEL": cmdTSDEL,
		"TS.GET": cmdTSGET, "TS.MGET": cmdTSMGET, "TS.RANGE": cmdTSRANGE, "TS.REVRANGE": cmdTSREVRANGE,
		"TS.MRANGE": cmdTSMRANGE, "TS.MREVRANGE": cmdTSMREVRANGE, "TS.INFO": cmdTSINFO,
		"TS.QUERYINDEX": cmdTSQUERYINDEX, "TS.QUERYLABELS": cmdTSQUERYLABELS,
		"TS.READ":   cmdTSREAD,
		"TS.NRANGE": cmdTSNRANGE, "TS.NREVRANGE": cmdTSNREVRANGE, "TS.CREATERULE": cmdTSCREATERULE, "TS.DELETERULE": cmdTSDELETERULE,
	} {
		router.Register(&CommandDef{Name: name, Handler: handler})
	}
}

// getTimeSeries returns the series at key, nil when the key is absent; a
// key of another type is wrongType.
func getTimeSeries(ctx *Context, key string, wrongType error) (*store.TimeSeriesValue, error) {
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return nil, nil
	}
	ts, ok := entry.Value.(*store.TimeSeriesValue)
	if !ok {
		return nil, wrongType
	}
	return ts, nil
}

// valueWritten accounts for a value changed in place: the key's memory and
// its watchers.
func valueWritten(ctx *Context, key string) {
	ctx.Store.Reaccount(key)
	ctx.Store.TouchKeys([]string{key})
}

// tsOptions are the series settings TS.CREATE, TS.ADD, TS.INCRBY and
// TS.ALTER take.
type tsOptions struct {
	retention              *int64
	chunkSize              *int64
	uncompressed           *bool
	policy                 string
	onDuplicate            string
	ignoreTime             *int64
	ignoreValue            float64
	labelKeys, labelValues []string
	labels                 bool
}

// parseTSOptions reads the settings from args[from:]; unknown words are
// skipped, as RedisTimeSeries does.
func parseTSOptions(ctx *Context, from int) (*tsOptions, error) {
	o := &tsOptions{}
	n := ctx.ArgCount()
	for i := from; i < n; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "RETENTION":
			if i+1 >= n {
				return nil, errTSRetention
			}
			i++
			v, err := strconv.ParseInt(ctx.ArgString(i), 10, 64)
			if err != nil || v < 0 {
				return nil, errTSRetentionValue
			}
			// A retention beyond what a duration holds (292 years) keeps
			// every sample anyway.
			v = min(v, maxExpireAtMillis)
			o.retention = &v
		case "CHUNK_SIZE":
			if i+1 >= n {
				return nil, errTSChunkParse
			}
			i++
			v, err := strconv.ParseInt(ctx.ArgString(i), 10, 64)
			if err != nil {
				return nil, errTSChunkParse
			}
			if v < 48 || v > 1048576 || v%8 != 0 {
				return nil, errTSChunkSize
			}
			o.chunkSize = &v
		case "ENCODING":
			if i+1 >= n {
				return nil, errTSEncoding
			}
			i++
			var u bool
			switch strings.ToUpper(ctx.ArgString(i)) {
			case "COMPRESSED":
			case "UNCOMPRESSED":
				u = true
			default:
				return nil, errTSEncoding
			}
			o.uncompressed = &u
		case "UNCOMPRESSED":
			u := true
			o.uncompressed = &u
		case "DUPLICATE_POLICY", "ON_DUPLICATE":
			word := strings.ToUpper(ctx.ArgString(i))
			if i+1 >= n {
				return nil, errTSPolicy
			}
			i++
			p, ok := store.ParseTSDuplicatePolicy(ctx.ArgString(i))
			if !ok {
				return nil, errTSPolicy
			}
			if word == "ON_DUPLICATE" {
				o.onDuplicate = p
			} else {
				o.policy = p
			}
		case "IGNORE":
			if i+2 >= n {
				return nil, errTSIgnore
			}
			t, err1 := strconv.ParseInt(ctx.ArgString(i+1), 10, 64)
			v, err2 := strconv.ParseFloat(ctx.ArgString(i+2), 64)
			if err1 != nil || err2 != nil || t < 0 || v < 0 {
				return nil, errTSIgnore
			}
			o.ignoreTime, o.ignoreValue = &t, v
			i += 2
		case "LABELS":
			o.labels = true
			for i+2 < n {
				o.labelKeys = append(o.labelKeys, ctx.ArgString(i+1))
				o.labelValues = append(o.labelValues, ctx.ArgString(i+2))
				i += 2
			}
			i = n
		}
	}
	return o, nil
}

func (o *tsOptions) apply(ts *store.TimeSeriesValue, creating bool) {
	if o.retention != nil {
		ts.SetRetention(time.Duration(*o.retention) * time.Millisecond)
	}
	if o.chunkSize != nil {
		ts.ChunkSize = *o.chunkSize
	}
	if o.uncompressed != nil {
		ts.Uncompressed = *o.uncompressed
	}
	if o.policy != "" {
		ts.DuplicatePolicy = o.policy
	}
	if o.ignoreTime != nil {
		ts.IgnoreMaxTimeDiff, ts.IgnoreMaxValDiff = *o.ignoreTime, o.ignoreValue
	}
	if o.labels || creating {
		ts.SetLabels(o.labelKeys, o.labelValues)
	}
}

// createSeries stores a new series at key with o's settings.
func createSeries(ctx *Context, key string, o *tsOptions) (*store.TimeSeriesValue, error) {
	ts := store.NewTimeSeriesValue(0)
	tsCreateDefaults(ts)
	o.apply(ts, true)
	if err := ctx.Store.Set(key, ts, store.SetOptions{}); err != nil {
		return nil, err
	}
	return ts, nil
}

func cmdTSCREATE(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	o, err := parseTSOptions(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	key := ctx.ArgString(0)
	if ctx.Store.Exists(key) {
		return ctx.WriteError(errTSKeyExists)
	}
	if _, err := createSeries(ctx, key, o); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyModule, "ts.create", key)
	return ctx.WriteOK()
}

func cmdTSALTER(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	o, err := parseTSOptions(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	key := ctx.ArgString(0)
	ts, err := getTimeSeries(ctx, key, errTSNotTSDB)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	ts.Lock()
	o.apply(ts, false)
	ts.Unlock()
	valueWritten(ctx, key)
	ctx.notify(store.NotifyModule, "ts.alter", key)
	return ctx.WriteOK()
}

// parseTSTimestamp reads a sample timestamp; * is the current time.
func parseTSTimestamp(s string) (int64, error) {
	if s == "*" {
		return time.Now().UnixMilli(), nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, errTSTimestamp
	}
	if v < 0 {
		return 0, errTSNegativeTS
	}
	return v, nil
}

// propagateSamples records the command with the times its samples got, so that
// a replica and a replay of the AOF give them the same ones and not the time
// they run it at. at has them by the argument they are for.
func propagateSamples(ctx *Context, at map[int]int64) {
	args := slices.Clone(ctx.Args)
	for i, ts := range at {
		args[i] = strconv.AppendInt(nil, ts, 10)
	}
	ctx.PropagateAs(ExecutedCommand{Name: ctx.Command, Args: args, DB: ctx.DB})
}

// sampleTimeNow is the time for a sample at the current time, now. Versions up
// to 0.5.1 recorded such a sample without its time: read back from their AOF
// or master, where many come in one millisecond, it goes after the last one.
func sampleTimeNow(ctx *Context, ts *store.TimeSeriesValue, now int64) int64 {
	if !ctx.Replaying && !ctx.LegacyReplay && !ctx.FromMaster {
		return now
	}
	ts.RLock()
	defer ts.RUnlock()
	if last, ok := ts.Last(); ok {
		return max(now, last.Timestamp+1)
	}
	return now
}

// parseTSValue reads a sample value: a finite number, or "nan", "+nan" or
// "-nan" in any case (as RedisTimeSeries 8.10 does), which is a NaN
// sample.
func parseTSValue(s string) (float64, bool) {
	if len(s) == 3 && strings.EqualFold(s, "nan") || len(s) == 4 && (s[0] == '+' || s[0] == '-') && strings.EqualFold(s[1:], "nan") {
		return math.NaN(), true
	}
	return parseTSNumber(s)
}

// parseTSNumber reads a finite number.
func parseTSNumber(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// tsDropDeadRefs forgets what a series no longer has to do with: a source
// without a rule to it, and rules to a key that is gone or is not a series
// they fill. Deleting a key does not do that; the commands that use these
// links do, first.
func tsDropDeadRefs(ctx *Context, key string, ts *store.TimeSeriesValue) {
	ts.RLock()
	source := ts.SourceKey
	dests := make([]string, len(ts.Rules))
	for i := range ts.Rules {
		dests[i] = ts.Rules[i].Dest
	}
	ts.RUnlock()

	orphan := source != ""
	if orphan {
		if src, err := getTimeSeries(ctx, source, errTSWrongType); err == nil && src != nil {
			src.RLock()
			orphan = !slices.ContainsFunc(src.Rules, func(r store.TSRule) bool { return r.Dest == key })
			src.RUnlock()
		}
	}
	dead := map[string]bool{}
	for _, name := range dests {
		dest, err := getTimeSeries(ctx, name, errTSWrongType)
		if err != nil || dest == nil {
			dead[name] = true
			continue
		}
		dest.RLock()
		if dest.SourceKey != key {
			dead[name] = true
		}
		dest.RUnlock()
	}
	if !orphan && len(dead) == 0 {
		return
	}

	ts.Lock()
	defer ts.Unlock()
	if orphan && ts.SourceKey == source {
		ts.SourceKey = ""
	}
	ts.Rules = slices.DeleteFunc(ts.Rules, func(r store.TSRule) bool { return dead[r.Dest] })
}

// addSample adds a sample to the series at key and feeds its compaction
// rules; policy overrides the series' duplicate policy when set.
func addSample(ctx *Context, key string, ts *store.TimeSeriesValue, at int64, value float64, policy string) (int64, error) {
	ts.RLock()
	hasRules := len(ts.Rules) > 0
	ts.RUnlock()
	if hasRules {
		tsDropDeadRefs(ctx, key, ts)
	}
	ts.Lock()
	last, had := ts.Last()
	ignored := ts.Ignores(at, value, policy)
	reply, err := ts.Upsert(at, value, policy)
	var closed []tsClosedBucket
	var recomputed []tsRuleChange
	switch {
	case err != nil || ignored:
	case had && at <= last.Timestamp:
		recomputed = recomputeRules(ts, at, at, last.Timestamp)
	default:
		closed = feedRules(ts, at, value)
	}
	ts.Unlock()
	if err != nil {
		return 0, err
	}
	valueWritten(ctx, key)
	// Wake the TS.READ waiters on the series, as RedisTimeSeries signals
	// the key at every sample it takes.
	ctx.Store.KeyNotifier().NotifyKey(key)
	for _, c := range closed {
		dest, derr := getTimeSeries(ctx, c.dest, errTSNotTSDB)
		if derr != nil || dest == nil {
			continue
		}
		addSample(ctx, c.dest, dest, c.start, c.value, "LAST") //nolint:errcheck // a compaction is best effort, as in RedisTimeSeries
		ctx.notify(store.NotifyModule, "ts.add:dest", c.dest)
	}
	applyRuleChanges(ctx, recomputed, 0)
	return reply, nil
}

type tsClosedBucket struct {
	dest  string
	start int64
	value float64
}

// upsertCompacted overwrites a recomputed bucket in a rule's destination,
// without feeding the destination's own rules, as in Redis.
func upsertCompacted(ctx *Context, c tsClosedBucket) {
	dest, err := getTimeSeries(ctx, c.dest, errTSNotTSDB)
	if err != nil || dest == nil {
		return
	}
	dest.Lock()
	dest.UpsertSample(c.start, c.value)
	dest.Unlock()
	valueWritten(ctx, c.dest)
	ctx.Store.KeyNotifier().NotifyKey(c.dest)
}

// tsRuleChange is what a change of a series' samples does to the
// destination of one of its rules.
type tsRuleChange struct {
	dest    string
	drops   [][2]int64
	buckets []tsClosedBucket
}

// recomputeRules brings the rules of a series up to date after samples from
// from to to were added, changed or deleted. The newest sample was at last,
// so the buckets before that one's are closed: those at the ends of the range
// are computed again, or dropped when nothing is left in them, as are all in
// between. The open bucket is the one of the newest sample there is now.
func recomputeRules(ts *store.TimeSeriesValue, from, to, last int64) []tsRuleChange {
	samples := ts.ValidSamples()
	changes := make([]tsRuleChange, 0, len(ts.Rules))
	for i := range ts.Rules {
		r := &ts.Rules[i]
		c := tsRuleChange{dest: r.Dest}
		open := r.BucketOf(last)
		if r.Started && r.BucketOf(to) >= open {
			if len(samples) == 0 {
				r.Started, r.Open = false, store.TSTally{}
			} else if ts.Reopen(r, samples[len(samples)-1].Timestamp); r.Start < open {
				c.drops = append(c.drops, [2]int64{r.Start, open - 1})
				open = r.Start
			}
		}
		recompute := func(at int64) {
			if start := r.BucketOf(at); start >= open {
				return
			} else if v, ok := ts.ClosedValue(r, at); ok {
				c.buckets = append(c.buckets, tsClosedBucket{r.Dest, start, v})
			} else {
				c.drops = append(c.drops, [2]int64{start, start})
			}
		}
		first, end := r.BucketOf(from), min(r.BucketOf(to), open)
		recompute(from)
		if end > first {
			if second := store.TSBucketStart(from, r.Bucket, r.Align) + r.Bucket; second < end {
				c.drops = append(c.drops, [2]int64{second, end - 1})
			}
			recompute(to)
		}
		changes = append(changes, c)
	}
	return changes
}

// applyRuleChanges writes the changes to the rules' destinations. Dropped
// buckets are deleted from a destination's own compactions, too.
func applyRuleChanges(ctx *Context, changes []tsRuleChange, depth int) {
	for _, c := range changes {
		if depth < 8 && len(c.drops) > 0 {
			if dest, err := getTimeSeries(ctx, c.dest, errTSNotTSDB); err == nil && dest != nil {
				for _, d := range c.drops {
					deleteSamples(ctx, c.dest, dest, d[0], d[1], depth+1)
				}
			}
		}
		for _, b := range c.buckets {
			upsertCompacted(ctx, b)
		}
	}
}

// deleteSamples deletes the samples from from to to of a series, and brings
// its compactions up to date.
func deleteSamples(ctx *Context, key string, ts *store.TimeSeriesValue, from, to int64, depth int) int {
	ts.RLock()
	hasRules := len(ts.Rules) > 0
	ts.RUnlock()
	if hasRules {
		tsDropDeadRefs(ctx, key, ts)
	}
	ts.Lock()
	last, had := ts.Last()
	deleted := ts.DeleteRange(from, to)
	var changes []tsRuleChange
	if had && from <= to {
		changes = recomputeRules(ts, from, to, last.Timestamp)
	}
	ts.Unlock()
	if deleted > 0 {
		valueWritten(ctx, key)
	}
	applyRuleChanges(ctx, changes, depth)
	return deleted
}

// feedRules adds a sample to each compaction rule's open bucket; a sample
// in a later bucket closes the open one, whose aggregate goes to the rule's
// destination.
func feedRules(ts *store.TimeSeriesValue, at int64, value float64) []tsClosedBucket {
	var closed []tsClosedBucket
	for i := range ts.Rules {
		r := &ts.Rules[i]
		if start, v, ok := r.Feed(at, value); ok {
			closed = append(closed, tsClosedBucket{r.Dest, start, v})
		}
	}
	return closed
}

func cmdTSADD(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	// RedisTimeSeries announces ts.add whatever became of the sample, after
	// the events of the compactions it closed.
	defer ctx.notify(store.NotifyModule, "ts.add", key)
	at, err := parseTSTimestamp(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(err)
	}
	value, ok := parseTSValue(ctx.ArgString(2))
	if !ok {
		return ctx.WriteError(errTSValue)
	}
	o, err := parseTSOptions(ctx, 3)
	if err != nil {
		return ctx.WriteError(err)
	}
	ts, err := getTimeSeries(ctx, key, errTSNotTSDB)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		if ts, err = createSeries(ctx, key, o); err != nil {
			return ctx.WriteError(err)
		}
		applyCompactionPolicy(ctx, key, ts)
	}
	now := ctx.ArgString(1) == "*"
	if now {
		at = sampleTimeNow(ctx, ts, at)
	}
	reply, err := addSample(ctx, key, ts, at, value, o.onDuplicate)
	if err != nil {
		return ctx.WriteError(err)
	}
	if now {
		propagateSamples(ctx, map[int]int64{1: at})
	}
	return ctx.WriteInteger(reply)
}

func cmdTSMADD(ctx *Context) error {
	if ctx.ArgCount() < 3 || ctx.ArgCount()%3 != 0 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	replies := make([]*resp.Value, 0, ctx.ArgCount()/3)
	now := map[int]int64{}
	for i := 0; i < ctx.ArgCount(); i += 3 {
		key := ctx.ArgString(i)
		at, err := parseTSTimestamp(ctx.ArgString(i + 1))
		if err != nil {
			replies = append(replies, resp.ErrorValue(err.Error()))
			continue
		}
		value, ok := parseTSValue(ctx.ArgString(i + 2))
		if !ok {
			replies = append(replies, resp.ErrorValue(errTSValue.Error()))
			continue
		}
		ts, err := getTimeSeries(ctx, key, errTSNotTSDB)
		if err == nil && ts == nil {
			err = errTSNotTSDB
		}
		if err == nil {
			if ctx.ArgString(i+1) == "*" {
				at = sampleTimeNow(ctx, ts, at)
				now[i+1] = at
			}
			var reply int64
			if reply, err = addSample(ctx, key, ts, at, value, ""); err == nil {
				replies = append(replies, resp.IntegerValue(reply))
				continue
			}
		}
		replies = append(replies, resp.ErrorValue(err.Error()))
	}
	if len(now) > 0 {
		propagateSamples(ctx, now)
	}
	// One ts.add per sample, whether it went in or not, as RedisTimeSeries.
	for i := 0; i < ctx.ArgCount(); i += 3 {
		ctx.notify(store.NotifyModule, "ts.add", ctx.ArgString(i))
	}
	return ctx.WriteArray(replies)
}

func tsIncrBy(ctx *Context, sign float64) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	delta, ok := parseTSNumber(ctx.ArgString(1))
	if !ok {
		return ctx.WriteError(errTSIncrValue)
	}
	at, atArg := time.Now().UnixMilli(), 0
	for i := 2; i+1 < ctx.ArgCount(); i++ {
		if strings.EqualFold(ctx.ArgString(i), "TIMESTAMP") {
			atArg = i + 1
			var err error
			if at, err = parseTSTimestamp(ctx.ArgString(i + 1)); err != nil {
				return ctx.WriteError(err)
			}
			break
		}
	}
	o, err := parseTSOptions(ctx, 2)
	if err != nil {
		return ctx.WriteError(err)
	}
	ts, err := getTimeSeries(ctx, key, errTSNotTSDB)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		if ts, err = createSeries(ctx, key, o); err != nil {
			return ctx.WriteError(err)
		}
		applyCompactionPolicy(ctx, key, ts)
	}
	now := atArg == 0 || ctx.ArgString(atArg) == "*"
	if now {
		at = sampleTimeNow(ctx, ts, at)
	}
	ts.RLock()
	last, hasLast := ts.Last()
	ts.RUnlock()
	value := sign * delta
	if hasLast {
		if at < last.Timestamp {
			return ctx.WriteError(errTSIncrOlder)
		}
		if math.IsNaN(last.Value) {
			return ctx.WriteError(errTSIncrNaN)
		}
		value += last.Value
	}
	reply, err := addSample(ctx, key, ts, at, value, "LAST")
	if err != nil {
		return ctx.WriteError(err)
	}
	switch {
	case atArg == 0:
		args := slices.Insert(slices.Clone(ctx.Args), 2, []byte("TIMESTAMP"), strconv.AppendInt(nil, at, 10))
		ctx.PropagateAs(ExecutedCommand{Name: ctx.Command, Args: args, DB: ctx.DB})
	case now:
		propagateSamples(ctx, map[int]int64{atArg: at})
	}
	// In the generic class, as RedisTimeSeries sends it.
	event := "ts.incrby"
	if sign < 0 {
		event = "ts.decrby"
	}
	ctx.notify(store.NotifyGeneric, event, key)
	return ctx.WriteInteger(reply)
}

func cmdTSINCRBY(ctx *Context) error { return tsIncrBy(ctx, 1) }
func cmdTSDECRBY(ctx *Context) error { return tsIncrBy(ctx, -1) }

// parseTSBound reads a range end: - and + are the extremes.
func parseTSBound(s string, err error) (int64, error) {
	switch s {
	case "-":
		return 0, nil
	case "+":
		return math.MaxInt64, nil
	}
	v, perr := strconv.ParseInt(s, 10, 64)
	if perr != nil || v < 0 {
		return 0, err
	}
	return v, nil
}

func cmdTSDEL(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	from, err := parseTSBound(ctx.ArgString(1), errTSFrom)
	if err != nil {
		return ctx.WriteError(err)
	}
	to, err := parseTSBound(ctx.ArgString(2), errTSTo)
	if err != nil {
		return ctx.WriteError(err)
	}
	key := ctx.ArgString(0)
	ts, err := getTimeSeries(ctx, key, errTSWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	ts.RLock()
	ok := tsDeletePossible(ts, from)
	ts.RUnlock()
	if !ok {
		return ctx.WriteError(errTSDelRetention)
	}
	n := deleteSamples(ctx, key, ts, from, to, 0)
	ctx.notify(store.NotifyModule, "ts.del", key)
	return ctx.WriteInteger(int64(n))
}

// tsDeletePossible reports whether TS.DEL may delete samples from from on. A
// compacted series refuses it if a bucket it would have to compute again
// starts before the retention period.
func tsDeletePossible(ts *store.TimeSeriesValue, from int64) bool {
	last, _ := ts.Last()
	floor := last.Timestamp - ts.Retention.Milliseconds()
	if ts.Retention == 0 || floor <= 0 {
		return true
	}
	for i := range ts.Rules {
		if from < floor || ts.Rules[i].BucketOf(from) < floor {
			return false
		}
	}
	return true
}

// tsDouble is a sample value as RedisTimeSeries replies with it: a simple
// string for RESP2 and a double for RESP3.
func tsDouble(resp3 bool, f float64) *resp.Value {
	if resp3 {
		return resp.DoubleValue(fpconvDtoa(f))
	}
	return resp.SimpleString(store.FormatTSValue(f))
}

func tsSampleReply(resp3 bool, s store.TimeSeriesSample) *resp.Value {
	return resp.ArrayValue([]*resp.Value{resp.IntegerValue(s.Timestamp), tsDouble(resp3, s.Value)})
}

func tsSamplesReply(resp3 bool, samples []store.TimeSeriesSample) *resp.Value {
	out := make([]*resp.Value, len(samples))
	for i, s := range samples {
		out[i] = tsSampleReply(resp3, s)
	}
	return resp.ArrayValue(out)
}

func tsLastReply(resp3 bool, ts *store.TimeSeriesValue) *resp.Value {
	ts.RLock()
	defer ts.RUnlock()
	if last, ok := ts.Last(); ok {
		return tsSampleReply(resp3, last)
	}
	return resp.ArrayValue([]*resp.Value{})
}

// tsPairs is a list of label pairs: a map for RESP3 and an array of
// two-element arrays for RESP2.
func tsPairs(resp3 bool, pairs [][2]*resp.Value) *resp.Value {
	if resp3 {
		flat := make([]*resp.Value, 0, 2*len(pairs))
		for _, p := range pairs {
			flat = append(flat, p[0], p[1])
		}
		return resp.PairsValue(flat)
	}
	out := make([]*resp.Value, len(pairs))
	for i, p := range pairs {
		out[i] = resp.ArrayValue(p[:])
	}
	return resp.ArrayValue(out)
}

// tsMultiReply is the reply of TS.MGET and TS.MRANGE: a map from key to its
// entry for RESP3 and an array of [key, entry...] for RESP2.
func tsMultiReply(ctx *Context, keys []string, entries [][]*resp.Value) error {
	if ctx.Writer.IsRESP3() {
		flat := make([]*resp.Value, 0, 2*len(keys))
		for i, k := range keys {
			flat = append(flat, resp.BulkString(k), resp.ArrayValue(entries[i]))
		}
		return ctx.WriteValue(resp.PairsValue(flat))
	}
	out := make([]*resp.Value, len(keys))
	for i, k := range keys {
		out[i] = resp.ArrayValue(append([]*resp.Value{resp.BulkString(k)}, entries[i]...))
	}
	return ctx.WriteArray(out)
}

func cmdTSGET(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	latest := false
	if ctx.ArgCount() == 2 {
		if !strings.EqualFold(ctx.ArgString(1), "LATEST") {
			return ctx.WriteError(errTSGetLatest)
		}
		latest = true
	}
	ts, err := getTimeSeries(ctx, ctx.ArgString(0), errTSWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	return ctx.WriteValue(tsGetReply(ctx, ctx.ArgString(0), ts, latest))
}

// tsGetReply is TS.GET's reply: the newest sample, or with latest the
// compaction's open bucket when it has one.
func tsGetReply(ctx *Context, key string, ts *store.TimeSeriesValue, latest bool) *resp.Value {
	if latest {
		if open, ok := latestSample(ctx, key, ts); ok {
			return tsSampleReply(ctx.Writer.IsRESP3(), open)
		}
	}
	return tsLastReply(ctx.Writer.IsRESP3(), ts)
}

// latestSample is what LATEST adds for a series a rule fills: the rule's open
// bucket, its aggregate as it stands. There is none if the source is empty.
func latestSample(ctx *Context, key string, ts *store.TimeSeriesValue) (store.TimeSeriesSample, bool) {
	ts.RLock()
	source := ts.SourceKey
	ts.RUnlock()
	if source == "" {
		return store.TimeSeriesSample{}, false
	}
	src, err := getTimeSeries(ctx, source, errTSWrongType)
	if err != nil || src == nil {
		return store.TimeSeriesSample{}, false
	}
	src.RLock()
	defer src.RUnlock()
	if len(src.Samples) == 0 {
		return store.TimeSeriesSample{}, false
	}
	for i := range src.Rules {
		r := &src.Rules[i]
		if r.Dest != key {
			continue
		}
		if !r.Started {
			return store.TimeSeriesSample{}, false
		}
		return store.TimeSeriesSample{Timestamp: r.Start, Value: r.Open.Result(r.Aggregation)}, true
	}
	return store.TimeSeriesSample{}, false
}

// tsMostAggs is how many aggregations a query may list.
const tsMostAggs = 16

// parseTSAggSpec reads an aggregation, or several separated by commas.
func parseTSAggSpec(spec string) ([]string, error) {
	var aggs []string
	for name := range strings.SplitSeq(spec, ",") {
		if name == "" {
			return nil, errTSAggEmpty
		}
		if len(aggs) == tsMostAggs {
			return nil, errTSAggTooMany
		}
		agg, ok := store.ParseTSAggregation(name)
		if !ok {
			return nil, errTSAggregation
		}
		aggs = append(aggs, agg)
	}
	return aggs, nil
}

// tsRow is one bucket of a query with several aggregators.
type tsRow struct {
	Timestamp int64
	Values    []float64
}

func tsRowsReply(resp3 bool, rows []tsRow) *resp.Value {
	out := make([]*resp.Value, len(rows))
	for i, r := range rows {
		row := make([]*resp.Value, 0, 1+len(r.Values))
		row = append(row, resp.IntegerValue(r.Timestamp))
		for _, v := range r.Values {
			row = append(row, tsDouble(resp3, v))
		}
		out[i] = resp.ArrayValue(row)
	}
	return resp.ArrayValue(out)
}

// tsRangeQuery is a TS.RANGE or TS.MRANGE query.
type tsRangeQuery struct {
	from, to  int64
	filterTS  []int64
	filterMin *float64
	filterMax float64
	count     int
	agg       string
	// aggs lists every aggregator of a comma-separated AGGREGATION
	// (RedisTimeSeries 8.10); agg is the first.
	aggs           []string
	bucket         int64
	align          int64
	bucketTS       string
	empty          bool
	withLabels     bool
	selectedLabels []string
	filters        []tsFilter
	groupBy        string
	reducer        string
	// latest adds the compaction's open bucket (LATEST); latestOf is
	// the series' key, to find the rule that fills it.
	latest bool
}

// parseTSRange reads a range query whose bounds are args[at] and
// args[at+1]; multi allows the TS.MRANGE options.
func parseTSRange(ctx *Context, at int, multi bool) (*tsRangeQuery, error) {
	q := &tsRangeQuery{to: math.MaxInt64, bucketTS: "start"}
	var err error
	fromText, toText := ctx.ArgString(at), ctx.ArgString(at+1)
	if q.from, err = parseTSBound(fromText, errTSFrom); err != nil {
		return nil, err
	}
	if q.to, err = parseTSBound(toText, errTSTo); err != nil {
		return nil, err
	}
	n := ctx.ArgCount()
	if multi {
		if n, err = parseTSMultiTail(ctx, at+2, q); err != nil {
			return nil, err
		}
	}
	alignText := ""
	for i := at + 2; i < n; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "FILTER_BY_TS":
			for i+1 < n {
				v, err := strconv.ParseInt(ctx.ArgString(i+1), 10, 64)
				if err != nil {
					break
				}
				q.filterTS = append(q.filterTS, v)
				i++
			}
			if len(q.filterTS) == 0 {
				return nil, errTSFilterByTS
			}
		case "FILTER_BY_VALUE":
			if i+2 >= n {
				return nil, errTSFilterMin
			}
			lo, err := strconv.ParseFloat(ctx.ArgString(i+1), 64)
			if err != nil {
				return nil, errTSFilterMin
			}
			hi, err := strconv.ParseFloat(ctx.ArgString(i+2), 64)
			if err != nil {
				return nil, errTSFilterMax
			}
			q.filterMin, q.filterMax = &lo, hi
			i += 2
		case "COUNT":
			if i+1 >= n {
				return nil, errTSCount
			}
			c, err := strconv.Atoi(ctx.ArgString(i + 1))
			if err != nil || c <= 0 {
				return nil, errTSCount
			}
			q.count = c
			i++
		case "ALIGN":
			if i+1 >= n {
				return nil, errTSAlign
			}
			alignText = ctx.ArgString(i + 1)
			i++
		case "AGGREGATION":
			// RedisTimeSeries reads the type and an integer duration
			// first, then checks the type, then the duration.
			if i+2 >= n {
				return nil, errTSParseAggregation
			}
			b, err := strconv.ParseInt(ctx.ArgString(i+2), 10, 64)
			if err != nil {
				return nil, errTSParseAggregation
			}
			aggs, err := parseTSAggSpec(ctx.ArgString(i + 1))
			if err != nil {
				return nil, err
			}
			if b <= 0 {
				return nil, errTSBucket
			}
			q.agg, q.aggs, q.bucket = aggs[0], aggs, b
			i += 2
		case "BUCKETTIMESTAMP":
			if i+1 >= n {
				return nil, errTSBucketTimestamp
			}
			switch strings.ToLower(ctx.ArgString(i + 1)) {
			case "-", "start":
				q.bucketTS = "start"
			case "+", "end":
				q.bucketTS = "end"
			case "~", "mid":
				q.bucketTS = "mid"
			default:
				return nil, errTSBucketTimestamp
			}
			i++
		case "EMPTY":
			q.empty = true
		case "LATEST":
			q.latest = true
		case "WITHLABELS":
			q.withLabels = multi
		case "SELECTED_LABELS":
			for i+1 < n && !tsMultiKeyword(ctx.ArgString(i+1)) {
				if multi {
					q.selectedLabels = append(q.selectedLabels, ctx.ArgString(i+1))
				}
				i++
			}
		case "FILTER":
			for i+1 < n && !tsMultiKeyword(ctx.ArgString(i+1)) {
				f, ok := parseTSFilter(ctx.ArgString(i + 1))
				if !ok {
					return nil, errTSFilter
				}
				if multi {
					q.filters = append(q.filters, f)
				}
				i++
			}
		case "GROUPBY":
			if !multi || i+3 >= n || !strings.EqualFold(ctx.ArgString(i+2), "REDUCE") {
				return nil, errTSGroupByReducer
			}
			q.groupBy = ctx.ArgString(i + 1)
			q.reducer = strings.ToLower(ctx.ArgString(i + 3))
			if _, ok := store.ParseTSAggregation(q.reducer); !ok || q.reducer == "first" || q.reducer == "last" || q.reducer == "twa" {
				return nil, errTSGroupByReducer
			}
			i += 3
		}
	}
	if q.withLabels && len(q.selectedLabels) > 0 {
		return nil, errTSSelectedWithBoth
	}
	if q.groupBy != "" && len(q.aggs) > 1 {
		return nil, errTSGroupByMulti
	}
	if alignText != "" {
		switch strings.ToLower(alignText) {
		case "-", "start":
			if fromText == "-" {
				return nil, errTSAlignStart
			}
			q.align = q.from
		case "+", "end":
			if toText == "+" {
				return nil, errTSAlignEnd
			}
			q.align = q.to
		default:
			v, err := strconv.ParseInt(alignText, 10, 64)
			if err != nil {
				return nil, errTSAlign
			}
			q.align = v
		}
	}
	return q, nil
}

// parseTSMultiTail reads the FILTER and GROUPBY tail of TS.MRANGE, which
// RedisTimeSeries requires last, and returns where the other options end.
func parseTSMultiTail(ctx *Context, from int, q *tsRangeQuery) (int, error) {
	n := ctx.ArgCount()
	filterAt := -1
	for i := from; i < n && filterAt < 0; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "FILTER":
			filterAt = i
		case "GROUPBY":
			for j := i + 1; j < n; j++ {
				if strings.EqualFold(ctx.ArgString(j), "FILTER") {
					return 0, errTSGroupByOrder
				}
			}
		}
	}
	if filterAt < 0 {
		return 0, errTSMissingFilter
	}
	end := n
	for i := filterAt + 1; i < n; i++ {
		if strings.EqualFold(ctx.ArgString(i), "GROUPBY") {
			end = i
			break
		}
	}
	if end == filterAt+1 {
		return 0, errTSFilterNoLabels
	}
	for i := filterAt + 1; i < end; i++ {
		f, ok := parseTSFilter(ctx.ArgString(i))
		if !ok {
			return 0, errTSFilter
		}
		q.filters = append(q.filters, f)
	}
	if end < n {
		if end+4 != n {
			return 0, arityError(ctx.Command)
		}
		if !strings.EqualFold(ctx.ArgString(end+2), "REDUCE") {
			return 0, errTSGroupByReducer
		}
		q.groupBy = ctx.ArgString(end + 1)
		q.reducer = strings.ToLower(ctx.ArgString(end + 3))
		if _, ok := store.ParseTSAggregation(q.reducer); !ok || q.reducer == "first" || q.reducer == "last" || q.reducer == "twa" {
			return 0, errTSGroupByReducer
		}
	}
	return filterAt, nil
}

func tsMultiKeyword(s string) bool {
	switch strings.ToUpper(s) {
	case "FILTER", "GROUPBY", "WITHLABELS", "SELECTED_LABELS", "COUNT", "AGGREGATION", "ALIGN", "FILTER_BY_TS", "FILTER_BY_VALUE", "LATEST", "EMPTY", "BUCKETTIMESTAMP":
		return true
	}
	return false
}

// samples returns the series' samples the query covers, after LATEST and
// the FILTER_BY_TS and FILTER_BY_VALUE filters (which a NaN never passes),
// oldest first. The caller holds the series' read lock. As in
// RedisTimeSeries, LATEST's open bucket comes after the samples when the
// query reaches past the series' newest sample, wherever it starts.
func (q *tsRangeQuery) samples(ts *store.TimeSeriesValue, open store.TimeSeriesSample, hasOpen bool) []store.TimeSeriesSample {
	samples := ts.RangeLocked(q.from, q.to)
	last, _ := ts.Last()
	if hasOpen && q.to > last.Timestamp && open.Timestamp >= q.from && open.Timestamp <= q.to {
		n := len(samples)
		// A copy: Range may share the series' own array.
		samples = append(samples[:n:n], open)
	}
	if len(q.filterTS) > 0 || q.filterMin != nil {
		kept := make([]store.TimeSeriesSample, 0, len(samples))
		for _, s := range samples {
			if q.keeps(s) {
				kept = append(kept, s)
			}
		}
		samples = kept
	}
	return samples
}

// keeps reports whether the query's FILTER_BY_TS and FILTER_BY_VALUE keep
// a sample.
func (q *tsRangeQuery) keeps(s store.TimeSeriesSample) bool {
	if len(q.filterTS) > 0 && !containsInt64(q.filterTS, s.Timestamp) {
		return false
	}
	return q.filterMin == nil || !math.IsNaN(s.Value) && s.Value >= *q.filterMin && s.Value <= q.filterMax
}

// run answers the query for one series, newest first when rev.
func (q *tsRangeQuery) run(ctx *Context, key string, ts *store.TimeSeriesValue, rev bool) []store.TimeSeriesSample {
	var open store.TimeSeriesSample
	hasOpen := false
	if q.latest {
		open, hasOpen = latestSample(ctx, key, ts)
	}
	ts.RLock()
	defer ts.RUnlock()
	samples := q.samples(ts, open, hasOpen)
	if q.agg != "" {
		rows := newTSBuckets(q, []string{q.agg}, ts.ValidSamples(), samples, rev).rows()
		samples = make([]store.TimeSeriesSample, len(rows))
		for i, r := range rows {
			samples[i] = store.TimeSeriesSample{Timestamp: r.Timestamp, Value: r.Values[0]}
		}
	} else if rev {
		reverseSamples(samples)
	}
	if q.count > 0 && len(samples) > q.count {
		samples = samples[:q.count]
	}
	return samples
}

// runRows answers a query with several aggregators: a row for each bucket
// some aggregator has a valid sample in (every bucket with EMPTY), the
// aggregators without one giving their empty value.
func (q *tsRangeQuery) runRows(ctx *Context, key string, ts *store.TimeSeriesValue, rev bool) []tsRow {
	var open store.TimeSeriesSample
	hasOpen := false
	if q.latest {
		open, hasOpen = latestSample(ctx, key, ts)
	}
	ts.RLock()
	samples := q.samples(ts, open, hasOpen)
	rows := newTSBuckets(q, q.aggs, ts.ValidSamples(), samples, rev).rows()
	ts.RUnlock()
	if q.count > 0 && len(rows) > q.count {
		rows = rows[:q.count]
	}
	return rows
}

func containsInt64(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (q *tsRangeQuery) bucketShift() int64 {
	switch q.bucketTS {
	case "end":
		return q.bucket
	case "mid":
		return q.bucket / 2
	}
	return 0
}

func tsRange(ctx *Context, rev bool) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	// RedisTimeSeries opens the series before it reads the options.
	ts, err := getTimeSeries(ctx, ctx.ArgString(0), errTSWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	q, err := parseTSRange(ctx, 1, false)
	if err != nil {
		return ctx.WriteError(err)
	}
	if len(q.aggs) > 1 {
		return ctx.WriteValue(tsRowsReply(ctx.Writer.IsRESP3(), q.runRows(ctx, ctx.ArgString(0), ts, rev)))
	}
	return ctx.WriteValue(tsSamplesReply(ctx.Writer.IsRESP3(), q.run(ctx, ctx.ArgString(0), ts, rev)))
}

func cmdTSRANGE(ctx *Context) error    { return tsRange(ctx, false) }
func cmdTSREVRANGE(ctx *Context) error { return tsRange(ctx, true) }

// matchingSeries returns the series of the database whose labels pass the
// filters, by key name.
func matchingSeries(ctx *Context, filters []tsFilter) ([]string, map[string]*store.TimeSeriesValue, error) {
	positive := false
	for _, f := range filters {
		positive = positive || (!f.negate && len(f.values) > 0)
	}
	if !positive {
		return nil, nil, errTSMatcher
	}
	series := make(map[string]*store.TimeSeriesValue)
	var keys []string
	err := ctx.Store.ForEachLive(func(key string, entry *store.Entry) error {
		ts, ok := entry.Value.(*store.TimeSeriesValue)
		if !ok {
			return nil
		}
		ts.RLock()
		matched := true
		for _, f := range filters {
			matched = matched && f.matches(ts.Labels)
		}
		ts.RUnlock()
		if matched {
			keys = append(keys, key)
			series[key] = ts
		}
		return nil
	})
	sort.Strings(keys)
	return keys, series, err
}

// seriesReadable refuses a query that matched a series the ACL user may not
// read.
func seriesReadable(ctx *Context, keys []string) error {
	for _, key := range keys {
		if !mayReadSeries(ctx, key) {
			return errTSNotAllowed
		}
	}
	return nil
}

func mayReadSeries(ctx *Context, key string) bool {
	return ctx.ACLUser == nil || ctx.ACLUser.CanReadKey(key)
}

// labelsReply is the labels part of TS.MGET and TS.MRANGE.
func labelsReply(resp3 bool, ts *store.TimeSeriesValue, all bool, selected []string) *resp.Value {
	ts.RLock()
	defer ts.RUnlock()
	return selectLabels(resp3, ts.LabelList(), all, selected)
}

func selectLabels(resp3 bool, labels [][2]string, all bool, selected []string) *resp.Value {
	var out [][2]*resp.Value
	switch {
	case all:
		for _, kv := range labels {
			out = append(out, [2]*resp.Value{resp.BulkString(kv[0]), resp.BulkString(kv[1])})
		}
	case len(selected) > 0:
		for _, k := range selected {
			value := resp.NullBulkString()
			if resp3 {
				value = resp.NullValue()
			}
			for _, kv := range labels {
				if kv[0] == k {
					value = resp.BulkString(kv[1])
					break
				}
			}
			out = append(out, [2]*resp.Value{resp.BulkString(k), value})
		}
	}
	return tsPairs(resp3, out)
}

func cmdTSMGET(ctx *Context) error {
	var withLabels, latest bool
	var selected []string
	filterAt := -1
	for i := 0; i < ctx.ArgCount() && filterAt < 0; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "LATEST":
			latest = true
		case "WITHLABELS":
			withLabels = true
		case "SELECTED_LABELS":
			for i+1 < ctx.ArgCount() && !tsMultiKeyword(ctx.ArgString(i+1)) {
				selected = append(selected, ctx.ArgString(i+1))
				i++
			}
		case "FILTER":
			filterAt = i
		}
	}
	if filterAt < 0 || filterAt+1 >= ctx.ArgCount() {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if withLabels && len(selected) > 0 {
		return ctx.WriteError(errTSSelectedWithBoth)
	}
	var filters []tsFilter
	for i := filterAt + 1; i < ctx.ArgCount(); i++ {
		f, ok := parseTSFilter(ctx.ArgString(i))
		if !ok {
			return ctx.WriteError(errTSFilter)
		}
		filters = append(filters, f)
	}
	keys, series, err := matchingSeries(ctx, filters)
	if err == nil {
		err = seriesReadable(ctx, keys)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	resp3 := ctx.Writer.IsRESP3()
	entries := make([][]*resp.Value, len(keys))
	for i, k := range keys {
		ts := series[k]
		entries[i] = []*resp.Value{labelsReply(resp3, ts, withLabels, selected), tsGetReply(ctx, k, ts, latest)}
	}
	return tsMultiReply(ctx, keys, entries)
}

func reverseSamples(s []store.TimeSeriesSample) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

func tsMRange(ctx *Context, rev bool) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	q, err := parseTSRange(ctx, 0, true)
	if err != nil {
		return ctx.WriteError(err)
	}
	if len(q.filters) == 0 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	keys, series, err := matchingSeries(ctx, q.filters)
	if err == nil {
		err = seriesReadable(ctx, keys)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	resp3 := ctx.Writer.IsRESP3()
	if q.groupBy == "" {
		var aggregators []*resp.Value
		for _, agg := range q.aggs {
			aggregators = append(aggregators, resp.BulkString(agg))
		}
		entries := make([][]*resp.Value, len(keys))
		for i, k := range keys {
			ts := series[k]
			entries[i] = []*resp.Value{labelsReply(resp3, ts, q.withLabels, q.selectedLabels)}
			if resp3 {
				entries[i] = append(entries[i], resp.PairsValue([]*resp.Value{resp.BulkString("aggregators"), resp.ArrayValue(aggregators)}))
			}
			if len(q.aggs) > 1 {
				entries[i] = append(entries[i], tsRowsReply(resp3, q.runRows(ctx, k, ts, rev)))
				continue
			}
			entries[i] = append(entries[i], tsSamplesReply(resp3, q.run(ctx, k, ts, rev)))
		}
		return tsMultiReply(ctx, keys, entries)
	}
	groups := make(map[string][]string)
	var values []string
	for _, k := range keys {
		ts := series[k]
		ts.RLock()
		v, ok := ts.Labels[q.groupBy]
		ts.RUnlock()
		if !ok {
			continue
		}
		if _, seen := groups[v]; !seen {
			values = append(values, v)
		}
		groups[v] = append(groups[v], k)
	}
	sort.Strings(values)
	names := make([]string, 0, len(values))
	entries := make([][]*resp.Value, 0, len(values))
	for _, v := range values {
		byTS := make(map[int64][]store.TimeSeriesSample)
		var stamps []int64
		for _, k := range groups[v] {
			for _, s := range q.run(ctx, k, series[k], false) {
				if _, seen := byTS[s.Timestamp]; !seen {
					stamps = append(stamps, s.Timestamp)
				}
				byTS[s.Timestamp] = append(byTS[s.Timestamp], s)
			}
		}
		sort.Slice(stamps, func(i, j int) bool { return stamps[i] < stamps[j] })
		reduced := make([]store.TimeSeriesSample, 0, len(stamps))
		for _, at := range stamps {
			reduced = append(reduced, store.TimeSeriesSample{Timestamp: at, Value: tsReduce(q.reducer, byTS[at])})
		}
		if rev {
			reverseSamples(reduced)
		}
		if q.count > 0 && len(reduced) > q.count {
			reduced = reduced[:q.count]
		}
		groupLabels := [][2]string{{q.groupBy, v}, {"__reducer__", q.reducer}, {"__source__", strings.Join(groups[v], ",")}}
		names = append(names, q.groupBy+"="+v)
		if !resp3 {
			entries = append(entries, []*resp.Value{selectLabels(false, groupLabels, q.withLabels, q.selectedLabels), tsSamplesReply(false, reduced)})
			continue
		}
		labels := selectLabels(true, groupLabels[:1], q.withLabels, nil)
		if len(q.selectedLabels) > 0 {
			labels = selectLabels(true, groupLabels, false, q.selectedLabels)
		}
		sources := make([]*resp.Value, len(groups[v]))
		for i, k := range groups[v] {
			sources[i] = resp.BulkString(k)
		}
		entries = append(entries, []*resp.Value{labels,
			resp.PairsValue([]*resp.Value{resp.BulkString("reducers"), resp.ArrayValue([]*resp.Value{resp.BulkString(q.reducer)})}),
			resp.PairsValue([]*resp.Value{resp.BulkString("sources"), resp.ArrayValue(sources)}),
			tsSamplesReply(true, reduced)})
	}
	return tsMultiReply(ctx, names, entries)
}

func cmdTSNRANGE(ctx *Context) error    { return tsNRange(ctx, false) }
func cmdTSNREVRANGE(ctx *Context) error { return tsNRange(ctx, true) }

// tsNRange is RedisTimeSeries 8.10's TS.NRANGE / TS.NREVRANGE numkeys key
// ... from to [options]: each key queried as TS.RANGE queries it, the
// results merged into one row per timestamp with a value for each key (and
// each of its aggregators), NaN where a key has no sample there. With
// several keys, AGGREGATION takes one aggregator spec per key before the
// shared bucket duration.
func tsNRange(ctx *Context, rev bool) error {
	n := ctx.ArgCount()
	if n < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	numKeys, err := redisAtoi64(ctx.ArgString(0))
	if err != nil || numKeys <= 0 {
		return ctx.WriteError(errTSNumKeys)
	}
	if numKeys > int64(n-3) {
		return ctx.WriteError(arityError(ctx.Command))
	}
	nk := int(numKeys)
	keys := make([]string, nk)
	for i := range keys {
		keys[i] = ctx.ArgString(1 + i)
	}
	rangeAt := 1 + nk
	perKey := make([][]string, nk)
	args := ctx.Args
	aggAt := -1
	for i := rangeAt; i < n; i++ {
		if strings.EqualFold(ctx.ArgString(i), "AGGREGATION") {
			aggAt = i
			break
		}
	}
	if nk > 1 && aggAt >= 0 {
		first := aggAt + 1
		for k := 0; k < nk; k++ {
			if first+k >= n {
				return ctx.WriteError(errTSNAggCount)
			}
			spec := ctx.ArgString(first + k)
			if _, err := redisAtoi64(spec); err == nil {
				return ctx.WriteError(errTSNAggCount)
			}
			if spec == "" {
				return ctx.WriteError(errTSAggregation)
			}
			aggs, err := parseTSAggSpec(spec)
			if err != nil {
				return ctx.WriteError(err)
			}
			perKey[k] = aggs
		}
		if first+nk < n {
			if _, ok := store.ParseTSAggregation(ctx.ArgString(first + nk)); ok {
				return ctx.WriteError(errTSNAggCount)
			}
		}
		// The range options as one key's: the first key's spec stands
		// for all of them.
		args = append(args[:first+1:first+1], args[first+nk:]...)
	}
	sub := *ctx
	sub.Args = args
	q, err := parseTSRange(&sub, rangeAt, false)
	if err != nil {
		return ctx.WriteError(err)
	}
	series := make([]*store.TimeSeriesValue, nk)
	for i, k := range keys {
		ts, err := getTimeSeries(ctx, k, errTSWrongType)
		if err != nil {
			return ctx.WriteError(err)
		}
		if ts == nil {
			return ctx.WriteError(errTSKeyMissing)
		}
		series[i] = ts
	}
	width := 0
	results := make([][]tsRow, nk)
	widths := make([]int, nk)
	for i, k := range keys {
		kq := *q
		if nk > 1 && aggAt >= 0 {
			kq.aggs, kq.agg = perKey[i], perKey[i][0]
		}
		kq.count = 0
		if len(kq.aggs) > 0 {
			results[i] = kq.runRows(ctx, k, series[i], rev)
			widths[i] = len(kq.aggs)
		} else {
			for _, s := range kq.run(ctx, k, series[i], rev) {
				results[i] = append(results[i], tsRow{Timestamp: s.Timestamp, Values: []float64{s.Value}})
			}
			widths[i] = 1
		}
		width += widths[i]
	}
	resp3 := ctx.Writer.IsRESP3()
	pos := make([]int, nk)
	var rows []*resp.Value
	for q.count <= 0 || len(rows) < q.count {
		found := false
		var target int64
		for i := range keys {
			if pos[i] >= len(results[i]) {
				continue
			}
			at := results[i][pos[i]].Timestamp
			if !found || (rev && at > target) || (!rev && at < target) {
				target, found = at, true
			}
		}
		if !found {
			break
		}
		values := make([]*resp.Value, 0, width)
		for i := range keys {
			if pos[i] < len(results[i]) && results[i][pos[i]].Timestamp == target {
				for _, v := range results[i][pos[i]].Values {
					values = append(values, tsDouble(resp3, v))
				}
				pos[i]++
				continue
			}
			for range widths[i] {
				values = append(values, tsDouble(resp3, math.NaN()))
			}
		}
		rows = append(rows, resp.ArrayValue([]*resp.Value{resp.IntegerValue(target), resp.ArrayValue(values)}))
	}
	return ctx.WriteValue(resp.ArrayValue(rows))
}

// tsReduce is a GROUPBY reducer over the series' values at one timestamp:
// the values the reducer does not take (NaN, but for countnan and
// countall) are left out, and with none left a count is 0 and the others
// NaN.
func tsReduce(reducer string, values []store.TimeSeriesSample) float64 {
	valid := make([]store.TimeSeriesSample, 0, len(values))
	for _, v := range values {
		if store.TSValueValid(reducer, v.Value) {
			valid = append(valid, v)
		}
	}
	if len(valid) == 0 {
		switch reducer {
		case "count", "countnan", "countall":
			return 0
		}
		return math.NaN()
	}
	return store.TSAggregate(reducer, valid)
}

func cmdTSMRANGE(ctx *Context) error    { return tsMRange(ctx, false) }
func cmdTSMREVRANGE(ctx *Context) error { return tsMRange(ctx, true) }

func cmdTSINFO(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	ts, err := getTimeSeries(ctx, key, errTSWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ts == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	tsDropDeadRefs(ctx, key, ts)
	ts.RLock()
	defer ts.RUnlock()
	info := ts.Info()
	chunkType := "compressed"
	if ts.Uncompressed {
		chunkType = "uncompressed"
	}
	resp3 := ctx.Writer.IsRESP3()
	source := resp.NullBulkString()
	if ts.SourceKey != "" {
		source = resp.BulkString(ts.SourceKey)
	}
	rules := []*resp.Value{}
	for i := range ts.Rules {
		r := &ts.Rules[i]
		rule := []*resp.Value{resp.IntegerValue(r.Bucket), resp.SimpleString(strings.ToUpper(r.Aggregation)), resp.IntegerValue(r.Align)}
		if resp3 {
			rules = append(rules, resp.BulkString(r.Dest), resp.ArrayValue(rule))
		} else {
			rules = append(rules, resp.ArrayValue(append([]*resp.Value{resp.BulkString(r.Dest)}, rule...)))
		}
	}
	rulesReply := resp.ArrayValue(rules)
	if resp3 {
		rulesReply = resp.PairsValue(rules)
	}
	ignoreValDiff := resp.BulkString(strconv.FormatFloat(ts.IgnoreMaxValDiff, 'f', -1, 64))
	if resp3 {
		ignoreValDiff = resp.DoubleValue(fpconvDtoa(ts.IgnoreMaxValDiff))
	}
	reply := []*resp.Value{
		resp.SimpleString("totalSamples"), resp.IntegerValue(info.Samples),
		resp.SimpleString("memoryUsage"), resp.IntegerValue(info.Memory + int64(len(key))),
		resp.SimpleString("firstTimestamp"), resp.IntegerValue(info.First),
		resp.SimpleString("lastTimestamp"), resp.IntegerValue(info.Last),
		resp.SimpleString("retentionTime"), resp.IntegerValue(ts.Retention.Milliseconds()),
		resp.SimpleString("chunkCount"), resp.IntegerValue(info.ChunkCount),
		resp.SimpleString("chunkSize"), resp.IntegerValue(info.ChunkSize),
		resp.SimpleString("chunkType"), resp.SimpleString(chunkType),
		resp.SimpleString("duplicatePolicy"), duplicatePolicyReply(ts),
		resp.SimpleString("labels"), selectLabels(resp3, ts.LabelList(), true, nil),
		resp.SimpleString("sourceKey"), source,
		resp.SimpleString("rules"), rulesReply,
		resp.SimpleString("ignoreMaxTimeDiff"), resp.IntegerValue(ts.IgnoreMaxTimeDiff),
		resp.SimpleString("ignoreMaxValDiff"), ignoreValDiff,
	}
	if ctx.ArgCount() == 2 && strings.EqualFold(ctx.ArgString(1), "DEBUG") {
		var chunks []*resp.Value
		for _, c := range ts.Chunks() {
			n := len(c.Samples)
			start, end := int64(-1), int64(-1)
			var perSample float64
			if n > 0 {
				start, end = c.Samples[0].Timestamp, c.Samples[n-1].Timestamp
				// In single precision, as Redis has it.
				perSample = float64(float32(c.Size) / float32(n))
			}
			perSampleReply := resp.BulkString(fpconvDtoa(perSample))
			if resp3 {
				perSampleReply = resp.DoubleValue(fpconvDtoa(perSample))
			}
			chunks = append(chunks, resp.PairsValue([]*resp.Value{
				resp.SimpleString("startTimestamp"), resp.IntegerValue(start),
				resp.SimpleString("endTimestamp"), resp.IntegerValue(end),
				resp.SimpleString("samples"), resp.IntegerValue(int64(n)),
				resp.SimpleString("size"), resp.IntegerValue(c.Size),
				resp.SimpleString("bytesPerSample"), perSampleReply,
			}))
		}
		reply = append(reply, resp.SimpleString("keySelfName"), resp.BulkString(key),
			resp.SimpleString("Chunks"), resp.ArrayValue(chunks))
	}
	return ctx.WriteValue(resp.PairsValue(reply))
}

func cmdTSCREATERULE(ctx *Context) error {
	if ctx.ArgCount() != 5 && ctx.ArgCount() != 6 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if !strings.EqualFold(ctx.ArgString(2), "AGGREGATION") {
		return ctx.WriteError(ErrSyntaxError)
	}
	aggs, err := parseTSAggSpec(ctx.ArgString(3))
	if err != nil {
		return ctx.WriteError(err)
	}
	if len(aggs) > 1 {
		return ctx.WriteError(errTSRuleOneAgg)
	}
	agg := aggs[0]
	bucket, err := strconv.ParseInt(ctx.ArgString(4), 10, 64)
	if err != nil || bucket <= 0 {
		return ctx.WriteError(errTSBucket)
	}
	var align int64
	if ctx.ArgCount() == 6 {
		if align, err = strconv.ParseInt(ctx.ArgString(5), 10, 64); err != nil {
			return ctx.WriteError(errTSAlign)
		}
	}
	srcKey, destKey := ctx.ArgString(0), ctx.ArgString(1)
	if srcKey == destKey {
		return ctx.WriteError(errTSSameKey)
	}
	// RedisTimeSeries' order: the source (dropping its dead references)
	// and whether it is a destination, then the destination.
	src, err := getTimeSeries(ctx, srcKey, errTSWrongType)
	if err == nil && src == nil {
		err = errTSKeyMissing
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	tsDropDeadRefs(ctx, srcKey, src)
	src.RLock()
	srcHasSource := src.SourceKey != ""
	src.RUnlock()
	if srcHasSource {
		return ctx.WriteError(errTSSrcHasSource)
	}
	dest, err := getTimeSeries(ctx, destKey, errTSWrongType)
	if err == nil && dest == nil {
		err = errTSKeyMissing
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	tsDropDeadRefs(ctx, destKey, dest)
	dest.Lock()
	if len(dest.Rules) > 0 || dest.SourceKey != "" {
		err := errTSDestHasDest
		if len(dest.Rules) == 0 {
			err = errTSDestHasSource
		}
		dest.Unlock()
		return ctx.WriteError(err)
	}
	dest.SourceKey = srcKey
	dest.Unlock()
	src.Lock()
	src.Rules = append(src.Rules, store.TSRule{Dest: destKey, Aggregation: agg, Bucket: bucket, Align: align})
	src.Unlock()
	valueWritten(ctx, srcKey)
	valueWritten(ctx, destKey)
	ctx.notify(store.NotifyModule, "ts.createrule:src", srcKey)
	ctx.notify(store.NotifyModule, "ts.createrule:dest", destKey)
	return ctx.WriteOK()
}

func duplicatePolicyReply(ts *store.TimeSeriesValue) *resp.Value {
	if ts.DuplicatePolicy == store.TSNoPolicy {
		return resp.NullBulkString()
	}
	return resp.SimpleString(strings.ToLower(ts.Policy()))
}

func cmdTSDELETERULE(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	srcKey, destKey := ctx.ArgString(0), ctx.ArgString(1)
	src, err := getTimeSeries(ctx, srcKey, errTSWrongType)
	if err != nil {
		return ctx.WriteError(err)
	}
	if src == nil {
		return ctx.WriteError(errTSKeyMissing)
	}
	tsDropDeadRefs(ctx, srcKey, src)
	src.Lock()
	found := false
	for i := range src.Rules {
		if src.Rules[i].Dest == destKey {
			src.Rules = append(src.Rules[:i], src.Rules[i+1:]...)
			found = true
			break
		}
	}
	src.Unlock()
	if !found {
		return ctx.WriteError(errTSRuleMissing)
	}
	if dest, err := getTimeSeries(ctx, destKey, errTSWrongType); err == nil && dest != nil {
		dest.Lock()
		dest.SourceKey = ""
		dest.Unlock()
		valueWritten(ctx, destKey)
	}
	valueWritten(ctx, srcKey)
	ctx.notify(store.NotifyModule, "ts.deleterule:src", srcKey)
	ctx.notify(store.NotifyModule, "ts.deleterule:dest", destKey)
	return ctx.WriteOK()
}

func cmdTSQUERYINDEX(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	filters := make([]tsFilter, 0, ctx.ArgCount())
	for i := 0; i < ctx.ArgCount(); i++ {
		f, ok := parseTSFilter(ctx.ArgString(i))
		if !ok {
			return ctx.WriteError(errTSFilter)
		}
		filters = append(filters, f)
	}
	keys, _, err := matchingSeries(ctx, filters)
	if err != nil {
		return ctx.WriteError(err)
	}
	results := make([]*resp.Value, 0, len(keys))
	for _, k := range keys {
		results = append(results, resp.BulkString(k))
	}
	return ctx.WriteValue(resp.SetValue(results))
}

// cmdTSQUERYLABELS is RedisTimeSeries 8.10's TS.QUERYLABELS LABELS|VALUES
// label [FILTER filterExpr ...]: the label names, or the values of one
// label, of the series the filter matches (every series without FILTER),
// as a set in byte order.
func cmdTSQUERYLABELS(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	values := false
	switch strings.ToUpper(ctx.ArgString(0)) {
	case "LABELS":
	case "VALUES":
		values = true
	default:
		return ctx.WriteError(errors.New("ERR TSDB: unknown subtype, must be one of LABELS|VALUES"))
	}
	label, filterAt := "", 1
	if values {
		if n < 2 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		label, filterAt = ctx.ArgString(1), 2
	}
	var keys []string
	var series map[string]*store.TimeSeriesValue
	if n > filterAt {
		if !strings.EqualFold(ctx.ArgString(filterAt), "FILTER") {
			return ctx.WriteError(errors.New("ERR TSDB: unknown argument, expected FILTER"))
		}
		if n-filterAt-1 <= 0 {
			return ctx.WriteError(errors.New("ERR TSDB: FILTER given with no filter expressions"))
		}
		filters := make([]tsFilter, 0, n-filterAt-1)
		for i := filterAt + 1; i < n; i++ {
			f, ok := parseTSFilter(ctx.ArgString(i))
			if !ok {
				return ctx.WriteError(errTSFilter)
			}
			filters = append(filters, f)
		}
		var err error
		if keys, series, err = matchingSeries(ctx, filters); err != nil {
			return ctx.WriteError(err)
		}
	} else {
		series = make(map[string]*store.TimeSeriesValue)
		//nolint:errcheck // the callback never fails
		ctx.Store.ForEachLive(func(key string, entry *store.Entry) error {
			if ts, ok := entry.Value.(*store.TimeSeriesValue); ok {
				keys = append(keys, key)
				series[key] = ts
			}
			return nil
		})
	}
	found := make(map[string]struct{})
	for _, key := range keys {
		if !mayReadSeries(ctx, key) {
			continue
		}
		ts := series[key]
		ts.RLock()
		for _, kv := range ts.LabelList() {
			switch {
			case !values:
				found[kv[0]] = struct{}{}
			case kv[0] == label:
				found[kv[1]] = struct{}{}
			}
		}
		ts.RUnlock()
	}
	out := make([]string, 0, len(found))
	for s := range found {
		out = append(out, s)
	}
	sort.Strings(out)
	reply := make([]*resp.Value, len(out))
	for i, s := range out {
		reply[i] = resp.BulkString(s)
	}
	return ctx.WriteValue(resp.SetValue(reply))
}

// tsFilter is one RedisTimeSeries label filter: label=value, label!=value,
// label= (no such label), label!= (has the label), or a value list in
// parentheses.
type tsFilter struct {
	label  string
	values []string
	negate bool
}

func parseTSFilter(s string) (tsFilter, bool) {
	i := strings.IndexByte(s, '=')
	if i <= 0 {
		return tsFilter{}, false
	}
	f := tsFilter{label: s[:i]}
	if s[i-1] == '!' {
		f.label, f.negate = s[:i-1], true
		if f.label == "" {
			return tsFilter{}, false
		}
	}
	value := s[i+1:]
	switch {
	case value == "":
	case strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")"):
		for _, v := range strings.Split(value[1:len(value)-1], ",") {
			if v = strings.TrimSpace(v); v != "" {
				f.values = append(f.values, v)
			}
		}
	default:
		f.values = []string{value}
	}
	return f, true
}

func (f tsFilter) matches(labels map[string]string) bool {
	value, has := labels[f.label]
	if len(f.values) == 0 {
		return has == f.negate
	}
	in := false
	for _, v := range f.values {
		in = in || (has && v == value)
	}
	return in != f.negate
}
