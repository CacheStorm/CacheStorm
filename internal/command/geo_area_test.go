package command

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func randomGeoArea(r *rand.Rand) geoArea {
	a := geoArea{center: store.GeoPoint{Lon: r.Float64()*360 - 180, Lat: (r.Float64()*2 - 1) * store.GeoLatitudeLimit}}
	switch r.IntN(5) {
	case 0:
		a.center.Lon = 180 - r.Float64()*0.01
	case 1:
		a.center.Lat = store.GeoLatitudeLimit - r.Float64()
	}
	length := func() float64 { return math.Exp(r.Float64() * math.Log(3e7)) }
	if r.IntN(2) == 0 {
		a.radius = length()
	} else {
		a.box, a.width, a.height = true, length(), length()
	}
	return a
}

func TestGeoSearchFindsWhatACheckOfEveryMemberDoes(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{50, 20000} {
		z := store.NewSortedSet(size)
		for i := range size {
			p := randomGeoArea(r).center
			if i%50 == 0 {
				p.Lon = []float64{-180, 180}[i/50%2]
			}
			if i%77 == 0 {
				p.Lat = []float64{-1, 1}[i/77%2] * store.GeoLatitudeLimit
			}
			z.Add(fmt.Sprint("m", i), store.GeoScore(p.Lon, p.Lat))
		}
		z.Add("negative", -5)
		z.Add("huge", 1e300)
		z.Add("infinite", math.Inf(1))
		all := z.RangeByRank(0, z.Card()-1, false)
		found := 0
		for range 400 {
			a := randomGeoArea(r)
			var want []geoHit
			for _, e := range all {
				p := store.GeoPointFromScore(e.Score)
				if d, in := a.distance(p); in && e.Score >= 0 && e.Score < 1<<54 {
					want = append(want, geoHit{e, p, d})
				}
			}
			found += len(want)
			q := geoQuery{set: z, area: a}
			if got := q.find(); !slices.Equal(got, want) {
				t.Fatalf("%+v: found %d of %d", a, len(got), len(want))
			}
			q.count = 1 + r.Int64N(30)
			for _, order := range []int{0, 1, -1} {
				q.order = order
				sorted := slices.Clone(want)
				slices.SortStableFunc(sorted, func(x, y geoHit) int { return cmp.Or(order, 1) * cmp.Compare(x.dist, y.dist) })
				if got := q.find(); !slices.Equal(got, sorted[:min(len(sorted), int(q.count))]) {
					t.Fatalf("%+v: COUNT %d in order %d differs", a, q.count, order)
				}
			}
			q.any, q.order = true, 0
			if got := q.find(); !slices.Equal(got, want[:min(len(want), int(q.count))]) {
				t.Fatalf("%+v: ANY differs", a)
			}
		}
		if found < size {
			t.Fatalf("only %d members found in all", found)
		}
	}
}

func TestGeoSpansAreFewAndTight(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 2000 {
		a := randomGeoArea(r)
		rects := a.rects()
		spans := geoSpans(rects)
		var cells, covered float64
		for _, q := range rects {
			cells += float64(q.x1-q.x0+1) * float64(q.y1-q.y0+1)
		}
		for i, s := range spans {
			covered += s.to - s.from
			if s.to <= s.from || i > 0 && s.from <= spans[i-1].to {
				t.Fatalf("spans out of order: %v", spans)
			}
		}
		if len(spans) > 128 || covered < cells {
			t.Fatalf("%+v: %d spans of %g scores for %g cells", a, len(spans), covered, cells)
		}
		if side := math.Sqrt(cells); !a.box && len(rects) == 1 && covered > 4*cells && side > 4 {
			t.Fatalf("%+v: spans of %g scores for %g cells", a, covered, cells)
		}
	}
}

func BenchmarkGeoSearch(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	z := store.NewSortedSet(200000)
	for i := range 200000 {
		z.Add(fmt.Sprint("m", i), store.GeoScore(r.Float64()*10, 40+r.Float64()*10))
	}
	for _, c := range []struct {
		name   string
		meters float64
		count  int64
	}{{"1km", 1e3, 0}, {"20km", 2e4, 0}, {"200km", 2e5, 0}, {"200kmCount10", 2e5, 10}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				q := geoQuery{set: z, count: c.count, area: geoArea{center: store.GeoPoint{Lon: 2 + r.Float64()*6, Lat: 42 + r.Float64()*6}, radius: c.meters}}
				q.find()
			}
		})
	}
}
