package command

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Set member expiration, Redis 8.12 (t_set.c section 5): SADDEX, the SEXPIRE
// family, the STTL family and SPERSIST. The member semantics are described
// in store/set_ttl.go.

// RegisterSetTTLCommands registers Redis 8.12's set member expiration
// commands.
func RegisterSetTTLCommands(router *Router) {
	router.Register(&CommandDef{Name: "SADDEX", Handler: cmdSADDEX})
	router.Register(&CommandDef{Name: "SEXPIRE", Handler: cmdSEXPIRE})
	router.Register(&CommandDef{Name: "SPEXPIRE", Handler: cmdSPEXPIRE})
	router.Register(&CommandDef{Name: "SEXPIREAT", Handler: cmdSEXPIREAT})
	router.Register(&CommandDef{Name: "SPEXPIREAT", Handler: cmdSPEXPIREAT})
	router.Register(&CommandDef{Name: "STTL", Handler: cmdSTTL})
	router.Register(&CommandDef{Name: "SPTTL", Handler: cmdSPTTL})
	router.Register(&CommandDef{Name: "SEXPIRETIME", Handler: cmdSEXPIRETIME})
	router.Register(&CommandDef{Name: "SPEXPIRETIME", Handler: cmdSPEXPIRETIME})
	router.Register(&CommandDef{Name: "SPERSIST", Handler: cmdSPERSIST})
}

var (
	errSMEMembersTwice       = errors.New("ERR MEMBERS keyword specified multiple times")
	errSMEMembersArgs        = errors.New("ERR MEMBERS requires at least nummembers and one member argument")
	errSMENumMembersZero     = errors.New("ERR Parameter `numMembers` should be greater than 0")
	errSMEMultipleConditions = errors.New("ERR Multiple condition flags specified")
	errSMEMissingMembers     = errors.New("ERR missing MEMBERS argument")
	errSMEMembersPosition    = errors.New("ERR Mandatory argument MEMBERS is missing or not at the right position")
	errSMENumMembersPositive = errors.New("ERR Number of members must be a positive integer")
	errSMENumMembersMismatch = errors.New("ERR The `nummembers` parameter must match the number of arguments")
	errSADDEXNumMembers      = errors.New("ERR invalid number of members")
	errSADDEXCondition       = errors.New("ERR Only one of MXX or MNX arguments can be specified")
)

// The per-member replies of the member expiration commands, the same as the
// hash field expiration commands'.
const (
	smeNoMember  = -2
	smeNoTTL     = -1
	smeCondNot   = 0
	smeUpdated   = 1
	smeDeleted   = 2
	smePersisted = 1
)

// setMemberClock is the command time against which a member is judged
// logically expired, or 0 while the store loads or applies its master's
// stream, where no member is (Redis' setTypeExpireTimeElapsed).
func setMemberClock(ctx *Context) int64 {
	if ctx.Store.SetMemberClock() == 0 {
		return 0
	}
	return ctx.nowMS()
}

// setIsMemberLazy is Redis' setTypeIsMemberLazy: whether member is a live
// member of set, the value at key, removing it (with its SREM propagated)
// when it is logically expired at now and this node removes expired members.
// It also reports whether that removal deleted the key. The caller holds no
// lock of the set.
func setIsMemberLazy(ctx *Context, key string, set *store.SetValue, member string, now int64) (bool, bool) {
	set.RLock()
	has := set.Has(member)
	at := set.MemberExpireAt(member)
	set.RUnlock()
	if !has {
		return false, false
	}
	if !store.MemberExpired(at, now) {
		return true, false
	}
	_, deleted := ctx.Store.ReapSetMembers(key, []string{member}, now)
	return false, deleted
}

// peekSet returns the live set at key for a check before the command's own
// lookup, without counting a keyspace hit or touching the key: nil when the
// key is missing or past its expiry, WRONGTYPE for another type.
func peekSet(ctx *Context, key string) (*store.SetValue, error) {
	entry, ok := ctx.Store.PeekStored(key)
	if !ok || entry.IsExpired() {
		return nil, nil
	}
	set, ok := entry.Value.(*store.SetValue)
	if !ok {
		return nil, store.ErrWrongType
	}
	return set, nil
}

// sweepSet is Redis' setTypeExpireIfNeeded: it removes the logically expired
// members of the set at key, as the commands that sample or store a set do
// first, and reports whether that deleted the key.
func sweepSet(ctx *Context, key string, set *store.SetValue) bool {
	now := setMemberClock(ctx)
	if set == nil || now == 0 {
		return false
	}
	if next := set.NextMemberExpiry(); next == 0 || next >= now {
		return false
	}
	_, deleted := ctx.Store.ReapSetMembers(key, nil, now)
	return deleted
}

// smeExpireAt parses a member expiry time as Redis' parseSubkeyExpireTime:
// unitMS is 1000 for seconds, base is the command time for a relative time
// and 0 for an absolute one.
func smeExpireAt(ctx *Context, arg string, unitMS, base int64) (int64, error) {
	t, err := redisAtoi64(arg)
	if err != nil {
		return 0, ErrNotInteger
	}
	if t < 0 {
		return 0, errHFEExpireNegative
	}
	if unitMS == 1000 {
		if t > store.MaxHashFieldExpireMS/1000 {
			return 0, errHFEExpireTime(ctx.Command)
		}
		t *= 1000
	}
	if t > store.MaxHashFieldExpireMS-base {
		return 0, errHFEExpireTime(ctx.Command)
	}
	return t + base, nil
}

func smeIntegers(n int, v int64) []*resp.Value {
	out := make([]*resp.Value, n)
	for i := range out {
		out[i] = resp.IntegerValue(v)
	}
	return out
}

func smeSREMs(ctx *Context, key string, members []string) []ExecutedCommand {
	cmds := make([]ExecutedCommand, 0, len(members))
	for _, m := range members {
		cmds = append(cmds, ExecutedCommand{Name: "SREM", Args: [][]byte{[]byte(key), []byte(m)}, DB: ctx.DB})
	}
	return cmds
}

// smeConditions are the conditions of the SEXPIRE family.
const (
	smeNX = 1 << iota
	smeXX
	smeGT
	smeLT
)

type sexpireArgs struct {
	at    int64
	cond  int
	first int // index in ctx.Args of the first member
	count int
	numAt int // index of nummembers
}

// parseSexpireArgs is Redis' parseSetExpireArgs: the time, then the
// condition and the MEMBERS block in any order.
func parseSexpireArgs(ctx *Context, unitMS, base int64) (sexpireArgs, error) {
	a := sexpireArgs{first: -1}
	at, err := smeExpireAt(ctx, ctx.ArgString(1), unitMS, base)
	if err != nil {
		return a, err
	}
	a.at = at
	n := ctx.ArgCount()
	for i := 2; i < n; i++ {
		arg := ctx.ArgString(i)
		if strings.EqualFold(arg, "MEMBERS") {
			if a.first != -1 {
				return a, errSMEMembersTwice
			}
			if i >= n-2 {
				return a, errSMEMembersArgs
			}
			v, err := redisAtoi64(ctx.ArgString(i + 1))
			if err != nil || v < 1 || v > math.MaxInt32 {
				return a, errSMENumMembersZero
			}
			a.numAt, a.first = i+1, i+2
			if v > int64(n-a.first) {
				return a, errHFEWrongArgs
			}
			a.count = int(v)
			i = a.first + a.count - 1
			continue
		}
		switch strings.ToUpper(arg) {
		case "NX":
			a.cond |= smeNX
		case "XX":
			a.cond |= smeXX
		case "GT":
			a.cond |= smeGT
		case "LT":
			a.cond |= smeLT
		default:
			return a, errors.New("ERR unknown argument: " + arg)
		}
	}
	if a.first == -1 {
		return a, errSMEMissingMembers
	}
	bits := 0
	for c := a.cond; c != 0; c &= c - 1 {
		bits++
	}
	if bits > 1 {
		return a, errSMEMultipleConditions
	}
	return a, nil
}

func cmdSEXPIRE(ctx *Context) error    { return sexpireGeneric(ctx, 1000, false) }
func cmdSPEXPIRE(ctx *Context) error   { return sexpireGeneric(ctx, 1, false) }
func cmdSEXPIREAT(ctx *Context) error  { return sexpireGeneric(ctx, 1000, true) }
func cmdSPEXPIREAT(ctx *Context) error { return sexpireGeneric(ctx, 1, true) }

// sexpireGeneric is Redis' sexpireGenericCommand. It replies per member and
// propagates an SREM for each member it deleted (a time already past) and
// SPEXPIREAT for the members it set.
func sexpireGeneric(ctx *Context, unitMS int64, absolute bool) error {
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	set, err := lockSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	// One time for the command: the base of a relative time and the check
	// whether the new time is already past read the same instant.
	now := ctx.nowMS()
	clock := setMemberClock(ctx)
	base := now
	if absolute {
		base = 0
	}
	a, err := parseSexpireArgs(ctx, unitMS, base)
	if err != nil {
		if set != nil {
			set.Unlock()
		}
		return ctx.WriteError(err)
	}
	if set == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(smeIntegers(a.count, smeNoMember))
	}
	// Applying what the master (or the AOF) decided: the propagated
	// SPEXPIREAT lists the members that were set, so the time is set even
	// if it is past, without the conditions.
	obey := clock == 0
	deletes := ctx.Store.SetMemberExpiryDeletes()
	results := make([]*resp.Value, a.count)
	var updated, deleted []string
	for i := 0; i < a.count; i++ {
		m := ctx.ArgString(a.first + i)
		exists := set.Has(m)
		cur := set.MemberExpireAt(m)
		var res int64
		switch {
		case obey:
			if !exists {
				res = smeNoMember
				break
			}
			set.ConvertToExpireEncoding()
			set.SetMemberExpire(m, a.at)
			updated = append(updated, m)
			res = smeUpdated
		case !exists || store.MemberExpired(cur, clock):
			res = smeNoMember
		case a.cond&smeNX != 0 && cur != 0,
			a.cond&smeXX != 0 && cur == 0,
			// A member without an expiry counts as an infinite one.
			a.cond&smeGT != 0 && (cur == 0 || a.at <= cur),
			a.cond&smeLT != 0 && cur != 0 && a.at >= cur:
			res = smeCondNot
		case deletes && a.at <= now:
			set.RemoveMember(m)
			deleted = append(deleted, m)
			res = smeDeleted
		default:
			set.ConvertToExpireEncoding()
			set.SetMemberExpire(m, a.at)
			updated = append(updated, m)
			res = smeUpdated
		}
		results[i] = resp.IntegerValue(res)
	}
	empty := set.Card() == 0
	set.Unlock()
	if len(deleted) > 0 {
		ctx.Store.NotifySubkeys(store.NotifySet, "srem", key, deleted)
	}
	if len(updated) > 0 {
		ctx.Store.NotifySubkeys(store.NotifySet, "sexpire", key, updated)
	}
	if empty {
		deleteIfEmpty(ctx, key, set)
	} else if len(updated) > 0 {
		ctx.Store.ScheduleSetMemberExpiry(key, set)
	}
	cmds := smeSREMs(ctx, key, deleted)
	if len(updated) > 0 {
		args := make([][]byte, 0, len(updated)+4)
		args = append(args, []byte(key), []byte(strconv.FormatInt(a.at, 10)), []byte("MEMBERS"), []byte(strconv.Itoa(len(updated))))
		for _, m := range updated {
			args = append(args, []byte(m))
		}
		cmds = append(cmds, ExecutedCommand{Name: "SPEXPIREAT", Args: args, DB: ctx.DB})
	}
	ctx.PropagateAs(cmds...)
	return ctx.WriteArray(results)
}

// parseSetMembersBlock is Redis' parseSetMembersBlock: MEMBERS right after
// the key, then exactly nummembers members.
func parseSetMembersBlock(ctx *Context) ([]string, error) {
	if !strings.EqualFold(ctx.ArgString(1), "MEMBERS") {
		return nil, errSMEMembersPosition
	}
	n, err := redisAtoi64(ctx.ArgString(2))
	if err != nil || n < 1 {
		return nil, errSMENumMembersPositive
	}
	if n != int64(ctx.ArgCount()-3) {
		return nil, errSMENumMembersMismatch
	}
	members := make([]string, n)
	for i := range members {
		members[i] = ctx.ArgString(3 + i)
	}
	return members, nil
}

func cmdSTTL(ctx *Context) error         { return sttlGeneric(ctx, 1000, false) }
func cmdSPTTL(ctx *Context) error        { return sttlGeneric(ctx, 1, false) }
func cmdSEXPIRETIME(ctx *Context) error  { return sttlGeneric(ctx, 1000, true) }
func cmdSPEXPIRETIME(ctx *Context) error { return sttlGeneric(ctx, 1, true) }

// sttlGeneric is Redis' sttlGenericCommand. It only reads: a member that is
// logically expired is reported missing and left in place.
func sttlGeneric(ctx *Context, unitMS int64, absolute bool) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	set, err := getSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	members, err := parseSetMembersBlock(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	if set == nil {
		return ctx.WriteArray(smeIntegers(len(members), smeNoMember))
	}
	now := ctx.nowMS()
	base := now
	if absolute {
		base = 0
	}
	results := make([]*resp.Value, len(members))
	set.RLock()
	for i, m := range members {
		at := set.MemberExpireAt(m)
		switch {
		case !set.Has(m):
			results[i] = resp.IntegerValue(smeNoMember)
		case at == 0:
			results[i] = resp.IntegerValue(smeNoTTL)
		case at < now:
			results[i] = resp.IntegerValue(smeNoMember)
		case unitMS == 1000:
			results[i] = resp.IntegerValue((at + 999 - base) / 1000)
		default:
			results[i] = resp.IntegerValue(at - base)
		}
	}
	set.RUnlock()
	return ctx.WriteArray(results)
}

// cmdSPERSIST is SPERSIST key MEMBERS nummembers member [member ...]. It
// propagates as SPERSIST of the members it persisted.
func cmdSPERSIST(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	set, err := lockSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	members, err := parseSetMembersBlock(ctx)
	if err != nil {
		if set != nil {
			set.Unlock()
		}
		return ctx.WriteError(err)
	}
	if set == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(smeIntegers(len(members), smeNoMember))
	}
	clock := setMemberClock(ctx)
	results := make([]*resp.Value, len(members))
	var persisted []string
	for i, m := range members {
		at := set.MemberExpireAt(m)
		switch {
		case !set.Has(m):
			results[i] = resp.IntegerValue(smeNoMember)
		case at == 0:
			results[i] = resp.IntegerValue(smeNoTTL)
		case store.MemberExpired(at, clock):
			results[i] = resp.IntegerValue(smeNoMember)
		default:
			set.SetMemberExpire(m, 0)
			persisted = append(persisted, m)
			results[i] = resp.IntegerValue(smePersisted)
		}
	}
	set.Unlock()
	if len(persisted) == 0 {
		ctx.PropagateAs()
		return ctx.WriteArray(results)
	}
	ctx.Store.NotifySubkeys(store.NotifySet, "spersist", key, persisted)
	args := make([][]byte, 0, len(persisted)+3)
	args = append(args, []byte(key), []byte("MEMBERS"), []byte(strconv.Itoa(len(persisted))))
	for _, m := range persisted {
		args = append(args, []byte(m))
	}
	ctx.PropagateAs(ExecutedCommand{Name: "SPERSIST", Args: args, DB: ctx.DB})
	return ctx.WriteArray(results)
}

// saddexArgs is what parseSaddexArgs reads.
type saddexArgs struct {
	expiry   string // EX, PX, EXAT or PXAT; "" without one
	expiryAt int    // index in ctx.Args of the expiry keyword
	at       int64
	keepTTL  bool
	mnx, mxx bool
	first    int
	count    int
}

// parseSaddexArgs is Redis' parseSaddexArgs: the options and the MEMBERS
// block in any order.
func parseSaddexArgs(ctx *Context, now int64) (saddexArgs, error) {
	a := saddexArgs{first: -1}
	n := ctx.ArgCount()
	for i := 1; i < n; i++ {
		arg := ctx.ArgString(i)
		opt := strings.ToUpper(arg)
		switch opt {
		case "MEMBERS":
			if a.first != -1 {
				return a, errSMEMembersTwice
			}
			if i+1 >= n {
				return a, arityError(ctx.Command)
			}
			v, err := redisAtoi64(ctx.ArgString(i + 1))
			if err != nil || v < 1 || v > math.MaxInt32 {
				return a, errSADDEXNumMembers
			}
			a.first, a.count = i+2, int(v)
			if int64(a.first)+v > int64(n) {
				return a, errHFEWrongArgs
			}
			i = a.first + a.count - 1
		case "EX", "PX", "EXAT", "PXAT":
			if a.expiry != "" || a.keepTTL {
				return a, errHSETEXExpiry
			}
			if i >= n-1 {
				return a, errHFEMissingExpire
			}
			unitMS, base := int64(1), int64(0)
			if opt == "EX" || opt == "EXAT" {
				unitMS = 1000
			}
			if opt == "EX" || opt == "PX" {
				base = now
			}
			at, err := smeExpireAt(ctx, ctx.ArgString(i+1), unitMS, base)
			if err != nil {
				return a, err
			}
			a.expiry, a.expiryAt, a.at = opt, i, at
			i++
		case "KEEPTTL":
			if a.expiry != "" || a.keepTTL {
				return a, errHSETEXExpiry
			}
			a.keepTTL = true
		case "MXX", "MNX":
			if a.mxx || a.mnx {
				return a, errSADDEXCondition
			}
			a.mxx, a.mnx = opt == "MXX", opt == "MNX"
		default:
			return a, errors.New("ERR unknown argument: " + arg)
		}
	}
	if a.first == -1 {
		return a, errSMEMissingMembers
	}
	return a, nil
}

// cmdSADDEX is Redis' saddexCommand: SADDEX key [MNX | MXX] [EX | PX | EXAT |
// PXAT time | KEEPTTL] MEMBERS nummembers member [member ...]. It replies 1
// when a member was added, deleted or got another expiry, and propagates
// with an absolute time (PXAT), or as SREMs for a time already past.
func cmdSADDEX(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	now := ctx.nowMS()
	a, err := parseSaddexArgs(ctx, now)
	if err != nil {
		return ctx.WriteError(err)
	}
	set, err := peekSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	// The logically expired members go first, with their SREMs, as for SADD.
	if sweepSet(ctx, key, set) {
		set = nil
	}
	clock := setMemberClock(ctx)
	members := make([]string, a.count)
	for i := range members {
		members[i] = ctx.ArgString(a.first + i)
	}
	setsExpire := a.expiry != ""
	pastTime := setsExpire && ctx.Store.SetMemberExpiryDeletes() && a.at <= now
	if pastTime || a.mxx {
		// Only members of an existing set are deleted or updated.
		if set != nil {
			if set, err = lockSet(ctx, key); err != nil {
				return ctx.WriteError(err)
			}
		}
	} else {
		set, _, err = lockOrCreate(ctx, key, func() *store.SetValue { return &store.SetValue{} })
		if err != nil {
			return ctx.WriteError(err)
		}
	}
	if set == nil {
		// MXX on a missing key, or a time in the past: nothing to do.
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	// The conditions are all or nothing, checked before changing anything.
	if set.Card() > 0 && (a.mxx || a.mnx) {
		found := 0
		for _, m := range members {
			if set.HasLive(m, clock) {
				found++
			}
		}
		if (a.mnx && found != 0) || (a.mxx && found != len(members)) {
			set.Unlock()
			ctx.PropagateAs()
			return ctx.WriteInteger(0)
		}
	}
	var added, updated, deleted []string
	if pastTime {
		for _, m := range members {
			if set.RemoveMember(m) {
				deleted = append(deleted, m)
			}
		}
	} else {
		if set.Card() == 0 {
			set.PrepareAdd(members[0], len(members))
		}
		if setsExpire {
			set.ConvertToExpireEncoding()
		}
		for _, m := range members {
			exists := set.Has(m)
			cur := set.MemberExpireAt(m)
			gone := !exists || store.MemberExpired(cur, clock)
			var changed bool
			if setsExpire {
				changed = gone || cur != a.at
			} else {
				changed = gone || (cur != 0 && !a.keepTTL)
			}
			if !changed {
				continue
			}
			if setsExpire {
				set.AddMemberEx(m, a.at)
				updated = append(updated, m)
			} else if !set.AddMember(m) && set.HasExpireSupport() && !a.keepTTL {
				// Without KEEPTTL a member added again loses its expiry.
				set.SetMemberExpire(m, 0)
			}
			added = append(added, m)
		}
	}
	empty := set.Card() == 0
	hasExpire := set.HasExpireSupport()
	set.Unlock()
	if len(added) > 0 {
		ctx.Store.NotifySubkeys(store.NotifySet, "sadd", key, added)
	}
	if len(deleted) > 0 {
		ctx.Store.NotifySubkeys(store.NotifySet, "srem", key, deleted)
	}
	if len(updated) > 0 {
		ctx.Store.NotifySubkeys(store.NotifySet, "sexpire", key, updated)
	}
	if empty {
		deleteIfEmpty(ctx, key, set)
	} else if hasExpire {
		ctx.Store.ScheduleSetMemberExpiry(key, set)
	}
	modified := len(added) + len(deleted)
	switch {
	case pastTime:
		ctx.PropagateAs(smeSREMs(ctx, key, deleted)...)
	case modified == 0:
		ctx.PropagateAs()
	case setsExpire && a.expiry != "PXAT":
		args := make([][]byte, len(ctx.Args))
		copy(args, ctx.Args)
		args[a.expiryAt] = []byte("PXAT")
		args[a.expiryAt+1] = []byte(strconv.FormatInt(a.at, 10))
		ctx.PropagateAs(ExecutedCommand{Name: "SADDEX", Args: args, DB: ctx.DB})
	}
	if modified > 0 {
		return ctx.WriteInteger(1)
	}
	return ctx.WriteInteger(0)
}
