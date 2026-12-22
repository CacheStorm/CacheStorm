package vectorset

import (
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// redisVectors holds VADD FP32 inputs with the VEMB RAW (vector bytes, l2,
// Q8 range) and VEMB outputs Redis 8.2.11 returned for them.
var redisVectors = []struct {
	quant Quant
	in    []uint32
	raw   string
	l2    uint32
	rng   uint32
	emb   []uint32
}{
	{0, []uint32{0xc0600000}, "000080bf", 0x40600000, 0, []uint32{0xc0600000}},
	{0, []uint32{0xc44189a6, 0x44c7cbc1, 0x430f01bb, 0xc4cf9460, 0xc3a9f0f4, 0xc3ec9b29, 0xc48b6512}, "bb9590be9a42153f90ab553d38131bbfe6e9fdbd7cc230be0146d0be", 0x452b566c, 0, []uint32{0xc44189a6, 0x44c7cbc0, 0x430f01bb, 0xc4cf9461, 0xc3a9f0f4, 0xc3ec9b29, 0xc48b6512}},
	{0, []uint32{0x3f337302, 0x3f10c1b5, 0x3f82a93e, 0xbd0eff47, 0x3f2c49e4, 0xbf15dd10, 0xbfb91c4f, 0x3d5b9328, 0x3fed9ce5}, "5ed07a3e16534a3e949fb63e87dd47bc3ece703e5c7651be055d01bfcf72993ce30d263f", 0x403728e3, 0, []uint32{0x3f337302, 0x3f10c1b5, 0x3f82a93e, 0xbd0eff47, 0x3f2c49e4, 0xbf15dd10, 0xbfb91c50, 0x3d5b9328, 0x3fed9ce5}},
	{0, []uint32{0x3f7c2727, 0xbf8da359, 0x3edcd540, 0x3fd13a19, 0xbeff29b6, 0x3f8c72bb, 0x3cb0dfa3, 0xbf098a93, 0xbf0b3e95, 0x3f5916be, 0x3f03c9a8, 0x3ee65acb, 0xbfb96262}, "16939c3e8ae6afbe5d20093e6deb013f91711ebe3c6cae3ed9a8db3b10d02abe8bed2cbe2dcd863ed8aa233ef5090f3ea33ae6be", 0x404e22b1, 0, []uint32{0x3f7c2727, 0xbf8da359, 0x3edcd540, 0x3fd13a1a, 0xbeff29b7, 0x3f8c72bb, 0x3cb0dfa3, 0xbf098a93, 0xbf0b3e95, 0x3f5916bd, 0x3f03c9a8, 0x3ee65acb, 0xbfb96262}},
	{0, []uint32{0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000}, "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000", 0x3f800000, 0, []uint32{0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000}},
	{1, []uint32{0xc0600000}, "81", 0x40600000, 0x3f800000, []uint32{0xc0600000}},
	{1, []uint32{0x42c50206, 0xc4a5e7dc, 0xc3ca1e7c, 0x4312541c, 0xc326d5a0, 0x4484492a, 0x443ea7ca}, "0981d90ef06549", 0x44eff880, 0x3f30fcd9, []uint32{0x42bc1d12, 0xc4a5e7dc, 0xc3cbca28, 0x43124f80, 0xc3273648, 0x4483f0d5, 0x443eb9ec}},
	{1, []uint32{0x3e3a8ff2, 0xbf4bb4dc, 0xbe0f5e30, 0xc021cabb, 0x3fe17575, 0xbfc21abb, 0x3f411e7f, 0xbffc1114, 0xbe698801}, "09d8f98158b4269df5", 0x4083da9a, 0x3f1d101e, []uint32{0x3e3772f9, 0xbf4bd515, 0xbe0eaec1, 0xc021cabb, 0x3fe0372f, 0xbfc1a406, 0x3f41a406, 0xbffc3e15, 0xbe60372f}},
	{1, []uint32{0xbf9696d4, 0x3f648b38, 0x3f763980, 0xbf7ffb79, 0xbf24cca8, 0x3f2a19ea, 0x3f69230a, 0xbfdd65f2, 0xbdfac7cc, 0xbf8258e7, 0x3d7387fa, 0x3fd7b8d1, 0x3efb612f}, "aa4247b7d1314381f7b5047c24", 0x40660b5d, 0x3ef660d8, []uint32{0xbf95ec57, 0x3f661d5d, 0x3f778c30, 0xbf7e8552, 0xbf23de9b, 0x3f2ad7bc, 0x3f6999ec, 0xbfdd65f2, 0xbdfb08c3, 0xbf82bf3a, 0x3d5f243a, 0x3fd82b18, 0x3efb08c3}},
	{1, []uint32{0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000}, "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000", 0x3f800000, 0x00000000, []uint32{0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000, 0x00000000}},
	{2, []uint32{0xc0600000}, "0000000000000000", 0x40600000, 0, []uint32{0xbf800000}},
	{2, []uint32{0xc459b636, 0xc4e24e0f, 0xc3a2e166, 0x44d4baee, 0xc2c6611c, 0x44d11cb6, 0xc4bd2683}, "2800000000000000", 0x4559bc55, 0, []uint32{0xbf800000, 0xbf800000, 0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000}},
	{2, []uint32{0x3f10c4b5, 0xbf511fec, 0x3fa09822, 0xbfc1dd12, 0x3ed6424f, 0x3fa02cc7, 0x3e8fc36c, 0x3fcd59f1, 0x3f833ca7}, "f501000000000000", 0x404d663c, 0, []uint32{0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000}},
	{2, []uint32{0xbf13810a, 0xbf97d1a9, 0x3f9fef14, 0x3eabf9d9, 0x401e9ce5, 0x3fcc5444, 0x3e2dfddc, 0xbf554ff3, 0x3e712706, 0x3ebaf5dc, 0xbf956d60, 0x3eac269c, 0xbd8e22a0}, "7c0b000000000000", 0x4073ab75, 0, []uint32{0xbf800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000}},
	{2, []uint32{0xc01d8384, 0x3f45c914, 0xbf52ac76, 0x3f8638ff, 0xbe905718, 0x3e566968, 0x3f4ec94e, 0xbe300b26, 0x3fdbd304, 0x3f823cca, 0xbf3198d1, 0x3ec1eb25, 0x400311f3, 0xbebe8843, 0x3f1b4a28, 0x3f947582, 0x3f7a5c39, 0x3ed14f04, 0xbf402502, 0xbf5a26f6, 0x3f899b54, 0xbe10ffed, 0xbfc4c51f, 0x3ed9d8c0, 0x3e6aa672, 0x3d9b55cb, 0x3f3c478e, 0xbf001013, 0x3e7cf1f5, 0x3fb50d76, 0x3f3f570d, 0xbd30aa11, 0x3f648a06, 0x4008b62e, 0x3f7b4647, 0xbec2c5fc, 0xbe1bfd9d, 0xbeeb6beb, 0x3f0e034e, 0xbf6895be, 0x3fe51c3c, 0x3f7e9ab0, 0xbec1429b, 0x3eccfe29, 0xbf2ed7a3, 0xbea9df37, 0xbcd42a97, 0x3fc886fd, 0x3f3fa974, 0x3e6fe057, 0x3f8b4869, 0xbf8cebd3, 0xbe2d03be, 0x3f8dc08b, 0x3fde38c6, 0x3f7014cb, 0xbf3b9624, 0x3fc15eb8, 0xbf25eb4c, 0x3f8ac21c, 0xbf5d8621, 0xbf8bd240, 0xbe096a42, 0x3f65e006, 0xbee935df, 0xbfcced3e, 0x3f0369ff, 0xbb38a23b, 0xbfa75160, 0xbf827bda}, "6adb9377478be78a0400000000000000", 0x4101f79b, 0, []uint32{0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0xbf800000, 0x3f800000, 0xbf800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0xbf800000, 0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000, 0xbf800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0xbf800000, 0x3f800000, 0x3f800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000, 0x3f800000, 0xbf800000, 0xbf800000, 0xbf800000, 0x3f800000, 0xbf800000, 0xbf800000, 0x3f800000, 0xbf800000, 0xbf800000, 0xbf800000}},
}

func floats(bits []uint32) []float32 {
	out := make([]float32, len(bits))
	for i, x := range bits {
		out[i] = math.Float32frombits(x)
	}
	return out
}

func TestVectorsAsRedisStoresThem(t *testing.T) {
	for i, g := range redisVectors {
		in := floats(g.in)
		ix := New(uint32(len(in)), g.quant, 0)
		n := ix.Insert(in, nil, 0)
		if got := hex.EncodeToString(ix.Raw(n)); got != g.raw {
			t.Fatalf("case %d: raw %s, want %s", i, got, g.raw)
		}
		if math.Float32bits(n.L2()) != g.l2 {
			t.Fatalf("case %d: l2 %x, want %x", i, math.Float32bits(n.L2()), g.l2)
		}
		if g.quant == QuantQ8 && math.Float32bits(n.QRange()) != g.rng {
			t.Fatalf("case %d: range %x, want %x", i, math.Float32bits(n.QRange()), g.rng)
		}
		for j, x := range ix.Vector(n) {
			if math.Float32bits(x) != g.emb[j] {
				t.Fatalf("case %d: emb[%d] %x, want %x", i, j, math.Float32bits(x), g.emb[j])
			}
		}
	}
}

// A half is not always exact: Redis stores -1/2 of the largest as -63 here.
func TestQuantizeHalf(t *testing.T) {
	ix := New(3, QuantQ8, 0)
	if got := ix.Raw(ix.Insert([]float32{-1, 0.5, 2}, nil, 0)); string(got) != "\xc1\x20\x7f" {
		t.Fatalf("%x", got)
	}
}

func TestDistances(t *testing.T) {
	for _, c := range []struct {
		quant Quant
		a, b  []float32
		want  float32
	}{
		{QuantNone, []float32{1, 0, 0}, []float32{0, 1, 0}, 1},
		{QuantNone, []float32{1, 0, 0}, []float32{-2, 0, 0}, 2},
		{QuantNone, []float32{0, 5, 0}, []float32{0, 1, 0}, 0},
		{QuantQ8, []float32{1, 2, 3}, []float32{-1, -2, -3}, 2},
		{QuantQ8, []float32{0, 0, 0}, []float32{1, 2, 3}, 1},
		{QuantBin, []float32{1, 1, 1, 1}, []float32{1, -1, 1, 1}, 0.5},
	} {
		ix := New(uint32(len(c.a)), c.quant, 0)
		if got := ix.Distance(ix.Insert(c.a, nil, 0), ix.Insert(c.b, nil, 0)); got != c.want {
			t.Errorf("quant %d %v %v: %v, want %v", c.quant, c.a, c.b, got, c.want)
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for n := range 70 {
		a, b := make([]int8, n), make([]int8, n)
		var want int32
		for i := range a {
			a[i], b[i] = int8(r.IntN(255)-127), int8(r.IntN(255)-127)
			want += int32(a[i]) * int32(b[i])
		}
		if got := dotInt8(a, b); got != want {
			t.Fatalf("dot of %d: %d, want %d", n, got, want)
		}
	}
}

type redisQuery struct {
	Vec       []uint32   `json:"vec"`
	Count     int        `json:"count"`
	EF        int        `json:"ef"`
	Truth     bool       `json:"truth"`
	FilterG   int        `json:"filter_g"`
	FilterEF  int        `json:"filter_ef"`
	HasFilter bool       `json:"has_filter"`
	Res       [][]string `json:"res"`
}

type redisNode struct {
	Ele    string   `json:"ele"`
	Attr   string   `json:"attr"`
	Vec    string   `json:"vec"`
	Params []uint64 `json:"params"`
}

type redisSet struct {
	Key   string `json:"key"`
	Quant string `json:"quant"`
	Dim   uint32 `json:"dim"`
	M     uint32 `json:"m"`
	EF    int    `json:"ef"`
	Ops   []struct {
		Op  string   `json:"op"`
		Ele string   `json:"ele"`
		Vec []uint32 `json:"vec"`
		G   int      `json:"g"`
	} `json:"ops"`
	Queries   []redisQuery `json:"queries"`
	Dump      []redisNode  `json:"dump"`
	RestoredQ []redisQuery `json:"restored_queries"`
	Init      []redisNode  `json:"init"`
}

type element struct {
	name  string
	group int
}

// queryAsRedis checks that exact searches give what Redis replied to VSIM
// TRUTH, and that approximate ones find nearly as near elements as Redis'
// did.
func queryAsRedis(t *testing.T, ix *Index, queries []redisQuery) {
	t.Helper()
	ours, theirs := 0.0, 0.0
	for qi, q := range queries {
		ef := q.EF
		if ef == 0 {
			ef = 100
		}
		ef = min(max(ef, q.Count), int(ix.Len()))
		var filter func(any) bool
		if q.HasFilter {
			filter = func(v any) bool { return v.(element).group == q.FilterG }
		}
		var nodes []*Node
		var dists []float32
		if q.Truth {
			nodes, dists = ix.Exact(floats(q.Vec), ef, filter)
		} else {
			budget := q.FilterEF
			if budget == 0 {
				budget = q.Count * 100
			}
			nodes, dists = ix.Search(floats(q.Vec), ef, filter, budget)
		}
		nodes = nodes[:min(len(nodes), q.Count)]
		scores := map[string]float64{}
		for i, res := range q.Res {
			want, err := strconv.ParseFloat(res[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			scores[res[0]] = want
			if !q.Truth {
				theirs += want
				if i < len(nodes) {
					ours += 1 - float64(dists[i])/2
				}
			} else if i >= len(nodes) || 1-float64(dists[i])/2 != want {
				t.Fatalf("query %d: result %d of %d is not Redis' %v", qi, i, len(nodes), res)
			}
		}
		for i, n := range nodes {
			if want, ok := scores[n.Value.(element).name]; ok && 1-float64(dists[i])/2 != want {
				t.Fatalf("query %d: %v scores %v, Redis says %v", qi, n.Value, 1-float64(dists[i])/2, want)
			}
		}
	}
	if ours < theirs*0.97 {
		t.Fatalf("approximate searches score %.3f in all, Redis' %.3f", ours, theirs)
	}
}

func loadRedisNodes(t *testing.T, s *redisSet, quant Quant, in []redisNode) (*Index, map[string]*Node) {
	t.Helper()
	ix, nodes := New(s.Dim, quant, s.M), map[string]*Node{}
	for _, rn := range in {
		raw, err := hex.DecodeString(rn.Vec)
		if err != nil {
			t.Fatal(err)
		}
		group := -1
		if rn.Attr != "" {
			group = int(rn.Attr[len(rn.Attr)-2] - '0')
		}
		n, err := ix.Load(raw, rn.Params, element{rn.Ele, group})
		if err != nil {
			t.Fatalf("%s: %v", rn.Ele, err)
		}
		nodes[rn.Ele] = n
	}
	if err := ix.FinishLoad(); err != nil {
		t.Fatal(err)
	}
	return ix, nodes
}

// testdata/redis82_vsim.json.gz holds VADD, VREM and VSIM calls with Redis
// 8.2.11's replies, and vector sets it dumped.
func TestSearchesAsRedis(t *testing.T) {
	f, err := os.Open("testdata/redis82_vsim.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Cases []redisSet `json:"cases"`
	}
	if err := json.NewDecoder(zr).Decode(&data); err != nil {
		t.Fatal(err)
	}
	quants := map[string]Quant{"NOQUANT": QuantNone, "Q8": QuantQ8, "BIN": QuantBin}
	for i := range data.Cases {
		s := &data.Cases[i]
		t.Run(s.Key, func(t *testing.T) {
			ix, nodes := loadRedisNodes(t, s, quants[s.Quant], s.Init)
			for _, op := range s.Ops {
				if old := nodes[op.Ele]; old != nil {
					ix.Delete(old)
					delete(nodes, op.Ele)
				}
				if op.Op == "add" {
					nodes[op.Ele] = ix.Insert(floats(op.Vec), element{op.Ele, op.G}, 200)
				}
			}
			checkGraph(t, ix)
			queryAsRedis(t, ix, s.Queries)
			if len(s.Dump) == 0 {
				return
			}
			ix, nodes = loadRedisNodes(t, s, quants[s.Quant], s.Dump)
			checkGraph(t, ix)
			queryAsRedis(t, ix, s.RestoredQ)
			for _, rn := range s.Dump {
				raw, params := ix.Serialize(nodes[rn.Ele])
				if hex.EncodeToString(raw) != rn.Vec || len(params) != len(rn.Params) ||
					params[0] != rn.Params[0] || params[1] != rn.Params[1] || params[len(params)-1] != rn.Params[len(params)-1] {
					t.Fatalf("%s is saved as %x %v, by Redis as %s %v", rn.Ele, raw, params, rn.Vec, rn.Params)
				}
				at := 2
				for range nodes[rn.Ele].links {
					end := at + 2 + int(params[at])
					want := slices.Sorted(slices.Values(rn.Params[at+2 : end]))
					if !slices.Equal(slices.Sorted(slices.Values(params[at+2:end])), want) || !slices.Equal(params[at:at+2], rn.Params[at:at+2]) {
						t.Fatalf("%s: links %v, want %v", rn.Ele, params[at:end], want)
					}
					if end > at+2 && params[end]>>32 != rn.Params[end]>>32 {
						t.Fatalf("%s: farthest link %x, Redis says %x", rn.Ele, params[end], rn.Params[end])
					}
					at = end + 1
				}
			}
		})
	}
}

func randomVectors(r *rand.Rand, n, dim int) [][]float32 {
	out := make([][]float32, n)
	for i := range out {
		out[i] = make([]float32, dim)
		for j := range out[i] {
			out[i][j] = float32(r.NormFloat64())
		}
	}
	return out
}

func reachable(ix *Index) int {
	if ix.entry == nil {
		return 0
	}
	seen := map[uint32]bool{ix.entry.slot: true}
	open := []uint32{ix.entry.slot}
	for len(open) > 0 {
		n := ix.nodes[open[len(open)-1]]
		open = open[:len(open)-1]
		for _, l := range n.links[0] {
			if !seen[l.slot] {
				seen[l.slot] = true
				open = append(open, l.slot)
			}
		}
	}
	return len(seen)
}

func checkGraph(t *testing.T, ix *Index) {
	t.Helper()
	var links int64
	top := 0
	for slot, n := range ix.nodes {
		if int(n.slot) != slot {
			t.Fatalf("node at slot %d thinks it is at %d", slot, n.slot)
		}
		top = max(top, len(n.links))
		for level := range n.links {
			links += int64(len(n.links[level]))
			seen := map[uint32]bool{}
			for i, l := range n.links[level] {
				if l.slot == n.slot || seen[l.slot] || !ix.linked(l.slot, n.slot, level) {
					t.Fatalf("bad link from %d to %d on level %d", slot, l.slot, level)
				}
				if l.dist != ix.between(n.slot, l.slot) || i > 0 && l.dist < n.links[level][i-1].dist {
					t.Fatalf("link from %d to %d: distance %v out of order or wrong", slot, l.slot, l.dist)
				}
				seen[l.slot] = true
			}
		}
	}
	if links != ix.links || len(ix.nodes) > 0 && len(ix.entry.links) != top {
		t.Fatalf("%d links counted as %d; entry of %d levels, top %d", links, ix.links, len(ix.entry.links), top)
	}
	if got := reachable(ix); got != len(ix.nodes) {
		t.Fatalf("%d of %d nodes reachable", got, len(ix.nodes))
	}
}

// recall is the share of the 10 nearest, or as near ones, that searches find.
func recall(ix *Index, queries [][]float32, ef int) float64 {
	hits, total := 0, 0
	for _, q := range queries {
		_, got := ix.Search(q, ef, nil, 0)
		_, want := ix.Exact(q, 10, nil)
		for i := range want {
			total++
			if i < len(got) && got[i] <= want[len(want)-1] {
				hits++
			}
		}
	}
	return float64(hits) / float64(total)
}

func TestRecall(t *testing.T) {
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		t.Run(strconv.Itoa(int(q)), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(1, uint64(q)))
			ix := New(32, q, 16)
			ix.levels = rand.New(rand.NewPCG(1, 2))
			var nodes []*Node
			for i, v := range randomVectors(r, 3000, 32) {
				nodes = append(nodes, ix.Insert(v, i, 200))
			}
			queries := randomVectors(r, 100, 32)
			full := recall(ix, queries, 100)
			for _, i := range r.Perm(3000)[:1500] {
				ix.Delete(nodes[i])
			}
			checkGraph(t, ix)
			half := recall(ix, queries, 100)
			t.Logf("recall@10 %.3f, after deleting half %.3f", full, half)
			if full < 0.98 || half < 0.98 {
				t.Fatal("too low")
			}
		})
	}
}

// Clustered vectors are where pruning by distance alone cuts a graph up.
func TestRecallOfClusters(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 4))
	ix := New(16, QuantQ8, 8)
	centers := randomVectors(r, 40, 16)
	near := func() []float32 {
		v := slices.Clone(centers[r.IntN(len(centers))])
		for i := range v {
			v[i] += float32(r.NormFloat64()) * 0.02
		}
		return v
	}
	for i := range 4000 {
		ix.Insert(near(), i, 100)
	}
	checkGraph(t, ix)
	queries := make([][]float32, 100)
	for i := range queries {
		queries[i] = near()
	}
	if got := recall(ix, queries, 100); got < 0.9 {
		t.Fatalf("recall %.3f", got)
	}
}

func TestChurn(t *testing.T) {
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		for _, m := range []uint32{4, 16} {
			r := rand.New(rand.NewPCG(uint64(m), uint64(q)))
			ix := New(8, q, m)
			var nodes []*Node
			var lastID uint64
			for op := range 3000 {
				if len(nodes) > 0 && r.IntN(5) < 2 {
					k := r.IntN(len(nodes))
					if op%17 == 0 {
						k = slices.Index(nodes, ix.entry)
					}
					ix.Delete(nodes[k])
					nodes[k] = nodes[len(nodes)-1]
					nodes = nodes[:len(nodes)-1]
				} else {
					v := randomVectors(r, 1, 8)[0]
					if r.IntN(10) == 0 && len(nodes) > 0 {
						v = ix.Vector(nodes[r.IntN(len(nodes))])
					}
					n := ix.Insert(v, op, 1+r.IntN(50))
					if n.ID() != lastID+1 {
						t.Fatalf("id %d after %d", n.ID(), lastID)
					}
					lastID = n.ID()
					nodes = append(nodes, n)
				}
				if op%100 == 0 {
					checkGraph(t, ix)
				}
			}
			for len(nodes) > 0 {
				ix.Delete(nodes[len(nodes)-1])
				nodes = nodes[:len(nodes)-1]
				if len(nodes)%50 == 0 {
					checkGraph(t, ix)
				}
			}
			if ix.Len() != 0 || ix.entry != nil || ix.links != 0 || len(ix.i8.chunks)+len(ix.f32.chunks)+len(ix.sign.chunks) != 0 {
				t.Fatal("index not empty")
			}
			if res, _ := ix.Search(make([]float32, 8), 5, nil, 0); res != nil {
				t.Fatal("search on empty index")
			}
		}
	}
}

// Many equal vectors fill each other's links with distance 0.
func TestEqualVectors(t *testing.T) {
	ix := New(4, QuantQ8, 4)
	for i := range 500 {
		ix.Insert([]float32{1, 2, 3, float32(i / 250)}, i, 20)
	}
	checkGraph(t, ix)
	for len(ix.nodes) > 100 {
		ix.Delete(ix.nodes[len(ix.nodes)/2])
	}
	checkGraph(t, ix)
}

func TestNotANumber(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 9))
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		ix := New(3, q, 4)
		bad := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 3e38, 0, 1}
		for i := range 300 {
			ix.Insert([]float32{bad[r.IntN(6)], bad[r.IntN(6)], bad[r.IntN(6)]}, i, 20)
			ix.Search([]float32{bad[r.IntN(6)], 1, 1}, 5, nil, 0)
			if i%3 == 2 {
				ix.Delete(ix.nodes[r.IntN(len(ix.nodes))])
			}
		}
	}
}

func TestFilteredSearch(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 3))
	ix := New(16, QuantQ8, 16)
	for i, v := range randomVectors(r, 2000, 16) {
		ix.Insert(v, i, 100)
	}
	for _, every := range []int{2, 50, 1999} {
		filter := func(v any) bool { return v.(int)%every == 0 }
		q := randomVectors(r, 1, 16)[0]
		got, dists := ix.Search(q, 10, filter, 0)
		want, _ := ix.Exact(q, 10, filter)
		if len(got) != len(want) {
			t.Fatalf("one in %d: %d results, want %d", every, len(got), len(want))
		}
		for i, n := range got {
			if !filter(n.Value) || i > 0 && dists[i] < dists[i-1] {
				t.Fatalf("one in %d: result %d is %v", every, i, n.Value)
			}
		}
	}
	calls := 0
	ix.Search(randomVectors(r, 1, 16)[0], 10, func(any) bool { calls++; return false }, 100)
	if calls > 101*32 {
		t.Fatalf("a search with a budget of 100 checked %d nodes", calls)
	}
}

func reload(t *testing.T, ix *Index, version uint64) *Index {
	t.Helper()
	out := New(ix.Dim(), ix.Quant(), ix.M())
	for _, n := range ix.Nodes() {
		raw, params := ix.Serialize(n)
		if version == 0 {
			old := []uint64{params[0], params[1] & 0xff}
			at := 2
			for range n.links {
				end := at + 2 + int(params[at])
				old = append(old, params[at:end]...)
				at = end + 1
			}
			params = append(old, params[at])
		}
		if _, err := out.Load(raw, params, n.Value); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.FinishLoad(); err != nil {
		t.Fatal(err)
	}
	return out
}

func sameIndex(t *testing.T, a, b *Index) {
	t.Helper()
	checkGraph(t, b)
	if a.Len() != b.Len() || a.MaxLevel() != b.MaxLevel() {
		t.Fatalf("%d nodes of %d levels, want %d and %d", b.Len(), b.MaxLevel(), a.Len(), a.MaxLevel())
	}
	for i, n := range a.Nodes() {
		m := b.Nodes()[i]
		if m.id != n.id || m.length != n.length || m.scale != n.scale || m.Value != n.Value || string(a.Raw(n)) != string(b.Raw(m)) {
			t.Fatalf("node %d differs", n.id)
		}
		for level := range n.links {
			got, want := slices.SortedFunc(slices.Values(m.links[level]), byDistance), slices.SortedFunc(slices.Values(n.links[level]), byDistance)
			if !slices.Equal(got, want) {
				t.Fatalf("node %d: links %v, want %v", n.id, got, want)
			}
		}
	}
}

func TestSaveAndLoad(t *testing.T) {
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		r := rand.New(rand.NewPCG(3, uint64(q)))
		ix := New(10, q, 8)
		for i, v := range randomVectors(r, 600, 10) {
			ix.Insert(v, i, 100)
		}
		for range 150 {
			ix.Delete(ix.nodes[r.IntN(len(ix.nodes))])
		}
		for version := range uint64(2) {
			back := reload(t, ix, version)
			sameIndex(t, ix, back)
			var highest uint64
			for _, n := range ix.nodes {
				highest = max(highest, n.id)
			}
			if n := back.Insert(make([]float32, 10), "new", 100); n.ID() != highest+1 {
				t.Fatalf("id after loading %d, want %d", n.ID(), highest+1)
			}
			back.Delete(back.entry)
			checkGraph(t, back)
		}
		c := ix.Clone(func(n *Node) any { return n.Value })
		sameIndex(t, ix, c)
		for len(c.nodes) > 0 {
			c.Delete(c.nodes[0])
		}
		checkGraph(t, ix)
	}
}

func TestLoadRefusesCorruptData(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 5))
	ix := New(4, QuantQ8, 4)
	for i, v := range randomVectors(r, 40, 4) {
		ix.Insert(v, i, 50)
	}
	type saved struct {
		raw    []byte
		params []uint64
	}
	save := func() (out []saved) {
		for _, n := range ix.nodes {
			raw, params := ix.Serialize(n)
			out = append(out, saved{raw, params})
		}
		return out
	}
	load := func(nodes []saved) (*Index, error) {
		out := New(4, QuantQ8, 4)
		for _, s := range nodes {
			if _, err := out.Load(s.raw, s.params, nil); err != nil {
				return nil, err
			}
		}
		return out, out.FinishLoad()
	}
	if _, err := load(save()); err != nil {
		t.Fatal(err)
	}
	for name, corrupt := range map[string]func(s []saved){
		"short vector":   func(s []saved) { s[0].raw = s[0].raw[:3] },
		"no params":      func(s []saved) { s[0].params = nil },
		"bad version":    func(s []saved) { s[0].params[1] |= 2 << 24 },
		"level too high": func(s []saved) { s[0].params[1] |= 16 },
		"truncated":      func(s []saved) { s[0].params = s[0].params[:len(s[0].params)-1] },
		"trailing":       func(s []saved) { s[0].params = append(s[0].params, 0) },
		"more than room": func(s []saved) { s[0].params[3] = s[0].params[2] - 1 },
		"too much room":  func(s []saved) { s[0].params[3] = maxSerialRoom + 1 },
		"farthest":       func(s []saved) { s[0].params[4+s[0].params[2]] |= 0xffff },
		"self link":      func(s []saved) { s[0].params[4] = s[0].params[0] },
		"dangling link":  func(s []saved) { s[0].params[4] = 1 << 40 },
		"double link":    func(s []saved) { s[0].params[5] = s[0].params[4] },
		"double id":      func(s []saved) { s[0].params[0] = s[1].params[0] },
		"one-way link": func(s []saved) {
			p := s[0].params
			end := 4 + p[2]
			s[0].params = slices.Concat([]uint64{p[0], p[1], p[2] - 1, p[3]}, p[5:end], []uint64{0}, p[end+1:])
		},
	} {
		nodes := save()
		corrupt(nodes)
		if _, err := load(nodes); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	accepted := 0
	for range 3000 {
		nodes := save()
		for range 1 + r.IntN(3) {
			s := &nodes[r.IntN(len(nodes))]
			if len(s.params) == 0 {
				continue
			}
			at := r.IntN(len(s.params))
			switch r.IntN(5) {
			case 0:
				s.params[at] ^= 1 << r.IntN(64)
			case 1:
				s.params[at] = uint64(r.IntN(50))
			case 2:
				s.params = s.params[:at]
			case 3:
				s.params[at] = r.Uint64()
			case 4:
				s.raw[r.IntN(len(s.raw))] ^= byte(r.IntN(256))
			}
		}
		back, err := load(nodes)
		if err != nil {
			continue
		}
		accepted++
		q := randomVectors(r, 1, 4)[0]
		back.Search(q, 5, nil, 0)
		back.Insert(q, nil, 20)
		back.Delete(back.entry)
		back.Search(q, 5, func(any) bool { return true }, 10)
	}
	if accepted == 0 {
		t.Fatal("no harmless change was accepted")
	}
}

func TestConcurrentSearches(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 8))
	ix := New(16, QuantQ8, 16)
	for i, v := range randomVectors(r, 2000, 16) {
		ix.Insert(v, i, 100)
	}
	queries := randomVectors(r, 64, 16)
	run := func(i int) []float32 {
		even := func(v any) bool { return v.(int)%2 == 0 }
		var dists []float32
		switch i % 3 {
		case 0:
			_, dists = ix.Search(queries[i], 20, nil, 0)
		case 1:
			_, dists = ix.Search(queries[i], 20, even, 500)
		default:
			_, dists = ix.Exact(queries[i], 20, even)
		}
		return dists
	}
	want := make([][]float32, len(queries))
	for i := range queries {
		want[i] = run(i)
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for it := range 200 {
				if i := (it*7 + g) % len(queries); !slices.Equal(run(i), want[i]) {
					t.Errorf("query %d gave another answer", i)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestNew(t *testing.T) {
	if New(2, QuantNone, 0).M() != DefaultM || New(2, QuantNone, 1<<20).M() != MaxM {
		t.Fatal("M")
	}
	if New(130, QuantBin, 0).VectorBytes() != 24 || New(3, QuantQ8, 0).VectorBytes() != 3 || New(3, QuantNone, 0).VectorBytes() != 12 {
		t.Fatal("vector bytes")
	}
	if New(2, QuantNone, 0).Insert([]float32{1}, nil, 10) != nil {
		t.Fatal("wrong dimension accepted")
	}
}

var (
	benchOnce sync.Once
	benchIx   *Index
	benchQs   [][]float32
)

func benchIndex(b *testing.B) (*Index, [][]float32) {
	benchOnce.Do(func() {
		r := rand.New(rand.NewPCG(1, 1))
		ix := New(128, QuantQ8, 16)
		for i, v := range randomVectors(r, 10000, 128) {
			ix.Insert(v, i, 200)
		}
		benchIx, benchQs = ix, randomVectors(r, 256, 128)
	})
	return benchIx, benchQs
}

func BenchmarkInsertQ8x128(b *testing.B) {
	ix, vecs := benchIndex(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n := ix.Insert(vecs[i%len(vecs)], i, 200)
		b.StopTimer()
		ix.Delete(n)
		b.StartTimer()
	}
}

func BenchmarkDeleteQ8x128(b *testing.B) {
	ix, vecs := benchIndex(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		n := ix.Insert(vecs[i%len(vecs)], i, 200)
		b.StartTimer()
		ix.Delete(n)
	}
}

func BenchmarkSearchQ8x128(b *testing.B) {
	ix, qs := benchIndex(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.Search(qs[i%len(qs)], 100, nil, 0)
	}
}

func BenchmarkSearchQ8x128Parallel(b *testing.B) {
	ix, qs := benchIndex(b)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			ix.Search(qs[i%len(qs)], 100, nil, 0)
			i++
		}
	})
}
