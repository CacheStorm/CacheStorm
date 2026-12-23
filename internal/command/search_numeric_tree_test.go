package command

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// A NUMERIC or GEO filter reads one iterator, whatever Redis cuts the
// field's values into. While the field's values fit in one run it is named
// and estimated as Redis names a field of one range: by the least and the
// greatest value, and the documents that hold any.
func TestFTProfileOfNumbers(t *testing.T) {
	h := newSearchHarness(t)
	RegisterStringCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "n", "NUMERIC", "g", "GEO")
	for k := range 12 {
		h.do("HSET", fmt.Sprintf("d:%d", k), "n", fmt.Sprint(k*3), "g", fmt.Sprintf("%d,40", k+1))
	}
	for _, q := range []struct{ query, want string }{
		{"@n:[-inf +inf]", "NUMERIC Term=0 - 33 Number of reading operations=12 Estimated number of matches=12\nRP Index:12 | Scorer:12 | Sorter:10"},
		{"-@n:[(3 9]", "NOT Number of reading operations=10\n  NUMERIC Term=0 - 33 Number of reading operations=2 Estimated number of matches=12\nRP Index:10 | Scorer:10 | Sorter:10"},
		{"@n:[(3 9]", "NUMERIC Term=0 - 33 Number of reading operations=2 Estimated number of matches=12\nRP Index:2 | Scorer:2 | Sorter:2"},
		{"@n:[4 5]", "NUMERIC Term=0 - 33 Number of reading operations=0 Estimated number of matches=12\nRP Index:0 | Scorer:0 | Sorter:0"},
		{"@g:[4 40 100 km]", "GEO Term=1,40 - 12,40 Number of reading operations=3 Estimated number of matches=12\nRP Index:3 | Scorer:3 | Sorter:3"},
	} {
		if got := profileOutline(t, h.do("FT.PROFILE", "i", "SEARCH", "QUERY", q.query, "NOCONTENT")); got != q.want {
			t.Errorf("%q:\n got %s\nwant %s", q.query, got, q.want)
		}
	}
	if got, want := profileOutline(t, h.do("FT.PROFILE", "i", "SEARCH", "QUERY", "*", "INKEYS", "2", "d:1", "d:4", "NOCONTENT")), "ID-LIST-SORTED Number of reading operations=2\nRP Index:2 | Scorer:2 | Sorter:2"; got != want {
		t.Errorf("INKEYS:\n got %s\nwant %s", got, want)
	}
	info := h.do("FT.INFO", "i")
	for _, want := range []string{"num_records\r\n:24\r\n", "total_inverted_index_blocks\r\n:2\r\n"} {
		if !strings.Contains(info, want) {
			t.Errorf("FT.INFO lacks %q", want)
		}
	}
}

func TestFTFiltersFollowWrites(t *testing.T) {
	h := newSearchHarness(t)
	RegisterStringCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "n", "NUMERIC", "g", "GEO", "t", "TAG")
	r := rand.New(rand.NewSource(11))
	type point struct{ n, lon, lat float64 }
	held := map[string]point{}
	keysOf := func(reply string) []string {
		var keys []string
		for _, line := range strings.Split(reply, "\r\n") {
			if strings.HasPrefix(line, "d:") {
				keys = append(keys, line)
			}
		}
		slices.Sort(keys)
		return keys
	}
	check := func(query string, holds func(key string, p point) bool) {
		t.Helper()
		want := []string{}
		for key, p := range held {
			if holds(key, p) {
				want = append(want, key)
			}
		}
		slices.Sort(want)
		got := keysOf(h.do("FT.SEARCH", "i", query, "NOCONTENT", "LIMIT", "0", "5000", "DIALECT", "2"))
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %d documents, want %d\n%v\n%v", query, len(got), len(want), got, want)
		}
	}
	tagOf := func(key string) string { return key[len(key)-1:] }
	for round := range 3000 {
		key := fmt.Sprintf("d:%d", r.Intn(1500))
		switch {
		case r.Intn(6) == 0:
			h.do("DEL", key)
			delete(held, key)
		case r.Intn(12) == 0:
			to := fmt.Sprintf("d:%d", r.Intn(1500))
			if p, ok := held[key]; ok && tagOf(key) == tagOf(to) && key != to {
				h.do("RENAME", key, to)
				delete(held, key)
				held[to] = p
			}
		default:
			p := point{float64(r.Intn(2000) - 1000), float64(r.Intn(3600)-1800) / 10, float64(r.Intn(1600)-800) / 10}
			h.do("HSET", key, "n", fmt.Sprint(p.n), "g", fmt.Sprintf("%g,%g", p.lon, p.lat), "t", tagOf(key))
			held[key] = p
		}
		if round%100 != 0 {
			continue
		}
		lo := float64(r.Intn(2000) - 1000)
		hi := lo + float64(r.Intn(300))
		in := func(p point) bool { return p.n >= lo && p.n < hi }
		check(fmt.Sprintf("@n:[%g (%g]", lo, hi), func(_ string, p point) bool { return in(p) })
		check(fmt.Sprintf("@t:{3} @n:[%g (%g]", lo, hi), func(k string, p point) bool { return in(p) && tagOf(k) == "3" })
		check(fmt.Sprintf("@t:{3} | @n:[%g (%g]", lo, hi), func(k string, p point) bool { return in(p) || tagOf(k) == "3" })
		check(fmt.Sprintf("-@n:[%g (%g]", lo, hi), func(_ string, p point) bool { return !in(p) })
		c := point{lon: float64(r.Intn(360) - 180), lat: float64(r.Intn(160) - 80)}
		km := []float64{50, 700, 4000}[r.Intn(3)]
		check(fmt.Sprintf("@g:[%g %g %g km]", c.lon, c.lat, km), func(_ string, p point) bool {
			rad := math.Pi / 180
			u, v := math.Sin((p.lat-c.lat)*rad/2), math.Sin((p.lon-c.lon)*rad/2)
			return 2*6372.797560856*math.Asin(math.Sqrt(u*u+math.Cos(p.lat*rad)*math.Cos(c.lat*rad)*v*v)) <= km
		})
	}
}
