package command

import (
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// profileOutline renders an FT.PROFILE reply's iterators, one per line
// and indented by depth, with their fields but the time, and then its
// result processors with what they processed.
func profileOutline(t *testing.T, raw string) string {
	t.Helper()
	v, err := resp.NewReader(strings.NewReader(raw)).ReadValue()
	if err != nil {
		t.Fatalf("reading %q: %v", raw, err)
	}
	if v.Type == resp.TypeError || len(v.Array) != 2 {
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
	shard := get(v.Array[1], "Shards").Array[0]
	walk(get(shard, "Iterators profile"), 0)
	var rps []string
	for _, rp := range get(shard, "Result processors profile").Array {
		rps = append(rps, get(rp, "Type").Str+":"+scalar(get(rp, "Results processed")))
	}
	b.WriteString("RP " + strings.Join(rps, " | "))
	return b.String()
}

func float32Pair(a, b float32) string {
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[:4], math.Float32bits(a))
	binary.LittleEndian.PutUint32(buf[4:], math.Float32bits(b))
	return string(buf[:])
}

// The profiles are Redis 8.12's (RediSearch 8.12.1): a KNN is a VECTOR
// iterator with its search mode, a filtered one reads its filter as the
// ad hoc or the batches search does (the batches one again for every
// batch), a vector range is a lazy id list, a metric one when it yields
// its distances, and a query that yields distances has them applied by a
// Metrics Applier right after the index.
func TestFTProfileVectorIterators(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "hi", "SCHEMA", "v", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT", "n", "NUMERIC")
	h.expect("+OK\r\n", "FT.CREATE", "fi", "SCHEMA", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT")
	for i := range 12 {
		word := "world"
		if i%2 == 1 {
			word = "hello"
		}
		h.expect(":3\r\n", "HSET", fmt.Sprintf("d%d", i), "v", float32Pair(float32(i), float32(i)*0.5), "t", word, "n", fmt.Sprint(i))
	}
	h.expect(":1\r\n", "HSET", "nov", "t", "hello")
	blob := float32Pair(1, 1)
	for _, c := range []struct{ index, query, want string }{
		{"hi", "*=>[KNN 3 @v $b]", "VECTOR Number of reading operations=3 Vector search mode=STANDARD_KNN\nRP Index:3 | Metrics Applier:3 | Scorer:3 | Sorter:3"},
		{"hi", "hello=>[KNN 3 @v $b]", "VECTOR Number of reading operations=3 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=hello Number of reading operations=7 Estimated number of matches=7\nRP Index:3 | Metrics Applier:3 | Scorer:3 | Sorter:3"},
		{"fi", "hello=>[KNN 3 @v $b HYBRID_POLICY BATCHES]", "VECTOR Number of reading operations=3 Vector search mode=HYBRID_BATCHES Batches number=1 Largest batch size=6 Largest batch iteration (zero based)=0\n  TEXT Term=hello Number of reading operations=3 Estimated number of matches=7\nRP Index:3 | Metrics Applier:3 | Scorer:3 | Sorter:3"},
		{"hi", "hello=>[KNN 2 @v $b HYBRID_POLICY BATCHES BATCH_SIZE 1]", "VECTOR Number of reading operations=2 Vector search mode=HYBRID_BATCHES Batches number=4 Largest batch size=1 Largest batch iteration (zero based)=0\n  TEXT Term=hello Number of reading operations=4 Estimated number of matches=7\nRP Index:2 | Metrics Applier:2 | Scorer:2 | Sorter:2"},
		{"hi", "nosuch=>[KNN 3 @v $b]", "EMPTY Number of reading operations=0\nRP Index:0 | Metrics Applier:0 | Scorer:0 | Sorter:0"},
		{"hi", "@v:[VECTOR_RANGE 2 $b] hello", "INTERSECT Number of reading operations=1\n  TEXT Term=hello Number of reading operations=2 Estimated number of matches=7\n  ID-LIST-SORTED Number of reading operations=1\nRP Index:1 | Scorer:1 | Sorter:1"},
		{"hi", "(@v:[VECTOR_RANGE 2 $b] | world)", "UNION Query type=UNION Number of reading operations=7\n  ID-LIST-SORTED Number of reading operations=3\n  TEXT Term=world Number of reading operations=6 Estimated number of matches=6\nRP Index:7 | Scorer:7 | Sorter:7"},
		{"hi", "@v:[VECTOR_RANGE 3 $b]=>{$YIELD_DISTANCE_AS: d}", "METRIC SORTED BY ID - VECTOR DISTANCE Number of reading operations=3 Vector search mode=RANGE_QUERY\nRP Index:3 | Metrics Applier:3 | Scorer:3 | Sorter:3"},
		{"hi", "-@v:[VECTOR_RANGE 0 $b]", "NOT Number of reading operations=13\n  ID-LIST-SORTED Number of reading operations=0\nRP Index:13 | Scorer:13 | Sorter:10"},
	} {
		raw := h.do("FT.PROFILE", c.index, "SEARCH", "QUERY", c.query, "PARAMS", "2", "b", blob, "DIALECT", "2", "NOCONTENT")
		if got := profileOutline(t, raw); got != c.want {
			t.Errorf("%s %q:\n got %s\nwant %s", c.index, c.query, got, c.want)
		}
	}
	raw := h.do("FT.PROFILE", "hi", "AGGREGATE", "QUERY", "hello=>[KNN 3 @v $b]", "PARAMS", "2", "b", blob, "DIALECT", "2")
	if got, want := profileOutline(t, raw), "VECTOR Number of reading operations=3 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=hello Number of reading operations=7 Estimated number of matches=7\nRP Index:3 | Metrics Applier:3"; got != want {
		t.Errorf("aggregate:\n got %s\nwant %s", got, want)
	}
}

// A KNN with a filter compares the documents the filter finds, however many
// vectors there are, unless the query asks for batches. (Redis chooses by the
// sizes of the index and the filter.)
func TestFTProfileVectorSearchModes(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "hi", "SCHEMA", "v", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT", "g", "TAG")
	h.expect("+OK\r\n", "FT.CREATE", "fi", "SCHEMA", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT", "g", "TAG")
	for i := range 6000 {
		var words []string
		for _, w := range []struct {
			m    int
			word string
		}{{2, "aa"}, {10, "bb"}, {4, "cc"}, {3, "dd"}} {
			if i%w.m == 0 {
				words = append(words, w.word)
			}
		}
		if len(words) == 0 {
			words = []string{"zz"}
		}
		v := float32Pair(float32(float64(i*7919%1000)/10), float32(float64(i*104729%997)/10))
		h.do("HSET", fmt.Sprintf("d%d", i), "v", v, "t", strings.Join(words, " "), "g", fmt.Sprintf("x%d", i%5))
	}
	blob := float32Pair(50, 50)
	for _, c := range []struct{ index, query, want string }{
		{"hi", "aa=>[KNN 10 @v $b]", "VECTOR Number of reading operations=10 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=aa Number of reading operations=3000 Estimated number of matches=3000"},
		{"hi", "bb=>[KNN 10 @v $b]", "VECTOR Number of reading operations=10 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=bb Number of reading operations=600 Estimated number of matches=600"},
		{"hi", "dd=>[KNN 20 @v $b]", "VECTOR Number of reading operations=20 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=dd Number of reading operations=2000 Estimated number of matches=2000"},
		{"fi", "dd=>[KNN 20 @v $b]", "VECTOR Number of reading operations=20 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=dd Number of reading operations=2000 Estimated number of matches=2000"},
		{"hi", "zz=>[KNN 10 @v $b]", "VECTOR Number of reading operations=10 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=zz Number of reading operations=2000 Estimated number of matches=2000"},
		{"fi", "zz=>[KNN 10 @v $b]", "VECTOR Number of reading operations=10 Vector search mode=HYBRID_ADHOC_BF\n  TEXT Term=zz Number of reading operations=2000 Estimated number of matches=2000"},
		{"hi", "(aa -cc)=>[KNN 10 @v $b]", "VECTOR Number of reading operations=10 Vector search mode=HYBRID_ADHOC_BF\n  INTERSECT Number of reading operations=1500\n    TEXT Term=aa Number of reading operations=3000 Estimated number of matches=3000\n    NOT Number of reading operations=3000\n      TEXT Term=cc Number of reading operations=1500 Estimated number of matches=1500"},
		{"hi", "@g:{x1|x2}=>[KNN 5 @v $b]", "VECTOR Number of reading operations=5 Vector search mode=HYBRID_ADHOC_BF\n  UNION Query type=TAG Number of reading operations=2400\n    TAG Term=x1 Number of reading operations=1200 Estimated number of matches=1200\n    TAG Term=x2 Number of reading operations=1200 Estimated number of matches=1200"},
		{"hi", "bb=>[KNN 100 @v $b HYBRID_POLICY BATCHES]", "VECTOR Number of reading operations=100 Vector search mode=HYBRID_BATCHES Batches number=2 Largest batch size=1001 Largest batch iteration (zero based)=0\n  TEXT Term=bb Number of reading operations=336 Estimated number of matches=600"},
	} {
		raw := h.do("FT.PROFILE", c.index, "SEARCH", "QUERY", c.query, "PARAMS", "2", "b", blob, "DIALECT", "2", "NOCONTENT")
		got := profileOutline(t, raw)
		if i := strings.LastIndex(got, "\nRP "); i >= 0 {
			got = got[:i]
		}
		if got != c.want {
			t.Errorf("%s %q:\n got %s\nwant %s", c.index, c.query, got, c.want)
		}
	}
}

// A document that fails to index (a vector of the wrong size) takes no
// document id in RediSearch, so the ids stay dense and a wildcard or a
// negation reads the indexed documents only; and a union of a term's
// expansions names its query type as a bulk string (Redis 8.12).
func TestFTProfileFailedDocumentTakesNoID(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "t", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	for i := range 6 {
		v := float32Pair(1, float32(i))
		if i == 2 {
			v = "bad"
		}
		h.do("HSET", fmt.Sprintf("k%d", i), "t", []string{"apple", "red", "apples", "car", "red", "app"}[i], "v", v)
	}
	for _, c := range []struct{ query, want string }{
		{"*", "WILDCARD Number of reading operations=5\nRP Index:5 | Scorer:5 | Sorter:5"},
		{"-red", "NOT Number of reading operations=3\n  TEXT Term=red Number of reading operations=2 Estimated number of matches=2\nRP Index:3 | Scorer:3 | Sorter:3"},
	} {
		if got := profileOutline(t, h.do("FT.PROFILE", "i", "SEARCH", "QUERY", c.query, "NOCONTENT")); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.query, got, c.want)
		}
	}
	if got := h.do("FT.PROFILE", "i", "SEARCH", "QUERY", "app*", "NOCONTENT"); !strings.Contains(got, "+Query type\r\n$12\r\nPREFIX - app\r\n") {
		t.Errorf("app*: %q", got)
	}
}

// RediSearch numbers every write it indexes: an overwrite takes a new id,
// a deletion or a document that fails to index takes none, an expiry or
// a rename keeps the document's id, and max_doc_id is the last id given
// (Redis 8.12, with its garbage collector run after every write). Its
// wildcard iterator reads the ids of deleted documents too; ours the
// documents there are.
func TestDocumentIDsAsRediSearchGivesThem(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "mx", "PREFIX", "5", "a", "b", "c", "d", "e", "SCHEMA", "t", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	state := func() string {
		info := h.do("FT.INFO", "mx")
		num := regexp.MustCompile(`num_docs\r\n:(\d+)`).FindStringSubmatch(info)
		maxID := regexp.MustCompile(`max_doc_id\r\n:(\d+)`).FindStringSubmatch(info)
		reads := regexp.MustCompile(`WILDCARD\r\n\+Time\r\n\$\d+\r\n[^\r]*\r\n\+Number of reading operations\r\n:(\d+)`).FindStringSubmatch(h.do("FT.PROFILE", "mx", "SEARCH", "QUERY", "*", "NOCONTENT", "LIMIT", "0", "0"))
		if num == nil || maxID == nil || reads == nil {
			t.Fatalf("no figures in %q", info)
		}
		return num[1] + "/" + maxID[1] + "/" + reads[1]
	}
	var got []string
	for _, step := range [][]string{
		{"HSET", "a", "t", "x"}, {"HSET", "b", "t", "y"}, nil,
		{"HSET", "a", "t", "z"}, nil,
		{"HSET", "a", "t", "w"}, {"HSET", "a", "t", "v"}, nil,
		{"UNLINK", "b"}, nil,
		{"HSET", "c", "t", "u", "v", "bad"}, nil,
		{"HSET", "d", "t", "u"}, nil,
		{"UNLINK", "zz"}, {"HSET", "e", "t", "q"}, nil,
		{"HSET", "nomatch:1", "t", "x"}, nil,
		{"EXPIRE", "a", "100"}, nil,
		{"HDEL", "e", "t"}, nil,
		{"RENAME", "a", "b"}, nil,
		{"HSET", "c", "t", "ok"}, nil,
		{"PERSIST", "b"}, {"HSET", "d", "t", "again"}, nil,
	} {
		if step == nil {
			got = append(got, state())
			continue
		}
		h.do(step...)
	}
	want := "2/2/2 2/3/2 2/5/2 1/5/1 1/5/1 2/6/2 3/7/3 3/7/3 3/7/3 2/7/2 2/7/2 2/7/2 2/8/2"
	if g := strings.Join(got, " "); g != want {
		t.Errorf("docs/max_doc_id/wildcard reads:\n got %s\nwant %s", g, want)
	}
}

// RediSearch's inverted index keeps the fields of every document it took
// a term from, deleted ones included, and opens a reader for a field by
// them: @body:cafe still reads cafe's postings after the only document
// with cafe in its body went, and builds no reader for a field the term
// never was in (Redis 8.12).
func TestTermReaderKeepsDeletedDocumentsFields(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "fm", "SCHEMA", "title", "TEXT", "body", "TEXT")
	h.do("HSET", "a", "body", "cafe")
	h.do("HSET", "b", "title", "cafe")
	// RediSearch indexes as keys are written; CacheStorm when a query
	// comes, so one does here.
	h.do("FT.SEARCH", "fm", "cafe", "NOCONTENT")
	h.do("UNLINK", "a")
	h.do("HSET", "c", "title", "zzz")
	for _, c := range []struct{ query, want string }{
		{"@body:cafe", "TEXT Term=cafe Number of reading operations=0 Estimated number of matches=1\nRP Index:0 | Scorer:0 | Sorter:0"},
		{"@body:zzz", "EMPTY Number of reading operations=0\nRP Index:0 | Scorer:0 | Sorter:0"},
		// Redis' optional reads to the last id, a's included, and asks its
		// child for each; ours reads the documents there are.
		{"~(cafe @body:cafe)", "OPTIONAL Number of reading operations=2\n  INTERSECT Number of reading operations=0\n    TEXT Term=cafe Number of reading operations=1 Estimated number of matches=1\n    TEXT Term=cafe Number of reading operations=0 Estimated number of matches=1\nRP Index:2 | Scorer:2 | Sorter:2"},
	} {
		if got := profileOutline(t, h.do("FT.PROFILE", "fm", "SEARCH", "QUERY", c.query, "NOCONTENT", "DIALECT", "1")); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.query, got, c.want)
		}
	}
}

// A document that matches a union by another branch than its vector range has
// no distance, and the field comes first in every document that has one.
func TestVectorRangeYieldsWhereItMatched(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT")
	h.do("HSET", "a", "t", "aa", "v", float32Pair(1, 1))
	h.do("HSET", "b", "t", "bb", "v", float32Pair(1, 2))
	h.do("HSET", "c", "t", "bb", "v", float32Pair(9, 9))
	h.expect("*5\r\n:2\r\n$1\r\na\r\n*4\r\n$1\r\nt\r\n$2\r\naa\r\n$1\r\nv\r\n$8\r\n"+float32Pair(1, 1)+"\r\n"+
		"$1\r\nb\r\n*6\r\n$1\r\nd\r\n$1\r\n1\r\n$1\r\nt\r\n$2\r\nbb\r\n$1\r\nv\r\n$8\r\n"+float32Pair(1, 2)+"\r\n",
		"FT.SEARCH", "i", "aa | (bb @v:[VECTOR_RANGE 2 $b]=>{$YIELD_DISTANCE_AS: d})", "PARAMS", "2", "b", float32Pair(1, 1), "DIALECT", "2", "SCORER", "DOCSCORE")
}

// A zero vector has no cosine distance: a KNN with a filter leaves it out,
// one without a filter does not.
func TestKNNOfVectorsWithoutDistance(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "COSINE", "t", "TEXT")
	h.do("HSET", "zero", "t", "aa", "v", float32Pair(0, 0))
	h.do("HSET", "far", "t", "aa", "v", float32Pair(-1, 0))
	h.do("HSET", "near", "t", "aa", "v", float32Pair(1, 0))
	params := []string{"PARAMS", "2", "b", float32Pair(1, 0), "DIALECT", "2", "NOCONTENT"}
	h.expect("*3\r\n:2\r\n$3\r\nfar\r\n$4\r\nnear\r\n", append([]string{"FT.SEARCH", "i", "aa=>[KNN 3 @v $b]"}, params...)...)
	h.expect("*4\r\n:3\r\n$4\r\nzero\r\n$3\r\nfar\r\n$4\r\nnear\r\n", append([]string{"FT.SEARCH", "i", "*=>[KNN 3 @v $b]"}, params...)...)
}
