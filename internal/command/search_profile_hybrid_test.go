package command

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// hybridProfileOutline renders an FT.PROFILE ... HYBRID reply's profile:
// each subquery's iterators (indented by depth, without times) and result
// processors (a loader with its field loads), then the coordinator's.
func hybridProfileOutline(t *testing.T, raw string) string {
	t.Helper()
	v, err := resp.NewReader(strings.NewReader(raw)).ReadValue()
	if err != nil {
		t.Fatalf("reading %q: %v", raw, err)
	}
	if v.Type == resp.TypeError || len(v.Array) != 9 {
		return raw
	}
	get := func(m *resp.Value, key string) *resp.Value {
		for i := 0; i+1 < len(m.Array); i += 2 {
			if m.Array[i].Str == key {
				return m.Array[i+1]
			}
		}
		return nil
	}
	scalar := func(x *resp.Value) string {
		switch {
		case x.Type == resp.TypeInteger:
			return fmt.Sprint(x.Int)
		case x.Bulk != nil:
			return string(x.Bulk)
		}
		return x.Str
	}
	var b strings.Builder
	var walk func(it *resp.Value, depth int)
	walk = func(it *resp.Value, depth int) {
		var fields []string
		var children []*resp.Value
		for i := 0; i+1 < len(it.Array); i += 2 {
			k, x := it.Array[i].Str, it.Array[i+1]
			switch k {
			case "Time":
			case "Type":
				fields = append(fields, scalar(x))
			case "Child iterator":
				children = []*resp.Value{x}
			case "Child iterators":
				children = x.Array
			default:
				fields = append(fields, k+"="+scalar(x))
			}
		}
		b.WriteString(strings.Repeat("  ", depth) + strings.Join(fields, " ") + "\n")
		for _, c := range children {
			walk(c, depth+1)
		}
	}
	rps := func(m *resp.Value) string {
		var out []string
		for _, rp := range get(m, "Result processors profile").Array {
			e := get(rp, "Type").Str + ":" + scalar(get(rp, "Results processed"))
			if loads := get(rp, "Field loads profile"); loads != nil {
				var fs []string
				for _, f := range loads.Array {
					fs = append(fs, scalar(get(f, "Field"))+":"+scalar(get(f, "Results processed")))
				}
				e += "{" + strings.Join(fs, ",") + "}"
			}
			out = append(out, e)
		}
		return strings.Join(out, " | ")
	}
	p := v.Array[8]
	shard := get(p, "Shards").Array[0]
	for _, name := range []string{"SEARCH", "VSIM"} {
		m := get(shard, name)
		b.WriteString(name + ":\n")
		walk(get(m, "Iterators profile"), 1)
		b.WriteString("  RP " + rps(m) + "\n")
	}
	b.WriteString("COORD " + rps(get(p, "Coordinator")))
	return b.String()
}

// The profiles are Redis 8.12's (RediSearch 8.12.1, search-workers on):
// each subquery is profiled as a shard pipeline of its own, the text one
// sorting its window by score and the vector one yielding and normalizing
// its distances, each LOAD step a loader and a depleter the merger reads
// up to its window from (counting one read less when it stops there); the
// coordinator merges them and runs the tail.
func TestFTProfileHybrid(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "hi", "SCHEMA", "v", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT", "n", "NUMERIC", "SORTABLE", "g", "TAG")
	for i := range 12 {
		word := "world"
		if i%2 == 1 {
			word = "hello"
		}
		h.do("HSET", fmt.Sprintf("d%d", i), "v", float32Pair(float32(i), float32(i)*0.5), "t", word, "n", fmt.Sprint(i), "g", fmt.Sprintf("x%d", i%3))
	}
	blob := float32Pair(1, 1)
	const (
		text    = "SEARCH:\n  TEXT Term=hello Number of reading operations=6 Estimated number of matches=6\n"
		textRPs = "  RP Index:6 | Scorer:6 | Sorter:6 | Threadsafe-Loader:6{__key:6,__score:6} | Threadsafe-Depleter:6\n"
		knn     = "VSIM:\n  VECTOR Number of reading operations=10 Vector search mode=STANDARD_KNN\n"
		knnRPs  = "  RP Index:10 | Metrics Applier:10 | Vector Normalizer:10 | Threadsafe-Loader:10{__key:10,__score:10} | Threadsafe-Depleter:10\n"
	)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b"}, text + textRPs + knn + knnRPs + "COORD Hybrid Merger:11 | Sorter:10"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "LOAD", "1", "@n", "FILTER", "@n>3", "LIMIT", "0", "2"},
			text + "  RP Index:6 | Scorer:6 | Sorter:6 | Threadsafe-Depleter:6\n" + knn + "  RP Index:10 | Metrics Applier:10 | Vector Normalizer:10 | Threadsafe-Depleter:10\n" +
				"COORD Hybrid Merger:11 | Filter - Predicate >:7 | Sorter:2"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "KNN", "2", "K", "3", "FILTER", "@n:[0 5]"},
			text + textRPs + "VSIM:\n  VECTOR Number of reading operations=3 Vector search mode=HYBRID_ADHOC_BF\n    NUMERIC Term=0 - 11 Number of reading operations=6 Estimated number of matches=12\n" +
				"  RP Index:3 | Metrics Applier:3 | Vector Normalizer:3 | Threadsafe-Loader:3{__key:3,__score:3} | Threadsafe-Depleter:3\nCOORD Hybrid Merger:8 | Sorter:8"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "RANGE", "2", "RADIUS", "3"},
			text + textRPs + "VSIM:\n  METRIC SORTED BY SCORE - VECTOR DISTANCE Number of reading operations=3 Vector search mode=RANGE_QUERY\n" +
				"  RP Index:3 | Metrics Applier:3 | Vector Normalizer:3 | Threadsafe-Loader:3{__key:3,__score:3} | Threadsafe-Depleter:3\nCOORD Hybrid Merger:8 | Sorter:8"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "RANGE", "2", "RADIUS", "30", "FILTER", "@n:[0 7]"},
			text + textRPs + "VSIM:\n  INTERSECT Number of reading operations=7\n    NUMERIC Term=0 - 11 Number of reading operations=8 Estimated number of matches=12\n" +
				"    METRIC SORTED BY ID - VECTOR DISTANCE Number of reading operations=7 Vector search mode=RANGE_QUERY\n" +
				"  RP Index:7 | Metrics Applier:7 | Vector Normalizer:7 | Threadsafe-Loader:7{__key:7,__score:7} | Threadsafe-Depleter:7\nCOORD Hybrid Merger:10 | Sorter:10"},
		{[]string{"SEARCH", "hello", "SCORER", "TFIDF", "VSIM", "@v", "$b", "COMBINE", "RRF", "2", "WINDOW", "3"},
			text + "  RP Index:6 | Scorer:6 | Sorter:3 | Threadsafe-Loader:3{__key:3,__score:3} | Threadsafe-Depleter:2\n" +
				"VSIM:\n  VECTOR Number of reading operations=3 Vector search mode=STANDARD_KNN\n" +
				"  RP Index:3 | Metrics Applier:3 | Vector Normalizer:3 | Threadsafe-Loader:3{__key:3,__score:3} | Threadsafe-Depleter:2\nCOORD Hybrid Merger:5 | Sorter:5"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "GROUPBY", "1", "@g", "REDUCE", "COUNT", "0", "AS", "c"},
			text + textRPs + knn + knnRPs + "COORD Hybrid Merger:11 | Loader:11{g:11} | Grouper:3 | Sorter:3"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "APPLY", "@n*2", "AS", "x"},
			text + textRPs + knn + knnRPs + "COORD Hybrid Merger:0 | Projector - Operator *:0 | Sorter:0"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "LOAD", "1", "@t", "LOAD", "*"},
			text + "  RP Index:6 | Scorer:6 | Sorter:6 | Threadsafe-Loader:6{t:6} | Threadsafe-Loader:6 | Threadsafe-Depleter:6\n" +
				knn + "  RP Index:10 | Metrics Applier:10 | Vector Normalizer:10 | Threadsafe-Loader:10{t:10} | Threadsafe-Loader:10 | Threadsafe-Depleter:10\nCOORD Hybrid Merger:11 | Sorter:10"},
		{[]string{"SEARCH", "@t:(hello|world)", "VSIM", "@v", "$b", "LIMIT", "0", "0"},
			"SEARCH:\n  UNION Query type=UNION Number of reading operations=12\n    TEXT Term=hello Number of reading operations=6 Estimated number of matches=6\n    TEXT Term=world Number of reading operations=6 Estimated number of matches=6\n" +
				"  RP Index:12 | Scorer:12 | Sorter:12 | Threadsafe-Loader:12{__key:12,__score:12} | Threadsafe-Depleter:12\n" + knn + knnRPs + "COORD Hybrid Merger:12 | Counter:1"},
		{[]string{"SEARCH", "hello", "VSIM", "@v", "$b", "EXPLAINSCORE"},
			text + textRPs + knn + "  RP Index:10 | Metrics Applier:10 | Scorer:10 | Vector Normalizer:10 | Threadsafe-Loader:10{__key:10,__score:10} | Threadsafe-Depleter:10\nCOORD Hybrid Merger:11 | Sorter:10"},
	} {
		args := append(append([]string{"FT.PROFILE", "hi", "HYBRID", "QUERY"}, c.args...), "PARAMS", "2", "b", blob)
		if got := hybridProfileOutline(t, h.do(args...)); got != c.want {
			t.Errorf("%v:\n got %s\nwant %s", c.args, got, c.want)
		}
	}
	h.expect("-FT.PROFILE does not support cursor\r\n", "FT.PROFILE", "hi", "HYBRID", "QUERY", "SEARCH", "hello", "VSIM", "@v", "$b", "WITHCURSOR", "PARAMS", "2", "b", blob)
	// In RESP3 the profile is the reply's "Profile" field.
	h.resp3 = true
	got := h.do("FT.PROFILE", "hi", "HYBRID", "QUERY", "SEARCH", "hello", "VSIM", "@v", "$b", "PARAMS", "2", "b", blob)
	if !strings.HasPrefix(got, "%5\r\n+total_results\r\n") || !strings.Contains(got, "+execution_time\r\n,") || !strings.Contains(got, "+Profile\r\n%2\r\n+Shards\r\n*1\r\n%2\r\n+SEARCH\r\n%8\r\n") {
		t.Errorf("RESP3 profile: %q", got)
	}
}
