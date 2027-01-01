package command

import (
	"errors"
	"math/rand"
	"sort"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// A count argument that must be non-negative: SPOP's pop count and XTRIM's
// MAXLEN both reject a negative value. (SRANDMEMBER instead treats a negative
// count as a repetition count, per Redis.)
var errCountOutOfRange = errors.New("ERR value is out of range, must be positive")

func RegisterSetCommands(router *Router) {
	router.Register(&CommandDef{Name: "SADD", Handler: cmdSADD})
	router.Register(&CommandDef{Name: "SREM", Handler: cmdSREM})
	router.Register(&CommandDef{Name: "SMEMBERS", Handler: cmdSMEMBERS})
	router.Register(&CommandDef{Name: "SISMEMBER", Handler: cmdSISMEMBER})
	router.Register(&CommandDef{Name: "SMISMEMBER", Handler: cmdSMISMEMBER})
	router.Register(&CommandDef{Name: "SCARD", Handler: cmdSCARD})
	router.Register(&CommandDef{Name: "SPOP", Handler: cmdSPOP})
	router.Register(&CommandDef{Name: "SRANDMEMBER", Handler: cmdSRANDMEMBER})
	router.Register(&CommandDef{Name: "SMOVE", Handler: cmdSMOVE})
	router.Register(&CommandDef{Name: "SUNION", Handler: cmdSUNION})
	router.Register(&CommandDef{Name: "SINTER", Handler: cmdSINTER})
	router.Register(&CommandDef{Name: "SINTERCARD", Handler: cmdSINTERCARD})
	router.Register(&CommandDef{Name: "SUNIONCARD", Handler: cmdSUNIONCARD})
	router.Register(&CommandDef{Name: "SDIFFCARD", Handler: cmdSDIFFCARD})
	router.Register(&CommandDef{Name: "SDIFF", Handler: cmdSDIFF})
	router.Register(&CommandDef{Name: "SUNIONSTORE", Handler: cmdSUNIONSTORE})
	router.Register(&CommandDef{Name: "SINTERSTORE", Handler: cmdSINTERSTORE})
	router.Register(&CommandDef{Name: "SDIFFSTORE", Handler: cmdSDIFFSTORE})
	router.Register(&CommandDef{Name: "SSCAN", Handler: cmdSSCAN})
	RegisterSetTTLCommands(router)
}

func getSet(ctx *Context, key string) (*store.SetValue, error) {
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return nil, nil
	}

	set, ok := entry.Value().(*store.SetValue)
	if !ok {
		return nil, store.ErrWrongType
	}

	return set, nil
}

func cmdSADD(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	ctx.writeEffectsHandled = true
	key := ctx.keyView()
	// The logically expired members are removed first, each with its SREM:
	// a member added again must not silently take the place of one that a
	// replica or the AOF would keep with its old expiry.
	added, expiring, err := ctx.Store.AddLastingSetMembers(key, ctx.Args[1:])
	if expiring {
		key = strings.Clone(key)
		if set, err := peekSet(ctx, key); err == nil {
			sweepSet(ctx, key, set)
		}
		members := make([]string, ctx.ArgCount()-1)
		for i := range members {
			members[i] = ctx.ArgString(i + 1)
		}
		added, err = ctx.Store.AddSetMembers(key, members)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	if added == 0 {
		ctx.PropagateAs()
	} else {
		ctx.notify(store.NotifySet, "sadd", key)
	}
	return ctx.WriteInteger(int64(added))
}

func cmdSREM(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	set, err := lockSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	removed := 0
	for i := 1; i < ctx.ArgCount(); i++ {
		member := ctx.ArgString(i)
		if exists := set.Has(member); exists {
			set.RemoveMember(member)
			removed++
		}
	}

	isEmpty := set.Card() == 0
	set.Unlock()

	if removed > 0 {
		ctx.notify(store.NotifySet, "srem", key)
	} else if !isEmpty {
		ctx.PropagateAs()
	}
	if isEmpty {
		deleteIfEmpty(ctx, key, set)
	}

	return ctx.WriteInteger(int64(removed))
}

func cmdSMEMBERS(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	set, err := getSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		return ctx.WriteSet([]*resp.Value{})
	}

	// The reply is written as the members are walked, under the set's lock,
	// instead of as a Value per member. Logically expired members are
	// skipped, not removed.
	set.RLock()
	defer set.RUnlock()
	w := ctx.Writer
	if now := setMemberClock(ctx); set.HasExpireSupport() {
		w.WriteSetHeader(set.LiveCard(now))
		items := w.Items()
		set.RangeLive(now, func(m string) bool {
			items.BulkString(m)
			return true
		})
		return items.Flush()
	}
	w.WriteSetHeader(set.Card())
	items := w.Items()
	if !set.RangeIntegers(items.BulkInt) {
		set.RangeTransient(func(m string) bool {
			items.BulkString(m)
			return true
		})
	}
	return items.Flush()
}

func cmdSISMEMBER(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	member := ctx.ArgString(1)

	set, err := getSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		return ctx.WriteInteger(0)
	}

	if live, _ := setIsMemberLazy(ctx, key, set, member, setMemberClock(ctx)); live {
		return ctx.WriteInteger(1)
	}
	return ctx.WriteInteger(0)
}

func cmdSCARD(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	set, err := getSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		return ctx.WriteInteger(0)
	}

	set.RLock()
	reply := int64(int64(set.Card()))
	set.RUnlock()
	return ctx.WriteInteger(reply)
}

func cmdSPOP(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	if ctx.ArgCount() > 2 {
		return ctx.WriteError(ErrSyntaxError)
	}
	key := ctx.ArgString(0)
	count := 1
	withCount := ctx.ArgCount() == 2
	if withCount {
		var err error
		if count, err = parsePositiveCount(ctx.ArgString(1)); err != nil {
			return ctx.WriteError(err)
		}
	}

	// The logically expired members are removed first (unless the count is
	// 0), so the rest of the command works on live members.
	if peek, err := peekSet(ctx, key); err != nil {
		return ctx.WriteError(err)
	} else if !withCount || count > 0 {
		sweepSet(ctx, key, peek)
	}
	set, err := lockSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		ctx.PropagateAs()
		if !withCount {
			return ctx.WriteNullBulkString()
		}
		return ctx.WriteSet([]*resp.Value{})
	}

	if !withCount {
		if member, ok := set.Draw(); ok {
			set.RemoveMember(member)
			isEmpty := set.Card() == 0
			set.Unlock()
			ctx.notify(store.NotifySet, "spop", key)
			if isEmpty {
				deleteIfEmpty(ctx, key, set)
			}
			propagateSREM(ctx, key, member)
			return ctx.WriteBulkString(member)
		}
		set.Unlock()
		ctx.PropagateAs()
		return ctx.WriteNullBulkString()
	}

	if count >= set.Card() {
		// Redis replies with the union of the set alone.
		whole := store.NewIntsetSet()
		set.Range(func(m string) bool {
			whole.AddMember(m)
			return true
		})
		members := setMembersReply(whole)
		popped := make([]string, 0, set.Card())
		whole.Range(func(m string) bool {
			popped = append(popped, m)
			return true
		})
		set.ClearMembers()
		set.Unlock()
		if len(popped) > 0 {
			ctx.notify(store.NotifySet, "spop", key)
		}
		deleteIfEmpty(ctx, key, set)
		propagateSREM(ctx, key, popped...)
		return ctx.WriteSet(members)
	}

	if remaining := set.Card() - count; remaining*spopRebuildRatio <= count {
		return spopKeepRemaining(ctx, key, set, remaining)
	}

	members := make([]*resp.Value, 0, count)
	popped := make([]string, 0, count)
	for _, member := range pickKeys(drawnSet{set}, int64(count)) {
		members = append(members, resp.BulkString(member))
		popped = append(popped, member)
	}
	for _, member := range popped {
		set.RemoveMember(member)
	}
	set.Unlock()
	if len(popped) > 0 {
		ctx.notify(store.NotifySet, "spop", key)
	}

	propagateSREM(ctx, key, popped...)
	return ctx.WriteSet(members)
}

// spopRebuildRatio says when SPOP rebuilds the set from the members it keeps:
// when it returns at least that many times more. Otherwise it takes out the
// returned ones one by one. Which way is taken shows in the order of a
// listpack, so the number is the same as in Redis.
const spopRebuildRatio = 5

// spopKeepRemaining is SPOP of nearly all members: it picks the remaining members at random, rebuilds the set from them and
// returns the rest in the old set's order. A listpack keeps its order.
// The caller holds set's write lock, which this releases.
func spopKeepRemaining(ctx *Context, key string, set *store.SetValue, remaining int) error {
	all := make([]string, 0, set.Card())
	set.Range(func(m string) bool {
		all = append(all, m)
		return true
	})
	picked := rand.Perm(len(all))[:remaining]
	if set.Encoding() == "listpack" {
		sort.Ints(picked)
	}
	keep := make([]string, remaining)
	kept := make(map[string]bool, remaining)
	for i, idx := range picked {
		keep[i] = all[idx]
		kept[all[idx]] = true
	}
	members := make([]*resp.Value, 0, len(all)-remaining)
	popped := make([]string, 0, len(all)-remaining)
	for _, m := range all {
		if !kept[m] {
			members = append(members, resp.BulkString(m))
			popped = append(popped, m)
		}
	}
	set.KeepOnly(keep)
	set.Unlock()
	ctx.notify(store.NotifySet, "spop", key)
	propagateSREM(ctx, key, popped...)
	return ctx.WriteSet(members)
}

// propagateSREM records an SPOP as the SREM of the members it popped: SPOP
// picks members at random, so replaying it would remove different ones.
func propagateSREM(ctx *Context, key string, members ...string) {
	if len(members) == 0 {
		ctx.PropagateAs()
		return
	}
	args := make([][]byte, 0, len(members)+1)
	args = append(args, []byte(key))
	for _, m := range members {
		args = append(args, []byte(m))
	}
	ctx.PropagateAs(ExecutedCommand{Name: "SREM", Args: args, DB: ctx.DB})
}

func cmdSRANDMEMBER(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if n > 2 {
		return ctx.WriteError(ErrSyntaxError)
	}

	key := ctx.ArgString(0)
	withCount := n == 2
	var count int64 = 1
	if withCount {
		var err error
		if count, err = parseRandCount(ctx.ArgString(1)); err != nil {
			return ctx.WriteError(err)
		}
	}

	set, err := getSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	// The logically expired members are removed first, so none is picked.
	if sweepSet(ctx, key, set) {
		set = nil
	}
	if set == nil {
		if withCount {
			return ctx.WriteArray([]*resp.Value{})
		}
		return ctx.WriteNullBulkString()
	}

	set.RLock()
	if !withCount {
		member, ok := set.Draw()
		set.RUnlock()
		if !ok {
			return ctx.WriteNullBulkString()
		}
		return ctx.WriteBulkString(member)
	}
	var picked []string
	switch {
	case count >= int64(set.Card()):
		// The whole set, as the union of the set alone.
		whole := store.NewIntsetSet()
		set.Range(func(m string) bool {
			whole.AddMember(m)
			return true
		})
		whole.Range(func(m string) bool {
			picked = append(picked, m)
			return true
		})
	case count > 0 && set.Encoding() == "listpack":
		// A sample of a listpack comes in the listpack's order.
		chosen := make(map[string]bool, count)
		for _, m := range pickKeys(drawnSet{set}, count) {
			chosen[m] = true
		}
		set.Range(func(m string) bool {
			if chosen[m] {
				picked = append(picked, m)
			}
			return true
		})
	default:
		picked = pickKeys(drawnSet{set}, count)
	}
	set.RUnlock()
	result := make([]*resp.Value, len(picked))
	for i, m := range picked {
		result[i] = resp.BulkString(m)
	}
	return ctx.WriteArray(result)
}

func cmdSMOVE(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	ctx.writeEffectsHandled = true
	srcKey, dstKey, member := ctx.ArgString(0), ctx.ArgString(1), ctx.ArgString(2)
	if gone, err := smoveExpireMembers(ctx, srcKey, dstKey, member); err != nil {
		return ctx.WriteError(err)
	} else if gone {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	moved, err := ctx.Store.MoveSetMember(srcKey, dstKey, member)
	if err != nil {
		return ctx.WriteError(err)
	}

	if !moved || ctx.ArgString(0) == ctx.ArgString(1) {
		ctx.PropagateAs()
	}
	if moved {
		return ctx.WriteInteger(1)
	}
	return ctx.WriteInteger(0)
}

// smoveExpireMembers removes member from the two sets where its time has
// come, before SMOVE moves it, and reports whether the source does not have
// it. In the destination it then arrives as a new member. SMOVE within one
// set only asks whether the member is there. A missing source is answered
// without looking at the destination, whatever that holds.
func smoveExpireMembers(ctx *Context, srcKey, dstKey, member string) (bool, error) {
	src, err := peekSet(ctx, srcKey)
	if src == nil || err != nil {
		return false, err
	}
	dst, err := peekSet(ctx, dstKey)
	if err != nil {
		return false, err
	}
	now := setMemberClock(ctx)
	if live, _ := setIsMemberLazy(ctx, srcKey, src, member, now); !live {
		return true, nil
	}
	if dst != nil && srcKey != dstKey {
		setIsMemberLazy(ctx, dstKey, dst, member, now)
	}
	return false, nil
}

func cmdSSCAN(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	cursor, err := parseCollectionScanCursor(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(err)
	}

	set, err := getSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		return writeEmptyCollectionScan(ctx)
	}

	opts, err := parseCollectionScanOptions(ctx, 2, false)
	if err != nil {
		return ctx.WriteError(err)
	}

	// SADD/SREM/SMOVE mutate Members under the set's write lock, so the page
	// is selected and written under the matching read lock.
	set.RLock()
	defer set.RUnlock()
	w := ctx.Writer
	// Logically expired members are skipped, not removed.
	now := setMemberClock(ctx)
	if enc := set.Encoding(); enc == "listpackex" {
		var members []string
		set.RangeLive(now, func(m string) bool {
			if !opts.match || matchPattern(m, opts.pattern) {
				members = append(members, m)
			}
			return true
		})
		writeScanHead(w, 0, len(members))
		items := w.Items()
		for _, m := range members {
			items.BulkString(m)
		}
		return items.Flush()
	} else if enc == "intset" || enc == "listpack" {
		// A compact set is returned whole, in its order, as Redis does.
		n := set.Card()
		if opts.match {
			n = 0
			set.RangeTransient(func(m string) bool {
				if matchPattern(m, opts.pattern) {
					n++
				}
				return true
			})
		}
		writeScanHead(w, 0, n)
		items := w.Items()
		set.RangeTransient(func(m string) bool {
			if !opts.match || matchPattern(m, opts.pattern) {
				items.BulkString(m)
			}
			return true
		})
		return items.Flush()
	}
	members, next := collectionScanPage(set, set.Card(), cursor, opts.count, func(emit func(string)) {
		for m := range set.All() {
			emit(m)
		}
	})
	if set.HasExpireSupport() {
		live := members[:0]
		for _, m := range members {
			if !store.MemberExpired(set.MemberExpireAt(m), now) {
				live = append(live, m)
			}
		}
		members = live
	}
	members = opts.matching(members)
	writeScanHead(w, next, len(members))
	items := w.Items()
	for _, m := range members {
		items.BulkString(m)
	}
	return items.Flush()
}

var errSetTooManyKeys = errors.New("ERR Number of keys can't be greater than number of args")

func cmdSINTERCARD(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	// Redis grammar: SINTERCARD numkeys key [key ...] [LIMIT limit].
	numKeys, err := redisAtoi64(ctx.ArgString(0))
	if err != nil || numKeys < 1 {
		return ctx.WriteError(errNumKeysPositive)
	}
	if numKeys > int64(n-1) {
		return ctx.WriteError(errSetTooManyKeys)
	}

	var limit int64
	for j := 1 + int(numKeys); j < n; j++ {
		if strings.EqualFold(ctx.ArgString(j), "LIMIT") && j+1 < n {
			v, err := redisAtoi64(ctx.ArgString(j + 1))
			if err != nil || v < 0 {
				return ctx.WriteError(errLimitNegative)
			}
			limit = v
			j++
			continue
		}
		return ctx.WriteError(ErrSyntaxError)
	}

	keys := make([]string, numKeys)
	for i := range keys {
		keys[i] = ctx.ArgString(i + 1)
	}
	src, err := openSets(ctx, keys)
	if err != nil {
		return ctx.WriteError(err)
	}
	defer src.close()
	count := int64(0)
	for _, set := range src.sets {
		if set == nil {
			return ctx.WriteInteger(0)
		}
	}
	sets := append([]*store.SetValue(nil), src.sets...)
	sort.SliceStable(sets, func(i, j int) bool { return sets[i].Card() < sets[j].Card() })
	src.each(sets[0], func(m string) bool {
		for _, other := range sets[1:] {
			if !src.has(other, m) {
				return true
			}
		}
		count++
		return count != limit
	})
	return ctx.WriteInteger(count)
}

func cmdSMISMEMBER(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)

	set, err := getSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}

	now := setMemberClock(ctx)
	result := make([]*resp.Value, 0, ctx.ArgCount()-1)
	for i := 1; i < ctx.ArgCount(); i++ {
		member := ctx.ArgString(i)
		if set == nil {
			result = append(result, resp.IntegerValue(0))
			continue
		}
		live, deleted := setIsMemberLazy(ctx, key, set, member, now)
		if deleted {
			// The last member was a logically expired one.
			set = nil
		}
		if live {
			result = append(result, resp.IntegerValue(1))
		} else {
			result = append(result, resp.IntegerValue(0))
		}
	}

	return ctx.WriteArray(result)
}
