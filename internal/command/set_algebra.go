package command

import (
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// SUNION, SDIFF, SINTER and their STORE forms. setSources holds the sets a
// command reads; the operations work on it and see only the members whose
// time has not come.

// setSources are the sets at a command's keys, locked for reading.
type setSources struct {
	ctx    *Context
	sets   []*store.SetValue // one for each key, nil where there is none
	locked []*store.SetValue // each once, in the order they were locked
	now    int64
}

// openSets looks the keys up and locks their sets, or fails with WRONGTYPE
// and nothing locked. No SMOVE runs until close, so that a member on its way
// from one of the sets to another is seen in exactly one.
func openSets(ctx *Context, keys []string) (*setSources, error) {
	src := &setSources{ctx: ctx, now: setMemberClock(ctx)}
	ctx.Store.SetOpsRLock()
	owner := make(map[*store.SetValue]string, len(keys))
	for _, key := range keys {
		set, err := getSet(ctx, key)
		if err != nil {
			ctx.Store.SetOpsRUnlock()
			return nil, err
		}
		src.sets = append(src.sets, set)
		if set != nil && owner[set] == "" {
			owner[set] = key
			src.locked = append(src.locked, set)
		}
	}
	// In the order of the keys, as everything that locks several sets does.
	slices.SortFunc(src.locked, func(a, b *store.SetValue) int { return strings.Compare(owner[a], owner[b]) })
	for _, set := range src.locked {
		set.RLock()
	}
	return src, nil
}

func (src *setSources) close() {
	for _, set := range src.locked {
		set.RUnlock()
	}
	src.ctx.Store.SetOpsRUnlock()
}

func (src *setSources) has(set *store.SetValue, member string) bool {
	return set != nil && set.HasLive(member, src.now)
}

// each calls fn for the members of set in its order, until it returns false.
func (src *setSources) each(set *store.SetValue, fn func(member string) bool) {
	if set != nil {
		set.RangeLive(src.now, fn)
	}
}

// setAlgebra is one of the three operations.
type setAlgebra struct {
	// collect fills a new set, giving the members the expiries they keep in
	// a stored result when timed.
	collect func(src *setSources, timed bool) *store.SetValue
	// list names the members of the result, each once, without making a set
	// of them. It reports false when that would take longer, or when the
	// set would give them an order they do not come in.
	list func(src *setSources) ([]string, bool)
	// empty is the set that collect starts with.
	empty func(src *setSources) *store.SetValue
}

// listedFrom is the size from which on a result has no order of its own: no
// limit of a compact encoding is higher by default.
const listedFrom = 512

// listUnion looks the members of each set up in the ones before it.
func listUnion(src *setSources) ([]string, bool) {
	largest := 0
	for _, set := range src.sets {
		if set != nil {
			largest = max(largest, set.LiveCard(src.now))
		}
	}
	if largest <= listedFrom || len(src.sets) > 4 {
		return nil, false
	}
	out := make([]string, 0, largest+largest/4)
	for i, set := range src.sets {
		before := src.sets[:i]
		src.each(set, func(m string) bool {
			for _, other := range before {
				if src.has(other, m) {
					return true
				}
			}
			out = append(out, m)
			return true
		})
	}
	return out, true
}

// listDifference leaves results that may be small to subtract, which has them in
// order.
func listDifference(src *setSources) ([]string, bool) {
	first, others := src.sets[0], src.sets[1:]
	if first == nil || first.Card() <= listedFrom || slices.Contains(others, first) || !probing(src) {
		return nil, false
	}
	var out []string
	src.each(first, func(m string) bool {
		for _, other := range others {
			if src.has(other, m) {
				return true
			}
		}
		out = append(out, m)
		return true
	})
	if len(out) <= listedFrom {
		small := store.NewIntsetSet()
		for _, m := range out {
			small.AddMember(m)
		}
		out = out[:0]
		small.Range(func(m string) bool { out = append(out, m); return true })
	}
	return out, true
}

func listCommon(src *setSources) ([]string, bool) {
	if slices.Contains(src.sets, nil) {
		return nil, true
	}
	var out []string
	src.eachCommon(src.smallest(), func(m string) bool { out = append(out, m); return true })
	return out, true
}

// unite collects the members of all the sets. One that is in several keeps
// the farthest expiry.
func unite(src *setSources, timed bool) *store.SetValue {
	out := store.NewIntsetSet()
	for _, set := range src.sets {
		src.each(set, func(m string) bool {
			if timed {
				out.AddMergeExpire(m, set.MemberExpireAt(m), true)
			} else {
				out.AddMember(m)
			}
			return true
		})
	}
	return out
}

// subtract collects the members of the first set that no other one has, with
// the expiries they have there. It either looks each of them up in the other
// sets or takes the other sets' members out of a copy, whichever touches
// fewer members.
func subtract(src *setSources, timed bool) *store.SetValue {
	out := store.NewIntsetSet()
	first, others := src.sets[0], src.sets[1:]
	if first == nil || slices.Contains(others, first) {
		return out
	}
	add := func(m string) {
		if timed {
			out.AddMergeExpire(m, first.MemberExpireAt(m), false)
		} else {
			out.AddMember(m)
		}
	}
	if probing(src) {
		src.each(first, func(m string) bool {
			if !slices.ContainsFunc(others, func(set *store.SetValue) bool { return src.has(set, m) }) {
				add(m)
			}
			return true
		})
		return out
	}
	src.each(first, func(m string) bool { add(m); return true })
	for _, set := range others {
		src.each(set, func(m string) bool {
			out.RemoveMember(m)
			return out.Card() > 0
		})
	}
	return out
}

// probing reports whether looking the first set's members up in the others
// touches fewer members than taking the others' out of a copy of it.
func probing(src *setSources) bool {
	taken := 0
	for _, set := range src.sets {
		if set != nil {
			taken += set.Card()
		}
	}
	return src.sets[0].Card()*len(src.sets)/2 <= taken
}

// intersect collects the members that all the sets have, in the order of the
// smallest one, with the nearest of their expiries.
func intersect(src *setSources, timed bool) *store.SetValue {
	if slices.Contains(src.sets, nil) {
		return store.NewIntsetSet()
	}
	out := emptyCommon(src)
	src.eachCommon(src.smallest(), func(m string) bool {
		at := int64(0)
		if timed {
			for _, set := range src.sets {
				if t := set.MemberExpireAt(m); t != 0 && (at == 0 || t < at) {
					at = t
				}
			}
		}
		out.AddMergeExpire(m, at, false)
		return true
	})
	return out
}

func emptyCommon(src *setSources) *store.SetValue {
	if slices.Contains(src.sets, nil) || src.smallest().Encoding() == "intset" {
		return store.NewIntsetSet()
	}
	return store.NewListpackSet()
}

func emptyIntset(*setSources) *store.SetValue { return store.NewIntsetSet() }

func (src *setSources) smallest() *store.SetValue {
	return slices.MinFunc(src.sets, func(a, b *store.SetValue) int { return a.Card() - b.Card() })
}

// eachCommon calls fn for the members of from that all the sets have, until
// it returns false.
func (src *setSources) eachCommon(from *store.SetValue, fn func(member string) bool) {
	src.each(from, func(m string) bool {
		for _, set := range src.locked {
			if set != from && !src.has(set, m) {
				return true
			}
		}
		return fn(m)
	})
}

// setMembersReply lists the members of a set no one else holds.
func setMembersReply(set *store.SetValue) []*resp.Value {
	out := make([]*resp.Value, 0, set.Card())
	set.Range(func(m string) bool {
		out = append(out, resp.BulkString(m))
		return true
	})
	return out
}

var (
	union        = setAlgebra{unite, listUnion, emptyIntset}
	difference   = setAlgebra{subtract, listDifference, emptyIntset}
	intersection = setAlgebra{intersect, listCommon, emptyCommon}

	cmdSUNION      = readSets(union)
	cmdSDIFF       = readSets(difference)
	cmdSINTER      = readSets(intersection)
	cmdSUNIONSTORE = storeSets(union, "sunionstore")
	cmdSDIFFSTORE  = storeSets(difference, "sdiffstore")
	cmdSINTERSTORE = storeSets(intersection, "sinterstore")
)

// readSets is the command that replies with the result of op.
func readSets(op setAlgebra) func(*Context) error {
	return func(ctx *Context) error {
		if ctx.ArgCount() < 1 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		src, err := openSets(ctx, namesOf(ctx.Args))
		if err != nil {
			return ctx.WriteError(err)
		}
		members, ok := op.list(src)
		if !ok {
			op.collect(src, false).Range(func(m string) bool { members = append(members, m); return true })
		}
		src.close()
		ctx.Writer.WriteSetHeader(len(members))
		items := ctx.Writer.Items()
		for _, m := range members {
			items.BulkString(m)
		}
		return items.Flush()
	}
}

// toStore is the result as the set to store.
func (op setAlgebra) toStore(src *setSources) *store.SetValue {
	if !slices.ContainsFunc(src.locked, (*store.SetValue).HasExpireSupport) {
		if members, ok := op.list(src); ok {
			out := store.NewLargeSet(members)
			if out == nil {
				out = op.empty(src)
				for _, m := range members {
					out.AddMember(m)
				}
			}
			return out
		}
	}
	return op.collect(src, true)
}

// storeSets is the command that stores the result of op at its first key, or
// deletes that key when the result is empty, and replies with its size.
func storeSets(op setAlgebra, event string) func(*Context) error {
	return func(ctx *Context) error {
		if ctx.ArgCount() < 2 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		keys := namesOf(ctx.Args)
		dst, keys := keys[0], keys[1:]
		// The members whose time has come leave the sources first, each
		// recorded, so that a replica does not decide which ones count.
		for _, key := range keys {
			set, err := peekSet(ctx, key)
			if err != nil {
				break
			}
			sweepSet(ctx, key, set)
		}
		src, err := openSets(ctx, keys)
		if err != nil {
			return ctx.WriteError(err)
		}
		out := op.toStore(src)
		src.close()

		if out.Card() == 0 {
			if ctx.Store.Delete(dst) {
				ctx.notify(store.NotifyGeneric, "del", dst)
			} else {
				ctx.PropagateAs()
			}
			return ctx.WriteInteger(0)
		}
		out.MaybeConvertToIntset()
		if err := ctx.replaceKey(dst, out, store.SetOptions{}); err != nil {
			return ctx.WriteError(err)
		}
		if out.NextMemberExpiry() != 0 {
			ctx.Store.ScheduleSetMemberExpiry(dst, out)
		}
		ctx.notify(store.NotifySet, event, dst)
		return ctx.WriteInteger(int64(out.Card()))
	}
}
