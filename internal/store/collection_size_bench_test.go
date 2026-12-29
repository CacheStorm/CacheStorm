package store

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkCollectionSizes is the cost of one operation on hashes and sets of
// the sizes at which they change their form.
func BenchmarkCollectionSizes(b *testing.B) {
	for _, n := range []int{100, 300, 5000, 200000} {
		hash, set := NewHash(0), NewIntsetSet()
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("name:%07d", i*61)
			hash.SetField(names[i], []byte("12345678"))
			set.AddMember(names[i])
		}
		sum := 0
		at := func(i int) string { return names[i*7919%n] }
		run := func(name string, op func(i int)) {
			b.Run(fmt.Sprintf("%s/%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for i := range b.N {
					op(i)
				}
			})
		}
		run("HashGet", func(i int) { hash.Get(at(i)) })
		run("HashSet", func(i int) { hash.SetField(at(i), []byte("abcdefgh")) })
		run("HashDelAdd", func(i int) {
			f := strings.Clone(at(i))
			hash.DeleteField(f)
			hash.SetField(f, []byte("abcdefgh"))
		})
		run("HashWalk", func(i int) {
			if i%n == 0 {
				hash.Range(func(f string, v []byte) bool { sum += int(f[0]) + int(v[0]); return true })
			}
		})
		run("SetHas", func(i int) { set.Has(at(i)) })
		run("SetRemAdd", func(i int) {
			m := strings.Clone(at(i))
			set.RemoveMember(m)
			set.AddMember(m)
		})
		run("SetWalk", func(i int) {
			if i%n == 0 {
				set.Range(func(m string) bool { sum += int(m[0]); return true })
			}
		})
	}
}
