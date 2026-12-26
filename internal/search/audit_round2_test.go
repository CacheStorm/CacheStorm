package search

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func testVec32(vals ...float32) string {
	b := make([]byte, len(vals)*4)
	for i, v := range vals {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	return string(b)
}

func testHash(kv ...string) *store.HashValue {
	h := &store.HashValue{}
	for i := 0; i < len(kv); i += 2 {
		h.SetField(kv[i], []byte(kv[i+1]))
	}
	return h
}

func TestProfileKNNEmptyFilterNoNilVectorPanic(t *testing.T) {
	st := store.NewStore()
	idx, err := ParseIndex("hi", []string{
		"ON", "HASH", "PREFIX", "1", "d:",
		"SCHEMA",
		"v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2",
		"n", "NUMERIC",
		"g", "TAG",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Set("d:0", testHash("v", testVec32(1, 0), "n", "1", "g", "a"), store.SetOptions{})
	opts := QueryOptions{Dialect: 2, Params: map[string]string{"b": testVec32(1, 0)}}
	for _, q := range []string{"@n:[100 200]=>[KNN 3 @v $b]", "@g:{missing}=>[KNN 3 @v $b]"} {
		n, err := ParseQuery(idx, q, opts)
		if err != nil {
			t.Fatal(err)
		}
		p := idx.Profile(st, n, opts, 10)
		if p.Type != "EMPTY" || p.Results != 0 {
			t.Fatalf("%q: %+v", q, p)
		}
	}
}

func TestProfileBatchesLargeKNoOverflowPanic(t *testing.T) {
	st := store.NewStore()
	idx, err := ParseIndex("fi", []string{
		"ON", "HASH", "PREFIX", "1", "d:",
		"SCHEMA",
		"v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2",
		"t", "TEXT",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Set("d:0", testHash("v", testVec32(1, 0), "t", "hello"), store.SetOptions{})
	st.Set("d:1", testHash("v", testVec32(0, 1), "t", "hello"), store.SetOptions{})
	opts := QueryOptions{Dialect: 2, Params: map[string]string{"b": testVec32(1, 0)}}
	for _, q := range []string{
		"hello=>[KNN 5000000000000000000 @v $b HYBRID_POLICY BATCHES]",
		"hello=>[KNN 9223372036854775807 @v $b HYBRID_POLICY BATCHES]",
		"hello=>[KNN 9223372036854775807 @v $b HYBRID_POLICY BATCHES BATCH_SIZE 100]",
	} {
		n, err := ParseQuery(idx, q, opts)
		if err != nil {
			t.Fatal(err)
		}
		p := idx.Profile(st, n, opts, 10)
		if p.Mode != "HYBRID_BATCHES" || p.Results != 2 {
			t.Fatalf("%q: %+v", q, p)
		}
	}
}

func TestGeoShapeIsMissingAndIndexingOps(t *testing.T) {
	st := store.NewStore()
	idx, err := ParseIndex("geo_idx", []string{
		"ON", "HASH", "PREFIX", "1", "d:",
		"SCHEMA",
		"s", "GEOSHAPE", "FLAT", "INDEXMISSING",
	})
	if err != nil {
		t.Fatal(err)
	}
	before := IndexingOps(FieldGeoShape)
	st.Set("d:1", testHash("s", "POINT(1 2)"), store.SetOptions{})
	st.Set("d:2", testHash("other", "x"), store.SetOptions{})
	opts := QueryOptions{Dialect: 2}
	n, err := ParseQuery(idx, "ismissing(@s)", opts)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := idx.Search(st, n, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Doc.Key != "d:2" {
		t.Fatalf("ismissing(@s) hits = %+v", hits)
	}
	if IndexingOps(FieldGeoShape)-before != 1 {
		t.Fatalf("IndexingOps(FieldGeoShape) delta = %d", IndexingOps(FieldGeoShape)-before)
	}
}

func TestProjectionKeepsAliasedHashFieldReadable(t *testing.T) {
	st := store.NewStore()
	idx, err := ParseIndex("proj_idx", []string{
		"ON", "HASH", "PREFIX", "1", "d:",
		"SCHEMA",
		"raw_price", "AS", "price", "NUMERIC",
		"title", "TEXT",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Set("d:1", testHash("raw_price", "42", "title", "hello"), store.SetOptions{})
	node, err := ParseQuery(idx, "*", QueryOptions{Dialect: 2})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := idx.Search(st, node, QueryOptions{Dialect: 2})
	if err != nil || len(hits) != 1 {
		t.Fatalf("Search err=%v len=%d", err, len(hits))
	}
	pd := idx.NewProjection([]string{"price"}, 1).Document(st, hits[0].Doc)
	if v, ok := pd.HashField("raw_price"); !ok || v != "42" {
		t.Fatalf("HashField(raw_price) = (%q, %v), want (\"42\", true)", v, ok)
	}
	if v, ok := FieldValue(idx, pd, "price"); !ok || v != "42" {
		t.Fatalf("FieldValue(price) = (%q, %v), want (\"42\", true)", v, ok)
	}
}

func TestGeoShapeWithinExcludesPolygonHole(t *testing.T) {
	st := store.NewStore()
	idx, err := ParseIndex("hole_idx", []string{
		"ON", "HASH", "PREFIX", "1", "d:",
		"SCHEMA",
		"s", "GEOSHAPE", "FLAT",
	})
	if err != nil {
		t.Fatal(err)
	}
	outer := "POLYGON((0 0, 10 0, 10 10, 0 10, 0 0), (2 2, 8 2, 8 8, 2 8, 2 2))"
	st.Set("d:hole", testHash("s", "POLYGON((2 2, 8 2, 8 8, 2 8, 2 2))"), store.SetOptions{})
	st.Set("d:in", testHash("s", "POLYGON((0.5 0.5, 1.5 0.5, 1.5 1.5, 0.5 1.5, 0.5 0.5))"), store.SetOptions{})
	opts := QueryOptions{Dialect: 2, Params: map[string]string{"outer": outer}}
	node, err := ParseQuery(idx, "@s:[WITHIN $outer]", opts)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := idx.Search(st, node, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Doc.Key != "d:in" {
		t.Fatalf("WITHIN outer hits = %+v, want only d:in", hits)
	}
}

func TestTextFieldBitDoesNotAliasAcrossNonTextFields(t *testing.T) {
	args := []string{"ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "f0", "TEXT"}
	for i := 1; i <= 63; i++ {
		args = append(args, "n"+string(rune('0'+i%10))+string(rune('a'+i/10)), "NUMERIC")
	}
	args = append(args, "flast", "TEXT")
	st := store.NewStore()
	idx, err := ParseIndex("idx65", args)
	if err != nil {
		t.Fatal(err)
	}
	st.Set("d:1", testHash("f0", "alpha", "flast", "omega"), store.SetOptions{})
	opts := QueryOptions{Dialect: 2}
	for _, tc := range []struct {
		q    string
		want int
	}{
		{"@f0:omega", 0},
		{"@flast:alpha", 0},
		{"@f0:alpha", 1},
		{"@flast:omega", 1},
	} {
		n, err := ParseQuery(idx, tc.q, opts)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := idx.Search(st, n, opts)
		if err != nil || len(hits) != tc.want {
			t.Fatalf("%s: err=%v len=%d, want %d", tc.q, err, len(hits), tc.want)
		}
	}
}
