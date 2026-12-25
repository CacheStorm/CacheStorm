package command

import (
	"math"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The replies of Redis 8.12.
func TestTDigestRepliesOfRedis(t *testing.T) {
	r, s := NewRouter(), store.NewStore()
	RegisterStatsCommands(r)
	var flat func(v *resp.Value) string
	flat = func(v *resp.Value) string {
		if v.Type != resp.TypeArray {
			return v.String()
		}
		parts := make([]string, len(v.Array))
		for i, e := range v.Array {
			parts[i] = flat(e)
		}
		return strings.Join(parts, " ")
	}
	for _, c := range []struct{ cmd, want string }{
		{"TDIGEST.CREATE e", "OK"},
		{"TDIGEST.TRIMMED_MEAN e 0 1", "nan"},
		{"TDIGEST.BYRANK e 0", "nan"},
		{"TDIGEST.CREATE t COMPRESSION 1", "OK"},
		{"TDIGEST.ADD t 30.5 13.7 61.3 11.2 2.7 70.5 97.1 28.6 35.3 13.5 27.1 82.5 34.4 21.5 37.6", "OK"},
		{"TDIGEST.INFO t", "Compression 1 Capacity 16 Merged nodes 0 Unmerged nodes 15 Merged weight 0 Unmerged weight 15 Observations 15 Total compressions 0 Memory usage 336"},
		{"TDIGEST.ADD t 200", "OK"},
		{"TDIGEST.INFO t", "Compression 1 Capacity 16 Merged nodes 3 Unmerged nodes 1 Merged weight 15 Unmerged weight 1 Observations 16 Total compressions 1 Memory usage 336"},
		{"TDIGEST.ADD t -7 31.25", "OK"},
		{"TDIGEST.QUANTILE t 0.5 0 0.02 0.1 0.9 0.97 1 0.3", "37.421875 -7 -7 -2.5578125 183.74218749999997 200 200 17.432031249999994"},
		{"TDIGEST.CDF t -8 -7 -6 0 20 50 90 199 200 201", "0 0.027777777777777776 0.06556063626060109 0.1255911204908743 0.3256927345917849 0.5343851780661006 0.6437343157669924 0.9417107160019221 0.9722222222222222 1"},
		{"TDIGEST.RANK t -8 -7 20 50 199 200 201", "-1 0 6 10 17 17 18"},
		{"TDIGEST.REVRANK t -8 -7 20 50 199 200 201", "18 17 12 8 1 0 -1"},
		{"TDIGEST.BYRANK t 0 1 9 17 18", "-7 -7 37.421875 200 inf"},
		{"TDIGEST.BYREVRANK t 0 1 9 17 18", "200 179.677734375 31.869140625 -7 -inf"},
		{"TDIGEST.TRIMMED_MEAN t 0 1", "43.986111111111114"},
		{"TDIGEST.TRIMMED_MEAN t 0.1 0.8", "37.421875"},
		{"TDIGEST.TRIMMED_MEAN t 0.03 0.33", "30.018229166666668"},
		{"TDIGEST.CREATE u", "OK"},
		{"TDIGEST.ADD u 1 2 3 4 5 6 7 8 9 10", "OK"},
		{"TDIGEST.CDF u 1 1.5 2 10", "0.05 0.1 0.15 0.95"},
		{"TDIGEST.TRIMMED_MEAN u 0.25 0.5", "4"},
		{"TDIGEST.TRIMMED_MEAN u 0.5 0.55", "6"},
		{"TDIGEST.MERGE u 2 t u COMPRESSION 5", "OK"},
		{"TDIGEST.INFO u", "Compression 5 Capacity 40 Merged nodes 5 Unmerged nodes 10 Merged weight 28 Unmerged weight 10 Observations 38 Total compressions 2 Memory usage 720"},
		{"TDIGEST.QUANTILE u 0.2 0.5 0.8", "3.90625 18.056640625 65.87304687500004"},
		{"TDIGEST.INFO u", "Compression 5 Capacity 40 Merged nodes 5 Unmerged nodes 0 Merged weight 38 Unmerged weight 0 Observations 38 Total compressions 3 Memory usage 720"},
	} {
		args := strings.Fields(c.cmd)
		if got := flat(auditFix2CRun(t, r, s, args...)); got != c.want {
			t.Errorf("%s = %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestTDigestKeepsTheOrderOfArrivalOut(t *testing.T) {
	quantiles := func(order func(i int) int) [3]float64 {
		td := newTDigestSketch(10)
		for i := range 60 {
			if err := td.addLocked(float64(order(i)%7), 1); err != nil {
				t.Fatal(err)
			}
		}
		return [3]float64{td.quantileLocked(0.1), td.quantileLocked(0.5), td.quantileLocked(0.95)}
	}
	up := quantiles(func(i int) int { return i })
	down := quantiles(func(i int) int { return 59 - i })
	if up != down {
		t.Errorf("the same samples give %v and, the other way round, %v", up, down)
	}
}

func TestTDigestLoadsTheSampleRedis82LeavesOut(t *testing.T) {
	v, err := loadRedisTDigest(store.TDigestState{
		Compression: 100, Min: 7.5, Max: 7.5, Cap: 610, UnmergedNodes: 1, UnmergedWeight: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	td := v.(*tdigestSketch)
	if got := td.quantileLocked(0.5); got != 7.5 {
		t.Errorf("median = %v, want 7.5", got)
	}
	if got := td.total(); got != 1 {
		t.Errorf("%d observations, want 1", got)
	}
}

func TestTDigestRefusesMoreWeightThanItCounts(t *testing.T) {
	td := newTDigestSketch(100)
	if err := td.addLocked(1, math.MaxInt64-1); err != nil {
		t.Fatal(err)
	}
	if err := td.addLocked(2, 1); err != nil {
		t.Fatal(err)
	}
	if err := td.addLocked(3, 1); err == nil {
		t.Error("the weight overflowed")
	}
	if got := td.total(); got != math.MaxInt64 {
		t.Errorf("total = %d", got)
	}
}

func TestTDigestRefusesWeightsItCannotCount(t *testing.T) {
	for _, weights := range [][]int64{{4, -1}, {math.MaxInt64, math.MaxInt64}, {3, 0}} {
		if _, err := loadRedisTDigest(store.TDigestState{
			Compression: 100, Min: 1, Max: 2, Cap: 610, MergedNodes: 2, MergedWeight: 3,
			Means: []float64{1, 2}, Weights: weights,
		}); err == nil {
			t.Errorf("weights %v were loaded", weights)
		}
	}
}

func TestTDigestCountsRoundedWeights(t *testing.T) {
	const weight = int64(1<<53 + 2)
	v, err := loadRedisTDigest(store.TDigestState{
		Compression: 100, Min: 1, Max: 2, Cap: 610, MergedNodes: 2, MergedWeight: 2*weight + 4,
		Means: []float64{1, 2}, Weights: []int64{weight, weight},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(*tdigestSketch).total(); got != 2*weight {
		t.Errorf("total = %d, want %d", got, 2*weight)
	}
}
