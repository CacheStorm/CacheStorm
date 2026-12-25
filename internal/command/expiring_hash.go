package command

import (
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Hash fields that expire: the HEXPIRE, HTTL and HPERSIST commands, which
// expiringKind describes, and HGETEX and HSETEX.

var hashFields = expiringKind{
	block:        fieldsBlock,
	expire:       &expirySyntax{block: fieldsBlock, conds: expireConds},
	lock:         lockExpiringHash,
	readExpiries: readHashExpiries,
	check: func(ctx *Context, key string) error {
		_, err := getHash(ctx, key)
		return err
	},
	notify:  (*Context).notifyFields,
	expired: (*Context).notifyExpire,
}

func init() {
	hashFields.records.expire = "HPEXPIREAT"
	hashFields.records.persist = "HPERSIST"
	hashFields.records.remove = "HDEL"
	hashFields.events.removed = "hdel"
	hashFields.events.persisted = "hpersist"
	hsetexSyntax.pairs = true
}

var (
	hgetexSyntax = newExpirySyntax(fieldsBlock, "", "", "PERSIST")
	hsetexSyntax = newExpirySyntax(fieldsBlock, "FNX", "FXX", "KEEPTTL")
)

// RegisterHashTTLCommands registers the commands of expiring hash fields.
func RegisterHashTTLCommands(router *Router) {
	for name, handler := range map[string]func(*Context) error{
		"HEXPIRE":      expireNames(&hashFields, 1000, true),
		"HPEXPIRE":     expireNames(&hashFields, 1, true),
		"HEXPIREAT":    expireNames(&hashFields, 1000, false),
		"HPEXPIREAT":   expireNames(&hashFields, 1, false),
		"HTTL":         readNameExpiries(&hashFields, 1000, true),
		"HPTTL":        readNameExpiries(&hashFields, 1, true),
		"HEXPIRETIME":  readNameExpiries(&hashFields, 1000, false),
		"HPEXPIRETIME": readNameExpiries(&hashFields, 1, false),
		"HPERSIST":     persistNames(&hashFields),
		"HGETEX":       cmdHGETEX,
		"HSETEX":       cmdHSETEX,
	} {
		router.Register(&CommandDef{Name: name, Handler: handler})
	}
}

// hashExpiry is a hash locked for writing.
type hashExpiry struct {
	*store.HashValue
	ctx *Context
	key string
	now int64
}

func lockExpiringHash(ctx *Context, key string) (expiring, error) {
	h, err := lockHash(ctx, key)
	if h == nil || err != nil {
		return nil, err
	}
	return &hashExpiry{h, ctx, key, ctx.Store.HashFieldClock()}, nil
}

func (h *hashExpiry) prepare()           { h.UseFieldTTLs() }
func (h *hashExpiry) value() store.Value { return h.HashValue }
func (h *hashExpiry) remove(name string) { h.DeleteField(name) }

func (h *hashExpiry) expiry(name string) (int64, bool) {
	return h.FieldExpireAt(name), h.FieldLive(name, h.now)
}

func (h *hashExpiry) setExpiry(name string, at int64) {
	if at == 0 {
		h.PersistField(name)
		return
	}
	h.SetFieldExpireAt(name, at)
}

func (h *hashExpiry) unlock(scheduled bool) {
	if scheduled {
		h.ctx.Store.ScheduleHashFieldExpiry(h.key, h.HashValue)
	}
	h.Unlock()
}

func readHashExpiries(ctx *Context, key string, fn func(func(string) (int64, bool))) error {
	h, err := getHash(ctx, key)
	if h == nil || err != nil {
		return err
	}
	now := ctx.Store.HashFieldClock()
	h.RLock()
	defer h.RUnlock()
	fn(func(name string) (int64, bool) { return h.FieldExpireAt(name), h.FieldLive(name, now) })
	return nil
}

// cmdHGETEX is HGETEX key [EX s | PX ms | EXAT t | PXAT t | PERSIST] FIELDS
// numfields field ...: the values of the fields, whose expiry it sets or
// takes away. A field named again shows what the first naming did to it.
func cmdHGETEX(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	if err := hashFields.check(ctx, key); err != nil {
		return ctx.WriteError(err)
	}
	a, err := hgetexSyntax.read(ctx, ctx.Args[1:])
	if err != nil {
		return ctx.WriteError(err)
	}
	hash, err := lockHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	reply := make([]*resp.Value, len(a.block))
	for i := range reply {
		reply[i] = resp.NullBulkString()
	}
	if hash == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(reply)
	}
	h := &hashExpiry{hash, ctx, key, ctx.Store.HashFieldClock()}
	if a.timed || a.extra {
		h.prepare()
	}
	var ch expiryChange
	for i, b := range a.block {
		name := string(b)
		value, live := h.LiveField(name, h.now)
		if !live {
			continue
		}
		reply[i] = resp.BulkBytes(value)
		had := h.FieldExpireAt(name)
		switch {
		case a.timed:
			ch.giveExpiry(ctx, h, name, had, a.at)
		case a.extra && had != 0:
			ch.persist(h, name)
		}
	}
	ch.finish(ctx, &hashFields, key, h)
	return ctx.WriteArray(reply)
}

// cmdHSETEX is HSETEX key [FNX | FXX] [EX s | PX ms | EXAT t | PXAT t |
// KEEPTTL] FIELDS numfields field value ...: it stores the fields, all or
// none, and replies whether it did. Without a time or KEEPTTL the fields lose
// the expiry they had, and with a time already past they end up removed.
func cmdHSETEX(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	a, err := hsetexSyntax.read(ctx, ctx.Args[1:])
	if err != nil {
		return ctx.WriteError(err)
	}
	opts := store.HashSetExOptions{FNX: a.cond == condNX, FXX: a.cond == condXX, KeepTTL: a.extra, ExpireAt: a.at}
	fields := make([]string, 0, len(a.block)/2)
	for i := 0; i < len(a.block); i += 2 {
		fields = append(fields, string(a.block[i]))
	}

	if a.timed && a.at <= ctx.commandNow() && ctx.Store.HashFieldExpiryDeletes() {
		return removeInsteadOfSet(ctx, key, fields, a)
	}
	stored, err := ctx.Store.ApplyHashSetEx(key, a.block, opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !stored {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	ctx.notifyFields("hset", key, fields)
	options := []string(nil)
	switch {
	case a.timed:
		ctx.notifyExpire(key, fields, fields)
		options = []string{"PXAT", i64(a.at)}
	case a.extra:
		options = []string{"KEEPTTL"}
	}
	args := blockArgs(fieldsBlock, key, nil, options...)
	args[len(args)-1] = []byte(i64(int64(len(fields))))
	ctx.PropagateAs(ExecutedCommand{Name: "HSETEX", Args: append(args, a.block...), DB: ctx.DB})
	return ctx.WriteInteger(1)
}

// removeInsteadOfSet is HSETEX with a time already past: storing the fields
// and expiring them at once comes to removing them. A field too long for a
// small hash still turns it into a hash table.
func removeInsteadOfSet(ctx *Context, key string, fields []string, a expiryArgs) error {
	hash, err := lockHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	now := ctx.Store.HashFieldClock()
	for _, f := range fields {
		live := hash != nil && hash.FieldLive(f, now)
		if a.cond == condNX && live || a.cond == condXX && !live {
			if hash != nil {
				hash.Unlock()
			}
			ctx.PropagateAs()
			return ctx.WriteInteger(0)
		}
	}
	if hash != nil {
		hash.UseFieldTTLs()
		for i, f := range fields {
			hash.FitEncoding(f, a.block[2*i+1])
		}
		for _, f := range fields {
			hash.DeleteField(f)
		}
		hash.Unlock()
	}
	ctx.notifyFields("hset", key, fields)
	ctx.notifyFields("hdel", key, fields)
	if hash == nil {
		ctx.notify(store.NotifyGeneric, "del", key)
	} else {
		deleteIfEmpty(ctx, key, hash)
	}
	ctx.Store.TouchKey(key)
	ctx.PropagateAs(ExecutedCommand{Name: "HDEL", Args: cmdArgs(append([]string{key}, fields...)...), DB: ctx.DB})
	return ctx.WriteInteger(1)
}
