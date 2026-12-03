package command

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// RegisterHashTTLCommands registers hash field expiration: the Redis 7.4
// HEXPIRE family, HTTL family and HPERSIST, and Redis 8's HGETEX and HSETEX.
func RegisterHashTTLCommands(router *Router) {
	router.Register(&CommandDef{Name: "HEXPIRE", Handler: cmdHEXPIRE})
	router.Register(&CommandDef{Name: "HPEXPIRE", Handler: cmdHPEXPIRE})
	router.Register(&CommandDef{Name: "HEXPIREAT", Handler: cmdHEXPIREAT})
	router.Register(&CommandDef{Name: "HPEXPIREAT", Handler: cmdHPEXPIREAT})
	router.Register(&CommandDef{Name: "HTTL", Handler: cmdHTTL})
	router.Register(&CommandDef{Name: "HPTTL", Handler: cmdHPTTL})
	router.Register(&CommandDef{Name: "HEXPIRETIME", Handler: cmdHEXPIRETIME})
	router.Register(&CommandDef{Name: "HPEXPIRETIME", Handler: cmdHPEXPIRETIME})
	router.Register(&CommandDef{Name: "HPERSIST", Handler: cmdHPERSIST})
	router.Register(&CommandDef{Name: "HGETEX", Handler: cmdHGETEX})
	router.Register(&CommandDef{Name: "HSETEX", Handler: cmdHSETEX})
}

var (
	errHFENumFieldsZero     = errors.New("ERR Parameter `numFields` should be greater than 0")
	errHFENumFieldsPositive = errors.New("ERR Number of fields must be a positive integer")
	errHFENumFieldsMismatch = errors.New("ERR The `numfields` parameter must match the number of arguments")
	errHFEFieldsMissing     = errors.New("ERR Mandatory argument FIELDS is missing or not at the right position")
	errHFEExpireNegative    = errors.New("ERR invalid expire time, must be >= 0")
	errHSETEXNumFields      = errors.New("ERR invalid number of fields")
	errHSETEXCondition      = errors.New("ERR Only one of FXX or FNX arguments can be specified")
	errHSETEXExpiry         = errors.New("ERR Only one of EX, PX, EXAT, PXAT or KEEPTTL arguments can be specified")
	errHGETEXExpiry         = errors.New("ERR Only one of EX, PX, EXAT, PXAT or PERSIST arguments can be specified")
	errHFEFieldsTwice       = errors.New("ERR FIELDS keyword specified multiple times")
	errHFEWrongArgs         = errors.New("ERR wrong number of arguments")
	errHFEMissingExpire     = errors.New("ERR missing expire time")
	errHFEMissingFields     = errors.New("ERR missing FIELDS argument")
)

func errHFEExpireTime(cmd string) error {
	return errors.New("ERR invalid expire time in '" + strings.ToLower(cmd) + "' command")
}

// hfeExpireAt converts a field expiry argument to unix milliseconds the way
// Redis 7.4 does: unitMS is 1000 for seconds, absolute is false for a time
// relative to now.
func hfeExpireAt(ctx *Context, now int64, arg string, unitMS int64, absolute bool) (int64, error) {
	t, err := strconv.ParseInt(arg, 10, 64)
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
	var base int64
	if !absolute {
		base = now
	}
	if t > store.MaxHashFieldExpireMS-base {
		return 0, errHFEExpireTime(ctx.Command)
	}
	return t + base, nil
}

// hfeFields parses "FIELDS numfields field ..." starting at args[at] for the
// HTTL family, HPERSIST and HGETEX.
func hfeFields(ctx *Context, at int) ([]string, error) {
	if at >= ctx.ArgCount() || !strings.EqualFold(ctx.ArgString(at), "FIELDS") {
		return nil, errHFEFieldsMissing
	}
	if at+1 >= ctx.ArgCount() {
		return nil, arityError(ctx.Command)
	}
	n, err := strconv.ParseInt(ctx.ArgString(at+1), 10, 64)
	if err != nil || n < 1 {
		return nil, errHFENumFieldsPositive
	}
	if n != int64(ctx.ArgCount()-at-2) {
		return nil, errHFENumFieldsMismatch
	}
	fields := make([]string, n)
	for i := range fields {
		fields[i] = ctx.ArgString(at + 2 + i)
	}
	return fields, nil
}

// hfeExArgs is what parseHashFieldExpireArgs reads from HGETEX or HSETEX.
type hfeExArgs struct {
	expiry   string // EX, PX, EXAT or PXAT; "" without one
	expireAt int64
	persist  bool
	keepTTL  bool
	fnx, fxx bool
	first    int // index of the first field
	count    int
}

// parseHashFieldExpireArgs is Redis 8.6's parseHashFieldExpireArgs for
// HGETEX (setex false) and HSETEX: the options and the FIELDS block may come
// in any order, the block taking exactly numfields fields (field-value pairs
// for HSETEX).
func parseHashFieldExpireArgs(ctx *Context, setex bool, now int64) (hfeExArgs, error) {
	a := hfeExArgs{first: -1}
	n := ctx.ArgCount()
	errExpiry := errHSETEXExpiry
	if !setex {
		errExpiry = errHGETEXExpiry
	}
	for i := 1; i < n; i++ {
		arg := ctx.ArgString(i)
		switch opt := strings.ToUpper(arg); {
		case opt == "FIELDS":
			if a.first != -1 {
				return a, errHFEFieldsTwice
			}
			if i+1 >= n {
				return a, arityError(ctx.Command)
			}
			v, err := redisAtoi64(ctx.ArgString(i + 1))
			if err != nil || v < 1 || v > math.MaxInt32 {
				return a, errHSETEXNumFields
			}
			per := int64(1)
			if setex {
				per = 2
			}
			a.first, a.count = i+2, int(v)
			if int64(a.first)+v*per > int64(n) {
				return a, errHFEWrongArgs
			}
			i = a.first + a.count*int(per) - 1
		case opt == "EX" || opt == "PX" || opt == "EXAT" || opt == "PXAT":
			if a.expiry != "" || a.keepTTL || a.persist {
				return a, errExpiry
			}
			if i >= n-1 {
				return a, errHFEMissingExpire
			}
			unitMS := int64(1)
			if opt == "EX" || opt == "EXAT" {
				unitMS = 1000
			}
			at, err := hfeExpireAt(ctx, now, ctx.ArgString(i+1), unitMS, opt == "EXAT" || opt == "PXAT")
			if err != nil {
				return a, err
			}
			a.expiry, a.expireAt = opt, at
			i++
		case !setex && opt == "PERSIST":
			if a.expiry != "" || a.persist {
				return a, errExpiry
			}
			a.persist = true
		case setex && opt == "KEEPTTL":
			if a.expiry != "" || a.keepTTL {
				return a, errExpiry
			}
			a.keepTTL = true
		case setex && (opt == "FNX" || opt == "FXX"):
			if a.fnx || a.fxx {
				return a, errHSETEXCondition
			}
			a.fnx, a.fxx = opt == "FNX", opt == "FXX"
		default:
			return a, errors.New("ERR unknown argument: " + arg)
		}
	}
	if a.first == -1 {
		return a, errHFEMissingFields
	}
	return a, nil
}

func hfeIntegers(n int, v int64) []*resp.Value {
	out := make([]*resp.Value, n)
	for i := range out {
		out[i] = resp.IntegerValue(v)
	}
	return out
}

func hfeArgs(key string, rest ...string) [][]byte {
	out := make([][]byte, 0, len(rest)+1)
	out = append(out, []byte(key))
	for _, s := range rest {
		out = append(out, []byte(s))
	}
	return out
}

// hfePropagation is what a field expiry command records: an HDEL for every
// field it deleted, then HPEXPIREAT for the fields it gave an expiry and
// HPERSIST for those it persisted.
func hfePropagation(ctx *Context, key string, deleted []string, at int64, updated, persisted []string) {
	cmds := make([]ExecutedCommand, 0, len(deleted)+2)
	for _, f := range deleted {
		cmds = append(cmds, ExecutedCommand{Name: "HDEL", Args: hfeArgs(key, f), DB: ctx.DB})
	}
	if len(updated) > 0 {
		args := append([]string{strconv.FormatInt(at, 10), "FIELDS", strconv.Itoa(len(updated))}, updated...)
		cmds = append(cmds, ExecutedCommand{Name: "HPEXPIREAT", Args: hfeArgs(key, args...), DB: ctx.DB})
	}
	if len(persisted) > 0 {
		args := append([]string{"FIELDS", strconv.Itoa(len(persisted))}, persisted...)
		cmds = append(cmds, ExecutedCommand{Name: "HPERSIST", Args: hfeArgs(key, args...), DB: ctx.DB})
	}
	ctx.PropagateAs(cmds...)
	if len(cmds) > 0 {
		ctx.Store.TouchKey(key)
	}
}

func cmdHEXPIRE(ctx *Context) error    { return hexpireGeneric(ctx, 1000, false) }
func cmdHPEXPIRE(ctx *Context) error   { return hexpireGeneric(ctx, 1, false) }
func cmdHEXPIREAT(ctx *Context) error  { return hexpireGeneric(ctx, 1000, true) }
func cmdHPEXPIREAT(ctx *Context) error { return hexpireGeneric(ctx, 1, true) }

const (
	hfeCondNone = iota
	hfeCondNX
	hfeCondXX
	hfeCondGT
	hfeCondLT
)

func hexpireGeneric(ctx *Context, unitMS int64, absolute bool) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	hash, err := getHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	// One clock for the command: a relative time and the check whether it
	// is already past read the same instant, as Redis' command time does.
	now := ctx.nowMS()
	at, err := hfeExpireAt(ctx, now, ctx.ArgString(1), unitMS, absolute)
	if err != nil {
		return ctx.WriteError(err)
	}
	cond, fieldsAt := hfeCondNone, 2
	switch strings.ToUpper(ctx.ArgString(2)) {
	case "NX":
		cond = hfeCondNX
	case "XX":
		cond = hfeCondXX
	case "GT":
		cond = hfeCondGT
	case "LT":
		cond = hfeCondLT
	}
	if cond != hfeCondNone {
		fieldsAt = 3
	}
	if !strings.EqualFold(ctx.ArgString(fieldsAt), "FIELDS") {
		return ctx.WriteError(errHFEFieldsMissing)
	}
	n, err := strconv.ParseInt(ctx.ArgString(fieldsAt+1), 10, 64)
	if err != nil || n < 1 {
		return ctx.WriteError(errHFENumFieldsZero)
	}
	if n != int64(ctx.ArgCount()-fieldsAt-2) {
		return ctx.WriteError(errHFENumFieldsMismatch)
	}
	fields := ctx.Args[fieldsAt+2:]
	if hash == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(hfeIntegers(len(fields), -2))
	}
	hash, err = lockHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if hash == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(hfeIntegers(len(fields), -2))
	}
	hash.UseFieldTTLs()
	deletes := ctx.Store.HashFieldExpiryDeletes()
	clock := ctx.Store.HashFieldClock()
	results := make([]*resp.Value, len(fields))
	var deleted, updated, gained []string
	for i, fb := range fields {
		f := string(fb)
		if !hash.FieldLive(f, clock) {
			results[i] = resp.IntegerValue(-2)
			continue
		}
		cur := hash.FieldExpireAt(f)
		skip := false
		switch cond {
		case hfeCondNX:
			skip = cur != 0
		case hfeCondXX:
			skip = cur == 0
		case hfeCondGT:
			skip = cur == 0 || at <= cur
		case hfeCondLT:
			skip = cur != 0 && at >= cur
		}
		if skip {
			results[i] = resp.IntegerValue(0)
			continue
		}
		if deletes && at <= now {
			hash.DeleteField(f)
			deleted = append(deleted, f)
			results[i] = resp.IntegerValue(2)
			continue
		}
		if cur == 0 {
			gained = append(gained, f)
		}
		hash.SetFieldExpireAt(f, at)
		updated = append(updated, f)
		results[i] = resp.IntegerValue(1)
	}
	empty := hash.Len() == 0
	hash.Unlock()
	if len(deleted) > 0 {
		ctx.notifyFields("hdel", key, deleted)
	} else if len(updated) > 0 {
		ctx.notifyExpire(key, updated, gained)
	}
	if empty {
		deleteIfEmpty(ctx, key, hash)
	} else if len(updated) > 0 {
		ctx.Store.ScheduleHashFieldExpiry(key, hash)
	}
	hfePropagation(ctx, key, deleted, at, updated, nil)
	return ctx.WriteArray(results)
}

func cmdHTTL(ctx *Context) error         { return httlGeneric(ctx, 1000, false) }
func cmdHPTTL(ctx *Context) error        { return httlGeneric(ctx, 1, false) }
func cmdHEXPIRETIME(ctx *Context) error  { return httlGeneric(ctx, 1000, true) }
func cmdHPEXPIRETIME(ctx *Context) error { return httlGeneric(ctx, 1, true) }

func httlGeneric(ctx *Context, unitMS int64, absolute bool) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	hash, err := getHash(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	fields, err := hfeFields(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	if hash == nil {
		return ctx.WriteArray(hfeIntegers(len(fields), -2))
	}
	now := ctx.nowMS()
	var base int64
	if !absolute {
		base = now
	}
	results := make([]*resp.Value, len(fields))
	hash.RLock()
	for i, f := range fields {
		if _, ok := hash.Get(f); !ok {
			results[i] = resp.IntegerValue(-2)
			continue
		}
		at := hash.FieldExpireAt(f)
		switch {
		case at == 0:
			results[i] = resp.IntegerValue(-1)
		case at < now:
			results[i] = resp.IntegerValue(-2)
		case unitMS == 1000:
			results[i] = resp.IntegerValue((at + 999 - base) / 1000)
		default:
			results[i] = resp.IntegerValue(at - base)
		}
	}
	hash.RUnlock()
	return ctx.WriteArray(results)
}

func cmdHPERSIST(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	hash, err := getHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	fields, err := hfeFields(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	if hash != nil {
		hash, err = lockHash(ctx, key)
		if err != nil {
			return ctx.WriteError(err)
		}
	}
	if hash == nil {
		ctx.PropagateAs()
		return ctx.WriteArray(hfeIntegers(len(fields), -2))
	}
	results := make([]*resp.Value, len(fields))
	var persisted []string
	for i, f := range fields {
		switch {
		case !hashHasField(ctx, hash, f):
			results[i] = resp.IntegerValue(-2)
		case hash.PersistField(f):
			persisted = append(persisted, f)
			results[i] = resp.IntegerValue(1)
		default:
			results[i] = resp.IntegerValue(-1)
		}
	}
	hash.Unlock()
	if len(persisted) > 0 {
		ctx.notifyFields("hpersist", key, persisted)
	}
	hfePropagation(ctx, key, nil, 0, nil, persisted)
	return ctx.WriteArray(results)
}

func hashHasField(ctx *Context, hash *store.HashValue, f string) bool {
	return hash.FieldLive(f, ctx.Store.HashFieldClock())
}

const (
	hgetexNone = iota
	hgetexExpire
	hgetexPersist
)

// cmdHGETEX is Redis 8's HGETEX key [EX s | PX ms | EXAT t | PXAT t |
// PERSIST] FIELDS numfields field ...: it returns the values of the fields
// and sets or removes their expiry.
func cmdHGETEX(ctx *Context) error {
	ctx.writeEffectsHandled = true
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	hash, err := getHash(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	now := ctx.nowMS()
	args, err := parseHashFieldExpireArgs(ctx, false, now)
	if err != nil {
		return ctx.WriteError(err)
	}
	mode, at := hgetexNone, args.expireAt
	switch {
	case args.expiry != "":
		mode = hgetexExpire
	case args.persist:
		mode = hgetexPersist
	}
	fields := make([]string, args.count)
	for i := range fields {
		fields[i] = ctx.ArgString(args.first + i)
	}
	if hash != nil {
		if mode == hgetexNone {
			hash.RLock()
		} else {
			hash, err = lockHash(ctx, key)
			if err != nil {
				return ctx.WriteError(err)
			}
		}
	}
	results := make([]*resp.Value, len(fields))
	if hash == nil {
		for i := range results {
			results[i] = resp.NullBulkString()
		}
		ctx.PropagateAs()
		return ctx.WriteArray(results)
	}
	deletes := ctx.Store.HashFieldExpiryDeletes()
	clock := ctx.Store.HashFieldClock()
	var deleted, updated, persisted, gained []string
	for i, f := range fields {
		val, ok := hash.Get(f)
		if !ok || !hash.FieldLive(f, clock) {
			results[i] = resp.NullBulkString()
			continue
		}
		results[i] = resp.BulkBytes(val)
		switch mode {
		case hgetexExpire:
			if deletes && at <= now {
				hash.DeleteField(f)
				deleted = append(deleted, f)
			} else {
				if hash.FieldExpireAt(f) == 0 {
					gained = append(gained, f)
				}
				hash.SetFieldExpireAt(f, at)
				updated = append(updated, f)
			}
		case hgetexPersist:
			if hash.PersistField(f) {
				persisted = append(persisted, f)
			}
		}
	}
	if mode == hgetexNone {
		hash.RUnlock()
		ctx.PropagateAs()
		return ctx.WriteArray(results)
	}
	empty := hash.Len() == 0
	hash.Unlock()
	switch {
	case len(deleted) > 0:
		ctx.notifyFields("hdel", key, deleted)
	case len(updated) > 0:
		ctx.notifyExpire(key, updated, gained)
	case len(persisted) > 0:
		ctx.notifyFields("hpersist", key, persisted)
	}
	if empty {
		deleteIfEmpty(ctx, key, hash)
	} else if len(updated) > 0 {
		ctx.Store.ScheduleHashFieldExpiry(key, hash)
	}
	hfePropagation(ctx, key, deleted, at, updated, persisted)
	return ctx.WriteArray(results)
}

// cmdHSETEX is Redis 8's HSETEX key [FNX | FXX] [EX s | PX ms | EXAT t |
// PXAT t | KEEPTTL] FIELDS numfields field value ...: it sets the fields,
// all or none (FNX: only when none exists, FXX: only when all exist), and
// gives them the expiry, keeps theirs (KEEPTTL) or removes it.
func cmdHSETEX(ctx *Context) error {
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	now := ctx.nowMS()
	parsed, err := parseHashFieldExpireArgs(ctx, true, now)
	if err != nil {
		return ctx.WriteError(err)
	}
	opts := store.HashSetExOptions{FNX: parsed.fnx, FXX: parsed.fxx, KeepTTL: parsed.keepTTL, ExpireAt: parsed.expireAt}
	expiryArg, first, count := parsed.expiry, parsed.first, parsed.count
	if _, err := getHash(ctx, key); err != nil {
		return ctx.WriteError(err)
	}
	pairs := ctx.Args[first : first+2*count]
	ctx.writeEffectsHandled = true
	var applied bool
	if expiryArg != "" && ctx.Store.HashFieldExpiryDeletes() && opts.ExpireAt <= now {
		applied, err = hsetexDelete(ctx, key, pairs, opts)
		if err != nil {
			return ctx.WriteError(err)
		}
		if applied {
			fields := make([]string, 0, count)
			for i := 0; i < len(pairs); i += 2 {
				fields = append(fields, string(pairs[i]))
			}
			hfePropagation(ctx, key, fields, 0, nil, nil)
			ctx.Store.TouchKey(key)
		} else {
			ctx.PropagateAs()
		}
		return ctx.WriteInteger(boolInt(applied))
	}
	applied, err = ctx.Store.ApplyHashSetEx(key, pairs, opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !applied {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	fields := ctx.pairFields(pairs)
	ctx.notifyFields("hset", key, fields)
	if expiryArg != "" {
		ctx.notifyFields("hexpire", key, fields)
	}
	args := []string{}
	if opts.KeepTTL {
		args = append(args, "KEEPTTL")
	} else if expiryArg != "" {
		args = append(args, "PXAT", strconv.FormatInt(opts.ExpireAt, 10))
	}
	args = append(args, "FIELDS", strconv.Itoa(count))
	for _, p := range pairs {
		args = append(args, string(p))
	}
	ctx.PropagateAs(ExecutedCommand{Name: "HSETEX", Args: hfeArgs(key, args...), DB: ctx.DB})
	return ctx.WriteInteger(1)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// hsetexDelete is HSETEX with an expiry already in the past: the condition
// is checked as for a set, and the fields end up deleted.
func hsetexDelete(ctx *Context, key string, pairs [][]byte, opts store.HashSetExOptions) (bool, error) {
	hash, err := lockHash(ctx, key)
	if err != nil {
		return false, err
	}
	if hash == nil {
		if opts.FXX {
			return false, nil
		}
		fields := ctx.pairFields(pairs)
		ctx.notifyFields("hset", key, fields)
		ctx.notifyFields("hdel", key, fields)
		ctx.notify(store.NotifyGeneric, "del", key)
		return true, nil
	}
	for i := 0; i < len(pairs); i += 2 {
		exists := hashHasField(ctx, hash, string(pairs[i]))
		if (opts.FNX && exists) || (opts.FXX && !exists) {
			hash.Unlock()
			return false, nil
		}
	}
	for i := 0; i < len(pairs); i += 2 {
		hash.DeleteField(string(pairs[i]))
	}
	empty := hash.Len() == 0
	hash.Unlock()
	fields := ctx.pairFields(pairs)
	ctx.notifyFields("hset", key, fields)
	ctx.notifyFields("hdel", key, fields)
	if empty {
		deleteIfEmpty(ctx, key, hash)
	}
	return true, nil
}
