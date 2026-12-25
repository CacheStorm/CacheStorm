package command

import (
	"fmt"
	"testing"
)

func numbered(n int) map[string]int {
	m := make(map[string]int, n)
	for i := range n {
		m[fmt.Sprint("k", i)] = i
	}
	return m
}

// Every way of picking gives as many keys as asked, all of the collection,
// and different ones for a positive count.
func TestPickKeysCounts(t *testing.T) {
	for _, n := range []int{0, 1, 5, 100, 5000} {
		dict := numbered(n)
		items := make([]string, 0, n)
		for key := range dict {
			items = append(items, key)
		}
		all := func() []string { return items }
		for _, count := range []int64{0, 1, 3, 70, 99, 100, 4999, 9000, -1, -70, -9000} {
			want := min(count, int64(n))
			if count < 0 && n > 0 {
				want = -count
			}
			for name, m := range map[string]map[string]int{"map": dict, "items": nil} {
				got := pickKeys(m, all, count)
				seen := map[string]bool{}
				for _, key := range got {
					if _, ok := dict[key]; !ok {
						t.Fatalf("%s of %d, count %d: %q is not a key", name, n, count, key)
					}
					seen[key] = true
				}
				if int64(len(got)) != max(want, 0) || count > 0 && len(seen) != len(got) {
					t.Errorf("%s of %d, count %d: %d keys, %d different", name, n, count, len(got), len(seen))
				}
			}
		}
	}
}

// Each key is as likely as another. A key of a map of 640 is picked 300 times
// on average; the bounds are 9 standard deviations away, and wider for the
// draws, which are only nearly even.
func TestPickKeysIsEven(t *testing.T) {
	const n, each = 640, 300
	dict := numbered(n)
	for _, tc := range []struct {
		count int64
		slack int
	}{{320, 160}, {-640, 160}, {5, 230}} {
		picked := map[string]int{}
		size := int(max(tc.count, -tc.count))
		for range n * each / size {
			for _, key := range pickKeys(dict, nil, tc.count) {
				picked[key]++
			}
		}
		for key := range dict {
			if got := picked[key]; got < each-tc.slack || got > each+tc.slack {
				t.Errorf("count %d: %s picked %d times, want about %d", tc.count, key, got, each)
			}
		}
	}
}
