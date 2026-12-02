package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func newTSHarness(t *testing.T) *cursorHarness {
	router := NewRouter()
	RegisterTSCommands(router)
	return &cursorHarness{t: t, router: router, st: store.NewStore()}
}

// RedisTimeSeries 8.12 rewrote how aggregations iterate buckets: EMPTY
// fills the range to its end and from its start, where the series has a
// sample beyond, in either direction; last carries the older neighbour
// into an empty bucket, first and last go by timestamp, and twa
// interpolates an empty bucket and bounds a reverse one as 8.12 does. The
// replies are Redis 8.12's.
func TestTSAggregationAsRedisTimeSeries812(t *testing.T) {
	h := newTSHarness(t)
	h.expect("+OK\r\n", "TS.CREATE", "s")
	h.expect("*6\r\n:35\r\n:37\r\n:72\r\n:101\r\n:130\r\n:133\r\n", strings.Fields("TS.MADD s 35 1 s 37 3 s 72 5 s 101 nan s 130 2 s 133 -4")...)
	for _, c := range []struct{ query, want string }{
		{"TS.RANGE s 20 100 AGGREGATION avg 10 EMPTY", "*8\r\n*2\r\n:30\r\n+2\r\n*2\r\n:40\r\n+NaN\r\n*2\r\n:50\r\n+NaN\r\n*2\r\n:60\r\n+NaN\r\n*2\r\n:70\r\n+5\r\n*2\r\n:80\r\n+NaN\r\n*2\r\n:90\r\n+NaN\r\n*2\r\n:100\r\n+NaN\r\n"},
		{"TS.REVRANGE s 20 100 AGGREGATION avg 10 EMPTY", "*8\r\n*2\r\n:100\r\n+NaN\r\n*2\r\n:90\r\n+NaN\r\n*2\r\n:80\r\n+NaN\r\n*2\r\n:70\r\n+5\r\n*2\r\n:60\r\n+NaN\r\n*2\r\n:50\r\n+NaN\r\n*2\r\n:40\r\n+NaN\r\n*2\r\n:30\r\n+2\r\n"},
		{"TS.REVRANGE s 27 363 AGGREGATION last 10 EMPTY", "*11\r\n*2\r\n:130\r\n+-4\r\n*2\r\n:120\r\n+5\r\n*2\r\n:110\r\n+5\r\n*2\r\n:100\r\n+5\r\n*2\r\n:90\r\n+5\r\n*2\r\n:80\r\n+5\r\n*2\r\n:70\r\n+5\r\n*2\r\n:60\r\n+3\r\n*2\r\n:50\r\n+3\r\n*2\r\n:40\r\n+3\r\n*2\r\n:30\r\n+3\r\n"},
		{"TS.RANGE s 27 363 AGGREGATION last,count 10 BUCKETTIMESTAMP ~ EMPTY", "*11\r\n*3\r\n:35\r\n+3\r\n+2\r\n*3\r\n:45\r\n+3\r\n+0\r\n*3\r\n:55\r\n+3\r\n+0\r\n*3\r\n:65\r\n+3\r\n+0\r\n*3\r\n:75\r\n+5\r\n+1\r\n*3\r\n:85\r\n+5\r\n+0\r\n*3\r\n:95\r\n+5\r\n+0\r\n*3\r\n:105\r\n+5\r\n+0\r\n*3\r\n:115\r\n+5\r\n+0\r\n*3\r\n:125\r\n+5\r\n+0\r\n*3\r\n:135\r\n+-4\r\n+2\r\n"},
		{"TS.REVRANGE s 0 125 AGGREGATION twa 10 EMPTY", "*10\r\n*2\r\n:120\r\n+2.387931034482759\r\n*2\r\n:110\r\n+2.775862068965517\r\n*2\r\n:100\r\n+3.293103448275862\r\n*2\r\n:90\r\n+3.810344827586207\r\n*2\r\n:80\r\n+4.327586206896552\r\n*2\r\n:70\r\n+4.942857142857143\r\n*2\r\n:60\r\n+4.6\r\n*2\r\n:50\r\n+4.0285714285714285\r\n*2\r\n:40\r\n+3.4571428571428573\r\n*2\r\n:30\r\n+2.6514285714285712\r\n"},
		{"TS.RANGE s 0 125 AGGREGATION twa 10 BUCKETTIMESTAMP + EMPTY", "*10\r\n*2\r\n:40\r\n+2.6514285714285712\r\n*2\r\n:50\r\n+3.4571428571428573\r\n*2\r\n:60\r\n+4.0285714285714285\r\n*2\r\n:70\r\n+4.6\r\n*2\r\n:80\r\n+4.942857142857143\r\n*2\r\n:90\r\n+4.327586206896552\r\n*2\r\n:100\r\n+3.810344827586207\r\n*2\r\n:110\r\n+3.293103448275862\r\n*2\r\n:120\r\n+2.775862068965517\r\n*2\r\n:130\r\n+2.387931034482759\r\n"},
		{"TS.REVRANGE s - + AGGREGATION twa,first,last 25", "*3\r\n*4\r\n:125\r\n+-1\r\n+2\r\n+-4\r\n*4\r\n:50\r\n+4.371428571428572\r\n+5\r\n+5\r\n*4\r\n:25\r\n+3.1885714285714286\r\n+1\r\n+3\r\n"},
		{"TS.REVRANGE s 30 140 ALIGN 3 AGGREGATION twa 20", "*3\r\n*2\r\n:123\r\n+-1\r\n*2\r\n:63\r\n+4.742857142857143\r\n*2\r\n:23\r\n+2.878571428571429\r\n"},
		{"TS.REVRANGE s - + FILTER_BY_VALUE 1 4 AGGREGATION twa 30", "*2\r\n*2\r\n:120\r\n+2.053763440860215\r\n*2\r\n:30\r\n+2.806236559139785\r\n"},
		{"TS.REVRANGE s - + FILTER_BY_VALUE 1 4 AGGREGATION last 20 EMPTY", "*6\r\n*2\r\n:120\r\n+2\r\n*2\r\n:100\r\n+3\r\n*2\r\n:80\r\n+3\r\n*2\r\n:60\r\n+3\r\n*2\r\n:40\r\n+3\r\n*2\r\n:20\r\n+3\r\n"},
		{"TS.RANGE s 0 50 AGGREGATION countnan,countall 10 EMPTY", "*3\r\n*3\r\n:30\r\n+0\r\n+2\r\n*3\r\n:40\r\n+0\r\n+0\r\n*3\r\n:50\r\n+0\r\n+0\r\n"},
		{"TS.REVRANGE s 140 400 AGGREGATION sum 10 EMPTY", "*0\r\n"},
		{"TS.REVRANGE s 95 105 AGGREGATION max 2 EMPTY", "*6\r\n*2\r\n:104\r\n+NaN\r\n*2\r\n:102\r\n+NaN\r\n*2\r\n:100\r\n+NaN\r\n*2\r\n:98\r\n+NaN\r\n*2\r\n:96\r\n+NaN\r\n*2\r\n:94\r\n+NaN\r\n"},
	} {
		h.expect(c.want, strings.Fields(c.query)...)
	}
}
