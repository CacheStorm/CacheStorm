package store

import (
	"math"
	"testing"
)

// The expected texts were taken from Redis 8.2's RedisTimeSeries.
func TestTSAvgOverflowMatchesRedis(t *testing.T) {
	var samples []TimeSeriesSample
	for i, v := range []float64{1.5e308, 1.7e308, -1e308, 1.6e308, math.MaxFloat64, 3, 1.1e308, 1.7e308, 1.7e308} {
		samples = append(samples, TimeSeriesSample{Timestamp: int64(i + 1), Value: v})
	}
	for _, c := range []struct {
		from, to int
		want     string
	}{{0, 9, "1.1219659038735906E308"}, {3, 7, "1.1244232837155789E308"}, {2, 5, "7.992310449541052E307"}, {5, 8, "9.333333333333332E307"}} {
		if got := FormatTSValue(TSAggregate("avg", samples[c.from:c.to])); got != c.want {
			t.Errorf("avg of %d..%d = %s, Redis %s", c.from, c.to, got, c.want)
		}
	}
}

func TestFormatTSValueLargeNumbers(t *testing.T) {
	for in, want := range map[float64]string{
		1758894235889692000: "1.758894235889692E18", -1403191434225110500: "-1.4031914342251105E18",
		1 << 53: "9007199254740992", 4503599627370500: "4.5035996273705E15", math.Inf(1): "Infinity",
	} {
		if got := FormatTSValue(in); got != want {
			t.Errorf("FormatTSValue(%v) = %s, want %s", in, got, want)
		}
	}
}

// TestTSRuleFeedTwaMatchesRange closes twa buckets as a range query
// aggregates them.
func TestTSRuleFeedTwaMatchesRange(t *testing.T) {
	r := TSRule{Dest: "d", Aggregation: "twa", Bucket: 10, Align: 3}
	v := NewTimeSeriesValue(0)
	var closed []TimeSeriesSample
	for i, ts := range []int64{1, 4, 9, 15, 16, 40, 41, 55} {
		val := float64(i*i) - 3
		v.Upsert(ts, val, "") //nolint:errcheck
		if start, agg, ok := r.Feed(ts, val); ok {
			closed = append(closed, TimeSeriesSample{Timestamp: start, Value: agg})
		}
	}
	for _, c := range closed {
		want, _ := v.ClosedValue(&r, c.Timestamp)
		if c.Timestamp > 0 && math.Float64bits(c.Value) != math.Float64bits(want) {
			t.Fatalf("bucket %d: fed %v, recomputed %v", c.Timestamp, c.Value, want)
		}
	}
}

// The variances Redis 8.12 gives, to the last bit.
func TestTSVarianceMatchesRedis(t *testing.T) {
	for _, c := range []struct {
		values []float64
		want   float64
	}{
		{[]float64{772910.5599358932, -0.13033584567379297, 3.1}, 132752986307.925},
		{[]float64{0.22095603274491682, 7.3, -0.11654254618785503}, 11.692430235614092},
		{[]float64{851523.759584596, 2.7, -0.25861573448985864, 1, 687618.9346910947}, 144823669421.55252},
	} {
		var tally TSTally
		for i, v := range c.values {
			tally.Add("var.p", v, int64(i))
		}
		if got := tally.Result("var.p"); got != c.want {
			t.Errorf("var.p of %v = %v, want %v", c.values, got, c.want)
		}
	}
}
