package server

import "testing"

// RedisTimeSeries 8.10's NaN samples, countnan/countall, aggregator lists
// and the references a deleted series leaves. The replies are Redis
// 8.10.3's.
func TestTimeSeriesNaN(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	steps := [][]string{
		{"1", "TS.ADD", "x", "1", "nan"},
		{"5", "TS.ADD", "x", "5", "-NaN"},
		{"12", "TS.ADD", "x", "12", "4"},
		{"15", "TS.ADD", "x", "15", "+nan"},
		{"31", "TS.ADD", "x", "31", "nan"},
		{"ERR:ERR TSDB: invalid value", "TS.ADD", "x", "32", "inf"},
		{"[[1 NaN] [5 NaN] [12 4] [15 NaN] [31 NaN]]", "TS.RANGE", "x", "-", "+"},
		{"[31 NaN]", "TS.GET", "x"},
		{"[[10 4]]", "TS.RANGE", "x", "0", "40", "AGGREGATION", "avg", "10"},
		{"[[0 2] [10 1] [30 1]]", "TS.RANGE", "x", "0", "40", "AGGREGATION", "countnan", "10"},
		{"[[0 2 0 NaN] [10 2 4 4] [30 1 0 4]]", "TS.RANGE", "x", "0", "40", "AGGREGATION", "countall,sum,last", "10"},
		{"ERR:ERR TSDB: Empty aggregation type in list", "TS.RANGE", "x", "0", "40", "AGGREGATION", "avg,", "10"},
		{"ERR:ERR TSDB: Too many aggregation types", "TS.RANGE", "x", "0", "40", "AGGREGATION", "avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg,avg", "10"},
		{"[[12 4]]", "TS.RANGE", "x", "-", "+", "FILTER_BY_VALUE", "-100", "100"},
		{"ERR:ERR TSDB: cannot increment/decrement NaN value", "TS.INCRBY", "x", "1", "TIMESTAMP", "40"},
		{"ERR:ERR TSDB: invalid increase/decrease value", "TS.INCRBY", "x", "nan", "TIMESTAMP", "41"},

		{"OK", "TS.CREATE", "m", "DUPLICATE_POLICY", "MAX"},
		{"1", "TS.ADD", "m", "1", "5"},
		{"ERR:ERR TSDB: Error at upsert, update is not supported when DUPLICATE_POLICY is set to BLOCK mode, or either current or new value is NaN and DUPLICATE_POLICY is MAX/MIN/SUM", "TS.ADD", "m", "1", "nan"},
		{"1", "TS.ADD", "m", "1", "7"},
		{"OK", "TS.CREATE", "l", "DUPLICATE_POLICY", "LAST"},
		{"1", "TS.ADD", "l", "1", "5"},
		{"1", "TS.ADD", "l", "1", "nan"},
		{"[[1 5]]", "TS.RANGE", "l", "-", "+"},

		{"OK", "TS.CREATE", "g1", "LABELS", "g", "a"},
		{"OK", "TS.CREATE", "g2", "LABELS", "g", "a"},
		{"1", "TS.ADD", "g1", "1", "1"},
		{"2", "TS.ADD", "g1", "2", "nan"},
		{"1", "TS.ADD", "g2", "1", "nan"},
		{"2", "TS.ADD", "g2", "2", "nan"},
		{"[[g=a [] [[1 1] [2 NaN]]]]", "TS.MRANGE", "-", "+", "FILTER", "g=a", "GROUPBY", "g", "REDUCE", "sum"},
		{"[[g=a [] [[1 1] [2 0]]]]", "TS.MRANGE", "-", "+", "FILTER", "g=a", "GROUPBY", "g", "REDUCE", "count"},
		{"ERR:ERR TSDB: GROUPBY is not allowed when multiple aggregators are specified", "TS.MRANGE", "-", "+", "AGGREGATION", "avg,sum", "10", "FILTER", "g=a", "GROUPBY", "g", "REDUCE", "sum"},

		// A rule writes a bucket only when it had a sample its aggregation
		// takes.
		{"OK", "TS.CREATE", "src"},
		{"OK", "TS.CREATE", "dst"},
		{"ERR:ERR TSDB: CREATERULE requires exactly one aggregation type", "TS.CREATERULE", "src", "dst", "AGGREGATION", "avg,sum", "10"},
		{"OK", "TS.CREATERULE", "src", "dst", "AGGREGATION", "countnan", "10"},
		{"1", "TS.ADD", "src", "1", "nan"},
		{"11", "TS.ADD", "src", "11", "nan"},
		{"12", "TS.ADD", "src", "12", "3"},
		{"25", "TS.ADD", "src", "25", "nan"},
		{"35", "TS.ADD", "src", "35", "1"},
		{"[[0 1] [10 1] [20 1]]", "TS.RANGE", "dst", "-", "+"},
		{"OK", "TS.CREATE", "s2"},
		{"OK", "TS.CREATE", "d2"},
		{"OK", "TS.CREATERULE", "s2", "d2", "AGGREGATION", "avg", "10"},
		{"1", "TS.ADD", "s2", "1", "nan"},
		{"11", "TS.ADD", "s2", "11", "3"},
		{"21", "TS.ADD", "s2", "21", "nan"},
		{"31", "TS.ADD", "s2", "31", "4"},
		{"[[10 3]]", "TS.RANGE", "d2", "-", "+"},

		// A deleted destination's rule goes with the next write to its
		// source, so a new series of that name is not fed.
		{"1", "DEL", "d2"},
		{"OK", "TS.CREATE", "d2"},
		{"45", "TS.ADD", "s2", "45", "1"},
		{"55", "TS.ADD", "s2", "55", "1"},
		{"[]", "TS.RANGE", "d2", "-", "+"},
	}
	for _, s := range steps {
		if got := c.str(s[1:]...); got != s[0] {
			t.Fatalf("%v = %q, want %q", s[1:], got, s[0])
		}
	}
}

// Compaction recomputes as RedisTimeSeries makes them: a recomputed bucket
// older than the destination's retention is not kept, and when TS.DEL
// empties the open bucket the destination's newest bucket is deleted and
// reopened. Redis 8.2.11 and 8.10.3 reply alike.
func TestTimeSeriesCompactionRecompute(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	steps := [][]string{
		{"OK", "TS.CREATE", "s"},
		{"OK", "TS.CREATE", "d", "RETENTION", "100"},
		{"OK", "TS.CREATERULE", "s", "d", "AGGREGATION", "count", "50"},
		{"176", "TS.ADD", "s", "176", "1"},
		{"200", "TS.ADD", "s", "200", "1"},
		{"[[150 1]]", "TS.RANGE", "d", "-", "+"},
		{"399", "TS.ADD", "d", "399", "5"},
		{"180", "TS.ADD", "s", "180", "1"},
		{"[[399 5]]", "TS.RANGE", "d", "-", "+"},

		{"OK", "TS.CREATE", "s2"},
		{"OK", "TS.CREATE", "d2"},
		{"OK", "TS.CREATERULE", "s2", "d2", "AGGREGATION", "max", "10"},
		{"5", "TS.ADD", "s2", "5", "1"},
		{"15", "TS.ADD", "s2", "15", "2"},
		{"25", "TS.ADD", "s2", "25", "3"},
		{"[[0 1] [10 2]]", "TS.RANGE", "d2", "-", "+"},
		{"1", "TS.DEL", "s2", "20", "30"},
		{"[[0 1]]", "TS.RANGE", "d2", "-", "+"},
		{"35", "TS.ADD", "s2", "35", "4"},
		{"[[0 1] [10 2]]", "TS.RANGE", "d2", "-", "+"},
		{"3", "TS.DEL", "s2", "0", "40"},
		{"[]", "TS.RANGE", "d2", "-", "+"},
	}
	for _, s := range steps {
		if got := c.str(s[1:]...); got != s[0] {
			t.Fatalf("%v = %q, want %q", s[1:], got, s[0])
		}
	}
}
