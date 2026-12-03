package store

import (
	"errors"
	"maps"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TimeSeriesSample is one sample of a time series. Labels is unused; it is
// kept so older saved series still decode.
type TimeSeriesSample struct {
	Timestamp int64
	Value     float64
	Labels    map[string]string
}

// TimeSeriesValue is a time series, RedisTimeSeries' TSDB-TYPE: samples in
// timestamp order, the series' labels (in the order they were given) and
// its settings and compaction rules.
type TimeSeriesValue struct {
	Samples           []TimeSeriesSample
	Labels            map[string]string
	LabelKeys         []string
	Retention         time.Duration
	DuplicatePolicy   string
	ChunkSize         int64
	Uncompressed      bool
	IgnoreMaxTimeDiff int64
	IgnoreMaxValDiff  float64
	Rules             []TSRule
	SourceKey         string
	layout            tsLayout
	loadedChunks      bool
	last              TimeSeriesSample
	lastSet           bool
	labelMem          int64
	labelMemSet       bool
	countSkew         int64
	mu                sync.RWMutex
}

// TSRule is a compaction rule: samples are aggregated per bucket into the
// series Dest. Ctx aggregates the bucket starting at Start, once Started
// (RedisTimeSeries' startCurrentTimeBucket, -1 before the first sample).
type TSRule struct {
	Dest        string
	Aggregation string
	Bucket      int64
	Align       int64
	Started     bool
	Start       uint64
	Ctx         TSAggContext
	// Valid is validSamplesInBucket: whether the open bucket has had a
	// sample the aggregation takes, so closing it writes a value.
	Valid bool
}

// TSDefaultChunkSize is a series' default CHUNK_SIZE.
const TSDefaultChunkSize = 4096

//nolint:staticcheck // RedisTimeSeries' reply texts
var (
	ErrTSDuplicateBlock = errors.New("ERR TSDB: Error at upsert, update is not supported when DUPLICATE_POLICY is set to BLOCK mode")
	// ErrTSDuplicateNaN is RedisTimeSeries 8.10's text for the same error,
	// given here only when a NaN is why the sample is refused.
	ErrTSDuplicateNaN = errors.New("ERR TSDB: Error at upsert, update is not supported when DUPLICATE_POLICY is set to BLOCK mode, or either current or new value is NaN and DUPLICATE_POLICY is MAX/MIN/SUM")
	ErrTSRetention    = errors.New("ERR TSDB: Timestamp is older than retention")
)

func (v *TimeSeriesValue) Lock()    { v.mu.Lock() }
func (v *TimeSeriesValue) Unlock()  { v.mu.Unlock() }
func (v *TimeSeriesValue) RLock()   { v.mu.RLock() }
func (v *TimeSeriesValue) RUnlock() { v.mu.RUnlock() }

func NewTimeSeriesValue(retention time.Duration) *TimeSeriesValue {
	return &TimeSeriesValue{
		Samples:   make([]TimeSeriesSample, 0),
		Labels:    make(map[string]string),
		Retention: retention,
		ChunkSize: TSDefaultChunkSize,
	}
}

func (v *TimeSeriesValue) Type() DataType { return DataTypeTimeSeries }
func (v *TimeSeriesValue) String() string { return "timeseries" }

func (v *TimeSeriesValue) SizeOf() int64 {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.memoryUsageLocked()
}

func (v *TimeSeriesValue) chunkSizeLocked() int64 {
	if v.ChunkSize <= 0 {
		return TSDefaultChunkSize
	}
	return v.ChunkSize
}

func (v *TimeSeriesValue) chunkCountLocked() int64 {
	return int64(len(v.layoutLocked()))
}

func (v *TimeSeriesValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	c := &TimeSeriesValue{
		Samples:           append([]TimeSeriesSample(nil), v.Samples...),
		Labels:            maps.Clone(v.Labels),
		LabelKeys:         append([]string(nil), v.LabelKeys...),
		Retention:         v.Retention,
		DuplicatePolicy:   v.DuplicatePolicy,
		ChunkSize:         v.ChunkSize,
		Uncompressed:      v.Uncompressed,
		IgnoreMaxTimeDiff: v.IgnoreMaxTimeDiff,
		IgnoreMaxValDiff:  v.IgnoreMaxValDiff,
		SourceKey:         v.SourceKey,
		loadedChunks:      v.loadedChunks,
		last:              v.last,
		lastSet:           v.lastSet,
		labelMem:          v.labelMem,
		labelMemSet:       v.labelMemSet,
		countSkew:         v.countSkew,
	}
	c.Rules = append(c.Rules, v.Rules...)
	return c
}

// TSDuplicatePolicies are the DUPLICATE_POLICY values.
var TSDuplicatePolicies = []string{"BLOCK", "FIRST", "LAST", "MIN", "MAX", "SUM"}

// ParseTSDuplicatePolicy returns a policy name in upper case.
func ParseTSDuplicatePolicy(s string) (string, bool) {
	p := strings.ToUpper(s)
	for _, known := range TSDuplicatePolicies {
		if p == known {
			return p, true
		}
	}
	return "", false
}

// Policy returns the series' duplicate policy, BLOCK by default.
func (v *TimeSeriesValue) Policy() string {
	if v.DuplicatePolicy == "" || v.DuplicatePolicy == TSNoPolicy {
		return "BLOCK"
	}
	return v.DuplicatePolicy
}

// TSNoPolicy marks a series that has no duplicate policy of its own, as
// the compactions RedisTimeSeries' compaction policy creates.
const TSNoPolicy = "NONE"

// SetLabels replaces the labels, keeping the order they are given in.
func (v *TimeSeriesValue) SetLabels(keys []string, values []string) {
	v.labelMemSet = false
	v.Labels = make(map[string]string, len(keys))
	v.LabelKeys = v.LabelKeys[:0]
	for i, k := range keys {
		if _, dup := v.Labels[k]; !dup {
			v.LabelKeys = append(v.LabelKeys, k)
		}
		v.Labels[k] = values[i]
	}
}

// LabelList returns the labels as key, value pairs in their order.
func (v *TimeSeriesValue) LabelList() [][2]string {
	keys := v.LabelKeys
	if len(keys) != len(v.Labels) {
		keys = make([]string, 0, len(v.Labels))
		for k := range v.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
	}
	out := make([][2]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, [2]string{k, v.Labels[k]})
	}
	return out
}

func (v *TimeSeriesValue) search(ts int64) int {
	return sort.Search(len(v.Samples), func(i int) bool { return v.Samples[i].Timestamp >= ts })
}

// Last returns RedisTimeSeries' last sample: the one appended last, which
// an upsert into a later bucket of a compaction's destination leaves
// behind the newest sample.
func (v *TimeSeriesValue) Last() (TimeSeriesSample, bool) {
	if len(v.Samples) == 0 {
		return TimeSeriesSample{}, false
	}
	if v.lastSet {
		return v.last, true
	}
	return v.Samples[len(v.Samples)-1], true
}

// TotalSamples is TS.INFO's totalSamples: the samples, and the difference
// a loaded series' own count had from them. RedisTimeSeries keeps a count
// that some sequences of upserts and deletions leave off by a few, and
// carries it through a save.
func (v *TimeSeriesValue) TotalSamples() int64 {
	return max(int64(len(v.Samples))+v.countSkew, 0)
}

// SetTotalSamples records the count a loaded series came with.
func (v *TimeSeriesValue) SetTotalSamples(n int64) {
	v.countSkew = n - int64(len(v.Samples))
}

// SetLast sets the last sample, as a loaded series carries it.
func (v *TimeSeriesValue) SetLast(s TimeSeriesSample) {
	v.last, v.lastSet = s, true
}

// Ignores reports whether IGNORE drops a sample as too close to the newest
// one. The caller holds the lock.
func (v *TimeSeriesValue) Ignores(ts int64, value float64, policy string) bool {
	if policy == "" {
		policy = v.Policy()
	}
	last, ok := v.Last()
	if math.IsNaN(value) || math.IsNaN(last.Value) {
		// RedisTimeSeries 8.10 never filters a NaN, nor next to one.
		return false
	}
	return ok && policy == "LAST" && ts >= last.Timestamp && ts-last.Timestamp <= v.IgnoreMaxTimeDiff &&
		math.Abs(value-last.Value) <= v.IgnoreMaxValDiff && (v.IgnoreMaxTimeDiff > 0 || v.IgnoreMaxValDiff > 0)
}

// Upsert adds a sample under policy (the series' own when empty) and
// returns the timestamp TS.ADD replies with. The caller holds the lock.
func (v *TimeSeriesValue) Upsert(ts int64, value float64, policy string) (int64, error) {
	if policy == "" {
		policy = v.Policy()
	}
	last, had := v.Last()
	if had {
		if v.Retention > 0 && ts < last.Timestamp-v.Retention.Milliseconds() {
			return 0, ErrTSRetention
		}
		if v.Ignores(ts, value, policy) {
			return last.Timestamp, nil
		}
	}
	if had && ts <= last.Timestamp {
		stored, err := v.upsertChunked(ts, value, policy)
		if err != nil {
			return 0, err
		}
		if ts == last.Timestamp && v.lastSet {
			v.last.Value = stored
		}
		return ts, nil
	}
	v.last, v.lastSet = TimeSeriesSample{Timestamp: ts, Value: value}, true
	i := v.search(ts)
	if i < len(v.Samples) && v.Samples[i].Timestamp == ts {
		// A compaction's destination written past its newest sample.
		v.Samples[i].Value = value
		v.layout.valid = false
		return ts, nil
	}
	v.Samples = append(v.Samples, TimeSeriesSample{})
	copy(v.Samples[i+1:], v.Samples[i:])
	v.Samples[i] = TimeSeriesSample{Timestamp: ts, Value: value}
	if i == len(v.Samples)-1 {
		v.appended()
		if had {
			v.trimLocked(last.Timestamp)
		}
	} else {
		v.layout.valid = false
	}
	return ts, nil
}

// upsertChunked is SeriesUpsertSample: it writes the sample at ts under
// policy into the chunk upsertTarget picks, and returns the value kept at
// ts. A refused duplicate leaves the samples as they were, but not a
// split the upsert made first. The caller holds the lock.
func (v *TimeSeriesValue) upsertChunked(ts int64, value float64, policy string) (float64, error) {
	v.layoutLocked()
	l := &v.layout
	c := v.upsertTarget(ts)
	start, n := l.start(c), int(l.counts[c])
	var first int64
	if n > 0 {
		first = v.Samples[start].Timestamp
	}
	i := v.search(ts)
	if i < len(v.Samples) && v.Samples[i].Timestamp == ts {
		merged, ok := tsDuplicate(policy, v.Samples[i].Value, value)
		if !ok {
			if math.IsNaN(v.Samples[i].Value) || math.IsNaN(value) {
				return 0, ErrTSDuplicateNaN
			}
			return 0, ErrTSDuplicateBlock
		}
		v.Samples[i].Value = merged
		if i >= start && i < start+n {
			v.chunkUpserted(c, false, first, n > 0)
		} else {
			l.valid = false
		}
		return merged, nil
	}
	v.Samples = append(v.Samples, TimeSeriesSample{})
	copy(v.Samples[i+1:], v.Samples[i:])
	v.Samples[i] = TimeSeriesSample{Timestamp: ts, Value: value}
	if i >= start && i <= start+n {
		v.chunkUpserted(c, true, first, n > 0)
	} else {
		l.valid = false
	}
	return value, nil
}

// tsDuplicate is handleDuplicateSample: the value a sample at an occupied
// timestamp leaves under policy; ok is false when BLOCK refuses it, or MIN,
// MAX or SUM when one of the two is NaN. Otherwise a NaN gives way to the
// other value whatever the policy.
func tsDuplicate(policy string, old, value float64) (float64, bool) {
	if math.IsNaN(old) != math.IsNaN(value) && (policy == "MIN" || policy == "MAX" || policy == "SUM") {
		return 0, false
	}
	if policy == "BLOCK" {
		return 0, false
	}
	if math.IsNaN(old) || math.IsNaN(value) {
		if math.IsNaN(value) {
			return old, true
		}
		return value, true
	}
	switch policy {
	case "FIRST":
		return old, true
	case "MIN":
		if old < value {
			return old, true
		}
	case "MAX":
		if old > value {
			return old, true
		}
	case "SUM":
		return value + old, true
	}
	return value, true
}

// UpsertSample is SeriesUpsertSample, which writes a compaction's
// recomputed bucket: the sample is inserted or overwrites the one at ts, and
// the last sample changes only when it is the one at ts. An empty series
// takes it as its last sample. The caller holds the lock.
func (v *TimeSeriesValue) UpsertSample(ts int64, value float64) {
	last, had := v.Last()
	if !had {
		v.Upsert(ts, value, "LAST") //nolint:errcheck // LAST never fails
		return
	}
	stored, _ := v.upsertChunked(ts, value, "LAST") //nolint:errcheck // LAST never fails
	if !v.lastSet {
		v.last, v.lastSet = last, true
	}
	if ts == last.Timestamp {
		v.last.Value = stored
	}
}

// DeleteSampleBefore is RedisTimeSeries' delete_sample_before: it deletes
// the last sample of the chunk with the greatest key below ts and returns
// that sample's timestamp. A chunk is keyed by its first timestamp, but a
// new series' first chunk by 0 until its first timestamp changes. The
// caller holds the lock.
func (v *TimeSeriesValue) DeleteSampleBefore(ts int64) (int64, bool) {
	v.layoutLocked()
	l := &v.layout
	end, idx, found := -1, 0, false
	var best uint64
	for c, n := range l.counts {
		if k := l.keys[c]; k < uint64(ts) && (!found || k > best) {
			best, found = k, true
			end = idx + int(n) - 1
			if n <= 0 {
				end = -1
			}
		}
		idx += int(n)
	}
	if end < 0 || end >= len(v.Samples) {
		return 0, false
	}
	at := v.Samples[end].Timestamp
	v.DeleteRange(at, at)
	return at, true
}

// retentionFloor is the oldest timestamp the retention period covers,
// counted back from the newest sample; ok is false when it covers the
// whole series.
func (v *TimeSeriesValue) retentionFloor() (int64, bool) {
	last, had := v.Last()
	r := v.Retention.Milliseconds()
	if !had || r <= 0 || last.Timestamp <= r {
		return 0, false
	}
	return last.Timestamp - r, true
}

// firstValid is the index of the oldest sample the retention period
// covers. RedisTimeSeries keeps older samples in their chunk until the
// chunk goes as a whole, but no query, compaction nor TS.INFO sees them;
// TS.DEL and a save do.
func (v *TimeSeriesValue) firstValid() int {
	if floor, ok := v.retentionFloor(); ok {
		return v.search(floor)
	}
	return 0
}

// ValidSamples are the samples the retention period covers, oldest first.
// The caller holds the lock.
func (v *TimeSeriesValue) ValidSamples() []TimeSeriesSample {
	return v.Samples[v.firstValid():]
}

// trimLocked is SeriesTrim, which RedisTimeSeries runs only as an appended
// sample opens a new chunk: the chunks before it whose newest sample is
// older than the retention period from prevLast, the newest sample before
// the append, go as a whole.
func (v *TimeSeriesValue) trimLocked(prevLast int64) {
	r := v.Retention.Milliseconds()
	if r <= 0 || prevLast <= r || len(v.Samples) < 2 || v.Samples[0].Timestamp >= prevLast-r {
		return
	}
	counts := v.layoutLocked()
	if len(counts) < 2 || counts[len(counts)-1] != 1 {
		return
	}
	floor := prevLast - r
	drop, n := 0, 0
	for _, c := range counts[:len(counts)-1] {
		if c > 0 && v.Samples[n+int(c)-1].Timestamp >= floor {
			break
		}
		drop++
		n += int(c)
	}
	if drop == 0 {
		return
	}
	l := &v.layout
	l.counts, l.sizes, l.keys = l.counts[drop:], l.sizes[drop:], l.keys[drop:]
	l.n -= n
	l.dict = -1
	l.keyFirst = true
	v.loadedChunks = true
	v.Samples = append(v.Samples[:0], v.Samples[n:]...)
}

// SetRetention changes the retention period. As TS.ALTER, it drops no
// sample: the chunks past it go when a new chunk is made.
func (v *TimeSeriesValue) SetRetention(retention time.Duration) {
	v.Retention = retention
}

// Range returns the samples with from <= timestamp <= to that the
// retention period covers.
func (v *TimeSeriesValue) Range(from, to int64) []TimeSeriesSample {
	if from > to {
		return nil
	}
	i, j := max(v.search(from), v.firstValid()), len(v.Samples)
	if to < math.MaxInt64 {
		j = max(v.search(to+1), i)
	}
	return append([]TimeSeriesSample(nil), v.Samples[i:j]...)
}

// DeleteRange removes the samples with from <= timestamp <= to.
func (v *TimeSeriesValue) DeleteRange(from, to int64) int {
	if from > to {
		return 0
	}
	i, j := v.search(from), len(v.Samples)
	if to < math.MaxInt64 {
		j = v.search(to + 1)
	}
	if j > i {
		v.deleteChunked(from, to)
	}
	if v.lastSet && from <= v.last.Timestamp && v.last.Timestamp <= to {
		v.lastSet = false
	}
	return j - i
}

// deleteChunked is SeriesDelRange on the series' chunks: a chunk the
// range covers goes as a whole, unless it holds every sample left; one it
// covers in part keeps its size and loses the samples in the range, and is
// keyed by its new first timestamp when that changes. The walk stops at
// the first chunk past the range, or an empty one.
func (v *TimeSeriesValue) deleteChunked(from, to int64) {
	v.layoutLocked()
	l := &v.layout
	total, deleted := len(v.Samples), 0
	counts, sizes, keys := l.counts[:0:0], l.sizes[:0:0], l.keys[:0:0]
	read, w, stop := 0, 0, false
	for c, cnt := range l.counts {
		n := int(cnt)
		chunk := v.Samples[read : read+n]
		read += n
		if !stop && (n == 0 || chunk[0].Timestamp > to) {
			stop = true
		}
		key := l.keys[c]
		switch {
		case stop || chunk[n-1].Timestamp < from:
			w += copy(v.Samples[w:], chunk)
		case chunk[0].Timestamp >= from && chunk[n-1].Timestamp <= to && n+deleted != total:
			deleted += n
			continue
		default:
			first, kept := chunk[0].Timestamp, 0
			for _, s := range chunk {
				if s.Timestamp < from || s.Timestamp > to {
					v.Samples[w+kept] = s
					kept++
				}
			}
			deleted += n - kept
			if kept == 0 {
				key = 0
			} else if v.Samples[w].Timestamp != first {
				key = uint64(v.Samples[w].Timestamp)
			}
			w += kept
			n = kept
		}
		counts, sizes, keys = append(counts, int64(n)), append(sizes, l.sizes[c]), append(keys, key)
	}
	v.Samples = v.Samples[:w]
	l.counts, l.sizes, l.keys, l.n, l.dict, l.tail = counts, sizes, keys, w, -1, nil
	if len(keys) > 0 && keys[0] != 0 {
		v.loadedChunks, l.keyFirst = true, true
	}
	if !l.uncompressed && len(counts) > 0 {
		last := counts[len(counts)-1]
		l.tail = NewTSGorillaChunk(uint64(sizes[len(sizes)-1]), false)
		for _, s := range v.Samples[w-int(last):] {
			l.tail.Append(uint64(s.Timestamp), s.Value)
		}
	}
}

// TSInfo is what TS.INFO reports besides the labels and rules.
type TSInfo struct {
	Samples, Memory, First, Last, ChunkCount, ChunkSize int64
}

func (v *TimeSeriesValue) Info() TSInfo {
	skipped := v.firstValid()
	info := TSInfo{Samples: v.TotalSamples() - int64(skipped), Memory: v.memoryUsageLocked(), ChunkCount: v.chunkCountLocked(), ChunkSize: v.chunkSizeLocked()}
	if last, ok := v.Last(); ok {
		// With every sample past the retention period, RedisTimeSeries
		// names the newest one it read.
		info.First, info.Last = v.Samples[min(skipped, len(v.Samples)-1)].Timestamp, last.Timestamp
	}
	return info
}

// TSAggregations are the aggregation types.
var TSAggregations = []string{"avg", "sum", "min", "max", "range", "count", "first", "last", "std.p", "std.s", "var.p", "var.s", "twa", "countnan", "countall"}

// TSValueValid is the aggregation's isValueValid: countnan takes only NaN
// samples, countall every sample, the others every sample but NaN.
func TSValueValid(agg string, value float64) bool {
	switch agg {
	case "countnan":
		return math.IsNaN(value)
	case "countall":
		return true
	}
	return !math.IsNaN(value)
}

// ParseTSAggregation returns an aggregation name in lower case.
func ParseTSAggregation(s string) (string, bool) {
	a := strings.ToLower(s)
	for _, known := range TSAggregations {
		if a == known {
			return a, true
		}
	}
	return "", false
}

// TSAggregate reduces the samples of one bucket.
func TSAggregate(agg string, samples []TimeSeriesSample) float64 {
	n := float64(len(samples))
	if n == 0 {
		switch agg {
		case "count", "sum", "countnan", "countall":
			return 0
		}
		return math.NaN()
	}
	if agg != "twa" {
		var c TSAggContext
		for _, s := range samples {
			c.Add(agg, s.Value, uint64(s.Timestamp))
		}
		v, _ := c.Finalize(agg)
		return v
	}
	if len(samples) == 1 {
		return samples[0].Value
	}
	sum, area := 0.0, 0.0
	for i, s := range samples {
		sum += s.Value
		if i > 0 {
			dt := float64(s.Timestamp - samples[i-1].Timestamp)
			area += (s.Value + samples[i-1].Value) / 2 * dt
		}
	}
	span := float64(samples[len(samples)-1].Timestamp - samples[0].Timestamp)
	if span == 0 {
		return sum / n
	}
	return area / span
}

// TSBucketStart is the start of the bucket ts falls in.
func TSBucketStart(ts, bucket, align int64) int64 {
	d := ts - align
	start := d - d%bucket
	if d < 0 && d%bucket != 0 {
		start -= bucket
	}
	return start + align
}

// FormatTSValue prints a sample value as RedisTimeSeries does: the shortest
// digits, in exponent notation (1E-1, 1E16) below 1 and when Dragonbox's
// decimal exponent is positive.
func FormatTSValue(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		if math.Signbit(f) {
			return "-0"
		}
		return "0"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	sign := ""
	if s[0] == '-' {
		sign, s = "-", s[1:]
	}
	mant, expText, _ := strings.Cut(s, "e")
	exp, err := strconv.Atoi(expText)
	if err != nil {
		return s
	}
	digits := strings.Replace(mant, ".", "", 1)
	k := exp - (len(digits) - 1)
	if exp < 0 || (math.Abs(f) >= 1<<52 && dragonboxExponent(math.Abs(f)) > 0) {
		out := digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		return sign + out + "E" + strconv.Itoa(exp)
	}
	if k >= 0 {
		return sign + digits + strings.Repeat("0", k)
	}
	return sign + digits[:exp+1] + "." + digits[exp+1:]
}

// dragonboxExponent is the decimal exponent Dragonbox gives f (at least
// 2^52) before removing trailing zeros: one more than its kappa exponent
// when a multiple of that larger power of ten lies in the interval of
// numbers rounding to f.
func dragonboxExponent(f float64) int {
	b := math.Float64bits(f)
	frac, biased := b&(1<<52-1), int(b>>52)
	fc := new(big.Int).SetUint64(frac | 1<<52)
	e2 := biased - 1075
	shorter := frac == 0 && biased > 1
	var e int
	if shorter {
		e = (e2*631305-261663)>>21 + 1
	} else {
		e = (e2*315653)>>20 + 1
	}
	// The interval, scaled by 4 so it has integer ends for e2 >= 0.
	v4 := new(big.Int).Lsh(fc, uint(e2+2))
	lowGap := new(big.Int).Lsh(big.NewInt(1), uint(e2+1))
	if shorter {
		lowGap.Rsh(lowGap, 1)
	}
	lo := new(big.Int).Sub(v4, lowGap)
	hi := new(big.Int).Add(v4, new(big.Int).Lsh(big.NewInt(1), uint(e2+1)))
	m := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(e)), nil)
	m.Lsh(m, 2)
	if frac&1 == 1 {
		lo.Add(lo, big.NewInt(1))
		hi.Sub(hi, big.NewInt(1))
	}
	q := new(big.Int).Div(hi, m)
	if q.Mul(q, m).Cmp(lo) >= 0 {
		return e
	}
	return e - 1
}
