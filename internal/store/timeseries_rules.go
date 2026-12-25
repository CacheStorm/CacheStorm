package store

import (
	"math"
	"math/big"
	"sort"
)

// TSTally aggregates the samples of a bucket one at a time. A compaction
// rule keeps one for its open bucket, and Redis reads it from a snapshot, so
// it holds what each aggregation needs and no samples.
type TSTally struct {
	// Count is how many samples it took, those the aggregation leaves out
	// aside.
	Count uint64
	// Sum and Squares are the sums of the samples and of their squares.
	Sum, Squares float64
	// Averaged is set when the sum of an average became too large: Sum is
	// then the average itself.
	Averaged  bool
	Low, High float64
	// Value is the first or the last sample, and At its timestamp.
	Value float64
	At    int64
	Line  TSLine
}

// TSLine is the line through the samples of a bucket, whose mean height twa
// gives. It starts and ends at the bucket's edges where the samples next to
// the bucket tell its height there, and at the samples otherwise.
type TSLine struct {
	// Area is the area under the line between From and To.
	Area     float64
	From, To int64
	// Value and At are the last sample: of the bucket or, while that has
	// none and Follows is set, before it.
	Value   float64
	At      int64
	Follows bool
}

// TSLineAt is the height at a time of the line through two samples.
func TSLineAt(a, b TimeSeriesSample, at int64) float64 {
	return a.Value + (b.Value-a.Value)*float64(at-a.Timestamp)/float64(b.Timestamp-a.Timestamp)
}

func (l *TSLine) last() TimeSeriesSample { return TimeSeriesSample{Timestamp: l.At, Value: l.Value} }

// follow starts the line of the bucket at start, which s comes before.
func (l *TSLine) follow(s TimeSeriesSample, start int64) {
	*l = TSLine{From: start, To: start, Value: s.Value, At: s.Timestamp, Follows: true}
}

// to draws the line on to a sample.
func (l *TSLine) to(s TimeSeriesSample, first bool) {
	switch {
	case !first:
		l.draw(l.last(), s)
	case l.Follows:
		l.draw(TimeSeriesSample{Timestamp: l.From, Value: TSLineAt(l.last(), s, l.From)}, s)
	default:
		l.From, l.To = s.Timestamp, s.Timestamp
	}
	l.Value, l.At = s.Value, s.Timestamp
}

// edge draws the line on to the end of the bucket, on the way to the next
// sample.
func (l *TSLine) edge(next TimeSeriesSample, end int64) {
	l.draw(l.last(), TimeSeriesSample{Timestamp: end, Value: TSLineAt(l.last(), next, end)})
}

func (l *TSLine) draw(a, b TimeSeriesSample) {
	area := (a.Value + b.Value) / 2 * float64(b.Timestamp-a.Timestamp)
	l.Area += area
	l.To = b.Timestamp
}

func (l *TSLine) mean() float64 {
	if l.From == l.To {
		return l.Value
	}
	return l.Area / float64(l.To-l.From)
}

// Add takes a sample.
func (t *TSTally) Add(agg string, value float64, at int64) {
	first := t.Count == 0
	t.Count++
	switch agg {
	case "sum":
		t.Sum += value
	case "avg":
		t.average(value)
	case "min", "max", "range":
		if first {
			t.Low, t.High = value, value
		}
		t.Low, t.High = min(t.Low, value), max(t.High, value)
	case "std.p", "std.s", "var.p", "var.s":
		square := value * value
		t.Sum += value
		t.Squares += square
	case "first":
		if first || at < t.At {
			t.Value, t.At = value, at
		}
	case "last":
		if first || at >= t.At {
			t.Value, t.At = value, at
		}
	case "twa":
		t.Line.to(TimeSeriesSample{Timestamp: at, Value: value}, first)
	}
}

// average adds a sample to the sum or, once that would leave the range of a
// double, to the average. That one is computed with the 64 bits of
// precision Redis has on x86-64.
func (t *TSTally) average(value float64) {
	if !t.Averaged {
		if sum := t.Sum + value; !math.IsInf(sum, 0) {
			t.Sum = sum
			return
		}
	}
	wide := func(f float64) *big.Float { return new(big.Float).SetPrec(64).SetFloat64(f) }
	n := wide(float64(t.Count))
	before := wide(float64(t.Count - 1))
	average := wide(t.Sum)
	if !t.Averaged {
		t.Averaged = true
		average.Quo(average, before)
	}
	average.Quo(average, before.Quo(n, before))
	average.Add(average, n.Quo(wide(value), n))
	t.Sum, _ = average.Float64()
}

// Result is the aggregate of the samples taken so far. TS.GET LATEST shows
// it of a bucket without any, too.
func (t *TSTally) Result(agg string) float64 {
	n := float64(t.Count)
	switch agg {
	case "count", "countnan", "countall":
		return n
	case "sum":
		return t.Sum
	case "first", "last":
		return t.Value
	case "twa":
		return t.Line.mean()
	}
	low, high := t.Extremes()
	switch agg {
	case "min":
		return low
	case "max":
		return high
	case "range":
		return high - low
	}
	if t.Count == 0 {
		return 0
	}
	if agg == "avg" {
		if t.Averaged {
			return t.Sum
		}
		return t.Sum / n
	}

	mean := t.Sum / n
	variance := (t.Squares - 2*t.Sum*t.Sum/n + mean*mean*n) / n
	switch {
	case agg == "var.p" || agg == "std.p":
	case t.Count == 1:
		variance = 0
	default:
		variance = variance * n / (n - 1)
	}
	if agg == "std.p" || agg == "std.s" {
		return math.Sqrt(max(variance, 0))
	}
	return variance
}

// Extremes are the least and the greatest sample; without one they are the
// other way round, as far apart as can be.
func (t *TSTally) Extremes() (low, high float64) {
	if t.Count == 0 {
		return math.MaxFloat64, -math.MaxFloat64
	}
	return t.Low, t.High
}

// NextBucket makes t the tally of a bucket that starts at start. It goes on
// from what the last one ended with: last its value, and twa its line.
func (t *TSTally) NextBucket(agg string, start int64) {
	old := *t
	*t = TSTally{}
	switch {
	case agg == "last":
		t.Value = old.Value
	case agg == "twa" && old.Count > 0:
		t.Line.follow(old.Line.last(), start)
	}
}

// bucket is where the bucket of a time starts, a start before zero counting
// as zero, and where it ends.
func (r *TSRule) bucket(at int64) (start, end int64) {
	start = TSBucketStart(at, r.Bucket, r.Align)
	if end = start + r.Bucket; end < start {
		end = math.MaxInt64
	}
	return max(start, 0), end
}

// BucketOf is where the bucket of a time starts.
func (r *TSRule) BucketOf(at int64) int64 {
	start, _ := r.bucket(at)
	return start
}

// OpenEnd is where the open bucket ends.
func (r *TSRule) OpenEnd() int64 {
	_, end := r.bucket(r.Start)
	return end
}

// Feed gives the rule a sample newer than all before. If that is past the
// open bucket, the bucket is closed: Feed returns its start and its
// aggregate, and closed is true, if it had a sample to aggregate.
func (r *TSRule) Feed(at int64, value float64) (bucket int64, agg float64, closed bool) {
	start, _ := r.bucket(at)
	valid := TSValueValid(r.Aggregation, value)
	if !r.Started {
		r.Started, r.Start, r.Open = true, start, TSTally{}
		if r.Aggregation == "last" {
			r.Open.Value = math.NaN()
		}
	} else if start > r.Start {
		bucket, closed = r.Start, r.Open.Count > 0
		if closed {
			if r.Aggregation == "twa" && valid {
				r.Open.Line.edge(TimeSeriesSample{Timestamp: at, Value: value}, r.OpenEnd())
			}
			agg = r.Open.Result(r.Aggregation)
		}
		r.Open.NextBucket(r.Aggregation, start)
		r.Start = start
	}
	if valid {
		r.Open.Add(r.Aggregation, value, at)
	}
	return bucket, agg, closed
}

// Tally aggregates the samples of a rule's bucket, from start and before
// end, that the retention period covers. For twa its line reaches the
// sample before them. The caller holds the lock.
func (v *TimeSeriesValue) Tally(agg string, start, end int64) TSTally {
	var t TSTally
	samples := v.ValidSamples()
	from := sort.Search(len(samples), func(i int) bool { return samples[i].Timestamp >= start })
	to := from + sort.Search(len(samples)-from, func(i int) bool { return samples[from+i].Timestamp >= end })
	if agg == "twa" && from > 0 && !math.IsNaN(samples[from-1].Value) {
		t.Line.follow(samples[from-1], start)
	}
	for _, s := range samples[from:to] {
		if TSValueValid(agg, s.Value) {
			t.Add(agg, s.Value, s.Timestamp)
		}
	}
	return t
}

// ClosedValue is the aggregate of a closed bucket of a rule, computed again.
// It is false if there is nothing to aggregate. The caller holds the lock.
func (v *TimeSeriesValue) ClosedValue(r *TSRule, at int64) (float64, bool) {
	start, end := r.bucket(at)
	t := v.Tally(r.Aggregation, start, end)
	if t.Count == 0 {
		return 0, false
	}
	if r.Aggregation == "twa" {
		samples := v.ValidSamples()
		next := sort.Search(len(samples), func(i int) bool { return samples[i].Timestamp >= end })
		if next < len(samples) && !math.IsNaN(samples[next].Value) {
			t.Line.edge(samples[next], end)
		}
	}
	return t.Result(r.Aggregation), true
}

// Reopen makes the bucket of a time the open bucket of a rule, with the
// samples the series has in it. The caller holds the lock.
func (v *TimeSeriesValue) Reopen(r *TSRule, at int64) {
	start, end := r.bucket(at)
	r.Started, r.Start, r.Open = true, start, v.Tally(r.Aggregation, start, end)
}
