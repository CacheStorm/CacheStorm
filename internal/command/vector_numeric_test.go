package command

import (
	"bytes"
	"math"
	"strconv"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestVectorNormalizationFiniteScale(t *testing.T) {
	for _, scale := range []float64{1, 1e308, 1e-300, math.MaxFloat64, math.SmallestNonzeroFloat64} {
		v := []float64{scale, -scale, scale}
		normalizeVector(v)
		var norm float64
		for _, x := range v {
			norm += x * x
		}
		if math.IsNaN(norm) || math.Abs(norm-1) > 1e-14 {
			t.Errorf("scale %g: vector %v has squared norm %g", scale, v, norm)
		}
	}
	zero := []float64{0, 0}
	normalizeVector(zero)
	if zero[0] != 0 || zero[1] != 0 {
		t.Fatal(zero)
	}
}

func TestVectorCosineFiniteScale(t *testing.T) {
	for _, scale := range []float64{1, 1e308, 1e-300, math.MaxFloat64, math.SmallestNonzeroFloat64} {
		a, b := []float64{scale, scale}, []float64{-scale, -scale}
		for _, tc := range []struct {
			v    []float64
			want float64
		}{{a, 1}, {b, -1}, {[]float64{scale, -scale}, 0}, {[]float64{0, 0}, 0}} {
			got := cosineSimilarity(a, tc.v)
			if math.IsNaN(got) || math.Abs(got-tc.want) > 1e-14 {
				t.Errorf("scale %g: similarity %g, want %g", scale, got, tc.want)
			}
		}
		if a[0] != scale || a[1] != scale {
			t.Fatal("similarity mutated its input")
		}
	}
}

func TestVectorMergeFiniteMean(t *testing.T) {
	for _, tc := range []struct{ a, b, want float64 }{
		{16, 16, 16}, {1e308, 1e308, 1e308}, {-1e308, -1e308, -1e308},
		{math.MaxFloat64, math.MaxFloat64, math.MaxFloat64},
		{math.MaxFloat64, -math.MaxFloat64, 0},
		{math.SmallestNonzeroFloat64, 2 * math.SmallestNonzeroFloat64, 2 * math.SmallestNonzeroFloat64},
	} {
		st := store.NewStore()
		router := newVectorRouter()
		run := func(parts ...string) {
			args := make([][]byte, len(parts)-1)
			for i, arg := range parts[1:] {
				args[i] = []byte(arg)
			}
			var out bytes.Buffer
			ctx := NewContext(parts[0], args, st, resp.NewWriter(&out))
			if err := router.Execute(ctx); err != nil {
				t.Fatal(err)
			}
			v, err := resp.NewReader(&out).ReadValue()
			if err != nil || v.Type == resp.TypeError {
				t.Fatal(v, err)
			}
		}
		run("VECTOR.CREATE", "v", "1")
		run("VECTOR.ADD", "v", "a", "1", strconv.FormatFloat(tc.a, 'g', -1, 64))
		run("VECTOR.ADD", "v", "b", "1", strconv.FormatFloat(tc.b, 'g', -1, 64))
		run("VECTOR.MERGE", "v", "a", "b", "out")
		ctx := NewContext("VECTOR.GET", nil, st, nil)
		v, err := loadVectorStore(ctx, "v")
		if err != nil {
			t.Fatal(err)
		}
		if got := v.vectors["out"][0]; got != tc.want {
			t.Errorf("mean of %g and %g is %g, want %g", tc.a, tc.b, got, tc.want)
		}
	}
}
