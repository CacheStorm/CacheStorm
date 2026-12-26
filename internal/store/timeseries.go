package store

import (
	"errors"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// TimeSeriesSample is a value at a time in milliseconds.
type TimeSeriesSample struct {
	Timestamp int64
	Value     float64
}

// TimeSeriesValue is a series of samples, one for a timestamp, in the order
// of time. The samples lie in one slice; blocks says how they are divided
// into chunks, the unit in which old samples are dropped and series saved.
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

	blocks tsBlocks
	mu     sync.RWMutex
}

// TSRule is a compaction: the samples of each bucket of time become one
// sample of another series.
type TSRule struct {
	Dest        string
	Aggregation string
	Bucket      int64
	Align       int64
	// Started is set once a bucket is open. It starts at Start, and Open
	// has its samples.
	Started bool
	Start   int64
	Open    TSTally
}

// TSDefaultChunkSize is a series' default CHUNK_SIZE.
const TSDefaultChunkSize = 4096

// TSNoPolicy marks a series that has no duplicate policy of its own.
const TSNoPolicy = "NONE"

var (
	// ErrTSDuplicate refuses a sample at a time that has one.
	ErrTSDuplicate = errors.New("ERR TSDB: Error at upsert, update is not supported when DUPLICATE_POLICY is set to BLOCK mode, or either current or new value is NaN and DUPLICATE_POLICY is MAX/MIN/SUM")
	// ErrTSRetention refuses a sample older than the series keeps.
	ErrTSRetention = errors.New("ERR TSDB: Timestamp is older than retention")
)

func (v *TimeSeriesValue) Lock()    { v.mu.Lock() }
func (v *TimeSeriesValue) Unlock()  { v.mu.Unlock() }
func (v *TimeSeriesValue) RLock()   { v.mu.RLock() }
func (v *TimeSeriesValue) RUnlock() { v.mu.RUnlock() }

func NewTimeSeriesValue(retention time.Duration) *TimeSeriesValue {
	return &TimeSeriesValue{
		Samples:   []TimeSeriesSample{},
		Labels:    map[string]string{},
		Retention: retention,
		ChunkSize: TSDefaultChunkSize,
	}
}

func (v *TimeSeriesValue) Type() DataType { return DataTypeTimeSeries }
func (v *TimeSeriesValue) String() string { return "timeseries" }

// SizeOf is the memory the series takes here: samples lie unpacked, so it
// does not depend on how they would be saved.
func (v *TimeSeriesValue) SizeOf() int64 {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.sizeLocked()
}

func (v *TimeSeriesValue) sizeLocked() int64 {
	const (
		header = int64(unsafe.Sizeof(TimeSeriesValue{}))
		sample = int64(unsafe.Sizeof(TimeSeriesSample{}))
		rule   = int64(unsafe.Sizeof(TSRule{}))
		text   = int64(unsafe.Sizeof(""))
	)
	size := header + sample*int64(cap(v.Samples)) + v.blocks.sizeOf() + int64(len(v.SourceKey))
	for k, val := range v.Labels {
		// Each label is in the map, and its name in LabelKeys too.
		size += 3*text + int64(len(k)+len(val))
	}
	for i := range v.Rules {
		size += rule + int64(len(v.Rules[i].Dest))
	}
	return size
}

func (v *TimeSeriesValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return &TimeSeriesValue{
		Samples:           append([]TimeSeriesSample{}, v.Samples...),
		Labels:            maps.Clone(v.Labels),
		LabelKeys:         slices.Clone(v.LabelKeys),
		Retention:         v.Retention,
		DuplicatePolicy:   v.DuplicatePolicy,
		ChunkSize:         v.ChunkSize,
		Uncompressed:      v.Uncompressed,
		IgnoreMaxTimeDiff: v.IgnoreMaxTimeDiff,
		IgnoreMaxValDiff:  v.IgnoreMaxValDiff,
		Rules:             slices.Clone(v.Rules),
		SourceKey:         v.SourceKey,
		blocks:            v.blocks.clone(),
	}
}

// TSDuplicatePolicies are what a sample at a time that has one can do.
var TSDuplicatePolicies = []string{"BLOCK", "FIRST", "LAST", "MIN", "MAX", "SUM"}

// ParseTSDuplicatePolicy returns a policy name in upper case.
func ParseTSDuplicatePolicy(s string) (string, bool) {
	s = strings.ToUpper(s)
	return s, slices.Contains(TSDuplicatePolicies, s)
}

// Policy returns the series' duplicate policy, BLOCK by default.
func (v *TimeSeriesValue) Policy() string {
	if v.DuplicatePolicy == "" || v.DuplicatePolicy == TSNoPolicy {
		return "BLOCK"
	}
	return v.DuplicatePolicy
}

// SetLabels replaces the labels, keeping the order they are given in. A name
// given twice has its last value.
func (v *TimeSeriesValue) SetLabels(names, values []string) {
	v.Labels, v.LabelKeys = make(map[string]string, len(names)), nil
	for i, name := range names {
		if _, again := v.Labels[name]; !again {
			v.LabelKeys = append(v.LabelKeys, name)
		}
		v.Labels[name] = values[i]
	}
}

// LabelList returns the labels as name and value in their order, or by name
// if that order is not known.
func (v *TimeSeriesValue) LabelList() [][2]string {
	names := v.LabelKeys
	if len(names) != len(v.Labels) {
		names = slices.Sorted(maps.Keys(v.Labels))
	}
	list := make([][2]string, len(names))
	for i, name := range names {
		list[i] = [2]string{name, v.Labels[name]}
	}
	return list
}

// search is the index of the first sample at or after ts.
func (v *TimeSeriesValue) search(ts int64) int {
	return sort.Search(len(v.Samples), func(i int) bool { return v.Samples[i].Timestamp >= ts })
}

// Last returns the newest sample.
func (v *TimeSeriesValue) Last() (TimeSeriesSample, bool) {
	if len(v.Samples) == 0 {
		return TimeSeriesSample{}, false
	}
	return v.Samples[len(v.Samples)-1], true
}

// oldest is the earliest time the retention period, counted back from the
// newest sample, covers.
func (v *TimeSeriesValue) oldest() int64 {
	last, ok := v.Last()
	if !ok || v.Retention <= 0 {
		return math.MinInt64
	}
	ret := v.Retention.Milliseconds()
	if last.Timestamp < math.MinInt64+ret {
		return math.MinInt64
	}
	return last.Timestamp - ret
}

// ValidSamples are the samples the retention period covers, oldest first.
// Older ones stay until their chunk is dropped, but only TS.DEL and a save
// see them. The caller holds the lock.
func (v *TimeSeriesValue) ValidSamples() []TimeSeriesSample {
	from := v.oldest()
	if len(v.Samples) == 0 || v.Samples[0].Timestamp >= from {
		return v.Samples
	}
	return v.Samples[v.search(from):]
}

// Range returns the samples with from <= timestamp <= to that the retention
// period covers.
func (v *TimeSeriesValue) Range(from, to int64) []TimeSeriesSample {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.RangeLocked(from, to)
}

func (v *TimeSeriesValue) RangeLocked(from, to int64) []TimeSeriesSample {
	i, j := v.span(max(from, v.oldest()), to)
	return slices.Clone(v.Samples[i:j])
}

// span is where the samples with from <= timestamp <= to lie.
func (v *TimeSeriesValue) span(from, to int64) (i, j int) {
	i, j = v.search(from), len(v.Samples)
	if to < math.MaxInt64 {
		j = v.search(to + 1)
	}
	return i, max(i, j)
}

// SetRetention changes the retention period. Samples past it are dropped
// when a new chunk is made.
func (v *TimeSeriesValue) SetRetention(retention time.Duration) { v.Retention = retention }

// Ignores reports whether IGNORE drops a sample as too close to the newest
// one. It works only where a duplicate would replace the sample. The caller
// holds the lock.
func (v *TimeSeriesValue) Ignores(ts int64, value float64, policy string) bool {
	if policy == "" {
		policy = v.Policy()
	}
	last, ok := v.Last()
	return ok && policy == "LAST" && (v.IgnoreMaxTimeDiff != 0 || v.IgnoreMaxValDiff != 0) &&
		ts >= last.Timestamp && uint64(ts)-uint64(last.Timestamp) <= uint64(max(v.IgnoreMaxTimeDiff, 0)) &&
		math.Abs(value-last.Value) <= v.IgnoreMaxValDiff
}

// Upsert adds a sample under a duplicate policy (the series' own when empty)
// and returns the time TS.ADD replies with. The caller holds the lock.
func (v *TimeSeriesValue) Upsert(ts int64, value float64, policy string) (int64, error) {
	if policy == "" {
		policy = v.Policy()
	}
	if ts < v.oldest() {
		return 0, ErrTSRetention
	}
	if v.Ignores(ts, value, policy) {
		return v.Samples[len(v.Samples)-1].Timestamp, nil
	}
	if i := v.search(ts); i < len(v.Samples) && v.Samples[i].Timestamp == ts {
		kept, ok := tsMerge(policy, v.Samples[i].Value, value)
		if !ok {
			return 0, ErrTSDuplicate
		}
		value = kept
	}
	v.UpsertSample(ts, value)
	return ts, nil
}

// UpsertSample writes a sample, over the one at its time if there is one,
// whatever the retention period and the policy. The caller holds the lock.
func (v *TimeSeriesValue) UpsertSample(ts int64, value float64) {
	s := TimeSeriesSample{Timestamp: ts, Value: value}
	if last, ok := v.Last(); !ok || ts > last.Timestamp {
		v.appendSample(s)
		return
	}
	v.writeSample(s)
}

// tsMerge is the value two samples at one time leave under a policy. A
// number is kept over a NaN where only one of the two stays; they do not
// compare or add up, so the other policies refuse the pair, as BLOCK refuses
// every pair.
func tsMerge(policy string, old, value float64) (float64, bool) {
	oldNaN, newNaN := math.IsNaN(old), math.IsNaN(value)
	switch policy {
	case "FIRST":
		if oldNaN {
			return value, true
		}
		return old, true
	case "LAST":
		if newNaN {
			return old, true
		}
		return value, true
	case "MIN", "MAX", "SUM":
		if oldNaN != newNaN {
			return 0, false
		}
	}
	switch policy {
	case "MIN":
		return min(old, value), true
	case "MAX":
		return max(old, value), true
	case "SUM":
		return old + value, true
	}
	return 0, false
}

// DeleteRange removes the samples with from <= timestamp <= to and returns
// how many there were. The caller holds the lock.
func (v *TimeSeriesValue) DeleteRange(from, to int64) int {
	i, j := v.span(from, to)
	if i == j {
		return 0
	}
	v.blocks = v.divided()
	v.blocks.cut(i, j)
	v.Samples = slices.Delete(v.Samples, i, j)
	return j - i
}

// TSInfo is what TS.INFO tells of the samples the retention period covers,
// and of the chunks.
type TSInfo struct {
	Samples, Memory, First, Last, ChunkCount, ChunkSize int64
}

// Info describes the series. The caller holds the lock.
func (v *TimeSeriesValue) Info() TSInfo {
	valid := v.ValidSamples()
	info := TSInfo{Samples: int64(len(valid)), Memory: v.sizeLocked(),
		ChunkCount: int64(len(v.divided().list)), ChunkSize: v.chunkSize()}
	if len(valid) > 0 {
		info.First, info.Last = valid[0].Timestamp, valid[len(valid)-1].Timestamp
	}
	return info
}

// TSAggregations are the aggregations of rules and queries.
var TSAggregations = []string{"avg", "sum", "min", "max", "range", "count", "first", "last", "std.p", "std.s", "var.p", "var.s", "twa", "countnan", "countall"}

// ParseTSAggregation returns an aggregation name in lower case.
func ParseTSAggregation(s string) (string, bool) {
	s = strings.ToLower(s)
	return s, slices.Contains(TSAggregations, s)
}

// TSValueValid reports whether an aggregation takes a value: countnan only
// NaN, countall all, the others all but NaN.
func TSValueValid(agg string, value float64) bool {
	return agg == "countall" || math.IsNaN(value) == (agg == "countnan")
}

// TSAggregate reduces the samples of one bucket.
func TSAggregate(agg string, samples []TimeSeriesSample) float64 {
	var t TSTally
	for _, s := range samples {
		t.Add(agg, s.Value, s.Timestamp)
	}
	if t.Count > 0 || strings.HasPrefix(agg, "count") || agg == "sum" {
		return t.Result(agg)
	}
	return math.NaN()
}

// TSBucketStart is the start of the bucket ts falls in, buckets being
// counted from align both ways.
func TSBucketStart(ts, bucket, align int64) int64 {
	if ts >= align {
		into := int64((uint64(ts) - uint64(align)) % uint64(bucket))
		return ts - into
	}
	rem := int64((uint64(align) - uint64(ts)) % uint64(bucket))
	if rem == 0 {
		return ts
	}
	return ts - (bucket - rem)
}

// FormatTSValue prints a value as replies show it: the fewest digits that
// read back as the same double. A number below 1 has an exponent, and so has
// one from 2^52 on whose digits end before the units.
func FormatTSValue(f float64) string {
	size := math.Abs(f)
	switch {
	case f != f:
		return "NaN"
	case size > math.MaxFloat64:
		if f < 0 {
			return "-Infinity"
		}
		return "Infinity"
	case f == 0:
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	var room [32]byte
	short := strconv.AppendFloat(room[:0], f, 'e', -1, 64)
	e := slices.Index(short, 'e')
	power, err := strconv.Atoi(string(short[e+1:]))
	if err != nil {
		return string(short)
	}
	digits := e
	if f < 0 {
		digits--
	}
	if digits > 1 {
		digits--
	}
	if size >= 1 && (size < 1<<52 || digits > power) {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return string(strconv.AppendInt(append(short[:e], 'E'), int64(power), 10))
}
