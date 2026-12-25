package command

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func tsRunner(t *testing.T) func(cmd string) string {
	t.Helper()
	r, s := NewRouter(), store.NewStore()
	RegisterTSCommands(r)
	var flat func(v *resp.Value) string
	flat = func(v *resp.Value) string {
		switch v.Type {
		case resp.TypeArray:
			parts := make([]string, len(v.Array))
			for i, e := range v.Array {
				parts[i] = flat(e)
			}
			return "[" + strings.Join(parts, " ") + "]"
		case resp.TypeInteger:
			return strconv.FormatInt(v.Int, 10)
		}
		return v.String()
	}
	return func(cmd string) string { return flat(auditFix2CRun(t, r, s, strings.Fields(cmd)...)) }
}

// The replies of Redis 8.12.
func TestTSCompactionRepliesOfRedis(t *testing.T) {
	run := tsRunner(t)
	for _, c := range []struct{ cmd, want string }{
		{"TS.CREATE s DUPLICATE_POLICY LAST", "OK"},
		{"TS.CREATE d", "OK"},
		{"TS.CREATE l", "OK"},
		{"TS.CREATERULE s d AGGREGATION twa 10", "OK"},
		{"TS.CREATERULE s l AGGREGATION last 10", "OK"},
		{"TS.GET d LATEST", "[]"},
		{"TS.ADD s 12 3", "12"},
		{"TS.GET d LATEST", "[10 3]"},
		{"TS.ADD s 15 4", "15"},
		{"TS.GET d LATEST", "[10 3.5]"},
		{"TS.ADD s 24 5", "24"},
		{"TS.RANGE d - +", "[[10 3.986111111111111]]"},
		{"TS.GET d LATEST", "[20 4.777777777777778]"},
		{"TS.ADD s 28 1", "28"},
		{"TS.ADD s 26 3", "26"},
		{"TS.ADD s 28 2", "28"},
		{"TS.GET d LATEST", "[20 4.013888888888889]"},
		{"TS.ADD s 13 9", "13"},
		{"TS.RANGE d - +", "[[10 5.048611111111111]]"},
		{"TS.RANGE l - +", "[[10 4]]"},
		{"TS.DEL s 24 26", "2"},
		{"TS.GET d LATEST", "[20 2.6153846153846154]"},
		{"TS.DEL s 28 28", "1"},
		{"TS.RANGE d - +", "[]"},
		{"TS.GET d LATEST", "[10 6.333333333333333]"},
		{"TS.ADD s 17 1", "17"},
		{"TS.GET d LATEST", "[10 4.8]"},
		{"TS.GET l LATEST", "[10 1]"},

		{"TS.CREATE n", "OK"},
		{"TS.CREATE nd", "OK"},
		{"TS.CREATERULE n nd AGGREGATION twa 10 3", "OK"},
		{"TS.ADD n 1 3", "1"},
		{"TS.ADD n 2 4", "2"},
		{"TS.ADD n 4 5", "4"},
		{"TS.RANGE nd - +", "[[0 3.875]]"},
		{"TS.ADD n 15 nan", "15"},
		{"TS.RANGE nd - +", "[[0 3.875] [3 4.75]]"},
		{"TS.ADD n 25 2", "25"},
		{"TS.RANGE nd - +", "[[0 3.875] [3 4.75]]"},
		{"TS.GET nd LATEST", "[23 2]"},
		{"TS.MRANGE - + FILTER a=1 GROUPBY g REDUCE last", "ERR TSDB: Invalid reducer type"},
	} {
		if got := run(c.cmd); got != c.want {
			t.Errorf("%s = %q, want %q", c.cmd, got, c.want)
		}
	}
}

// A closed bucket holds what TS.RANGE gives over the source, whatever was
// added late, overwritten or deleted.
func TestTSCompactionsFollowTheirSource(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 150 {
		run := tsRunner(t)
		bucket, align := []int{5, 10, 17}[r.IntN(3)], []int{0, 3}[r.IntN(2)]
		run("TS.CREATE s DUPLICATE_POLICY LAST")
		for _, agg := range store.TSAggregations {
			run("TS.CREATE d:" + agg)
			run(fmt.Sprintf("TS.CREATERULE s d:%s AGGREGATION %s %d %d", agg, agg, bucket, align))
		}
		var history []string
		at := 0
		for range 3 + r.IntN(25) {
			value := []string{"nan", strconv.Itoa(r.IntN(30) - 9), strconv.FormatFloat(r.NormFloat64(), 'g', -1, 64)}[r.IntN(3)]
			cmd := ""
			switch x := r.IntN(10); {
			case x < 6:
				at += 1 + r.IntN(20)
				cmd = fmt.Sprintf("TS.ADD s %d %s", at, value)
			case x < 8:
				cmd = fmt.Sprintf("TS.ADD s %d %s", r.IntN(at+1), value)
			default:
				from := r.IntN(at + 1)
				cmd = fmt.Sprintf("TS.DEL s %d %d", from, from+r.IntN(30))
			}
			run(cmd)
			history = append(history, cmd)
		}
		newest := 0
		if last := run("TS.GET s"); last != "[]" {
			newest, _ = strconv.Atoi(strings.Fields(strings.Trim(last, "[]"))[0])
		}
		open := max(0, store.TSBucketStart(int64(newest), int64(bucket), int64(align)))
		for _, agg := range store.TSAggregations {
			if agg == "twa" {
				continue // its line may reach samples deleted since, as in Redis
			}
			want := "[]"
			if open > 0 {
				want = run(fmt.Sprintf("TS.RANGE s - %d ALIGN %d AGGREGATION %s %d", open-1, align, agg, bucket))
			}
			if got := run("TS.RANGE d:" + agg + " - +"); got != want {
				t.Fatalf("%s by %d from %d: %s, want %s, after\n%s", agg, bucket, align, got, want, strings.Join(history, "\n"))
			}
		}
	}
}
