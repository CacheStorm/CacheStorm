package search

import (
	"math"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func TestGreatestIsTheTopOfASort(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for round := 0; round < 3000; round++ {
		items := r.Perm(r.Intn(70))
		keep := r.Intn(len(items) + 3)
		want := slices.Clone(items)
		sort.Sort(sort.Reverse(sort.IntSlice(want)))
		want = want[:min(keep, len(want))]
		if got := greatest(items, keep, func(a, b int) int { return a - b }); !slices.Equal(got, want) {
			t.Fatalf("%d of %v: %v", keep, items, got)
		}
	}
}

func TestGroupsComeInTheOrderOfTheirFirstRows(t *testing.T) {
	var rows []*Row
	for _, v := range []string{"m", "z", "m", "a", "z", "k"} {
		r := &Row{}
		r.Set("g", v)
		rows = append(rows, r)
	}
	groups, err := Group(rows, []string{"@g"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	order := func(rows []*Row) string {
		var b strings.Builder
		for _, r := range rows {
			v, _ := r.Get("g")
			b.WriteString(v)
		}
		return b.String()
	}
	if got := order(groups); got != "mzak" {
		t.Errorf("groups %s", got)
	}
	// Equal groups keep that order when sorted up, and turn it when down.
	for desc, want := range map[bool]string{false: "mzak", true: "kazm"} {
		sorted, err := SortRowsTopErr(groups, []SortKey{{Field: "none", Desc: desc}}, 4)
		if err != nil || order(sorted) != want {
			t.Errorf("sorted, descending %v: %s %v", desc, order(sorted), err)
		}
	}
}

func TestWithinSlop(t *testing.T) {
	for _, c := range []struct {
		lists   [][]int
		slop    int
		inOrder bool
		want    bool
	}{
		{[][]int{{4}}, 0, true, true},
		{[][]int{{1}, {2}}, 0, true, true},
		{[][]int{{2}, {1}}, 0, true, false},
		{[][]int{{2}, {1}}, 0, false, true},
		{[][]int{{1}, {6}}, 3, false, false},
		{[][]int{{1}, {6}}, 4, false, true},
		{[][]int{{1, 20}, {9, 22}, {23}}, 1, true, true},
		{[][]int{{1, 20}, {9, 22}, {23}}, 0, true, false},
		{[][]int{{3}, {3}}, 5, false, false},
		{[][]int{{3}, {3}}, 0, true, true},
		{[][]int{{1}, {900}}, math.MaxInt32, false, true},
		{[][]int{{1}, {}}, 9, false, false},
	} {
		if got := withinSlop(c.lists, c.slop, c.inOrder); got != c.want {
			t.Errorf("%v slop %d in order %v: %v", c.lists, c.slop, c.inOrder, got)
		}
	}

	// Terms in places of their own: every choice of positions, tried.
	r := rand.New(rand.NewSource(2))
	for round := 0; round < 5000; round++ {
		lists := make([][]int, 2+r.Intn(3))
		for p := 1; p < 25; p++ {
			if r.Intn(2) == 0 {
				i := r.Intn(len(lists))
				lists[i] = append(lists[i], p)
			}
		}
		slop := r.Intn(6)
		for _, inOrder := range []bool{false, true} {
			var try func(i, first, last, before int) bool
			try = func(i, first, last, before int) bool {
				if i == len(lists) {
					return last-first-len(lists)+1 <= slop
				}
				return slices.ContainsFunc(lists[i], func(p int) bool {
					return (!inOrder || p > before) && try(i+1, min(first, p), max(last, p), p)
				})
			}
			if got, want := withinSlop(lists, slop, inOrder), try(0, math.MaxInt32, 0, 0); got != want {
				t.Fatalf("%v slop %d in order %v: %v", lists, slop, inOrder, got)
			}
		}
	}
}

func TestSuffixIndex(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	word := func(alphabet string, longest int) string {
		letters := []rune(alphabet)
		b := make([]rune, r.Intn(longest+1))
		for i := range b {
			b[i] = letters[r.Intn(len(letters))]
		}
		return string(b)
	}
	x := newSuffixIndex()
	var terms []string
	for round := 0; round < 400; round++ {
		if w := word("abcé𝒳", 6); w != "" {
			if !x.has(w) {
				terms = append(terms, w)
			}
			x.add(w)
		}
		read := func(n *qnode, s string) []string {
			seen := map[string]bool{}
			var out []string
			x.each(n, s, func(term string) {
				if !seen[term] {
					seen[term] = true
					out = append(out, term)
				}
			})
			sort.Strings(out)
			return out
		}
		want := func(n *qnode, s string) []string {
			var out []string
			for _, term := range terms {
				if affixMatch(n, s, term) {
					out = append(out, term)
				}
			}
			sort.Strings(out)
			return out
		}
		text := word("abé", 2) + "a"
		for _, n := range []*qnode{{typ: qPrefix, suffix: true}, {typ: qPrefix, prefix: true, suffix: true}} {
			if got := read(n, text); !slices.Equal(got, want(n, text)) {
				t.Fatalf("infix %v %q: %q", n.prefix, text, got)
			}
		}
		n, pattern := &qnode{typ: qWildcardQuery}, word("ab*?é*", 5)+"b"
		if got := read(n, pattern); !slices.Equal(got, want(n, pattern)) {
			t.Fatalf("pattern %q: %q", pattern, got)
		}
	}
	if len(x.sorted) != len(x.terms) || !slices.IsSorted(x.sorted) {
		t.Error("the suffixes are not in order")
	}

	order := newSuffixIndex()
	for _, w := range []string{"hello", "jello", "hell"} {
		order.add(w)
	}
	var got []string
	order.each(&qnode{typ: qPrefix, prefix: true, suffix: true}, "ell", func(term string) { got = append(got, term) })
	if !slices.Equal(got, []string{"hell", "hello", "jello"}) {
		t.Errorf("order %q", got)
	}
}

func TestPatternKey(t *testing.T) {
	for pattern, want := range map[string]string{
		"a*b": "b", "a?c*bcd": "bcd", "ab*cde*": "cde*", "abc*?de*": "abc*", "a*bcdefg*hi": "hi",
		"a*bcdefghi*jk": "bcdefghi*", "a??b": "a??b", "***": "", "": "", "é*ab": "ab",
	} {
		if got := patternKey(pattern); got != want {
			t.Errorf("%q: %q, want %q", pattern, got, want)
		}
	}
}

func TestSipHash13(t *testing.T) {
	// "abc" under a key of zeros, as Rust's DefaultHasher gives it.
	if got := sipHash13([]byte("abc")); got != 0xc03bc3a0042630f2 {
		t.Errorf("%x", got)
	}
}

func TestIdentity(t *testing.T) {
	num := func(f float64) cell { return cell{present: true, num: true, f: f} }
	str := func(s string) cell { return cell{present: true, v: s} }
	list := func(items ...cell) cell { return cell{present: true, isArr: true, arr: items} }
	null := cell{present: true, null: true}
	values := []cell{
		num(1), num(0), num(math.Copysign(0, -1)), num(math.NaN()), str("1"), str(""), str("ab"), null,
		list(), list(str("a"), str("b")), list(str("ab")), list(list(str("a")), str("b")), list(null),
	}
	for i, a := range values {
		for j, b := range values {
			if same := string(a.appendIdentity(nil)) == string(b.appendIdentity(nil)); same != (i == j) {
				t.Errorf("values %d and %d: same %v", i, j, same)
			}
		}
	}
	for _, same := range [][2]cell{
		{num(math.NaN()), num(math.Float64frombits(0x7ff8000000000123))},
		{num(2), {present: true, num: true, duo: true, f: 2, v: "[2]"}},
		{str("x"), {present: true, sduo: true, ds: "x", v: `["x"]`}},
		{null, {present: true, dnull: true, v: "[null]"}},
		{null, {}},
	} {
		if string(same[0].appendIdentity(nil)) != string(same[1].appendIdentity(nil)) {
			t.Errorf("%+v and %+v differ", same[0], same[1])
		}
	}
}

func TestFastFloat(t *testing.T) {
	inf, nan := math.Inf(1), math.NaN()
	for _, c := range []struct {
		s      string
		whole  float64
		ok     bool
		prefix float64
		okPre  bool
	}{
		{"", 0, true, 0, false}, {" ", 0, true, 0, true}, {"\t2", 2, true, 2, true}, {"1 ", 0, false, 1, true},
		{"+1", 1, true, 1, true}, {"+-1", 0, false, 0, false}, {".5", 0.5, true, 0.5, true}, {"5.", 5, true, 5, true},
		{".", 0, false, 0, false}, {"1e5", 1e5, true, 1e5, true}, {"1e+", 0, false, 1, true}, {"0x10", 0, false, 0, true},
		{"-INF", -inf, true, -inf, true}, {"infi", 0, false, inf, true}, {"nan(a_1)", nan, true, nan, true},
		{"nan(", 0, false, nan, true}, {"1e999", inf, true, inf, true}, {"1_0", 0, false, 1, true}, {" x", 0, false, 0, true},
	} {
		same := func(a, b float64) bool { return a == b || a != a && b != b }
		if v, ok := FastFloatWhole(c.s); ok != c.ok || !same(v, c.whole) {
			t.Errorf("whole %q: %v %v", c.s, v, ok)
		}
		if v, ok := FastFloatPrefix(c.s); ok != c.okPre || !same(v, c.prefix) {
			t.Errorf("prefix %q: %v %v", c.s, v, ok)
		}
	}
}

// Every point within a circle lies in one of its boxes.
func TestGeoBoxesHoldTheCircle(t *testing.T) {
	const degrees = 180 / math.Pi
	r := rand.New(rand.NewSource(4))
	for round := 0; round < 100000; round++ {
		center := store.GeoPoint{Lon: r.Float64()*360 - 180, Lat: (r.Float64()*2 - 1) * store.GeoLatitudeLimit}
		if round%4 == 0 {
			center = store.GeoPoint{Lon: float64(r.Intn(9)*45 - 180), Lat: float64(r.Intn(5)*42 - 84)}
		}
		meters := math.Exp(r.Float64()*18 - 1)
		// A point some way off in some direction.
		away, course := meters/store.GeoEarthRadius*math.Sqrt(r.Float64()), r.Float64()*2*math.Pi
		from := center.Lat / degrees
		lat := math.Asin(math.Sin(from)*math.Cos(away) + math.Cos(from)*math.Sin(away)*math.Cos(course))
		lon := center.Lon + degrees*math.Atan2(math.Sin(course)*math.Sin(away)*math.Cos(from), math.Cos(away)-math.Sin(from)*math.Sin(lat))
		number, ok := geoFile(math.Remainder(lon, 360), lat*degrees)
		if !ok || !geoInCircle(center, meters, number) {
			continue
		}
		boxes := geoBoxes(center, meters)
		if !slices.ContainsFunc(boxes, func(b [2]float64) bool { return number >= b[0] && number < b[1] }) {
			t.Fatalf("%v within %v m: %v is in none of %v", center, meters, geoFiled(number), boxes)
		}
	}
}

func TestGeoFile(t *testing.T) {
	for _, c := range []struct {
		lon, lat, number float64
		ok               bool
	}{
		{13.361389, 38.115556, 3479099956230698, true},
		{-180, -store.GeoLatitudeLimit, 0, true},
		{180, store.GeoLatitudeLimit, 1<<52 - 1, true},
		{0, 86, -1, false}, {180.1, 0, -1, false}, {math.NaN(), 0, -1, false},
	} {
		if number, ok := geoFile(c.lon, c.lat); number != c.number || ok != c.ok {
			t.Errorf("%v,%v: %v %v", c.lon, c.lat, number, ok)
		}
	}
}
