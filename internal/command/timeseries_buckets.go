package command

import (
	"math"
	"slices"
	"sort"

	"github.com/cachestorm/cachestorm/internal/store"
)

// tsBuckets divides the samples of an aggregated query into buckets. Every
// bucket is worked out by itself, so they can be read in either direction.
type tsBuckets struct {
	q    *tsRangeQuery
	aggs []string
	rev  bool
	// samples are those the query covers, oldest first.
	samples []store.TimeSeriesSample
	// before and after are the numbers of the series, past the query's
	// filters, next to its range: what buckets on its edges lean on.
	before, after *store.TimeSeriesSample
	// carried is the last number before the first bucket, which last gives
	// until there is a newer one.
	carried *store.TimeSeriesSample
	series  []store.TimeSeriesSample
}

func newTSBuckets(q *tsRangeQuery, aggs []string, all, samples []store.TimeSeriesSample, rev bool) *tsBuckets {
	first := sort.Search(len(all), func(i int) bool { return all[i].Timestamp >= q.from })
	end := sort.Search(len(all), func(i int) bool { return all[i].Timestamp > q.to })
	b := &tsBuckets{q: q, aggs: aggs, rev: rev, samples: samples, series: all}
	b.before = b.lastBefore(first)
	for i := max(first, end); i < len(all) && b.after == nil; i++ {
		if !math.IsNaN(all[i].Value) && q.keeps(all[i]) {
			b.after = &all[i]
		}
	}
	return b
}

// lastBefore returns the last number before series[i] that the query keeps.
func (b *tsBuckets) lastBefore(i int) *store.TimeSeriesSample {
	for i--; i >= 0; i-- {
		if s := &b.series[i]; !math.IsNaN(s.Value) && b.q.keeps(*s) {
			return s
		}
	}
	return nil
}

func (b *tsBuckets) start(ts int64) int64 {
	return store.TSBucketStart(ts, b.q.bucket, b.q.align)
}

// rows returns the buckets in the query's order, up to its COUNT: those with a
// sample some aggregator takes, and with EMPTY all between them, from the
// start of the range if the series has samples before it, and to its end if it
// has samples after it.
func (b *tsBuckets) rows() []tsRow {
	n := len(b.samples)
	numbers := slices.ContainsFunc(b.samples, func(s store.TimeSeriesSample) bool { return !math.IsNaN(s.Value) })
	fromStart := b.q.empty && b.before != nil && (numbers || b.after != nil)
	toEnd := b.q.empty && b.after != nil && (numbers || b.before != nil)
	if n == 0 && !fromStart {
		return nil
	}
	var first, last int64
	if n > 0 {
		first, last = b.start(b.samples[0].Timestamp), b.start(b.samples[n-1].Timestamp)
	}
	if fromStart {
		first = b.start(b.q.from)
	}
	if toEnd {
		last = b.start(b.q.to)
	}
	b.carried = b.lastBefore(sort.Search(len(b.series), func(i int) bool { return b.series[i].Timestamp >= first }))

	var out []tsRow
	add := func(bucket int64, lo, hi int) bool {
		if row, ok := b.row(bucket, lo, hi); ok {
			out = append(out, row)
		}
		return b.q.count <= 0 || len(out) < b.q.count
	}
	if b.rev {
		for bucket, hi := last, n; bucket >= first; {
			lo := hi
			for lo > 0 && b.samples[lo-1].Timestamp >= bucket {
				lo--
			}
			if !add(bucket, lo, hi) || uint64(bucket)-uint64(first) < uint64(b.q.bucket) {
				break
			}
			hi = lo
			if !b.q.empty {
				if hi == 0 {
					break
				}
				bucket = b.start(b.samples[hi-1].Timestamp)
			} else {
				bucket -= b.q.bucket
			}
		}
		return out
	}
	for bucket, lo := first, 0; bucket <= last; {
		hi := lo
		for hi < n && tsWithinBucket(b.samples[hi].Timestamp, bucket, b.q.bucket) {
			hi++
		}
		if !add(bucket, lo, hi) || uint64(last)-uint64(bucket) < uint64(b.q.bucket) {
			break
		}
		lo = hi
		if !b.q.empty {
			if lo == n {
				break
			}
			bucket = b.start(b.samples[lo].Timestamp)
		} else {
			bucket += b.q.bucket
		}
	}
	return out
}

func tsWithinBucket(ts, bucket, width int64) bool {
	return ts >= bucket && uint64(ts)-uint64(bucket) < uint64(width)
}

// row aggregates samples[lo:hi], the ones in a bucket.
func (b *tsBuckets) row(bucket int64, lo, hi int) (tsRow, bool) {
	found := b.q.empty
	values := make([]float64, len(b.aggs))
	for i, agg := range b.aggs {
		var t store.TSTally
		for j := lo; j < hi; j++ {
			s := b.samples[j]
			if b.rev {
				s = b.samples[lo+hi-1-j]
			}
			if store.TSValueValid(agg, s.Value) {
				t.Add(agg, s.Value, s.Timestamp)
			}
		}
		found = found || t.Count > 0
		switch {
		case agg == "twa":
			values[i] = b.timeWeighted(bucket, lo, hi)
		case t.Count > 0:
			values[i] = t.Result(agg)
		case agg == "last":
			values[i] = math.NaN()
			if s := b.older(lo, true); s != nil && s != b.before {
				values[i] = s.Value
			} else if b.carried != nil {
				values[i] = b.carried.Value
			}
		default:
			values[i] = store.TSAggregate(agg, nil)
		}
	}
	return tsRow{Timestamp: max(0, bucket) + b.q.bucketShift(), Values: values}, found
}

// older returns the last number before samples[i], and younger the first from
// it on. If through is not set they stop at a bucket without a number.
func (b *tsBuckets) older(i int, through bool) *store.TimeSeriesSample {
	for i--; i >= 0; i-- {
		if s := &b.samples[i]; !math.IsNaN(s.Value) {
			return s
		} else if start := b.start(s.Timestamp); !through && (i == 0 || b.samples[i-1].Timestamp < start) && !b.hasNumber(i, start) {
			return nil
		}
	}
	return b.before
}

func (b *tsBuckets) younger(i int, through bool) *store.TimeSeriesSample {
	for first := i; i < len(b.samples); i++ {
		s := &b.samples[i]
		if !math.IsNaN(s.Value) {
			return s
		}
		if start := b.start(s.Timestamp); !through && (i == first || b.samples[i-1].Timestamp < start) && !b.hasNumber(i, start) {
			return nil
		}
	}
	return b.after
}

// hasNumber reports whether the bucket that starts at start, and whose first
// sample is samples[i], has a number.
func (b *tsBuckets) hasNumber(i int, start int64) bool {
	for ; i < len(b.samples) && tsWithinBucket(b.samples[i].Timestamp, start, b.q.bucket); i++ {
		if !math.IsNaN(b.samples[i].Value) {
			return true
		}
	}
	return false
}

// timeWeighted returns the mean of the line through the samples over the part
// of a bucket in the query's range. The line comes from the last number before
// the bucket and goes on to the first after it, unless a bucket with only NaN
// is between. A bucket without a number gets the mean of the line that passes
// over it.
func (b *tsBuckets) timeWeighted(bucket int64, lo, hi int) float64 {
	from, to := max(0, bucket, b.q.from), b.q.to
	if to >= bucket && uint64(to)-uint64(bucket) > uint64(b.q.bucket) {
		to = bucket + b.q.bucket
	}
	var line []store.TimeSeriesSample
	for _, s := range b.samples[lo:hi] {
		if !math.IsNaN(s.Value) {
			line = append(line, s)
		}
	}
	if len(line) == 0 {
		left, right := b.older(lo, true), b.younger(hi, true)
		if left == nil || right == nil {
			return math.NaN()
		}
		return (store.TSLineAt(*left, *right, from) + store.TSLineAt(*left, *right, to)) / 2
	}
	start, end := line[0], line[len(line)-1]
	if s := b.older(lo, false); s != nil && from < start.Timestamp {
		line = append([]store.TimeSeriesSample{{Timestamp: from, Value: store.TSLineAt(*s, start, from)}}, line...)
	}
	if s := b.younger(hi, false); s != nil && to > end.Timestamp {
		line = append(line, store.TimeSeriesSample{Timestamp: to, Value: store.TSLineAt(end, *s, to)})
	}
	if len(line) == 1 {
		return line[0].Value
	}
	if b.rev {
		slices.Reverse(line)
	}
	area := 0.0
	for i := 1; i < len(line); i++ {
		area += (line[i-1].Value + line[i].Value) / 2 * math.Abs(float64(line[i].Timestamp-line[i-1].Timestamp))
	}
	return area / math.Abs(float64(line[len(line)-1].Timestamp-line[0].Timestamp))
}
