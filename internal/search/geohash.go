package search

import (
	"math"
	"slices"

	"github.com/cachestorm/cachestorm/internal/store"
)

// A GEO field's points are filed in its value index under the number of the
// cell they fall in, on a grid of 2^26 by 2^26 cells over the longitudes and
// the Web Mercator latitudes. The number interleaves the bits of the cell's
// column and row, so each quarter of the grid, and each quarter of that, is
// one run of numbers.

// geoMeters are the units' sizes in meters.
var geoMeters = map[string]float64{"m": 1, "km": 1000, "ft": 0.3048, "mi": 1609.34}

const (
	geoGridLevel = 26
	// geoHalfEquator is about half the equator's length on the Web Mercator
	// map, in meters.
	geoHalfEquator = 20037726.37
)

func geoOnGrid(lon, lat float64) bool {
	return math.Abs(lon) <= 180 && math.Abs(lat) <= store.GeoLatitudeLimit
}

// geoCell is the column or row of v, which lies from -limit to limit, when
// that span is cut in 2^level cells. The limit itself is in the last one.
func geoCell(v, limit float64, level int) uint32 {
	cells := uint32(1) << level
	return min(uint32((v+limit)/(2*limit)*float64(cells)), cells-1)
}

// geoFile returns the number a point is filed under, false for one off the
// grid.
func geoFile(lon, lat float64) (float64, bool) {
	if !geoOnGrid(lon, lat) {
		return -1, false
	}
	x := geoCell(lon, 180, geoGridLevel)
	y := geoCell(lat, store.GeoLatitudeLimit, geoGridLevel)
	return store.GeoCellScore(x, y), true
}

// geoFiled returns the point a number stands for: the middle of its cell.
func geoFiled(number float64) store.GeoPoint { return store.GeoPointFromScore(number) }

// geoInCircle reports whether the point filed under number is at most meters
// away from center.
func geoInCircle(center store.GeoPoint, meters, number float64) bool {
	return store.GeoDistanceMeters(center, geoFiled(number)) <= meters
}

// geoReach returns how many degrees of longitude and latitude a circle
// extends from its center. The slack makes up for rounding.
func geoReach(lat, meters float64) (lon, up float64) {
	const degrees = 180 / math.Pi * (1 + 1e-9)
	angle := meters / store.GeoEarthRadius
	if angle >= math.Pi/2 {
		return 360, 180
	}
	widest := math.Sin(angle) / math.Cos(lat*math.Pi/180)
	if widest >= 1 {
		// The circle holds a pole.
		return 360, angle * degrees
	}
	return math.Asin(widest) * degrees, angle * degrees
}

// geoBoxes returns runs of numbers, each from its first to before its
// second, that hold every point within meters of the center: the boxes of a
// coarser grid the center and up to eight neighbours lie in. FT.PROFILE shows
// them, so their size follows Redis': the level is one less than the times the
// radius doubles before it reaches half the equator, less one more past each
// of two parallels, as the map stretches towards the poles.
func geoBoxes(center store.GeoPoint, meters float64) [][2]float64 {
	fraction, level := math.Frexp(geoHalfEquator / meters)
	if fraction == 0.5 {
		level--
	}
	level--
	for _, parallel := range []float64{66, 80} {
		if math.Abs(center.Lat) > parallel {
			level--
		}
	}
	level = max(1, min(geoGridLevel, level))

	reachLon, reachLat := geoReach(center.Lat, meters)
	var x, y uint32
	var west, east, south, north bool
	for ; ; level-- {
		width := 360 / float64(uint32(1)<<level)
		height := 2 * store.GeoLatitudeLimit / float64(uint32(1)<<level)
		x = geoCell(center.Lon, 180, level)
		y = geoCell(center.Lat, store.GeoLatitudeLimit, level)
		toWest := center.Lon + 180 - float64(x)*width
		toSouth := center.Lat + store.GeoLatitudeLimit - float64(y)*height
		west, east = reachLon > toWest, reachLon > width-toWest
		last := uint32(1)<<level - 1
		south, north = y > 0 && reachLat > toSouth, y < last && reachLat > height-toSouth
		covered := reachLon <= width+min(toWest, width-toWest) &&
			(y < 2 || reachLat <= toSouth+height) &&
			(y+2 > last || reachLat <= 2*height-toSouth)
		if covered || level == 1 {
			break
		}
	}

	var boxes [][2]float64
	add := func(use bool, dx, dy int) {
		if !use {
			return
		}
		mask := uint32(1)<<level - 1
		shift := geoGridLevel - level
		from := store.GeoCellScore((x+uint32(dx))&mask<<shift, (y+uint32(dy))<<shift)
		box := [2]float64{from, from + math.Ldexp(1, 2*shift)}
		if !slices.Contains(boxes, box) {
			boxes = append(boxes, box)
		}
	}
	add(true, 0, 0)
	add(north, 0, 1)
	add(south, 0, -1)
	add(east, 1, 0)
	add(west, -1, 0)
	add(north && east, 1, 1)
	add(north && west, -1, 1)
	add(south && east, 1, -1)
	add(south && west, -1, -1)
	return boxes
}
