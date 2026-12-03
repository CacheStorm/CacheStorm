package command

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/search"
)

// A NUMERIC field's values sit in RediSearch 8.12's range tree: a leaf
// splits at its median once its HyperLogLog counts enough distinct values
// for its depth, the tree rotates when one side grows two levels deeper,
// and a query reads one iterator per range it reaches. Deleted documents'
// values go when the garbage collector runs (CacheStorm collects at once;
// Redis was made to collect after each write), and half-empty trees are
// trimmed. The outlines are Redis 8.12's, with search-_numeric-ranges-
// parents 0 and 2 (which keeps ranges on the two levels above the leaves).
func TestFTNumericRangeTreeAsRediSearch812(t *testing.T) {
	for _, c := range []struct {
		parents         string
		records, blocks int
		queries         []struct{ query, want string }
	}{
		{"0", 130, 4, []struct{ query, want string }{
			{"@n:[-inf +inf]", "UNION Query type=NUMERIC Number of reading operations=130\n  NUMERIC Term=-199 - -68 Number of reading operations=34 Estimated number of matches=34\n  NUMERIC Term=-62 - 6 Number of reading operations=25 Estimated number of matches=25\n  NUMERIC Term=8 - 33 Number of reading operations=25 Estimated number of matches=25\n  NUMERIC Term=35 - 196 Number of reading operations=46 Estimated number of matches=46\nRP Index:130 | Scorer:130 | Sorter:10"},
			{"@n:[0 7]", "NUMERIC Term=-62 - 6 Number of reading operations=7 Estimated number of matches=25\nRP Index:7 | Scorer:7 | Sorter:7"},
			{"@n:[(-50 50]", "UNION Query type=NUMERIC Number of reading operations=53\n  NUMERIC Term=-62 - 6 Number of reading operations=22 Estimated number of matches=25\n  NUMERIC Term=8 - 33 Number of reading operations=25 Estimated number of matches=25\n  NUMERIC Term=35 - 196 Number of reading operations=6 Estimated number of matches=46\nRP Index:53 | Scorer:53 | Sorter:10"},
			{"@n:[150 (199]", "NUMERIC Term=35 - 196 Number of reading operations=14 Estimated number of matches=46\nRP Index:14 | Scorer:14 | Sorter:10"},
			{"@n:[-200 -150]", "NUMERIC Term=-199 - -68 Number of reading operations=12 Estimated number of matches=34\nRP Index:12 | Scorer:12 | Sorter:10"},
		}},
		{"2", 390, 11, []struct{ query, want string }{
			{"@n:[-inf +inf]", "NUMERIC Term=-199 - 196 Number of reading operations=130 Estimated number of matches=130\nRP Index:130 | Scorer:130 | Sorter:10"},
			{"@n:[0 7]", "NUMERIC Term=-62 - 6 Number of reading operations=7 Estimated number of matches=25\nRP Index:7 | Scorer:7 | Sorter:7"},
			{"@n:[(-50 50]", "UNION Query type=NUMERIC Number of reading operations=53\n  NUMERIC Term=-62 - 6 Number of reading operations=22 Estimated number of matches=25\n  NUMERIC Term=8 - 33 Number of reading operations=25 Estimated number of matches=25\n  NUMERIC Term=35 - 196 Number of reading operations=6 Estimated number of matches=46\nRP Index:53 | Scorer:53 | Sorter:10"},
			{"@n:[150 (199]", "NUMERIC Term=35 - 196 Number of reading operations=14 Estimated number of matches=46\nRP Index:14 | Scorer:14 | Sorter:10"},
			{"@n:[-200 -150]", "NUMERIC Term=-199 - -68 Number of reading operations=12 Estimated number of matches=34\nRP Index:12 | Scorer:12 | Sorter:10"},
		}},
	} {
		t.Run("parents="+c.parents, func(t *testing.T) {
			if _, err := search.ConfigSet("_NUMERIC_RANGES_PARENTS", []string{c.parents}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { search.ConfigSet("_NUMERIC_RANGES_PARENTS", []string{"0"}) }) //nolint:errcheck
			h := newSearchHarness(t)
			RegisterStringCommands(h.router)
			h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "n", "NUMERIC")
			write := func(args ...string) {
				h.do(args...)
				h.do("FT.SEARCH", "i", "*", "LIMIT", "0", "0")
			}
			for k := range 40 {
				write("HSET", fmt.Sprintf("d:%d", k), "n", fmt.Sprint(k))
			}
			for k := range 300 {
				write("HSET", fmt.Sprintf("d:%d", 40+k%150), "n", fmt.Sprint((k*7919)%401-200))
			}
			for k := range 60 {
				write("DEL", fmt.Sprintf("d:%d", (k*37)%190))
			}
			for _, q := range c.queries {
				if got := profileOutline(t, h.do("FT.PROFILE", "i", "SEARCH", "QUERY", q.query, "NOCONTENT")); got != q.want {
					t.Errorf("%q:\n got %s\nwant %s", q.query, got, q.want)
				}
			}
			info := h.do("FT.INFO", "i")
			for _, want := range []string{fmt.Sprintf("num_records\r\n:%d\r\n", c.records), fmt.Sprintf("total_inverted_index_blocks\r\n:%d\r\n", c.blocks)} {
				if !strings.Contains(info, want) {
					t.Errorf("FT.INFO lacks %q", want)
				}
			}
		})
	}
}
