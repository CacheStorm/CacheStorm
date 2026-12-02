package command

import (
	"math"

	"github.com/cachestorm/cachestorm/internal/store"
)

// tsAggIter is RedisTimeSeries 8.12's AggregationIterator
// (filter_iterator.c), run over a query's samples in one pass, oldest
// first or newest first. A bucket is finalized when a sample of the next
// one comes; with EMPTY the buckets between get the aggregators' empty
// values, and so do the buckets from the range's start to the first sample
// and from the last sample to the range's end, but only where the series
// has a sample on both sides of them (the range's edges are not filled
// out to nothing). "last" carries the older neighbour's value into an
// empty bucket, and "twa" interpolates one from the samples around it.
// Timestamps are unsigned, as RedisTimeSeries' are.
type tsAggIter struct {
	aggs     []string
	ctx      []*store.TSAggContext
	validPer []bool
	rev      bool
	empty    bool
	hasTwa   bool
	delta    uint64
	align    uint64
	shift    uint64
	// start and end are the query's bounds, before retention.
	start, end uint64
	// all are the series' samples the query's filters keep, whatever
	// the range, that neighbour lookups read.
	all []store.TimeSeriesSample

	aggLast       uint64
	validBucket   bool
	handledSuffix bool
	rows          []tsRow
}

func newTSAggIter(q *tsRangeQuery, aggs []string, all []store.TimeSeriesSample, rev bool) *tsAggIter {
	it := &tsAggIter{
		aggs: aggs, rev: rev, empty: q.empty,
		delta: uint64(q.bucket), align: uint64(q.align), shift: uint64(q.bucketShift()),
		start: uint64(q.from), end: uint64(q.to),
		validPer: make([]bool, len(aggs)),
	}
	for _, s := range all {
		if !math.IsNaN(s.Value) && q.keeps(s) {
			it.all = append(it.all, s)
		}
	}
	for _, agg := range aggs {
		c := &store.TSAggContext{Reverse: rev}
		c.Init()
		if agg == "last" {
			// LastValueCreateContext: no value until a sample comes.
			c.Value = math.NaN()
		}
		it.ctx = append(it.ctx, c)
		if agg == "twa" {
			it.hasTwa = true
		}
	}
	return it
}

func (it *tsAggIter) bucketStart(ts uint64) uint64 {
	return store.TSCalcBucketStart(ts, it.delta, it.align)
}

// nonNegative is max(0, (int64_t)v).
func nonNegative(v uint64) uint64 {
	if int64(v) < 0 {
		return 0
	}
	return v
}

// left returns up to two samples older than ts, the newest first.
func (it *tsAggIter) left(ts uint64) []store.TimeSeriesSample {
	var out []store.TimeSeriesSample
	if ts == 0 {
		return nil
	}
	for i := len(it.all) - 1; i >= 0 && len(out) < 2; i-- {
		if uint64(it.all[i].Timestamp) <= ts-1 {
			out = append(out, it.all[i])
		}
	}
	return out
}

// right returns up to two samples at or after ts, the oldest first.
func (it *tsAggIter) right(ts uint64) []store.TimeSeriesSample {
	var out []store.TimeSeriesSample
	if ts == math.MaxUint64 {
		return nil
	}
	for i := 0; i < len(it.all) && len(out) < 2; i++ {
		if uint64(it.all[i].Timestamp) >= ts {
			out = append(out, it.all[i])
		}
	}
	return out
}

func twaTA(rev bool, bucketStart, bucketEnd, rangeStart, rangeEnd uint64) uint64 {
	if !rev {
		return max(bucketStart, rangeStart)
	}
	return min(bucketEnd, rangeEnd)
}

func twaTB(rev bool, bucketStart, bucketEnd, rangeStart, rangeEnd uint64) uint64 {
	if !rev {
		return min(bucketEnd, rangeEnd)
	}
	return max(bucketStart, rangeStart)
}

// twaEmptyValue is twa_calc_empty_bucket_val: an empty bucket's time
// weighted average from its neighbours, NaN when no neighbour reaches it.
func twaEmptyValue(ta, tb uint64, before, after []store.TimeSeriesSample) float64 {
	empty, both := true, false
	if len(before) > 1 {
		d := uint64(before[0].Timestamp - before[1].Timestamp)
		if uint64(before[0].Timestamp)+d > ta {
			empty = false
		}
	}
	if len(after) > 1 {
		d := uint64(after[1].Timestamp - after[0].Timestamp)
		if tb+d > uint64(after[0].Timestamp) {
			empty = false
		}
	}
	if len(after) != 0 && len(before) != 0 {
		empty, both = false, true
	}
	switch {
	case empty:
		return math.NaN()
	case both:
		b, a := before[0], after[0]
		dv := a.Value - b.Value
		dt := float64(uint64(a.Timestamp) - uint64(b.Timestamp))
		va := b.Value + float64(ta-uint64(b.Timestamp))*dv/dt
		vb := b.Value + float64(tb-uint64(b.Timestamp))*dv/dt
		return (va + vb) / 2.0
	case len(after) > 1:
		d := uint64(after[1].Timestamp - after[0].Timestamp)
		if tb+d/2 <= uint64(after[0].Timestamp) {
			return math.NaN()
		}
		return after[0].Value
	}
	d := uint64(before[0].Timestamp - before[1].Timestamp)
	if uint64(before[0].Timestamp)+d/2 <= ta {
		return math.NaN()
	}
	return before[0].Value
}

// twaBucketValue is twa_compute_empty_bucket_value, for a bucket of no
// valid sample.
func (it *tsAggIter) twaBucketValue(bucket uint64) float64 {
	ta := twaTA(false, bucket, bucket+it.delta, it.start, it.end)
	tb := twaTB(false, bucket, bucket+it.delta, it.start, it.end)
	return twaEmptyValue(ta, tb, it.left(ta), it.right(tb))
}

// emptyValue is an aggregator's finalizeEmpty.
func (it *tsAggIter) emptyValue(a int) float64 {
	switch it.aggs[a] {
	case "sum", "count", "countnan", "countall":
		return 0
	case "last":
		return it.ctx[a].Value
	}
	return math.NaN()
}

func (it *tsAggIter) resetAll() {
	for a, agg := range it.aggs {
		it.ctx[a].ResetFor(agg)
		it.validPer[a] = false
	}
	it.validBucket = false
}

// finalizeBucket is finalizeBucket: the current bucket's row, unless it
// had no valid sample and EMPTY is off.
func (it *tsAggIter) finalizeBucket(reset bool) (tsRow, bool) {
	if !it.validBucket && !it.empty {
		it.resetAll()
		return tsRow{}, false
	}
	row := tsRow{Timestamp: int64(it.aggLast + it.shift), Values: make([]float64, len(it.aggs))}
	twa, twaDone := 0.0, false
	for a, agg := range it.aggs {
		switch {
		case it.validBucket && it.validPer[a]:
			row.Values[a], _ = it.ctx[a].Finalize(agg)
		case agg == "twa":
			if !twaDone {
				twa, twaDone = it.twaBucketValue(it.aggLast), true
			}
			row.Values[a] = twa
		default:
			row.Values[a] = it.emptyValue(a)
		}
	}
	if reset {
		it.resetAll()
	} else {
		for a := range it.validPer {
			it.validPer[a] = false
		}
		it.validBucket = false
	}
	return row, true
}

// seedLOCF is seed_locf_for_empty_gap: "last" carries the newest sample
// older than the gap into it.
func (it *tsAggIter) seedLOCF(lowest uint64) {
	for a, agg := range it.aggs {
		if agg != "last" || !it.rev && !math.IsNaN(it.ctx[a].Value) {
			continue
		}
		if older := it.left(lowest); len(older) > 0 {
			it.ctx[a].Value, it.ctx[a].TS = older[0].Value, uint64(older[0].Timestamp)
		} else {
			it.ctx[a].Value, it.ctx[a].TS = math.NaN(), 0
		}
	}
}

// fill is fillEmptyBuckets: the empty buckets from first to last, in the
// query's order. An edge run (edge) is dropped when the series has no
// sample on one side of it. It reports false where RedisTimeSeries fails
// and ends the reply.
func (it *tsAggIter) fill(first, last uint64, edge bool) bool {
	if it.rev {
		first, last = last, first
	}
	if last < first || (last-first)%it.delta != 0 {
		return false
	}
	n := (last-first)/it.delta + 1
	cur := first
	if it.rev {
		cur = last
	}
	ta0 := twaTA(false, cur, cur+it.delta, it.start, it.end)
	before, after := it.left(ta0), it.right(ta0)
	if edge && (len(before) == 0 || len(after) == 0) {
		return true
	}
	it.seedLOCF(first)
	for range n {
		row := tsRow{Timestamp: int64(cur + it.shift), Values: make([]float64, len(it.aggs))}
		ta := twaTA(false, cur, cur+it.delta, it.start, it.end)
		tb := twaTB(false, cur, cur+it.delta, it.start, it.end)
		for a, agg := range it.aggs {
			if agg == "twa" {
				row.Values[a] = twaEmptyValue(ta, tb, before, after)
			} else {
				row.Values[a] = it.emptyValue(a)
			}
		}
		it.rows = append(it.rows, row)
		if it.rev {
			cur -= it.delta
		} else {
			cur += it.delta
		}
	}
	return true
}

func (it *tsAggIter) twaBucketParams(ta, tb uint64) {
	for a, agg := range it.aggs {
		if agg == "twa" {
			it.ctx[a].TwaBucket(ta, tb)
		}
	}
}

// run aggregates in, the query's samples in its order, into rows.
func (it *tsAggIter) run(in []store.TimeSeriesSample) []tsRow {
	if len(in) == 0 {
		if it.empty {
			first, last := it.bucketStart(it.start), it.bucketStart(it.end)
			if it.rev {
				first, last = last, first
			}
			it.fill(first, last, true)
		}
		return it.rows
	}
	if it.empty {
		// agg_iter_apply_empty_prefix
		first := it.bucketStart(it.start)
		if it.rev {
			first = it.bucketStart(it.end)
		}
		last := it.bucketStart(uint64(in[0].Timestamp))
		var has bool
		if !it.rev {
			has = first < last
			last = nonNegative(last - it.delta)
		} else {
			last += it.delta
			has = first >= last
		}
		if has && !it.fill(first, last, true) {
			return it.rows
		}
	}
	// agg_iter_init_if_needed
	init := uint64(in[0].Timestamp)
	it.aggLast = it.bucketStart(init)
	if it.hasTwa {
		bs, be := nonNegative(it.aggLast), it.aggLast+it.delta
		ta := twaTA(it.rev, bs, be, it.start, it.end)
		tb := twaTB(it.rev, bs, be, it.start, it.end)
		if !it.rev {
			it.twaBucketParams(ta, tb)
		} else {
			it.twaBucketParams(tb, ta)
		}
		if it.rev || init != 0 {
			var prev []store.TimeSeriesSample
			if !it.rev {
				prev = it.left(init)
			} else {
				prev = it.right(init + 1)
			}
			if len(prev) > 0 {
				for a, agg := range it.aggs {
					if agg == "twa" {
						it.ctx[a].TwaPrev(prev[0].Value, uint64(prev[0].Timestamp))
					}
				}
			}
		}
	}
	scope := it.aggLast + it.delta
	it.aggLast = nonNegative(it.aggLast)
	type twaLast struct {
		value float64
		ts    uint64
		valid bool
	}
	lasts := make([]twaLast, len(it.aggs))
	for _, s := range in {
		ts := uint64(s.Timestamp)
		if !it.rev && ts >= scope || it.rev && ts < it.aggLast {
			// agg_iter_general_on_bucket_boundary
			for a, agg := range it.aggs {
				if agg == "twa" && !math.IsNaN(s.Value) {
					it.ctx[a].TwaNext(s.Value, ts)
				}
				if agg == "twa" {
					lasts[a] = twaLast{it.ctx[a].PrevValue, it.ctx[a].PrevTS, it.validPer[a]}
				}
			}
			if row, ok := it.finalizeBucket(true); ok {
				it.rows = append(it.rows, row)
			}
			it.aggLast = it.bucketStart(ts)
			if it.empty {
				var first, last uint64
				var has bool
				if it.rev {
					first = nonNegative(scope - 2*it.delta)
					last = it.aggLast + it.delta
					has = scope >= last+2*it.delta
				} else {
					first = scope
					has = first < it.aggLast
					last = nonNegative(it.aggLast - it.delta)
				}
				if has && !it.fill(first, last, false) {
					return it.rows
				}
			}
			scope = it.aggLast + it.delta
			it.aggLast = nonNegative(it.aggLast)
			if it.hasTwa {
				tb := twaTB(it.rev, it.aggLast, scope, it.start, it.end)
				for a, agg := range it.aggs {
					if agg != "twa" {
						continue
					}
					if lasts[a].valid && !math.IsNaN(lasts[a].value) {
						it.ctx[a].TwaPrev(lasts[a].value, lasts[a].ts)
					}
					if !it.rev {
						it.ctx[a].TwaBucket(it.aggLast, tb)
					} else {
						it.ctx[a].TwaBucket(tb, scope)
					}
				}
			}
		}
		for a, agg := range it.aggs {
			if store.TSValueValid(agg, s.Value) {
				it.ctx[a].Add(agg, s.Value, ts)
				it.validBucket = true
				it.validPer[a] = true
			}
		}
	}
	// agg_iter_finalize
	for a, agg := range it.aggs {
		if agg != "twa" {
			continue
		}
		last := it.ctx[a].PrevTS
		if it.rev && last == 0 {
			continue
		}
		var next []store.TimeSeriesSample
		if !it.rev {
			next = it.right(last + 1)
		} else {
			next = it.left(last)
		}
		if len(next) > 0 {
			it.ctx[a].TwaNext(next[0].Value, uint64(next[0].Timestamp))
		}
	}
	row, ok := it.finalizeBucket(false)
	if !ok {
		return it.rows
	}
	n := len(it.rows)
	it.rows = append(it.rows, row)
	if it.empty && !it.handledSuffix {
		it.handledSuffix = true
		last := it.bucketStart(it.end)
		if it.rev {
			last = it.bucketStart(it.start)
		}
		first := it.bucketStart(it.aggLast)
		var has bool
		if it.rev {
			has = first > last
			first = nonNegative(first - it.delta)
		} else {
			has = first < last
			first += it.delta
		}
		if has && !it.fill(first, last, true) {
			// The reply ends without the last bucket either.
			it.rows = it.rows[:n]
		}
	}
	return it.rows
}
