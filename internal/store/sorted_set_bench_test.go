package store

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkSortedSets is the cost of one operation on big sorted sets, of
// SortedMerge for each member.
func BenchmarkSortedSets(b *testing.B) {
	for _, n := range []int{300, 5000, 200000} {
		names := make([]string, n)
		entries, others := make([]SortedEntry, n), make([]SortedEntry, n)
		for i := range names {
			names[i] = fmt.Sprintf("member:%08d", i*61)
			entries[i] = SortedEntry{Member: names[i], Score: float64(hashKey(names[i]) >> 40)}
			others[i] = SortedEntry{Member: fmt.Sprintf("member:%08d", i*122), Score: 1}
		}
		set, other := NewSortedSetOf(entries), NewSortedSetOf(others)
		at := func(i int) string { return names[i*7919%n] }
		sum := 0.0
		run := func(name string, op func(i int)) {
			b.Run(fmt.Sprintf("%s/%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for i := range b.N {
					op(i)
				}
			})
		}
		run("Score", func(i int) { sum += set.Score(at(i)) })
		run("Rank", func(i int) { sum += float64(set.Rank(at(i), false)) })
		run("Nudge", func(i int) { m := at(i); set.Put(m, set.Score(m)+0.25) })
		run("Move", func(i int) { m := at(i); set.Put(m, float64(hashKey(m)*uint64(i+1)>>40)) })
		run("RemAdd", func(i int) {
			m := strings.Clone(at(i))
			set.Remove(m)
			set.Put(m, float64(i&0xFFFFF))
		})
		run("Range100", func(i int) {
			set.walk(i*7919%(n-100), false, func() func(SortedEntry) bool {
				left := 100
				return func(e SortedEntry) bool { sum += e.Score; left--; return left > 0 }
			}())
		})
		run("Merge", func(i int) {
			if i%n == 0 {
				set.MergedWith(other.All(), func(x, y float64) float64 { return x + y })
			}
		})
		run("Build", func(i int) {
			if i%n == 0 {
				NewSortedSetOf(entries)
			}
		})
	}
}
