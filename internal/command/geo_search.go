package command

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// geoQuery is a search of a geo set: GEORADIUS, GEORADIUSBYMEMBER, GEOSEARCH
// or GEOSEARCHSTORE once parsed.
type geoQuery struct {
	set               *store.SortedSetValue
	area              geoArea
	unit              float64
	count             int64
	any               bool
	order             int
	dist, hash, coord bool
	store, storeDist  bool
	dest              string
	from, by          string
}

type geoHit struct {
	store.SortedEntry
	point store.GeoPoint
	dist  float64
}

func cmdGEORADIUS(ctx *Context) error         { return geoRadius(ctx, false) }
func cmdGEORADIUSBYMEMBER(ctx *Context) error { return geoRadius(ctx, true) }

// geoRadius is GEORADIUS key lon lat radius unit [option ...], or
// GEORADIUSBYMEMBER with a member in place of lon and lat.
func geoRadius(ctx *Context, byMember bool) error {
	// Only STORE writes, and publishGeoResult records what it does.
	ctx.writeEffectsHandled = true
	ctx.PropagateAs()
	shape := 3
	if byMember {
		shape = 2
	}
	if ctx.ArgCount() < shape+2 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	var q geoQuery
	err := q.open(ctx, ctx.ArgString(0))
	if err == nil {
		if byMember {
			err = q.fromMember(ctx.ArgString(1))
		} else {
			err = q.fromLonLat(ctx.ArgString(1), ctx.ArgString(2))
		}
	}
	if err == nil && (q.set != nil || !byMember) {
		err = q.byRadius(ctx.ArgString(shape), ctx.ArgString(shape+1))
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	writes := !strings.HasSuffix(strings.ToUpper(ctx.Command), "_RO")
	for i := shape + 2; i < ctx.ArgCount(); {
		used, err := q.option(ctx, i)
		if err != nil {
			return ctx.WriteError(err)
		}
		opt := strings.ToUpper(ctx.ArgString(i))
		if used == 0 && writes && (opt == "STORE" || opt == "STOREDIST") && i+1 < ctx.ArgCount() {
			q.store, q.storeDist, q.dest = true, opt == "STOREDIST", ctx.ArgString(i+1)
			used = 2
		}
		if used == 0 {
			return ctx.WriteError(ErrSyntaxError)
		}
		i += used
	}
	if q.store && (q.dist || q.hash || q.coord) {
		return ctx.WriteError(errors.New("ERR STORE option in GEORADIUS is not compatible with WITHDIST, WITHHASH and WITHCOORD options"))
	}
	return q.run(ctx)
}

// cmdGEOSEARCH is GEOSEARCH key FROMMEMBER member|FROMLONLAT lon lat
// BYRADIUS radius unit|BYBOX width height unit [option ...].
func cmdGEOSEARCH(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	return geoSearch(ctx, &geoQuery{}, 0)
}

// cmdGEOSEARCHSTORE is GEOSEARCHSTORE destination, then as GEOSEARCH, with
// STOREDIST as another option.
func cmdGEOSEARCHSTORE(ctx *Context) error {
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	return geoSearch(ctx, &geoQuery{store: true, dest: ctx.ArgString(0)}, 1)
}

func geoSearch(ctx *Context, q *geoQuery, key int) error {
	if err := q.open(ctx, ctx.ArgString(key)); err != nil {
		return ctx.WriteError(err)
	}
	for i := key + 1; i < ctx.ArgCount(); {
		used, err := q.option(ctx, i)
		if used == 0 && err == nil {
			used, err = q.clause(ctx, i)
		}
		if err != nil {
			return ctx.WriteError(err)
		}
		i += used
	}
	name := strings.ToUpper(ctx.Command)
	switch {
	case q.store && (q.dist || q.hash || q.coord):
		return ctx.WriteError(errors.New("ERR GEOSEARCHSTORE is not compatible with WITHDIST, WITHHASH and WITHCOORD options"))
	case q.from == "":
		return ctx.WriteError(fmt.Errorf("ERR exactly one of FROMMEMBER or FROMLONLAT can be specified for %s", name))
	case q.by == "":
		return ctx.WriteError(fmt.Errorf("ERR exactly one of BYRADIUS and BYBOX can be specified for %s", name))
	}
	return q.run(ctx)
}

// clause reads what only GEOSEARCH and GEOSEARCHSTORE take, at argument i, and
// returns the number of arguments it took. Of a clause given again the last
// counts, but the center and the shape can each be given in one way only.
func (q *geoQuery) clause(ctx *Context, i int) (int, error) {
	left := ctx.ArgCount() - i - 1
	arg := func(n int) string { return ctx.ArgString(i + n) }
	opt := strings.ToUpper(arg(0))
	first := func(way *string) bool {
		if *way == "" {
			*way = opt
		}
		return *way == opt
	}
	switch {
	case opt == "FROMMEMBER" && left >= 1 && first(&q.from):
		return 2, q.fromMember(arg(1))
	case opt == "FROMLONLAT" && left >= 2 && first(&q.from):
		return 3, q.fromLonLat(arg(1), arg(2))
	case opt == "BYRADIUS" && left >= 2 && first(&q.by):
		return 3, q.byRadius(arg(1), arg(2))
	case opt == "BYBOX" && left >= 3 && first(&q.by):
		return 4, q.byBox(arg(1), arg(2), arg(3))
	case opt == "STOREDIST" && q.store:
		q.storeDist = true
		return 1, nil
	}
	return 0, ErrSyntaxError
}

// option reads an option that every search takes, at argument i, and returns
// the number of arguments it took: 0 if it is none.
func (q *geoQuery) option(ctx *Context, i int) (int, error) {
	switch strings.ToUpper(ctx.ArgString(i)) {
	case "WITHDIST":
		q.dist = true
	case "WITHHASH":
		q.hash = true
	case "WITHCOORD":
		q.coord = true
	case "ASC":
		q.order = 1
	case "DESC":
		q.order = -1
	case "ANY":
		q.any = true
	case "COUNT":
		if i+1 >= ctx.ArgCount() {
			return 0, nil
		}
		n, ok := parseRedisInt(ctx.Arg(i + 1))
		if !ok {
			return 0, ErrNotInteger
		}
		if n <= 0 {
			return 0, errors.New("ERR COUNT must be > 0")
		}
		q.count = n
		return 2, nil
	default:
		return 0, nil
	}
	return 1, nil
}

// open looks up the set to search. A missing one is searched as an empty one.
func (q *geoQuery) open(ctx *Context, key string) error {
	entry, ok := ctx.Store.Get(key)
	if !ok {
		return nil
	}
	switch v := entry.Value().(type) {
	case *store.SortedSetValue:
		q.set = v
		return nil
	case *store.GeoValue:
		if q.set, ok = v.SortedSet(); ok {
			return nil
		}
	}
	return store.ErrWrongType
}

func (q *geoQuery) fromMember(member string) error {
	if q.set == nil {
		return nil
	}
	q.set.RLock()
	score, ok := q.set.GetScore(member)
	q.set.RUnlock()
	if !ok {
		return errors.New("ERR could not decode requested zset member")
	}
	q.area.center = store.GeoPointFromScore(score)
	return nil
}

func (q *geoQuery) fromLonLat(lon, lat string) error {
	x, okX := geoNumber(lon)
	y, okY := geoNumber(lat)
	if !okX || !okY {
		return ErrNotFloat
	}
	if math.Abs(x) > 180 || math.Abs(y) > store.GeoLatitudeLimit {
		return fmt.Errorf("ERR invalid longitude,latitude pair %s,%s", geoCoordinateString(x), geoCoordinateString(y))
	}
	q.area.center = store.GeoPoint{Lon: x, Lat: y}
	return nil
}

func (q *geoQuery) byRadius(radius, unit string) error {
	r, ok := geoNumber(radius)
	if !ok {
		return errors.New("ERR need numeric radius")
	}
	if r < 0 {
		return errors.New("ERR radius cannot be negative")
	}
	err := q.setUnit(unit)
	q.area.radius = r * q.unit
	return err
}

func (q *geoQuery) byBox(width, height, unit string) error {
	w, ok := geoNumber(width)
	if !ok {
		return errors.New("ERR need numeric width")
	}
	h, ok := geoNumber(height)
	if !ok {
		return errors.New("ERR need numeric height")
	}
	if w < 0 || h < 0 {
		return errors.New("ERR height or width cannot be negative")
	}
	err := q.setUnit(unit)
	q.area.box, q.area.width, q.area.height = true, w*q.unit, h*q.unit
	return err
}

func (q *geoQuery) setUnit(name string) error {
	unit, ok := geoUnitMeters(strings.ToLower(name))
	if !ok {
		return errUnsupportedGeoUnit
	}
	q.unit = unit
	return nil
}

func geoNumber(s string) (float64, bool) {
	f, err := strconv.ParseFloat(cFloat(s), 64)
	return f, err == nil && !math.IsNaN(f)
}

// run searches, and replies or stores what it finds.
func (q *geoQuery) run(ctx *Context) error {
	if q.any && q.count == 0 {
		return ctx.WriteError(errors.New("ERR the ANY argument requires COUNT argument"))
	}
	var hits []geoHit
	if q.set != nil {
		hits = q.find()
	}
	if q.store {
		found := store.NewSortedSet(len(hits))
		for _, h := range hits {
			score := h.Score
			if q.storeDist {
				score = store.GeoDistanceMetersExact(q.area.center, h.point) / q.unit
			}
			found.Add(h.Member, score)
		}
		return publishGeoResult(ctx, q.dest, found)
	}
	out := make([]*resp.Value, len(hits))
	for i, h := range hits {
		out[i] = resp.BulkString(h.Member)
		if !q.dist && !q.hash && !q.coord {
			continue
		}
		row := []*resp.Value{out[i]}
		if q.dist {
			row = append(row, resp.BulkString(strconv.FormatFloat(h.dist/q.unit, 'f', 4, 64)))
		}
		if q.hash {
			row = append(row, resp.IntegerValue(int64(h.Score)))
		}
		if q.coord {
			row = append(row, resp.ArrayValue([]*resp.Value{
				resp.DoubleValue(geoPositionString(h.point.Lon)),
				resp.DoubleValue(geoPositionString(h.point.Lat)),
			}))
		}
		out[i] = resp.ArrayValue(row)
	}
	return ctx.WriteArray(out)
}

// find returns the members in the area: the first ones with ANY, else the
// first by distance if there is a count, and all without one. Members no order
// tells apart come by score.
func (q *geoQuery) find() []geoHit {
	order := q.order
	if order == 0 && q.count > 0 && !q.any {
		order = 1
	}
	byDistance := func(a, b geoHit) int { return order * cmp.Compare(a.dist, b.dist) }

	var hits []geoHit
	var limit float64
	full := false
	q.set.RLock()
	defer q.set.RUnlock()
	geoScan(q.set, geoSpans(q.area.rects()), func(e store.SortedEntry) bool {
		p := store.GeoPointFromScore(e.Score)
		d, in := q.area.distance(p)
		if !in || full && cmp.Compare(d, limit)*order >= 0 {
			return true
		}
		hits = append(hits, geoHit{e, p, d})
		if q.any {
			return int64(len(hits)) < q.count
		}
		// Of twice as many as asked for, half can go.
		if n := int(min(q.count, math.MaxInt32)); n > 0 && len(hits) >= 2*n+64 {
			slices.SortStableFunc(hits, byDistance)
			hits = hits[:n]
			full, limit = true, hits[n-1].dist
		}
		return true
	})
	if order != 0 {
		slices.SortStableFunc(hits, byDistance)
	}
	if q.count > 0 && int64(len(hits)) > q.count {
		hits = hits[:q.count]
	}
	return hits
}
