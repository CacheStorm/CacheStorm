package command

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func sameTSRows(a, b []tsRow) bool {
	return slices.EqualFunc(a, b, func(x, y tsRow) bool {
		return x.Timestamp == y.Timestamp && slices.EqualFunc(x.Values, y.Values, func(v, w float64) bool {
			return math.IsNaN(v) && math.IsNaN(w) || math.Abs(v-w) < 1e-9
		})
	})
}

func TestTSBucketsReadTheSameBothWays(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	aggs := []string{"avg", "sum", "min", "max", "count", "first", "last", "std.p", "twa", "countnan", "countall"}
	for range 5000 {
		var all []store.TimeSeriesSample
		for ts := r.Int64N(20); ts < 100; ts += 1 + r.Int64N(25) {
			v := float64(r.IntN(9) - 4)
			if r.IntN(5) == 0 {
				v = math.NaN()
			}
			all = append(all, store.TimeSeriesSample{Timestamp: ts, Value: v})
		}
		q := &tsRangeQuery{from: r.Int64N(60), bucket: 1 + r.Int64N(30), align: r.Int64N(10), empty: r.IntN(2) == 0}
		q.to = q.from + r.Int64N(60)
		var in []store.TimeSeriesSample
		for _, s := range all {
			if s.Timestamp >= q.from && s.Timestamp <= q.to {
				in = append(in, s)
			}
		}
		rows := newTSBuckets(q, aggs, all, in, false).rows()
		back := newTSBuckets(q, aggs, all, in, true).rows()
		for _, reverse := range []bool{false, true} {
			full := rows
			if reverse {
				full = back
			}
			limited := *q
			limited.count = 1 + r.IntN(4)
			if got := newTSBuckets(&limited, aggs, all, in, reverse).rows(); !sameTSRows(got, full[:min(len(full), limited.count)]) {
				t.Fatalf("%+v of %v: COUNT %d gave %v of %v", q, all, limited.count, got, full)
			}
		}
		slices.Reverse(back)
		if !sameTSRows(rows, back) {
			t.Fatalf("%+v of %v:\nforward %v\nreverse %v", q, all, rows, back)
		}
	}
}

func TestTSBucketsWithoutNumbers(t *testing.T) {
	h := newTSHarness(t)
	h.expect("+OK\r\n", "TS.CREATE", "s")
	h.expect("*4\r\n:9\r\n:25\r\n:45\r\n:70\r\n", strings.Fields("TS.MADD s 9 4 s 25 nan s 45 8 s 70 1")...)
	for _, c := range []struct{ query, want string }{
		// The last number before the first bucket is carried into it.
		{"TS.RANGE s 20 39 AGGREGATION last 10 EMPTY", "*2\r\n*2\r\n:20\r\n+4\r\n*2\r\n:30\r\n+4\r\n"},
		{"TS.REVRANGE s 5 12 AGGREGATION last 20 EMPTY", "*1\r\n*2\r\n:0\r\n+4\r\n"},
		{"TS.RANGE s 12 18 AGGREGATION last 20 EMPTY", "*1\r\n*2\r\n:0\r\n+NaN\r\n"},
		// A line over NaN, but not into the next bucket.
		{"TS.RANGE s 18 30 AGGREGATION twa,countnan 9", "*1\r\n*3\r\n:18\r\n+5.5\r\n+1\r\n"},
		{"TS.RANGE s 20 80 AGGREGATION twa 30 EMPTY", "*3\r\n*2\r\n:0\r\n+5.777777777777779\r\n*2\r\n:30\r\n+5.9\r\n*2\r\n:60\r\n+2.4\r\n"},
		// An ALIGN past the start of the range fills like any other.
		{"TS.RANGE s 10 20 ALIGN 15 AGGREGATION count 20 EMPTY", "*2\r\n*2\r\n:0\r\n+0\r\n*2\r\n:15\r\n+0\r\n"},
		{"TS.RANGE s 0 9223372036854775807 AGGREGATION sum 9223372036854775807 EMPTY", "*1\r\n*2\r\n:0\r\n+13\r\n"},
	} {
		h.expect(c.want, strings.Fields(c.query)...)
	}
}

func TestTSBucketsStopAtCount(t *testing.T) {
	all := []store.TimeSeriesSample{{Timestamp: 1, Value: 1}, {Timestamp: math.MaxInt64 - 1, Value: 2}}
	for _, rev := range []bool{false, true} {
		q := &tsRangeQuery{to: math.MaxInt64, bucket: 1, empty: true, count: 3}
		if got := newTSBuckets(q, []string{"last"}, all, all, rev).rows(); len(got) != 3 {
			t.Fatalf("rev %v: %v", rev, got)
		}
	}
}
