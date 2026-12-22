package command

import (
	"math"

	"github.com/cachestorm/cachestorm/internal/store"
)

// geoArea is what a search looks in: a circle, or a box with sides along the
// parallels and meridians. Lengths are in meters.
type geoArea struct {
	center        store.GeoPoint
	radius        float64
	box           bool
	width, height float64
}

// distance returns how far p is from the center, and whether the area has it.
func (a *geoArea) distance(p store.GeoPoint) (float64, bool) {
	if a.box {
		side := store.GeoPoint{Lon: a.center.Lon, Lat: p.Lat}
		if store.GeoDistanceMeters(a.center, side) > a.height/2 || store.GeoDistanceMeters(side, p) > a.width/2 {
			return 0, false
		}
		return store.GeoDistanceMeters(a.center, p), true
	}
	d := store.GeoDistanceMeters(a.center, p)
	return d, d <= a.radius
}

// geoRect is a rectangle of the grid of cells that scores number, its last
// row and column included.
type geoRect struct {
	x0, x1, y0, y1 uint32
}

// geoGridBits is one more than the bits of a coordinate, as the easternmost
// and northernmost points are filed a cell past the grid.
const geoGridBits = 27

// rects returns the rectangles of cells the area lies in: two if it crosses
// the antimeridian.
func (a *geoArea) rects() []geoRect {
	const degrees = 180 / math.Pi
	const margin = 1e-7
	lat := a.center.Lat / degrees
	reach := a.radius / store.GeoEarthRadius
	if a.box {
		reach = a.height / 2 / store.GeoEarthRadius
	}
	south, north := lat-reach, lat+reach
	aside := math.Pi
	if a.box {
		// The farther from the equator, the more degrees the width spans.
		far := min(max(math.Abs(south), math.Abs(north)), store.GeoLatitudeLimit/degrees)
		if half := a.width / 4 / store.GeoEarthRadius; half < math.Pi/2 {
			if s := math.Sin(half) / math.Cos(far); s < 1 {
				aside = 2 * math.Asin(s)
			}
		}
	} else if south > -math.Pi/2 && north < math.Pi/2 {
		aside = math.Asin(min(1, math.Sin(reach)/math.Cos(lat)))
	}
	row := func(lat float64) uint32 {
		return geoColumn((lat + store.GeoLatitudeLimit) / (2 * store.GeoLatitudeLimit))
	}
	column := func(lon float64) uint32 { return geoColumn((lon + 180) / 360) }

	y0, y1 := row(south*degrees-margin), row(north*degrees+margin)
	west, east := a.center.Lon-aside*degrees-margin, a.center.Lon+aside*degrees+margin
	switch {
	case east-west >= 360:
		return []geoRect{{0, geoColumn(1), y0, y1}}
	case west <= -180:
		return []geoRect{{0, column(east), y0, y1}, {column(west + 360), geoColumn(1), y0, y1}}
	case east >= 180:
		return []geoRect{{0, column(east - 360), y0, y1}, {column(west), geoColumn(1), y0, y1}}
	}
	return []geoRect{{column(west), column(east), y0, y1}}
}

// geoColumn returns the cell at a part of the way along an axis.
func geoColumn(part float64) uint32 {
	return uint32(min(1, max(0, part)) * (1 << (geoGridBits - 1)))
}

// geoSpan is a range of scores, without its end.
type geoSpan struct {
	from, to float64
}

// geoSpans returns ranges of scores, in order, that cover the rectangles. It
// quarters the grid, whose cells are numbered quarter by quarter, and drops
// the quarters outside, until the rest are all inside or there are many.
func geoSpans(rects []geoRect) []geoSpan {
	const many = 32
	type square struct {
		x, y uint32
		bits uint
	}
	squares, next := make([]square, 1, 4*many+4), make([]square, 0, 4*many+4)
	squares[0].bits = geoGridBits
	for split := true; split && len(squares) <= many; {
		split = false
		next = next[:0]
		for _, s := range squares {
			if s.bits == 0 || geoInside(rects, s.x, s.y, 1<<s.bits-1) {
				next = append(next, s)
				continue
			}
			split = true
			half := uint32(1) << (s.bits - 1)
			for quarter := range uint32(4) {
				q := square{s.x + quarter>>1*half, s.y + quarter&1*half, s.bits - 1}
				if geoTouches(rects, q.x, q.y, half-1) {
					next = append(next, q)
				}
			}
		}
		squares, next = next, squares
	}
	spans := make([]geoSpan, 0, len(squares))
	for _, s := range squares {
		from := store.GeoCellScore(s.x, s.y)
		to := from + float64(uint64(1)<<(2*s.bits))
		if n := len(spans); n > 0 && spans[n-1].to == from {
			spans[n-1].to = to
		} else {
			spans = append(spans, geoSpan{from, to})
		}
	}
	return spans
}

func geoInside(rects []geoRect, x, y, last uint32) bool {
	for _, r := range rects {
		if x >= r.x0 && x+last <= r.x1 && y >= r.y0 && y+last <= r.y1 {
			return true
		}
	}
	return false
}

func geoTouches(rects []geoRect, x, y, last uint32) bool {
	for _, r := range rects {
		if x <= r.x1 && x+last >= r.x0 && y <= r.y1 && y+last >= r.y0 {
			return true
		}
	}
	return false
}

// geoScan calls fn for the members of z with a score in one of the spans,
// until it returns false.
func geoScan(z *store.SortedSetValue, spans []geoSpan, fn func(store.SortedEntry) bool) {
	if len(spans) > 0 && z.Card() <= 4*len(spans) {
		spans = []geoSpan{{spans[0].from, spans[len(spans)-1].to}}
	}
	for len(spans) > 0 {
		stopped := false
		z.EachFromScore(spans[0].from, func(e store.SortedEntry) bool {
			for len(spans) > 0 && e.Score >= spans[0].to {
				spans = spans[1:]
			}
			if len(spans) == 0 || e.Score < spans[0].from {
				stopped = true
				return false
			}
			if !fn(e) {
				spans, stopped = nil, true
				return false
			}
			return true
		})
		if !stopped {
			return
		}
	}
}
