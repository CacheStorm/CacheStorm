package command

import (
	"sort"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The set operations follow Redis' sunionDiffGenericCommand and
// sinterGenericCommand: the result is built by adding members, in the order
// the source sets list them, to a set that starts as an intset, so its order
// and encoding are the ones Redis gives it.

const (
	setOpUnion = iota
	setOpDiff
	setOpInter
)

// setOpSources holds the sets an operation reads, nil for a missing key,
// read-locked together in key order so the result is one snapshot. Members
// logically expired at now are not in the sets (see store/set_ttl.go).
type setOpSources struct {
	ctx    *Context
	sets   []*store.SetValue
	locked []*store.SetValue
	now    int64
}

// has reports whether member is a live member of set.
func (s *setOpSources) has(set *store.SetValue, member string) bool {
	return set.HasLive(member, s.now)
}

// each calls fn for the live members of set, in its order.
func (s *setOpSources) each(set *store.SetValue, fn func(member string) bool) {
	set.RangeLive(s.now, fn)
}

// sweepSetOpSources removes the logically expired members of the sources of
// a STORE command first, as Redis does with the SREM of each propagated, so
// a replica does not decide which ones count. Like Redis it goes through the
// keys in order and stops at one holding another type, which
// openSetOpSources then refuses.
func sweepSetOpSources(ctx *Context, keys []string) {
	now := setMemberClock(ctx)
	if now == 0 {
		return
	}
	for _, key := range keys {
		entry, ok := ctx.Store.PeekStored(key)
		if !ok {
			continue
		}
		set, isSet := entry.Value.(*store.SetValue)
		if !isSet {
			return
		}
		if next := set.NextMemberExpiry(); next != 0 && next < now {
			ctx.Store.ReapSetMembers(key, nil, now)
		}
	}
}

// openSetOpSources resolves keys and locks the sets. On error nothing is
// left locked.
func openSetOpSources(ctx *Context, keys []string) (*setOpSources, error) {
	now := setMemberClock(ctx)
	ctx.Store.SetOpsRLock()
	src := &setOpSources{ctx: ctx, sets: make([]*store.SetValue, len(keys)), now: now}
	type keyed struct {
		key string
		set *store.SetValue
	}
	var order []keyed
	seen := make(map[*store.SetValue]bool, len(keys))
	for i, key := range keys {
		set, err := getSet(ctx, key)
		if err != nil {
			ctx.Store.SetOpsRUnlock()
			return nil, err
		}
		src.sets[i] = set
		if set != nil && !seen[set] {
			seen[set] = true
			order = append(order, keyed{key, set})
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i].key < order[j].key })
	for _, k := range order {
		k.set.RLock()
		src.locked = append(src.locked, k.set)
	}
	return src, nil
}

func (s *setOpSources) close() {
	for _, set := range s.locked {
		set.RUnlock()
	}
	s.ctx.Store.SetOpsRUnlock()
}

// unionDiff is sunionDiffGenericCommand's computation. With keepTTL, the
// result of SUNIONSTORE or SDIFFSTORE, a member keeps its expiry: the
// farthest of its sources' for a union, the first set's for a difference.
func (s *setOpSources) unionDiff(op int, keepTTL bool) *store.SetValue {
	dst := store.NewIntsetSet()
	sets := s.sets
	add := func(set *store.SetValue, m string, farthest bool) {
		if !keepTTL {
			dst.AddMember(m)
			return
		}
		dst.AddMergeExpire(m, set.MemberExpireAt(m), farthest)
	}
	switch op {
	case setOpUnion:
		for _, set := range sets {
			if set == nil {
				continue
			}
			s.each(set, func(m string) bool {
				add(set, m, true)
				return true
			})
		}
	case setOpDiff:
		if sets[0] == nil {
			return dst
		}
		for _, set := range sets[1:] {
			if set == sets[0] {
				return dst
			}
		}
		var one, two int
		for _, set := range sets {
			if set != nil {
				one += sets[0].Card()
				two += set.Card()
			}
		}
		if one/2 <= two {
			s.each(sets[0], func(m string) bool {
				for _, other := range sets[1:] {
					if other != nil && s.has(other, m) {
						return true
					}
				}
				add(sets[0], m, false)
				return true
			})
		} else {
			s.each(sets[0], func(m string) bool {
				add(sets[0], m, false)
				return true
			})
			for _, other := range sets[1:] {
				if other == nil {
					continue
				}
				s.each(other, func(m string) bool {
					dst.RemoveMember(m)
					return true
				})
			}
		}
	}
	return dst
}

// inter is sinterGenericCommand's computation: the members of the smallest
// set found in all the others, in its order. It returns nil when a key is
// missing.
func (s *setOpSources) inter() []string {
	members, _ := s.interFirst()
	return members
}

// interFirst is inter, also returning the smallest set, whose encoding
// SINTERSTORE's result starts in.
func (s *setOpSources) interFirst() ([]string, *store.SetValue) {
	sets := append([]*store.SetValue(nil), s.sets...)
	for _, set := range sets {
		if set == nil {
			return nil, nil
		}
	}
	sort.SliceStable(sets, func(i, j int) bool { return sets[i].Card() < sets[j].Card() })
	var out []string
	s.each(sets[0], func(m string) bool {
		for _, other := range sets[1:] {
			if other == sets[0] {
				continue
			}
			if !s.has(other, m) {
				return true
			}
		}
		out = append(out, m)
		return true
	})
	return out, sets[0]
}

// interExpiry is the expiry SINTERSTORE gives member: the nearest of the
// sets', 0 when none has one.
func (s *setOpSources) interExpiry(member string) int64 {
	var at int64
	for _, set := range s.sets {
		if e := set.MemberExpireAt(member); e != 0 && (at == 0 || e < at) {
			at = e
		}
	}
	return at
}

func setMembersReply(set *store.SetValue) []*resp.Value {
	out := make([]*resp.Value, 0, set.Card())
	set.Range(func(m string) bool {
		out = append(out, resp.BulkString(m))
		return true
	})
	return out
}

func setOpKeys(ctx *Context, from int) []string {
	keys := make([]string, 0, ctx.ArgCount()-from)
	for i := from; i < ctx.ArgCount(); i++ {
		keys = append(keys, ctx.ArgString(i))
	}
	return keys
}

// setOpCommand answers SUNION, SDIFF and SINTER.
func setOpCommand(ctx *Context, op int) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	src, err := openSetOpSources(ctx, setOpKeys(ctx, 0))
	if err != nil {
		return ctx.WriteError(err)
	}
	// The sets-operations lock is released before the reply is written. The
	// result is a private set, or members that stay valid: compact sets
	// copy their buffer on change.
	w := ctx.Writer
	if op == setOpInter {
		members := src.inter()
		src.close()
		w.WriteSetHeader(len(members))
		for _, m := range members {
			w.WriteBulkStringItem(m)
		}
		return w.Flush()
	}
	dst := src.unionDiff(op, false)
	src.close()
	w.WriteSetHeader(dst.Card())
	dst.RangeTransient(func(m string) bool {
		w.WriteBulkStringItem(m)
		return true
	})
	return w.Flush()
}

// setOpStoreCommand answers SUNIONSTORE, SDIFFSTORE and SINTERSTORE.
func setOpStoreCommand(ctx *Context, op int, event string) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	ctx.writeEffectsHandled = true
	dstKey := ctx.ArgString(0)
	keys := setOpKeys(ctx, 1)
	sweepSetOpSources(ctx, keys)
	src, err := openSetOpSources(ctx, keys)
	if err != nil {
		return ctx.WriteError(err)
	}
	var dst *store.SetValue
	if op == setOpInter {
		// As sinterGenericCommand: the result starts as an intset when the
		// smallest set is one and as a listpack otherwise, and becomes an
		// intset at the end when it holds only integers and no expiry.
		members, first := src.interFirst()
		if first != nil && first.Encoding() == "intset" {
			dst = store.NewIntsetSet()
		} else {
			dst = store.NewListpackSet()
		}
		for _, m := range members {
			dst.AddMergeExpire(m, src.interExpiry(m), false)
		}
		if !dst.HasExpireSupport() {
			dst.MaybeConvertToIntset()
		}
	} else {
		dst = src.unionDiff(op, true)
	}
	for _, set := range src.locked {
		set.RUnlock()
	}
	src.locked = nil
	defer ctx.Store.SetOpsRUnlock()

	if dst.Card() == 0 {
		if ctx.Store.Delete(dstKey) {
			ctx.notify(store.NotifyGeneric, "del", dstKey)
			ctx.Store.KeyNotifier().NotifyKey(dstKey)
		} else {
			ctx.PropagateAs()
		}
		return ctx.WriteInteger(0)
	}
	if err := ctx.replaceKey(dstKey, dst, store.SetOptions{Overwrite: true}); err != nil {
		return ctx.WriteError(err)
	}
	ctx.Store.ScheduleSetMemberExpiry(dstKey, dst)
	ctx.notify(store.NotifySet, event, dstKey)
	return ctx.WriteInteger(int64(dst.Card()))
}

func cmdSUNION(ctx *Context) error { return setOpCommand(ctx, setOpUnion) }
func cmdSINTER(ctx *Context) error { return setOpCommand(ctx, setOpInter) }
func cmdSDIFF(ctx *Context) error  { return setOpCommand(ctx, setOpDiff) }

func cmdSUNIONSTORE(ctx *Context) error { return setOpStoreCommand(ctx, setOpUnion, "sunionstore") }
func cmdSINTERSTORE(ctx *Context) error { return setOpStoreCommand(ctx, setOpInter, "sinterstore") }
func cmdSDIFFSTORE(ctx *Context) error  { return setOpStoreCommand(ctx, setOpDiff, "sdiffstore") }
