package command

import (
	"errors"
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

func cmdEXPIRE(ctx *Context) error    { return expireKey(ctx, "expire", 1000, true) }
func cmdPEXPIRE(ctx *Context) error   { return expireKey(ctx, "pexpire", 1, true) }
func cmdEXPIREAT(ctx *Context) error  { return expireKey(ctx, "expireat", 1000, false) }
func cmdPEXPIREAT(ctx *Context) error { return expireKey(ctx, "pexpireat", 1, false) }

// expireKey sets the expiry of a key to a time in units of unitMS
// milliseconds, counted from the command's own time when relative. A time
// that is over deletes the key at once.
func expireKey(ctx *Context, command string, unitMS int64, relative bool) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	conds, err := readExpiryConds(ctx.Args[2:])
	if err != nil {
		return ctx.WriteError(err)
	}
	at, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	from := int64(0)
	if relative {
		from = ctx.commandNow()
	}
	if at < math.MinInt64/unitMS || at > math.MaxInt64/unitMS || at*unitMS > math.MaxInt64-from {
		return ctx.WriteError(errInvalidExpireIn(command))
	}
	at = at*unitMS + from

	key := ctx.ArgString(0)
	entry, changed := ctx.Store.Get(key)
	for _, cond := range conds {
		changed = changed && cond.allows(entry.ExpiresAt.Load(), at)
	}
	switch {
	case !changed:
	case at <= ctx.nowMS() && !ctx.Replaying:
		ctx.Store.Delete(key)
		ctx.propagateDelete(key)
		ctx.notify(store.NotifyGeneric, "del", key)
		return ctx.WriteInteger(1)
	case ctx.Store.SetExpiresAt(key, at):
		ctx.propagateExpiry(key, at)
		ctx.notify(store.NotifyGeneric, "expire", key)
		return ctx.WriteInteger(1)
	}
	ctx.PropagateAs()
	return ctx.WriteInteger(0)
}

var expiryCondNames = map[string]expiryCond{"NX": condNX, "XX": condXX, "GT": condGT, "LT": condLT}

// readExpiryConds reads the conditions behind the time, which all have to
// hold. The unknown ones are reported before those that exclude each other.
func readExpiryConds(args [][]byte) ([]expiryCond, error) {
	if len(args) == 0 {
		return nil, nil
	}
	conds := make([]expiryCond, len(args))
	var given [condLT + 1]bool
	for i, arg := range args {
		cond, ok := expiryCondNames[strings.ToUpper(string(arg))]
		if !ok {
			return nil, errors.New("ERR Unsupported option " + string(arg))
		}
		conds[i], given[cond] = cond, true
	}
	switch {
	case given[condNX] && (given[condXX] || given[condGT] || given[condLT]):
		return nil, errors.New("ERR NX and XX, GT or LT options at the same time are not compatible")
	case given[condGT] && given[condLT]:
		return nil, errors.New("ERR GT and LT options at the same time are not compatible")
	}
	return conds, nil
}
