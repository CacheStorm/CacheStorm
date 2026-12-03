package search

import (
	"math"
	"math/bits"
)

// This file ports RediSearch 8.12's geo hash module (the Rust geo crate):
// a GEO field files each point as its 52-bit geohash in the field's range
// tree, and a radius query reads the tree for the geohash boxes covering
// the circle.

const (
	rsGeoStepMax   = 26
	rsGeoLatMin    = -85.05112878
	rsGeoLatMax    = 85.05112878
	rsGeoLonMin    = -180.0
	rsGeoLonMax    = 180.0
	rsMercatorMax  = 20037726.37
	rsEarthRadiusM = 6372797.560856
	// rsGeoRanges is how many boxes a radius query reads: the center's
	// and its eight neighbours.
	rsGeoRanges = 9
)

type rsGeoHash struct {
	bits uint64
	step uint
}

// rsRadians and rsDegrees are Rust's f64::to_radians and to_degrees.
func rsRadians(x float64) float64 { return x * (math.Pi / 180) }
func rsDegrees(x float64) float64 { return x * (180 / math.Pi) }

func rsValidCoords(lon, lat float64) bool {
	return lon >= rsGeoLonMin && lon <= rsGeoLonMax && lat >= rsGeoLatMin && lat <= rsGeoLatMax
}

func rsInterleave(lat, lon uint32) uint64 {
	b := [5]uint64{0x5555555555555555, 0x3333333333333333, 0x0F0F0F0F0F0F0F0F, 0x00FF00FF00FF00FF, 0x0000FFFF0000FFFF}
	x, y := uint64(lat), uint64(lon)
	for i, s := range [5]uint{16, 8, 4, 2, 1} {
		x = (x | x<<s) & b[4-i]
		y = (y | y<<s) & b[4-i]
	}
	return x | y<<1
}

func rsDeinterleave(v uint64) (lat, lon uint32) {
	b := [6]uint64{0x5555555555555555, 0x3333333333333333, 0x0F0F0F0F0F0F0F0F, 0x00FF00FF00FF00FF, 0x0000FFFF0000FFFF, 0x00000000FFFFFFFF}
	x, y := v, v>>1
	for i, s := range [6]uint{0, 1, 2, 4, 8, 16} {
		x = (x | x>>s) & b[i]
		y = (y | y>>s) & b[i]
	}
	return uint32(x), uint32(y)
}

// rsFixed is Rust's saturating float to u64 cast, capped at max.
func rsFixed(f float64, max uint64) uint32 {
	switch {
	case !(f > 0):
		return 0
	case f >= 18446744073709551615.0:
		return uint32(max)
	}
	return uint32(min(uint64(f), max))
}

func rsGeoEncode(lon, lat float64, step uint) rsGeoHash {
	lonOff := (lon - rsGeoLonMin) / (rsGeoLonMax - rsGeoLonMin)
	latOff := (lat - rsGeoLatMin) / (rsGeoLatMax - rsGeoLatMin)
	size := float64(uint64(1) << step)
	maxFixed := uint64(1)<<step - 1
	return rsGeoHash{bits: rsInterleave(rsFixed(latOff*size, maxFixed), rsFixed(lonOff*size, maxFixed)), step: step}
}

type rsGeoArea struct{ latMin, latMax, lonMin, lonMax float64 }

func rsGeoDecode(h rsGeoHash) rsGeoArea {
	ilat, ilon := rsDeinterleave(h.bits)
	size := float64(uint64(1) << h.step)
	latScale, lonScale := rsGeoLatMax-rsGeoLatMin, rsGeoLonMax-rsGeoLonMin
	return rsGeoArea{
		latMin: rsGeoLatMin + (float64(ilat)/size)*latScale,
		latMax: rsGeoLatMin + ((float64(ilat)+1)/size)*latScale,
		lonMin: rsGeoLonMin + (float64(ilon)/size)*lonScale,
		lonMax: rsGeoLonMin + ((float64(ilon)+1)/size)*lonScale,
	}
}

// rsGeoCenter is decode_to_lon_lat: the middle of the hash's box.
func rsGeoCenter(h rsGeoHash) (lon, lat float64) {
	ilat, ilon := rsDeinterleave(h.bits)
	size := float64(uint64(1) << h.step)
	lon = min(max(rsGeoLonMin+((float64(ilon)+0.5)/size)*(rsGeoLonMax-rsGeoLonMin), rsGeoLonMin), rsGeoLonMax)
	lat = min(max(rsGeoLatMin+((float64(ilat)+0.5)/size)*(rsGeoLatMax-rsGeoLatMin), rsGeoLatMin), rsGeoLatMax)
	return lon, lat
}

func rsAlign52(h rsGeoHash) uint64 { return h.bits << (52 - h.step*2) }

// rsEncodeGeo is encodeGeo: the value a point is filed under.
func rsEncodeGeo(lon, lat float64) (float64, bool) {
	if !rsValidCoords(lon, lat) {
		return -1, false
	}
	return float64(rsAlign52(rsGeoEncode(lon, lat, rsGeoStepMax))), true
}

// rsDecodeGeo is decodeGeo: the point a filed value stands for.
func rsDecodeGeo(v float64) (lon, lat float64) {
	var u uint64
	if v > 0 {
		u = uint64(v)
	}
	return rsGeoCenter(rsGeoHash{bits: u, step: rsGeoStepMax})
}

func rsMoveX(h *rsGeoHash, d int) {
	x, y := h.bits&0xAAAAAAAAAAAAAAAA, h.bits&0x5555555555555555
	zz := uint64(0x5555555555555555) >> (64 - h.step*2)
	mask := uint64(0xAAAAAAAAAAAAAAAA) >> (64 - h.step*2)
	if d > 0 {
		x = (x + zz + 1) & mask
	} else {
		x = ((x | zz) - (zz + 1)) & mask
	}
	h.bits = x | y
}

func rsMoveY(h *rsGeoHash, d int) {
	x, y := h.bits&0xAAAAAAAAAAAAAAAA, h.bits&0x5555555555555555
	zz := uint64(0xAAAAAAAAAAAAAAAA) >> (64 - h.step*2)
	mask := uint64(0x5555555555555555) >> (64 - h.step*2)
	if d > 0 {
		y = (y + zz + 1) & mask
	} else {
		y = ((y | zz) - (zz + 1)) & mask
	}
	h.bits = x | y
}

// rsHaversine is haversine_distance in meters.
func rsHaversine(lon1, lat1, lon2, lat2 float64) float64 {
	lat1r, lon1r, lat2r, lon2r := rsRadians(lat1), rsRadians(lon1), rsRadians(lat2), rsRadians(lon2)
	u := math.Sin((lat2r - lat1r) / 2)
	v := math.Sin((lon2r - lon1r) / 2)
	return 2 * rsEarthRadiusM * math.Asin(min(math.Sqrt(u*u+math.Cos(lat1r)*math.Cos(lat2r)*v*v), 1))
}

func rsMeridianDistance(lat1, lat2 float64) float64 {
	u := math.Sin((rsRadians(lat2) - rsRadians(lat1)) / 2)
	return 2 * rsEarthRadiusM * math.Asin(min(math.Abs(u), 1))
}

func rsParallelDistance(lat, lon1, lon2 float64) float64 {
	v := math.Sin((rsRadians(lon2) - rsRadians(lon1)) / 2)
	return 2 * rsEarthRadiusM * math.Asin(min(math.Cos(rsRadians(lat))*math.Abs(v), 1))
}

func rsEstimateSteps(meters, lat float64) uint {
	if !(meters > 0) {
		return rsGeoStepMax
	}
	ratio := uint64(min(math.Ceil(rsMercatorMax/meters), math.MaxUint32))
	next := uint64(1)
	if ratio > 1 {
		next = uint64(1) << bits.Len64(ratio-1)
	}
	step := bits.Len64(next) - 2
	switch a := math.Abs(lat); {
	case a > 80:
		step -= 2
	case a > 66:
		step--
	}
	return uint(min(max(step, 1), rsGeoStepMax))
}

// rsGeoRangesFor is calc_ranges: the 52-bit geohash ranges of the boxes a
// circle covers (the center's and the neighbours it reaches), zero where
// a box is left out.
func rsGeoRangesFor(lon, lat, meters float64) [rsGeoRanges][2]uint64 {
	latRad := rsRadians(lat)
	lonDelta := rsDegrees(meters / rsEarthRadiusM / math.Cos(latRad))
	latDelta := rsDegrees(meters / rsEarthRadiusM)
	minLon, minLat, maxLon, maxLat := lon-lonDelta, lat-latDelta, lon+lonDelta, lat+latDelta

	steps := rsEstimateSteps(meters, lat)
	areas := func() (rsGeoHash, [8]rsGeoHash, rsGeoArea) {
		h := rsGeoEncode(lon, lat, steps)
		east, west, north, south := h, h, h, h
		rsMoveX(&east, 1)
		rsMoveX(&west, -1)
		rsMoveY(&north, 1)
		rsMoveY(&south, -1)
		ne, nw, se, sw := north, north, south, south
		rsMoveX(&ne, 1)
		rsMoveX(&nw, -1)
		rsMoveX(&se, 1)
		rsMoveX(&sw, -1)
		return h, [8]rsGeoHash{north, south, east, west, ne, nw, se, sw}, rsGeoDecode(h)
	}
	hash, nb, area := areas()
	const n, s, e, w, ne, nw, se, sw = 0, 1, 2, 3, 4, 5, 6, 7
	if steps > 1 && (rsMeridianDistance(lat, rsGeoDecode(nb[n]).latMax) < meters ||
		rsMeridianDistance(lat, rsGeoDecode(nb[s]).latMin) < meters ||
		rsParallelDistance(lat, lon, rsGeoDecode(nb[e]).lonMax) < meters ||
		rsParallelDistance(lat, lon, rsGeoDecode(nb[w]).lonMin) < meters) {
		steps--
		hash, nb, area = areas()
	}
	present := [8]bool{true, true, true, true, true, true, true, true}
	if steps >= 2 {
		if area.latMin < minLat {
			present[s], present[sw], present[se] = false, false, false
		}
		if area.latMax > maxLat {
			present[n], present[ne], present[nw] = false, false, false
		}
		if area.lonMin < minLon {
			present[w], present[sw], present[nw] = false, false, false
		}
		if area.lonMax > maxLon {
			present[e], present[se], present[ne] = false, false, false
		}
	}
	cells := [rsGeoRanges]rsGeoHash{hash}
	have := [rsGeoRanges]bool{true}
	for i := range nb {
		cells[i+1], have[i+1] = nb[i], present[i]
	}
	var out [rsGeoRanges][2]uint64
	last := 0
	for i := range cells {
		if !have[i] {
			continue
		}
		if last != 0 && have[last] && cells[i] == cells[last] {
			continue
		}
		out[i] = [2]uint64{rsAlign52(cells[i]), rsAlign52(rsGeoHash{bits: cells[i].bits + 1, step: cells[i].step})}
		last = i
	}
	return out
}

// geoMeters are the units' sizes in meters.
var geoMeters = map[string]float64{"m": 1, "km": 1000, "ft": 0.3048, "mi": 1609.34}
