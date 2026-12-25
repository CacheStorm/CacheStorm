package command

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

var (
	errZScoreRange      = errors.New("ERR min or max is not a float")
	errZLexRange        = errors.New("ERR min or max not valid string range item")
	errZNaNScore        = errors.New("ERR resulting score is not a number (NaN)")
	errZAddXXNX         = errors.New("ERR XX and NX options at the same time are not compatible")
	errZAddGTLTNX       = errors.New("ERR GT, LT, and/or NX options at the same time are not compatible")
	errZAddIncrPair     = errors.New("ERR INCR option supports a single increment-element pair")
	errNumKeysPositive  = errors.New("ERR numkeys should be greater than 0")
	errPopCountPositive = errors.New("ERR count should be greater than 0")
	errLimitNegative    = errors.New("ERR LIMIT can't be negative")
	errValueOutOfRange  = errors.New("ERR value is out of range")
)

func RegisterSortedSetCommands(router *Router) {
	router.Register(&CommandDef{Name: "ZADD", Handler: cmdZADD})
	router.Register(&CommandDef{Name: "ZCARD", Handler: cmdZCARD})
	router.Register(&CommandDef{Name: "ZCOUNT", Handler: cmdZCOUNT})
	router.Register(&CommandDef{Name: "ZINCRBY", Handler: cmdZINCRBY})
	router.Register(&CommandDef{Name: "ZRANGE", Handler: cmdZRANGE})
	router.Register(&CommandDef{Name: "ZRANGEBYSCORE", Handler: cmdZRANGEBYSCORE})
	router.Register(&CommandDef{Name: "ZRANGESTORE", Handler: cmdZRANGESTORE})
	router.Register(&CommandDef{Name: "ZRANK", Handler: cmdZRANK})
	router.Register(&CommandDef{Name: "ZREM", Handler: cmdZREM})
	router.Register(&CommandDef{Name: "ZREMRANGEBYRANK", Handler: cmdZREMRANGEBYRANK})
	router.Register(&CommandDef{Name: "ZREMRANGEBYSCORE", Handler: cmdZREMRANGEBYSCORE})
	router.Register(&CommandDef{Name: "ZSCORE", Handler: cmdZSCORE})
	router.Register(&CommandDef{Name: "ZREVRANGE", Handler: cmdZREVRANGE})
	router.Register(&CommandDef{Name: "ZREVRANK", Handler: cmdZREVRANK})
	router.Register(&CommandDef{Name: "ZREVRANGEBYSCORE", Handler: cmdZREVRANGEBYSCORE})
	router.Register(&CommandDef{Name: "ZLEXCOUNT", Handler: cmdZLEXCOUNT})
	router.Register(&CommandDef{Name: "ZRANGEBYLEX", Handler: cmdZRANGEBYLEX})
	router.Register(&CommandDef{Name: "ZREMRANGEBYLEX", Handler: cmdZREMRANGEBYLEX})
	router.Register(&CommandDef{Name: "ZSCAN", Handler: cmdZSCAN})
	router.Register(&CommandDef{Name: "ZPOPMIN", Handler: cmdZPOPMIN})
	router.Register(&CommandDef{Name: "ZPOPMAX", Handler: cmdZPOPMAX})
	router.Register(&CommandDef{Name: "ZRANDMEMBER", Handler: cmdZRANDMEMBER})
	router.Register(&CommandDef{Name: "ZMSCORE", Handler: cmdZMSCORE})
	router.Register(&CommandDef{Name: "ZUNIONSTORE", Handler: cmdZUNIONSTORE})
	router.Register(&CommandDef{Name: "ZINTERSTORE", Handler: cmdZINTERSTORE})
	router.Register(&CommandDef{Name: "ZDIFFSTORE", Handler: cmdZDIFFSTORE})
	router.Register(&CommandDef{Name: "ZUNION", Handler: cmdZUNION})
	router.Register(&CommandDef{Name: "ZINTER", Handler: cmdZINTER})
	router.Register(&CommandDef{Name: "ZDIFF", Handler: cmdZDIFF})
	router.Register(&CommandDef{Name: "ZINTERCARD", Handler: cmdZINTERCARD})
	router.Register(&CommandDef{Name: "ZMPOP", Handler: cmdZMPOP})
	router.Register(&CommandDef{Name: "BZPOPMIN", Handler: cmdBZPOPMIN})
	router.Register(&CommandDef{Name: "BZPOPMAX", Handler: cmdBZPOPMAX})
	router.Register(&CommandDef{Name: "BZMPOP", Handler: cmdBZMPOP})
	registerZMoveCommands(router)
	router.Register(&CommandDef{Name: "ZREVRANGEBYLEX", Handler: cmdZREVRANGEBYLEX})
}

func getSortedSet(ctx *Context, key string) (*store.SortedSetValue, error) {
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return nil, nil
	}

	zset, ok := entry.Value.(*store.SortedSetValue)
	if !ok {
		return nil, store.ErrWrongType
	}

	return zset, nil
}

// formatScanScore writes a score with 17 significant digits, as ZSCAN does
// for a set held as a skiplist.
func formatScanScore(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', 17, 64)
}

// formatZScore writes a score as replies have it: a whole number within half
// the int64 range in full, others with the fewest digits that read back the
// same.
func formatZScore(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case f == 0:
		if math.Signbit(f) {
			return "-0"
		}
		return "0"
	}
	if f >= -4.611686018427387904e18 && f <= 4.611686018427387904e18 && f == math.Trunc(f) {
		return strconv.FormatInt(int64(f), 10)
	}
	return fpconvDtoa(f)
}

// cFloat is s as C's strtod reads it, made ready for Go's float parsers: a
// hexadecimal float gets the binary exponent Go requires ("0x10" parses in C
// without one), and the forms Go accepts but strtod does not -- digit
// separators ("1_0") and a binary exponent on a decimal ("1p1") -- become
// text no parser accepts.
func cFloat(s string) string {
	body := strings.TrimLeft(s, "+-")
	hex := len(body) > 2 && (body[:2] == "0x" || body[:2] == "0X")
	switch {
	case strings.ContainsRune(s, '_'), !hex && strings.ContainsAny(body, "pP"):
		return "\x00"
	case hex && !strings.ContainsAny(body, "pP"):
		return s + "p0"
	}
	return s
}

// parseZScore parses a score or increment: NaN and
// out-of-range values are refused, infinities are accepted.
func parseZScore(s string) (float64, bool) {
	f, err := strconv.ParseFloat(cFloat(s), 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// zScoreRange is a ZRANGEBYSCORE-style interval.
type zScoreRange struct {
	min, max     float64
	minex, maxex bool
}

func parseScoreBound(s string) (float64, bool, error) {
	ex := strings.HasPrefix(s, "(")
	if ex {
		s = s[1:]
	}
	if s == "" {
		// strtod converts nothing and stops at the end: 0.
		return 0, ex, nil
	}
	// Spaces before a bound are skipped, unlike before a score.
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	f, err := strconv.ParseFloat(cFloat(s), 64)
	if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsNaN(f) {
		return 0, ex, errZScoreRange
	}
	return f, ex, nil
}

// parseScoreRange parses a score interval such as "(1" "+inf".
func parseScoreRange(minStr, maxStr string) (min float64, minExclusive bool, max float64, maxExclusive bool, err error) {
	if min, minExclusive, err = parseScoreBound(minStr); err != nil {
		return
	}
	max, maxExclusive, err = parseScoreBound(maxStr)
	return
}

func parseZScoreRange(minStr, maxStr string) (zScoreRange, error) {
	min, minex, max, maxex, err := parseScoreRange(minStr, maxStr)
	return zScoreRange{min: min, max: max, minex: minex, maxex: maxex}, err
}

// zLexBound is one end of a lexicographic interval; inf is -1 for "-" and
// +1 for "+".
type zLexBound struct {
	val string
	ex  bool
	inf int
}

type zLexRange struct {
	min, max zLexBound
}

func parseZLexBound(s string) (zLexBound, bool) {
	switch {
	case s == "-":
		return zLexBound{inf: -1}, true
	case s == "+":
		return zLexBound{inf: 1}, true
	case strings.HasPrefix(s, "("):
		return zLexBound{val: s[1:], ex: true}, true
	case strings.HasPrefix(s, "["):
		return zLexBound{val: s[1:]}, true
	}
	return zLexBound{}, false
}

func parseZLexRange(minStr, maxStr string) (zLexRange, error) {
	min, ok1 := parseZLexBound(minStr)
	max, ok2 := parseZLexBound(maxStr)
	if !ok1 || !ok2 {
		return zLexRange{}, errZLexRange
	}
	return zLexRange{min: min, max: max}, nil
}

func (b zLexBound) store() store.LexBound {
	return store.LexBound{Val: b.val, Ex: b.ex, Inf: b.inf}
}

// zScoreValue is a score reply: a RESP3 double, or its text in RESP2.
func zScoreValue(score float64) *resp.Value {
	return resp.DoubleValue(formatZScore(score))
}

// writeZEntries writes members, optionally with scores: a flat member,
// score, ... array in RESP2 and [member, score] pairs in RESP3, as Redis
// does, without a Value per member and score.
func writeZEntries(ctx *Context, entries []store.SortedEntry, withScores bool) error {
	w := ctx.Writer
	switch {
	case withScores && w.IsRESP3():
		w.WriteArrayHeader(len(entries))
		for _, e := range entries {
			w.WriteArrayHeader(2)
			w.WriteBulkStringItem(e.Member)
			w.WriteDoubleItem(formatZScore(e.Score))
		}
	case withScores:
		w.WriteArrayHeader(2 * len(entries))
		for _, e := range entries {
			w.WriteBulkStringItem(e.Member)
			w.WriteDoubleItem(formatZScore(e.Score))
		}
	default:
		w.WriteArrayHeader(len(entries))
		for _, e := range entries {
			w.WriteBulkStringItem(e.Member)
		}
	}
	return w.Flush()
}

// zEntriesReply renders members, optionally each followed by its score.
func zEntriesReply(entries []store.SortedEntry, withScores bool) []*resp.Value {
	n := len(entries)
	if withScores {
		n *= 2
	}
	out := make([]*resp.Value, 0, n)
	for _, e := range entries {
		out = append(out, resp.BulkString(e.Member))
		if withScores {
			out = append(out, zScoreValue(e.Score))
		}
	}
	return out
}

// zPairsReply renders entries as nested [member, score] pairs (ZMPOP shape).
func zPairsReply(entries []store.SortedEntry) []*resp.Value {
	out := make([]*resp.Value, 0, len(entries))
	for _, e := range entries {
		out = append(out, resp.ArrayValue([]*resp.Value{
			resp.BulkString(e.Member),
			zScoreValue(e.Score),
		}))
	}
	return out
}

// storeSortedSet replaces dst with entries, or deletes it when entries is
// empty, as the *STORE commands do whatever type dst held.
func storeSortedSet(ctx *Context, dst string, entries []store.SortedEntry, event string) error {
	if len(entries) == 0 {
		if ctx.Store.Delete(dst) {
			ctx.notify(store.NotifyGeneric, "del", dst)
		} else {
			// An empty result over a missing destination changed nothing.
			ctx.PropagateAs()
		}
		return nil
	}
	z := store.NewSortedSet(len(entries))
	for _, e := range entries {
		z.Add(e.Member, e.Score)
	}
	if err := ctx.replaceKey(dst, z, store.SetOptions{Overwrite: true}); err != nil {
		return err
	}
	ctx.notify(store.NotifyZSet, event, dst)
	return nil
}

func cmdZADD(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	var nx, xx, ch, incr, gt, lt bool
	i := 1
flags:
	for ; i < n; i++ {
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "NX":
			nx = true
		case "XX":
			xx = true
		case "CH":
			ch = true
		case "INCR":
			incr = true
		case "GT":
			gt = true
		case "LT":
			lt = true
		default:
			break flags
		}
	}

	elements := n - i
	if elements == 0 || elements%2 != 0 {
		return ctx.WriteError(ErrSyntaxError)
	}
	if nx && xx {
		return ctx.WriteError(errZAddXXNX)
	}
	if (gt && nx) || (lt && nx) || (gt && lt) {
		return ctx.WriteError(errZAddGTLTNX)
	}
	pairs := elements / 2
	if incr && pairs > 1 {
		return ctx.WriteError(errZAddIncrPair)
	}

	scores := make([]float64, pairs)
	for j := 0; j < pairs; j++ {
		score, ok := parseZScore(ctx.ArgString(i + 2*j))
		if !ok {
			return ctx.WriteError(ErrNotFloat)
		}
		scores[j] = score
	}

	var zset *store.SortedSetValue
	var err error
	if xx {
		zset, err = lockSortedSet(ctx, key)
	} else {
		zset, err = lockOrCreateSortedSet(ctx, key)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		if incr {
			return ctx.WriteNullBulkString()
		}
		return ctx.WriteInteger(0)
	}

	maxLen := 0
	if zset.Card() == 0 {
		for j := 0; j < pairs; j++ {
			maxLen = max(maxLen, len(ctx.Arg(i+2*j+1)))
		}
	}
	zset.NoteAdd(pairs, maxLen)

	added, updated, processed := 0, 0, 0
	var lastScore float64
	for j := 0; j < pairs; j++ {
		score := scores[j]
		member := ctx.ArgString(i + 2*j + 1)
		cur, exists := zset.GetScore(member)
		if exists {
			if nx {
				continue
			}
			if incr {
				score += cur
				if math.IsNaN(score) {
					zset.Unlock()
					deleteIfEmpty(ctx, key, zset)
					return ctx.WriteError(errZNaNScore)
				}
			}
			if (lt && score >= cur) || (gt && score <= cur) {
				continue
			}
			processed++
			lastScore = score
			if score != cur {
				zset.Add(member, score)
				updated++
			}
		} else if !xx {
			zset.Add(member, score)
			added++
			processed++
			lastScore = score
		}
	}
	empty := zset.Card() == 0
	zset.Unlock()
	if added+updated > 0 {
		if incr {
			ctx.notify(store.NotifyZSet, "zincr", key)
		} else {
			ctx.notify(store.NotifyZSet, "zadd", key)
		}
	} else if !empty {
		ctx.PropagateAs()
	}
	if empty {
		deleteIfEmpty(ctx, key, zset)
	}

	if added+updated > 0 {
		ctx.Store.KeyNotifier().NotifyKey(key)
	}

	if incr {
		if processed == 0 {
			return ctx.WriteNullBulkString()
		}
		return ctx.Writer.WriteValue(zScoreValue(lastScore))
	}
	if ch {
		return ctx.WriteInteger(int64(added + updated))
	}
	return ctx.WriteInteger(int64(added))
}

func cmdZCARD(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		return ctx.WriteInteger(0)
	}

	zset.RLock()
	reply := int64(zset.Card())
	zset.RUnlock()
	return ctx.WriteInteger(reply)
}

func cmdZCOUNT(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	r, err := parseZScoreRange(ctx.ArgString(1), ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		return ctx.WriteInteger(0)
	}

	zset.RLock()
	first, last := zset.ScoreRanks(r.min, r.minex, r.max, r.maxex)
	zset.RUnlock()
	if last < first {
		return ctx.WriteInteger(0)
	}
	return ctx.WriteInteger(int64(last - first + 1))
}

func cmdZINCRBY(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	incr, ok := parseZScore(ctx.ArgString(1))
	if !ok {
		return ctx.WriteError(ErrNotFloat)
	}
	member := ctx.ArgString(2)

	zset, err := lockOrCreateSortedSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}

	newScore := incr
	changed := true
	if cur, exists := zset.GetScore(member); exists {
		newScore = cur + incr
		changed = newScore != cur
	}
	if math.IsNaN(newScore) {
		empty := zset.Card() == 0
		zset.Unlock()
		if empty {
			deleteIfEmpty(ctx, key, zset)
		}
		return ctx.WriteError(errZNaNScore)
	}
	zset.Add(member, newScore)
	zset.Unlock()

	if changed {
		ctx.notify(store.NotifyZSet, "zincr", key)
	}
	ctx.Store.KeyNotifier().NotifyKey(key)
	return ctx.Writer.WriteValue(zScoreValue(newScore))
}

func cmdZREM(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	zset, err := lockSortedSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	removed := 0
	for i := 1; i < ctx.ArgCount(); i++ {
		member := ctx.ArgString(i)
		if _, exists := zset.GetScore(member); exists {
			zset.Remove(member)
			removed++
		}
	}
	isEmpty := zset.Card() == 0
	zset.Unlock()

	if removed > 0 {
		ctx.notify(store.NotifyZSet, "zrem", key)
	} else if !isEmpty {
		ctx.PropagateAs()
	}
	if isEmpty {
		deleteIfEmpty(ctx, key, zset)
	}
	return ctx.WriteInteger(int64(removed))
}

// zremRange removes the members selected by pick from the zset at key and
// deletes the key once it is empty.
func zremRange(ctx *Context, key, event string, pick func(z *store.SortedSetValue) []store.SortedEntry) error {
	zset, err := lockSortedSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	victims := pick(zset)
	for _, e := range victims {
		zset.Remove(e.Member)
	}
	isEmpty := zset.Card() == 0
	zset.Unlock()

	if len(victims) > 0 {
		ctx.notify(store.NotifyZSet, event, key)
	} else if !isEmpty {
		ctx.PropagateAs()
	}
	if isEmpty {
		deleteIfEmpty(ctx, key, zset)
	}
	return ctx.WriteInteger(int64(len(victims)))
}

func cmdZSCORE(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		return ctx.WriteNull()
	}

	zset.RLock()
	score, exists := zset.GetScore(ctx.ArgString(1))
	zset.RUnlock()
	if !exists {
		return ctx.WriteNull()
	}
	return ctx.Writer.WriteValue(zScoreValue(score))
}

func cmdZMSCORE(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}

	result := make([]*resp.Value, 0, ctx.ArgCount()-1)
	if zset != nil {
		zset.RLock()
	}
	for i := 1; i < ctx.ArgCount(); i++ {
		if zset == nil {
			result = append(result, resp.NullValue())
			continue
		}
		if score, exists := zset.GetScore(ctx.ArgString(i)); exists {
			result = append(result, zScoreValue(score))
		} else {
			result = append(result, resp.NullValue())
		}
	}
	if zset != nil {
		zset.RUnlock()
	}
	return ctx.WriteArray(result)
}

func cmdZLEXCOUNT(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	r, err := parseZLexRange(ctx.ArgString(1), ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		return ctx.WriteInteger(0)
	}

	zset.RLock()
	count := zset.CountLex(r.min.store(), r.max.store())
	zset.RUnlock()
	return ctx.WriteInteger(int64(count))
}

func cmdZSCAN(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	cursor, err := parseCollectionScanCursor(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(err)
	}

	zset, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil {
		return writeEmptyCollectionScan(ctx)
	}

	opts, err := parseCollectionScanOptions(ctx, 2, false)
	if err != nil {
		return ctx.WriteError(err)
	}

	zset.RLock()
	defer zset.RUnlock()
	w := ctx.Writer
	// Redis writes a listpack's scores as ZRANGE does, and a skiplist's as
	// a long double with 17 significant digits.
	format := formatZScore
	if zsetIsSkiplist(zset) {
		format = formatScanScore
	}
	if card := zset.Card(); card <= collectionScanSmall {
		// A small set is returned whole with cursor 0. Walking it with its
		// scores saves a lookup per member, which is a pass over a listpack.
		entries := make([]store.SortedEntry, 0, card)
		for m, score := range zset.All() {
			if !opts.match || matchPattern(m, opts.pattern) {
				entries = append(entries, store.SortedEntry{Member: m, Score: score})
			}
		}
		writeScanHead(w, 0, 2*len(entries))
		for _, e := range entries {
			w.WriteBulkStringItem(e.Member)
			w.WriteBulkStringItem(format(e.Score))
		}
		return w.Flush()
	}
	members, next := collectionScanPage(zset, zset.Card(), cursor, opts.count, func(emit func(string)) {
		for m := range zset.All() {
			emit(m)
		}
	})
	members = opts.matching(members)
	writeScanHead(w, next, 2*len(members))
	for _, m := range members {
		w.WriteBulkStringItem(m)
		w.WriteBulkStringItem(format(zset.Score(m)))
	}
	return w.Flush()
}

// parsePositiveCount parses a pop count: a non-integer and a negative value both get the "must be positive"
// reply.
func parsePositiveCount(arg string) (int, error) {
	v, err := redisAtoi64(arg)
	if err != nil || v < 0 {
		return 0, errCountOutOfRange
	}
	if v > math.MaxInt32 {
		v = math.MaxInt32
	}
	return int(v), nil
}

// zpopFrom pops up to count lowest (or highest) members from the zset at key
// under its lock, deleting key when the set empties. It returns nil when the
// set is missing or empty.
func zpopFrom(ctx *Context, key string, count int, max bool) []store.SortedEntry {
	zset, err := lockSortedSet(ctx, key)
	if err != nil || zset == nil {
		return nil
	}
	if zset.Card() == 0 {
		zset.Unlock()
		return nil
	}
	all := zset.RangeByRank(0, count-1, max)
	for _, e := range all {
		zset.Remove(e.Member)
	}
	isEmpty := zset.Card() == 0
	zset.Unlock()

	if max {
		ctx.notify(store.NotifyZSet, "zpopmax", key)
	} else {
		ctx.notify(store.NotifyZSet, "zpopmin", key)
	}
	if isEmpty {
		deleteIfEmpty(ctx, key, zset)
	}
	return all
}

// zpopFirst pops from the first key that holds a sorted set. A key of
// another type met before it is a WRONGTYPE error, as in Redis.
func zpopFirst(ctx *Context, keys []string, count int, max bool) (string, []store.SortedEntry, error) {
	for _, key := range keys {
		zset, err := getSortedSet(ctx, key)
		if err != nil {
			return "", nil, err
		}
		if zset == nil {
			continue
		}
		if popped := zpopFrom(ctx, key, count, max); len(popped) > 0 {
			return key, popped, nil
		}
	}
	return "", nil, nil
}

func zpopMinMax(ctx *Context, max bool) error {
	n := ctx.ArgCount()
	if n < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if n > 2 {
		return ctx.WriteError(ErrSyntaxError)
	}
	count := 1
	if n == 2 {
		var err error
		if count, err = parsePositiveCount(ctx.ArgString(1)); err != nil {
			return ctx.WriteError(err)
		}
	}

	key := ctx.ArgString(0)
	zset, err := getSortedSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if zset == nil || count == 0 {
		ctx.PropagateAs()
		return ctx.WriteArray([]*resp.Value{})
	}
	popped := zpopFrom(ctx, key, count, max)
	// RESP3 pairs each member with its score, except when no count was
	// given: then the single member and score come flat, as in Redis.
	if n == 1 {
		return ctx.WriteArray(zEntriesReply(popped, true))
	}
	return writeZEntries(ctx, popped, true)
}

func cmdZPOPMIN(ctx *Context) error {
	return zpopMinMax(ctx, false)
}

func cmdZPOPMAX(ctx *Context) error {
	return zpopMinMax(ctx, true)
}

// parseZMPop reads numkeys key [key ...] MIN|MAX [COUNT count], the arguments
// of ZMPOP and BZMPOP from the one at from on.
func parseZMPop(ctx *Context, from int) (keys []string, max bool, count int, err error) {
	n, ok := parseRedisInt(ctx.Arg(from))
	if !ok || n < 1 {
		return nil, false, 0, errNumKeysPositive
	}
	args := ctx.Args[from+1:]
	if n >= int64(len(args)) {
		return nil, false, 0, ErrSyntaxError
	}
	for _, key := range args[:n] {
		keys = append(keys, string(key))
	}
	if max, _, err = readEnd(string(args[n])); err != nil {
		return nil, false, 0, err
	}
	args = args[n+1:]
	if len(args) == 0 {
		return keys, max, 1, nil
	}
	if len(args) != 2 || !strings.EqualFold(string(args[0]), "COUNT") {
		return nil, false, 0, ErrSyntaxError
	}
	many, ok := parseRedisInt(args[1])
	if !ok || many < 1 {
		return nil, false, 0, errPopCountPositive
	}
	return keys, max, int(min(many, math.MaxInt32)), nil
}

func cmdZMPOP(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	keys, max, count, err := parseZMPop(ctx, 0)
	if err != nil {
		return ctx.WriteError(err)
	}
	key, popped, err := zpopFirst(ctx, keys, count, max)
	if err != nil {
		return ctx.WriteError(err)
	}
	if popped == nil {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteArray([]*resp.Value{resp.BulkString(key), resp.ArrayValue(zPairsReply(popped))})
}

// zpopName is the plain pop a blocking sorted-set pop is recorded as.
func zpopName(max bool) string {
	if max {
		return "ZPOPMAX"
	}
	return "ZPOPMIN"
}

func cmdBZPOPMIN(ctx *Context) error {
	return cmdBZPOPGeneric(ctx, false)
}

func cmdBZPOPMAX(ctx *Context) error {
	return cmdBZPOPGeneric(ctx, true)
}

// bzpopWait blocks on keys until pop succeeds, the timeout expires or the
// client goes away, returning false on timeout. A key that changed to
// another type while waiting is skipped, as Redis keeps such a client
// blocked.
func bzpopWait(ctx *Context, keys []string, timeout time.Duration, pop func(keys []string) bool) bool {
	return blockOnKeys(ctx, keys, timeout, ctx.waitForZSetKeys, func(k string) bool {
		return pop([]string{k})
	})
}

func cmdBZPOPGeneric(ctx *Context, max bool) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	keys := make([]string, 0, ctx.ArgCount()-1)
	for i := 0; i < ctx.ArgCount()-1; i++ {
		keys = append(keys, ctx.ArgString(i))
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(ctx.ArgCount() - 1))
	if err != nil {
		return ctx.WriteError(err)
	}

	var reply []*resp.Value
	pop := func(ks []string) bool {
		key, popped, err := zpopFirst(ctx, ks, 1, max)
		if err != nil || popped == nil {
			return false
		}
		propagatePop(ctx, zpopName(max), key, 0)
		reply = []*resp.Value{
			resp.BulkString(key),
			resp.BulkString(popped[0].Member),
			zScoreValue(popped[0].Score),
		}
		return true
	}

	key, popped, err := zpopFirst(ctx, keys, 1, max)
	if err != nil {
		return ctx.WriteError(err)
	}
	if popped != nil {
		propagatePop(ctx, zpopName(max), key, 0)
		return ctx.WriteArray([]*resp.Value{
			resp.BulkString(key),
			resp.BulkString(popped[0].Member),
			zScoreValue(popped[0].Score),
		})
	}
	if !bzpopWait(ctx, keys, timeout, pop) {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteArray(reply)
}

func cmdBZMPOP(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	keys, max, count, err := parseZMPop(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}

	var reply []*resp.Value
	pop := func(ks []string) bool {
		key, popped, err := zpopFirst(ctx, ks, count, max)
		if err != nil || popped == nil {
			return false
		}
		propagatePop(ctx, zpopName(max), key, len(popped))
		reply = []*resp.Value{resp.BulkString(key), resp.ArrayValue(zPairsReply(popped))}
		return true
	}

	key, popped, err := zpopFirst(ctx, keys, count, max)
	if err != nil {
		return ctx.WriteError(err)
	}
	if popped != nil {
		propagatePop(ctx, zpopName(max), key, len(popped))
		return ctx.WriteArray([]*resp.Value{resp.BulkString(key), resp.ArrayValue(zPairsReply(popped))})
	}
	if !bzpopWait(ctx, keys, timeout, pop) {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteArray(reply)
}
