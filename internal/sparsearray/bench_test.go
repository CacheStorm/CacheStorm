package sparsearray

import (
	"math/rand/v2"
	"runtime"
	"testing"
)

const benchN = 1 << 17

// benchIndexes are the shapes arrays take: a filled run, indexes scattered
// over a window sixteen times their number, and indexes anywhere at all.
func benchIndexes() map[string][]uint64 {
	r := rand.New(rand.NewPCG(1, 1))
	seq, scattered, huge := make([]uint64, benchN), make([]uint64, benchN), make([]uint64, benchN)
	for i := range seq {
		seq[i] = uint64(i)
		scattered[i] = r.Uint64N(benchN * 16)
		huge[i] = r.Uint64N(1 << 60)
	}
	return map[string][]uint64{"sequential": seq, "scattered": scattered, "huge": huge}
}

func BenchmarkArray(b *testing.B) {
	for name, idx := range benchIndexes() {
		full := newArray()
		for _, i := range idx {
			full.Set(i, "v")
		}
		b.Run("Set/"+name, func(b *testing.B) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			var a *Array
			for b.Loop() {
				a = newArray()
				for _, i := range idx {
					a.Set(i, "v")
				}
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*benchN), "ns/elem")
			b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/float64(a.Count()), "heapB/elem")
		})
		b.Run("Get/"+name, func(b *testing.B) {
			for b.Loop() {
				for _, i := range idx {
					full.Get(i)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*benchN), "ns/elem")
		})
		b.Run("Scan/"+name, func(b *testing.B) {
			for b.Loop() {
				full.Scan(0, 1<<62, func(uint64, string) bool { return true })
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*int(full.Count())), "ns/elem")
		})
		b.Run("SetDel/"+name, func(b *testing.B) {
			for b.Loop() {
				a := newArray()
				for _, i := range idx {
					a.Set(i, "v")
				}
				for _, i := range idx {
					a.Del(i)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*benchN*2), "ns/elem")
		})
	}
}
