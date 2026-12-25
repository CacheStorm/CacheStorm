package command

import (
	"github.com/cachestorm/cachestorm/internal/store"
)

// Set members that expire: the SEXPIRE, STTL and SPERSIST commands, which
// expiringKind describes, SADDEX, and what the other set commands do about
// members whose time has come. Such a member stays in the set until a
// command that looks it up or active expiry removes it; the rest treat it as
// missing.

var setMembers = expiringKind{
	block:        membersBlock,
	expire:       &expirySyntax{block: membersBlock, conds: expireConds},
	lock:         lockExpiringSet,
	readExpiries: readSetExpiries,
	check: func(ctx *Context, key string) error {
		_, err := peekSet(ctx, key)
		return err
	},
	notify: notifyMembers,
	expired: func(ctx *Context, key string, members, _ []string) {
		notifyMembers(ctx, "sexpire", key, members)
	},
}

func init() {
	setMembers.records.expire = "SPEXPIREAT"
	setMembers.records.persist = "SPERSIST"
	setMembers.records.remove = "SREM"
	setMembers.events.removed = "srem"
	setMembers.events.persisted = "spersist"
}

var saddexSyntax = newExpirySyntax(membersBlock, "MNX", "MXX", "KEEPTTL")

// RegisterSetTTLCommands registers the commands of expiring set members.
func RegisterSetTTLCommands(router *Router) {
	for name, handler := range map[string]func(*Context) error{
		"SEXPIRE":      expireNames(&setMembers, 1000, true),
		"SPEXPIRE":     expireNames(&setMembers, 1, true),
		"SEXPIREAT":    expireNames(&setMembers, 1000, false),
		"SPEXPIREAT":   expireNames(&setMembers, 1, false),
		"STTL":         readNameExpiries(&setMembers, 1000, true),
		"SPTTL":        readNameExpiries(&setMembers, 1, true),
		"SEXPIRETIME":  readNameExpiries(&setMembers, 1000, false),
		"SPEXPIRETIME": readNameExpiries(&setMembers, 1, false),
		"SPERSIST":     persistNames(&setMembers),
		"SADDEX":       cmdSADDEX,
	} {
		router.Register(&CommandDef{Name: name, Handler: handler})
	}
}

func notifyMembers(ctx *Context, event, key string, members []string) {
	ctx.Store.NotifySubkeys(store.NotifySet, event, key, members)
}

// setExpiry is a set locked for writing.
type setExpiry struct {
	*store.SetValue
	ctx *Context
	key string
	now int64
}

func lockExpiringSet(ctx *Context, key string) (expiring, error) {
	s, err := lockSet(ctx, key)
	if s == nil || err != nil {
		return nil, err
	}
	return &setExpiry{s, ctx, key, setMemberClock(ctx)}, nil
}

func (s *setExpiry) prepare()           {}
func (s *setExpiry) value() store.Value { return s.SetValue }
func (s *setExpiry) remove(name string) { s.RemoveMember(name) }

func (s *setExpiry) expiry(name string) (int64, bool) {
	return s.MemberExpireAt(name), s.HasLive(name, s.now)
}

func (s *setExpiry) setExpiry(name string, at int64) {
	if at != 0 && !s.HasExpireSupport() {
		s.ConvertToExpireEncoding()
	}
	s.SetMemberExpire(name, at)
}

func (s *setExpiry) unlock(scheduled bool) {
	if scheduled {
		s.ctx.Store.ScheduleSetMemberExpiry(s.key, s.SetValue)
	}
	s.Unlock()
}

func readSetExpiries(ctx *Context, key string, fn func(func(string) (int64, bool))) error {
	s, err := getSet(ctx, key)
	if s == nil || err != nil {
		return err
	}
	now := setMemberClock(ctx)
	s.RLock()
	defer s.RUnlock()
	fn(func(name string) (int64, bool) { return s.MemberExpireAt(name), s.HasLive(name, now) })
	return nil
}

// setMemberClock is the time against which members are judged expired: the
// command's, or 0, when nothing expires, while the store loads or applies its
// master's stream.
func setMemberClock(ctx *Context) int64 {
	if ctx.Store.SetMemberClock() == 0 {
		return 0
	}
	return ctx.commandNow()
}

// peekSet returns the set at key without counting a lookup, nil when there is
// none.
func peekSet(ctx *Context, key string) (*store.SetValue, error) {
	entry, ok := ctx.Store.Peek(key)
	if !ok {
		return nil, nil
	}
	set, ok := entry.Value.(*store.SetValue)
	if !ok {
		return nil, store.ErrWrongType
	}
	return set, nil
}

// setIsMemberLazy reports whether member is in the set at key, removing it
// when its time has come, and whether that removed the key. The caller holds
// no lock of the set.
func setIsMemberLazy(ctx *Context, key string, set *store.SetValue, member string, now int64) (live, deleted bool) {
	set.RLock()
	there, live := set.Has(member), set.HasLive(member, now)
	set.RUnlock()
	if there && !live {
		_, deleted = ctx.Store.ReapSetMembers(key, []string{member}, now)
	}
	return live, deleted
}

// sweepSet removes the members of the set at key whose time has come, for the
// commands that sample, store or add to it, and reports whether that removed
// the key.
func sweepSet(ctx *Context, key string, set *store.SetValue) bool {
	if set == nil {
		return false
	}
	now, next := setMemberClock(ctx), set.NextMemberExpiry()
	if now == 0 || next == 0 || next >= now {
		return false
	}
	_, deleted := ctx.Store.ReapSetMembers(key, nil, now)
	return deleted
}

// cmdSADDEX is SADDEX key [MNX | MXX] [EX s | PX ms | EXAT t | PXAT t |
// KEEPTTL] MEMBERS nummembers member ...: it adds the members, all or none,
// with an expiry, and replies whether that changed anything. Without a time
// or KEEPTTL the members lose the expiry they had, and with a time already
// past they are removed.
func cmdSADDEX(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	a, err := saddexSyntax.read(ctx, ctx.Args[1:])
	if err != nil {
		return ctx.WriteError(err)
	}
	set, err := peekSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	sweepSet(ctx, key, set)

	members := namesOf(a.block)
	past := a.timed && a.at <= ctx.commandNow() && ctx.Store.SetMemberExpiryDeletes()
	if past || a.cond == condXX {
		set, err = lockSet(ctx, key)
	} else {
		set, _, err = lockOrCreate(ctx, key, func() *store.SetValue { return &store.SetValue{} })
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	if a.cond != condNone {
		for _, m := range members {
			if set.Has(m) == (a.cond == condNX) {
				set.Unlock()
				ctx.PropagateAs()
				return ctx.WriteInteger(0)
			}
		}
	}

	s := &setExpiry{set, ctx, key, setMemberClock(ctx)}
	if past {
		var ch expiryChange
		for _, m := range members {
			if set.Has(m) {
				ch.giveExpiry(ctx, s, m, 0, a.at)
			}
		}
		ch.finish(ctx, &setMembers, key, s)
		return ctx.WriteInteger(min(int64(len(ch.removed)), 1))
	}

	if set.Card() == 0 {
		set.PrepareAdd(members[0], len(members))
	}
	if a.timed && !set.HasExpireSupport() {
		set.ConvertToExpireEncoding()
	}
	var changed []string
	for _, m := range members {
		there := set.Has(m)
		if there && (a.extra || set.MemberExpireAt(m) == a.at) {
			continue
		}
		if there {
			set.SetMemberExpire(m, a.at)
		} else {
			set.AddMemberEx(m, a.at)
		}
		changed = append(changed, m)
	}
	s.unlock(a.timed && len(changed) > 0)
	if len(changed) == 0 {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	notifyMembers(ctx, "sadd", key, changed)
	options := []string(nil)
	switch {
	case a.timed:
		notifyMembers(ctx, "sexpire", key, changed)
		options = []string{"PXAT", i64(a.at)}
	case a.extra:
		options = []string{"KEEPTTL"}
	}
	ctx.Store.TouchKey(key)
	ctx.PropagateAs(ExecutedCommand{Name: "SADDEX", Args: blockArgs(membersBlock, key, members, options...), DB: ctx.DB})
	return ctx.WriteInteger(1)
}
