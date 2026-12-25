package command

import (
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Hash fields and set members expire on their own. The commands that set,
// read and remove their expiries do the same to both, so each is written
// once, over an expiring collection, and expiringKind holds what differs.

// expiring is a hash or a set, locked for writing, whose names (fields or
// members) can expire.
type expiring interface {
	// prepare tells that an expiry command runs, whatever it will change.
	prepare()
	// expiry returns when name expires, 0 for never, and whether it is there
	// and not expired already.
	expiry(name string) (int64, bool)
	// setExpiry gives name an expiry, or takes it away when at is 0.
	setExpiry(name string, at int64)
	remove(name string)
	// unlock ends the change; scheduled says that names got an expiry.
	unlock(scheduled bool)
	value() store.Value
}

// expiringKind is what the commands of hashes and sets differ in.
type expiringKind struct {
	block   *blockWords
	expire  *expirySyntax
	records struct{ expire, persist, remove string } // commands with absolute times
	events  struct{ removed, persisted string }
	// lock returns the collection at key, nil when there is none.
	lock func(ctx *Context, key string) (expiring, error)
	// readExpiries calls fn with the collection at key locked for reading;
	// expiry is nil when there is none.
	readExpiries func(ctx *Context, key string, fn func(expiry func(name string) (int64, bool))) error
	// check returns WRONGTYPE when key holds something else.
	check  func(ctx *Context, key string) error
	notify func(ctx *Context, event, key string, names []string)
	// expired announces an expiry given to names; gained are those that had
	// none before.
	expired func(ctx *Context, key string, names, gained []string)
}

var expireConds = map[string]expiryCond{"NX": condNX, "XX": condXX, "GT": condGT, "LT": condLT}

// The replies about a name.
const (
	nameMissing   = -2
	nameNoExpiry  = -1
	nameUnchanged = 0
	nameChanged   = 1
	nameRemoved   = 2
)

func repeatedReply(n int, v int64) []*resp.Value {
	out := make([]*resp.Value, n)
	for i := range out {
		out[i] = resp.IntegerValue(v)
	}
	return out
}

// expiryChange is what a command did to the names of a collection.
type expiryChange struct {
	removed, persisted, set, gained []string
	at                              int64 // the expiry of set
}

// giveExpiry gives name the expiry at, or removes it when that time has come
// and this node removes expired names itself.
func (ch *expiryChange) giveExpiry(ctx *Context, c expiring, name string, had, at int64) {
	if at <= ctx.commandNow() && ctx.Store.HashFieldExpiryDeletes() {
		c.remove(name)
		ch.removed = append(ch.removed, name)
		return
	}
	c.setExpiry(name, at)
	ch.at = at
	ch.set = append(ch.set, name)
	if had == 0 {
		ch.gained = append(ch.gained, name)
	}
}

func (ch *expiryChange) persist(c expiring, name string) {
	c.setExpiry(name, 0)
	ch.persisted = append(ch.persisted, name)
}

// finish unlocks c, announces the change and records it, in absolute times
// and without conditions, so that a replica and the AOF get what was decided
// here whenever they apply it.
func (ch *expiryChange) finish(ctx *Context, k *expiringKind, key string, c expiring) {
	c.unlock(len(ch.set) > 0)
	var cmds []ExecutedCommand
	record := func(name string, args [][]byte) {
		cmds = append(cmds, ExecutedCommand{Name: name, Args: args, DB: ctx.DB})
	}
	if len(ch.removed) > 0 {
		k.notify(ctx, k.events.removed, key, ch.removed)
		record(k.records.remove, cmdArgs(append([]string{key}, ch.removed...)...))
		deleteIfEmpty(ctx, key, c.value())
	}
	if len(ch.set) > 0 {
		k.expired(ctx, key, ch.set, ch.gained)
		record(k.records.expire, blockArgs(k.block, key, ch.set, i64(ch.at)))
	}
	if len(ch.persisted) > 0 {
		k.notify(ctx, k.events.persisted, key, ch.persisted)
		record(k.records.persist, blockArgs(k.block, key, ch.persisted))
	}
	if len(cmds) > 0 {
		ctx.Store.TouchKey(key)
	}
	ctx.PropagateAs(cmds...)
}

// expireNames is the EXPIRE command of a kind for one unit: key time
// [NX | XX | GT | LT] and the block. It replies for each name.
func expireNames(k *expiringKind, unitMS int64, relative bool) func(*Context) error {
	return func(ctx *Context) error {
		ctx.writeEffectsHandled = true
		if ctx.ArgCount() < 5 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		key := ctx.ArgString(0)
		if err := k.check(ctx, key); err != nil {
			return ctx.WriteError(err)
		}
		at, err := readExpiry(ctx, ctx.Arg(1), unitMS, relative)
		if err != nil {
			return ctx.WriteError(err)
		}
		a, err := k.expire.read(ctx, ctx.Args[2:])
		if err != nil {
			return ctx.WriteError(err)
		}
		c, err := k.lock(ctx, key)
		if err != nil {
			return ctx.WriteError(err)
		}
		if c == nil {
			ctx.PropagateAs()
			return ctx.WriteArray(repeatedReply(len(a.block), nameMissing))
		}
		c.prepare()
		var ch expiryChange
		reply := make([]*resp.Value, len(a.block))
		for i, b := range a.block {
			name, result := string(b), int64(nameChanged)
			had, live := c.expiry(name)
			switch {
			case !live:
				result = nameMissing
			case !a.cond.allows(had, at):
				result = nameUnchanged
			default:
				removed := len(ch.removed)
				if ch.giveExpiry(ctx, c, name, had, at); len(ch.removed) > removed {
					result = nameRemoved
				}
			}
			reply[i] = resp.IntegerValue(result)
		}
		ch.finish(ctx, k, key, c)
		return ctx.WriteArray(reply)
	}
}

// persistNames is the PERSIST command of a kind: key and the block.
func persistNames(k *expiringKind) func(*Context) error {
	return func(ctx *Context) error {
		ctx.writeEffectsHandled = true
		if ctx.ArgCount() < 4 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		key := ctx.ArgString(0)
		if err := k.check(ctx, key); err != nil {
			return ctx.WriteError(err)
		}
		names, err := k.block.names(ctx.Args[1:])
		if err != nil {
			return ctx.WriteError(err)
		}
		c, err := k.lock(ctx, key)
		if err != nil {
			return ctx.WriteError(err)
		}
		if c == nil {
			ctx.PropagateAs()
			return ctx.WriteArray(repeatedReply(len(names), nameMissing))
		}
		var ch expiryChange
		reply := make([]*resp.Value, len(names))
		for i, name := range names {
			had, live := c.expiry(name)
			switch {
			case !live:
				reply[i] = resp.IntegerValue(nameMissing)
			case had == 0:
				reply[i] = resp.IntegerValue(nameNoExpiry)
			default:
				ch.persist(c, name)
				reply[i] = resp.IntegerValue(nameChanged)
			}
		}
		ch.finish(ctx, k, key, c)
		return ctx.WriteArray(reply)
	}
}

// readNameExpiries is the TTL and EXPIRETIME commands of a kind: key and the
// block. Seconds are rounded up. It removes nothing: an expired name is
// missing.
func readNameExpiries(k *expiringKind, unitMS int64, relative bool) func(*Context) error {
	return func(ctx *Context) error {
		if ctx.ArgCount() < 4 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		key := ctx.ArgString(0)
		if err := k.check(ctx, key); err != nil {
			return ctx.WriteError(err)
		}
		names, err := k.block.names(ctx.Args[1:])
		if err != nil {
			return ctx.WriteError(err)
		}
		var from int64
		if relative {
			from = ctx.commandNow()
		}
		reply := repeatedReply(len(names), nameMissing)
		err = k.readExpiries(ctx, key, func(expiry func(string) (int64, bool)) {
			for i, name := range names {
				at, live := expiry(name)
				switch {
				case !live:
				case at == 0:
					reply[i] = resp.IntegerValue(nameNoExpiry)
				default:
					reply[i] = resp.IntegerValue((max(at-from, 0) + unitMS - 1) / unitMS)
				}
			}
		})
		if err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteArray(reply)
	}
}
