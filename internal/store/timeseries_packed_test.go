package store

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"unsafe"
)

func sameSamples(a, b []TimeSeriesSample) bool {
	return slices.EqualFunc(a, b, func(x, y TimeSeriesSample) bool {
		return x.Timestamp == y.Timestamp && math.Float64bits(TSCanonical(x.Value)) == math.Float64bits(TSCanonical(y.Value))
	})
}

// Series packed until they are full read back bit for bit, take the bits
// measured, and are refused when bits are missing.
func TestTSPackedReadsBack(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	for range 300 {
		limit := uint64(64 * (6 + rng.IntN(60)))
		p, m := &TSPacked{}, &TSPacked{Measure: true}
		var want []TimeSeriesSample
		at := rng.Int64N(1 << 40)
		for {
			switch rng.IntN(5) {
			case 0:
				at += 1 + rng.Int64N(1<<34)
			case 1:
				at += 1 + rng.Int64N(20000)
			default:
				at += 1 + rng.Int64N(20)
			}
			v := math.Float64frombits(rng.Uint64())
			if rng.IntN(3) == 0 {
				v = float64(rng.IntN(100))
			}
			s := TimeSeriesSample{Timestamp: at, Value: v}
			fits := p.Add(s, limit)
			if m.Add(s, limit) != fits || m.Bits != p.Bits || p.Bits > limit {
				t.Fatalf("measured %d bits, wrote %d of %d", m.Bits, p.Bits, limit)
			}
			if !fits {
				break
			}
			want = append(want, s)
		}
		got, err := p.Samples()
		if err != nil || !sameSamples(got, want) {
			t.Fatalf("read %d of %d samples: %v", len(got), len(want), err)
		}
		if len(want) > 1 {
			p.Bits--
			if _, err := p.Samples(); err == nil {
				t.Fatal("a missing bit went unnoticed")
			}
		}
	}
}

// What Redis 8.12 writes: the number of bits, and the first word.
func TestTSPackedAsRedisWrites(t *testing.T) {
	for _, c := range []struct {
		samples []TimeSeriesSample
		bits    uint64
		word    uint64
	}{
		{[]TimeSeriesSample{{1000, 1.5}, {1001, 1.5}}, 8, 0b101},
		{[]TimeSeriesSample{{1000, 1.5}, {1002, 1.5}}, 8, 0b1001},
		{[]TimeSeriesSample{{1000, 1.5}, {1033, 1.5}}, 12, 0b100001_011},
		{[]TimeSeriesSample{{1000, 1.5}, {2000, 1.5}}, 16, 1000<<4 | 0b0111},
		{[]TimeSeriesSample{{1000, 1.5}, {101000, 1.5}}, 39, 100000<<6 | 0b011111},
		{[]TimeSeriesSample{{1000, 1.5}, {1001, -1.5}}, 21, 1<<20 | 0b11<<7 | 0b101},
	} {
		if p := tsPack(c.samples, false); p.Bits != c.bits || p.Words[0] != c.word {
			t.Errorf("%v: %d bits %b, want %d bits %b", c.samples, p.Bits, p.Words[0], c.bits, c.word)
		}
	}
}

// Random writes and deletions leave a series as a plain list of samples would
// be, with every sample in one chunk, no chunk much too long, and the chunks
// as they are said to be when counted afresh.
func TestTSChunksHoldTheSamples(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 9))
	for round := range 120 {
		v := NewTimeSeriesValue(0)
		v.ChunkSize, v.Uncompressed = int64(48+16*rng.IntN(8)), round%3 == 0
		plain := map[int64]float64{}
		for range 400 {
			switch at := rng.Int64N(2000); rng.IntN(12) {
			case 0:
				to := at + rng.Int64N(200)
				gone := 0
				for k := range plain {
					if at <= k && k <= to {
						delete(plain, k)
						gone++
					}
				}
				if got := v.DeleteRange(at, to); got != gone {
					t.Fatalf("deleted %d, want %d", got, gone)
				}
			case 1, 2, 3, 4:
				if last, ok := v.Last(); ok {
					at = last.Timestamp + 1 + rng.Int64N(9)
				}
				fallthrough
			default:
				value := rng.Float64()
				plain[at] = value
				if _, err := v.Upsert(at, value, "LAST"); err != nil {
					t.Fatal(err)
				}
			}
			next := 0
			for _, c := range v.Chunks() {
				if len(c.Samples) == 0 && len(plain) > 0 {
					t.Fatal("an empty chunk")
				}
				if len(c.Samples) > 0 && &c.Samples[0] != &v.Samples[next] {
					t.Fatal("a chunk is out of place")
				}
				next += len(c.Samples)
				if c.Size > 2*v.ChunkSize+tsLateBits/8 {
					t.Fatalf("a chunk of %d bytes, not %d", c.Size, v.ChunkSize)
				}
			}
			if next != len(plain) || len(v.Samples) != len(plain) {
				t.Fatalf("%d samples in chunks, %d in all, want %d", next, len(v.Samples), len(plain))
			}
		}
		for i, s := range v.Samples {
			if i > 0 && v.Samples[i-1].Timestamp >= s.Timestamp || plain[s.Timestamp] != s.Value {
				t.Fatalf("sample %d is %v", i, s)
			}
		}
	}
}

// Late samples split a chunk grown by over a fifth, the larger half first.
func TestTSLateSamplesSplitChunks(t *testing.T) {
	v := NewTimeSeriesValue(0)
	v.ChunkSize, v.Uncompressed = 64, true
	for at := int64(10); at <= 100; at += 10 {
		v.Upsert(at, 1, "") //nolint:errcheck
	}
	for _, c := range []struct {
		at   int64
		want []int
	}{
		{0, []int{4, 4, 2}}, {11, []int{5, 4, 2}}, {12, []int{4, 2, 4, 2}}, {13, []int{5, 2, 4, 2}},
		{14, []int{3, 3, 2, 4, 2}}, {15, []int{3, 4, 2, 4, 2}}, {16, []int{3, 5, 2, 4, 2}}, {17, []int{3, 3, 3, 2, 4, 2}},
	} {
		if c.at > 0 {
			v.Upsert(c.at, 0, "") //nolint:errcheck
		}
		var got []int
		for _, chunk := range v.Chunks() {
			got = append(got, len(chunk.Samples))
		}
		if !slices.Equal(got, c.want) {
			t.Fatalf("after %d: %v, Redis %v", c.at, got, c.want)
		}
	}
}

// A new chunk drops those before it that the retention period has left.
func TestTSNewChunkDropsOldOnes(t *testing.T) {
	v := NewTimeSeriesValue(50e6)
	v.ChunkSize, v.Uncompressed = 64, true
	for at := int64(10); at <= 170; at += 10 {
		v.Upsert(at, 1, "") //nolint:errcheck
		first := map[int64]int64{120: 10, 130: 50, 160: 50, 170: 90}[at]
		if first != 0 && v.Samples[0].Timestamp != first {
			t.Fatalf("at %d the first sample is %d, Redis %d", at, v.Samples[0].Timestamp, first)
		}
	}
	if info := v.Info(); info.Samples != 6 || info.First != 120 || info.ChunkCount != 3 {
		t.Fatalf("info %+v", info)
	}
}

// Two samples at one time, as Redis 8.12 merges them.
func TestTSMerge(t *testing.T) {
	nan := math.NaN()
	for policy, want := range map[string][6]float64{ // -1 is a refusal
		"BLOCK": {-1, -1, -1, -1, -1, -1},
		"FIRST": {1, 1, 1, 2, 0, nan},
		"LAST":  {2, 0, 1, 2, 0, nan},
		"MIN":   {1, 0, -1, -1, -1, nan},
		"MAX":   {2, 1, -1, -1, -1, nan},
		"SUM":   {3, 1, -1, -1, -1, nan},
	} {
		for i, pair := range [6][2]float64{{1, 2}, {1, 0}, {1, nan}, {nan, 2}, {nan, 0}, {nan, nan}} {
			got, ok := tsMerge(policy, pair[0], pair[1])
			if ok != (want[i] != -1) || ok && got != want[i] && !(math.IsNaN(got) && math.IsNaN(want[i])) {
				t.Errorf("%s of %v = %v %v, want %v", policy, pair, got, ok, want[i])
			}
		}
	}
}

// maxmemory counts what samples take here, however well they would pack.
func TestTimeSeriesSizeFollowsSamples(t *testing.T) {
	if s := unsafe.Sizeof(TimeSeriesSample{}); s != 16 {
		t.Fatalf("a sample takes %d bytes", s)
	}
	v := NewTimeSeriesValue(0)
	empty := v.SizeOf()
	for i := range int64(10000) {
		v.Upsert(i, 1, "") //nolint:errcheck
	}
	if grown := v.SizeOf() - empty; grown < 160000 || grown > 400000 {
		t.Fatalf("10000 samples take %d bytes", grown)
	}
}

func BenchmarkTimeSeriesAppend(b *testing.B) {
	v := NewTimeSeriesValue(0)
	for i := range b.N {
		v.UpsertSample(int64(i)*1000, float64(i%100)/10)
	}
}

func BenchmarkTimeSeriesLate(b *testing.B) {
	v := NewTimeSeriesValue(0)
	for i := range 20000 {
		v.UpsertSample(int64(i)*1000, float64(i%100)/10)
	}
	b.ResetTimer()
	for i := range b.N {
		v.UpsertSample(int64(i*7919%20000)*1000+int64(i%999), 1)
	}
}
