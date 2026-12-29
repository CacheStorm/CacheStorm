package command

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func numbered(n int, prefix string) map[string]drawn {
	hash, set := store.NewHash(0), store.NewIntsetSet()
	for i := range n {
		hash.SetField(fmt.Sprint(prefix, i), nil)
		set.AddMember(fmt.Sprint(prefix, i))
	}
	return map[string]drawn{"hash": drawnHash{hash}, "set": drawnSet{set}}
}

// Every way of picking gives as many keys as asked, all of the collection,
// and different ones for a positive count.
func TestPickKeysCounts(t *testing.T) {
	for _, n := range []int{0, 1, 5, 100, 400, 5000} {
		for _, count := range []int64{0, 1, 3, 70, 99, 100, 4999, 9000, -1, -70, -9000} {
			want := min(count, int64(n))
			if count < 0 && n > 0 {
				want = -count
			}
			for name, c := range numbered(n, "k") {
				got := pickKeys(c, count)
				seen := map[string]bool{}
				for _, key := range got {
					if i, err := strconv.Atoi(strings.TrimPrefix(key, "k")); err != nil || i >= n {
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

// Each key is as likely as another, in every form of a collection. A key is
// picked 300 times on average; the bounds are 9 standard deviations away.
func TestPickKeysIsEven(t *testing.T) {
	const each, slack = 300, 160
	for _, tc := range []struct {
		n      int
		prefix string
	}{{100, "k"}, {100, ""}, {400, "k"}, {400, ""}, {640, "k"}, {3000, "k"}} {
		for name, c := range numbered(tc.n, tc.prefix) {
			for _, count := range []int{tc.n / 2, -tc.n, 5, -1} {
				picked := map[string]int{}
				for range tc.n * each / max(count, -count) {
					for _, key := range pickKeys(c, int64(count)) {
						picked[key]++
					}
				}
				c.each(func(key string) bool {
					if got := picked[key]; got < each-slack || got > each+slack {
						t.Errorf("%s of %d, count %d: %s picked %d times, want about %d", name, tc.n, count, key, got, each)
					}
					return true
				})
			}
		}
	}
}
