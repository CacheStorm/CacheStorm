package command

import (
	"bytes"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// stringValueOf returns the raw bytes of any value that Redis models as the
// string type.
//
// CacheStorm keeps bitmap bits in a *BitmapValue, which is a SECOND Go
// representation of the same Redis type: BitmapValue.Type() reports
// store.DataTypeString, so TYPE answers "string" and GET (which already
// bridged the two) returns the bytes. Every other string command used to
// type-assert *store.StringValue alone and answer WRONGTYPE, so the server
// would report a key's type and then refuse to serve that key — a
// self-contradiction, and a compatibility break: in Redis a bit is not a
// distinct type, so SETBIT/BITCOUNT/BITFIELD all operate on an ordinary
// string and STRLEN/APPEND/GETRANGE must all work on the result.
//
// Values that are genuinely not strings (lists, hashes, ...) still return
// false and keep their WRONGTYPE reply.
func stringValueOf(v store.Value) ([]byte, bool) {
	switch val := v.(type) {
	case *store.StringValue:
		return val.Data, true
	case store.FrozenString:
		return val.Bytes(), true
	case *HyperLogLogValue:
		data, err := val.RedisStringBytes()
		return data, err == nil
	case *BitmapValue:
		val.mu.RLock()
		defer val.mu.RUnlock()
		return append([]byte(nil), val.Data...), true
	}
	return nil, false
}

// growString returns cur with room for n bytes, to be appended to. It grows a string APPEND or SETRANGE extends by doubling it, up
// to a megabyte at a time, so a string built by repeated appends costs
// linear time; it appends in place only to a buffer such a command made, as
// the bytes past a published string's length are then nobody else's.
func growString(v store.Value, cur []byte, n int) []byte {
	if sv, ok := v.(*store.StringValue); ok && sv.Enc == store.StringEncRaw && cap(cur) >= n {
		return cur
	}
	room := n + min(n, 1<<20)
	if int64(room) > store.MaxValueSize {
		room = n
	}
	return append(make([]byte, 0, room), cur...)
}

func RegisterStringCommands(router *Router) {
	router.Register(&CommandDef{Name: "SET", Handler: cmdSET})
	router.Register(&CommandDef{Name: "GET", Handler: cmdGET})
	router.Register(&CommandDef{Name: "DEL", Handler: cmdDEL})
	router.Register(&CommandDef{Name: "EXISTS", Handler: cmdEXISTS})
	router.Register(&CommandDef{Name: "MSET", Handler: cmdMSET})
	router.Register(&CommandDef{Name: "MGET", Handler: cmdMGET})
	router.Register(&CommandDef{Name: "INCR", Handler: cmdINCR})
	router.Register(&CommandDef{Name: "DECR", Handler: cmdDECR})
	router.Register(&CommandDef{Name: "INCRBY", Handler: cmdINCRBY})
	router.Register(&CommandDef{Name: "DECRBY", Handler: cmdDECRBY})
	router.Register(&CommandDef{Name: "INCRBYFLOAT", Handler: cmdINCRBYFLOAT})
	router.Register(&CommandDef{Name: "APPEND", Handler: cmdAPPEND})
	router.Register(&CommandDef{Name: "STRLEN", Handler: cmdSTRLEN})
	router.Register(&CommandDef{Name: "GETRANGE", Handler: cmdGETRANGE})
	router.Register(&CommandDef{Name: "SETRANGE", Handler: cmdSETRANGE})
	router.Register(&CommandDef{Name: "SETNX", Handler: cmdSETNX})
	router.Register(&CommandDef{Name: "SETEX", Handler: cmdSETEX})
	router.Register(&CommandDef{Name: "PSETEX", Handler: cmdPSETEX})
	router.Register(&CommandDef{Name: "MSETNX", Handler: cmdMSETNX})
	router.Register(&CommandDef{Name: "GETSET", Handler: cmdGETSET})
	router.Register(&CommandDef{Name: "GETDEL", Handler: cmdGETDEL})
	router.Register(&CommandDef{Name: "GETEX", Handler: cmdGETEX})
	router.Register(&CommandDef{Name: "LCS", Handler: cmdLCS})
	router.Register(&CommandDef{Name: "SUBSTR", Handler: cmdGETRANGE})
	router.Register(&CommandDef{Name: "DIGEST", Handler: cmdDIGEST})
	router.Register(&CommandDef{Name: "DELEX", Handler: cmdDELEX})
	router.Register(&CommandDef{Name: "MSETEX", Handler: cmdMSETEX})
	router.Register(&CommandDef{Name: "INCREX", Handler: cmdINCREX})
}

func cmdSET(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	value := ctx.Arg(1)

	opts, tags, err := splitSetTags(ctx.Args[2:])
	if err != nil {
		return ctx.WriteError(err)
	}
	flags, expireArg, match, err := parseStringArgs(opts, strModeSet)
	if err != nil {
		return ctx.WriteError(err)
	}
	var whenMs int64
	if expireArg != nil {
		if whenMs, err = stringOptionsExpireMs(flags, expireArg, "set", ctx.commandNow()); err != nil {
			return ctx.WriteError(err)
		}
	}
	ctx.setTags = tags
	key := ctx.keyView()
	if len(tags) > 0 {
		// The tag index keeps the key.
		key = ctx.ArgString(0)
	}
	return setGenericIf(ctx, key, value, flags, expireArg != nil, whenMs, match)
}

var (
	tagsOption = []byte("TAGS")
	// setValueOptions are SET's options followed by a value.
	setValueOptions = [][]byte{[]byte("EX"), []byte("PX"), []byte("EXAT"), []byte("PXAT"), []byte("IFEQ"), []byte("IFNE"), []byte("IFDEQ"), []byte("IFDNE")}
)

// splitSetTags takes SET's CacheStorm-only TAGS tag [tag ...] option, the
// last one, off its options, so a key gets its value, expiry and tags in one
// write. It steps over the options that take a value, so a value spelled
// TAGS is not taken for the option. tags is nil without the option.
func splitSetTags(args [][]byte) (rest [][]byte, tags []string, err error) {
	for j := 0; j < len(args); j++ {
		if !bytes.EqualFold(args[j], tagsOption) {
			for _, opt := range setValueOptions {
				if bytes.EqualFold(args[j], opt) {
					j++
					break
				}
			}
			continue
		}
		if j+1 >= len(args) {
			return nil, nil, ErrSyntaxError
		}
		tags = make([]string, len(args)-j-1)
		for i := range tags {
			tags[i] = string(args[j+1+i])
		}
		return args[:j], tags, nil
	}
	return args, nil, nil
}

// setGeneric is SET and the commands like it: with GET the old value (which must
// be a string) is the reply whether or not the write happens, and an NX/XX
// abort otherwise replies nil. An expire instant that already passed stores
// nothing, as in Redis 8.8: a key that was there is deleted ("del", DEL
// propagated) and the expiry is counted as if the key was set and expired.
func setGeneric(ctx *Context, key string, value []byte, flags int, hasExpire bool, whenMs int64) error {
	return setGenericIf(ctx, key, value, flags, hasExpire, whenMs, nil)
}

// setGenericIf is setGeneric with Redis 8.4's conditions: IFEQ and IFDEQ
// set only an existing string whose value or digest matches, IFNE and
// IFDNE a missing key or a string whose value or digest differs.
func setGenericIf(ctx *Context, key string, value []byte, flags int, hasExpire bool, whenMs int64, match []byte) error {
	var old []byte
	oldFound := false
	if flags&strOptGET != 0 {
		if entry, exists := ctx.Store.Get(key); exists {
			data, ok := stringValueOf(entry.Value())
			if !ok {
				return ctx.WriteError(store.ErrWrongType)
			}
			old = make([]byte, len(data))
			copy(old, data)
			oldFound = true
		}
	}
	reply := func() error {
		if flags&strOptGET == 0 {
			return ctx.WriteOK()
		}
		if oldFound {
			return ctx.WriteBulkBytes(old)
		}
		return ctx.WriteNullBulkString()
	}
	abort := func() error {
		ctx.PropagateAs()
		if flags&strOptGET != 0 {
			return reply()
		}
		return ctx.WriteNull()
	}

	if flags&strOptIf != 0 {
		entry, found := ctx.Store.Get(key)
		if !found {
			if flags&(strOptIFEQ|strOptIFDEQ) != 0 {
				return abort()
			}
		} else {
			cur, ok := stringValueOf(entry.Value())
			if !ok {
				return ctx.WriteError(store.ErrWrongType)
			}
			holds, err := stringConditionHolds(flags, cur, match)
			if err != nil {
				return ctx.WriteError(err)
			}
			if !holds {
				return abort()
			}
		}
	}

	if hasExpire && whenMs <= ctx.nowMS() && !ctx.Replaying {
		found := ctx.Store.Exists(key)
		if (flags&strOptNX != 0 && found) || (flags&strOptXX != 0 && !found) {
			return abort()
		}
		if found && ctx.Store.Delete(key) {
			ctx.notify(store.NotifyGeneric, "del", key)
			ctx.propagateDelete(key)
		} else {
			ctx.PropagateAs()
		}
		store.GlobalMetrics.RecordExpiration()
		return reply()
	}

	opts := store.SetOptions{
		NX:      flags&strOptNX != 0,
		XX:      flags&strOptXX != 0,
		KeepTTL: flags&strOptKEEPTTL != 0,
		Tags:    ctx.setTags,
	}
	if hasExpire {
		opts.ExpireAtMS = whenMs
	}
	if err := ctx.replaceWith(key, store.DataTypeString, opts, func(opts store.SetOptions) error { return ctx.Store.SetText(key, value, opts) }); err != nil {
		if errors.Is(err, store.ErrKeyExists) || errors.Is(err, store.ErrKeyNotFound) {
			return abort()
		}
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "set", key)
	if hasExpire {
		ctx.notify(store.NotifyGeneric, "expire", key)
	}
	if flags&strOptKEEPTTL != 0 {
		var exists bool
		whenMs, exists = ctx.Store.ExpiryDeadline(key)
		if !exists {
			ctx.propagateDelete(key)
			return reply()
		}
	}
	ctx.propagateSetX(key, value, whenMs)
	if len(ctx.setTags) > 0 {
		// The replicas and the AOF get the tags with the value.
		args := [][]byte{[]byte(key), value}
		if whenMs != 0 {
			args = append(args, []byte("PXAT"), strconv.AppendInt(nil, whenMs, 10))
		}
		args = append(args, []byte("TAGS"))
		for _, tag := range ctx.setTags {
			args = append(args, []byte(tag))
		}
		ctx.PropagateAs(ExecutedCommand{Name: "SET", Args: args, DB: ctx.DB})
	}
	return reply()
}

func cmdGET(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	entry, exists := ctx.Store.GetBytes(ctx.Arg(0))
	if !exists {
		return ctx.WriteNullBulkString()
	}

	data, ok := stringValueOf(entry.Value())
	if !ok {
		return ctx.WriteError(store.ErrWrongType)
	}

	return ctx.WriteBulkBytes(data)
}

func cmdDEL(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	deleted := int64(0)
	for i := 0; i < ctx.ArgCount(); i++ {
		if key := ctx.ArgString(i); ctx.Store.Delete(key) {
			deleted++
			ctx.notify(store.NotifyGeneric, "del", key)
		}
	}
	if deleted == 0 {
		// Deleting nothing is not recorded; an expired key it met was, as
		// the DEL of its expiry.
		ctx.PropagateAs()
	}
	return ctx.WriteInteger(deleted)
}

func cmdEXISTS(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	count := int64(0)
	for i := 0; i < ctx.ArgCount(); i++ {
		if ctx.Store.Exists(ctx.ArgString(i)) {
			count++
		}
	}

	return ctx.WriteInteger(count)
}

// stringPairs are the keys and values MSET and MSETNX are given, as views of the
// arguments. They are good until release, while the command runs.
type stringPairs struct{ list []store.StringPair }

// maxPooledPairs is the longest list kept for the next command.
const maxPooledPairs = 1024

var stringPairLists = sync.Pool{New: func() any { return new(stringPairs) }}

func (p *stringPairs) release() {
	if cap(p.list) <= maxPooledPairs {
		clear(p.list)
		p.list = p.list[:0]
		stringPairLists.Put(p)
	}
}

func (ctx *Context) stringPairs() (*stringPairs, error) {
	p := stringPairLists.Get().(*stringPairs)
	for i := 0; i+1 < ctx.ArgCount(); i += 2 {
		if len(ctx.Arg(i)) > store.MaxKeySize {
			p.release()
			return nil, store.ErrInvalidKey
		}
		p.list = append(p.list, store.StringPair{Key: viewString(ctx.Arg(i)), Data: ctx.Arg(i + 1)})
	}
	return p, nil
}

func cmdMSET(ctx *Context) error {
	if ctx.ArgCount() < 2 || ctx.ArgCount()%2 != 0 {
		return ctx.WriteError(arityError("mset"))
	}

	ctx.writeEffectsHandled = true
	pairs, err := ctx.stringPairs()
	if err != nil {
		return ctx.WriteError(err)
	}
	defer pairs.release()
	if _, err := ctx.Store.SetStringBatch(pairs.list, false); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

func cmdMGET(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	w := ctx.Writer
	w.WriteArrayHeader(ctx.ArgCount())
	items := w.Items()
	for i := 0; i < ctx.ArgCount(); i++ {
		entry, exists := ctx.Store.GetBytes(ctx.Arg(i))
		if !exists {
			items.Null()
			continue
		}
		data, ok := stringValueOf(entry.Value())
		if !ok {
			items.Null()
			continue
		}
		items.Bulk(data)
	}
	return items.Flush()
}

func cmdINCR(ctx *Context) error {
	return incrBy(ctx, 1)
}

func cmdDECR(ctx *Context) error {
	return incrBy(ctx, -1)
}

func cmdINCRBY(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	incr, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	return incrBy(ctx, incr)
}

func cmdDECRBY(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	decr, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	if decr == math.MinInt64 {
		return ctx.WriteError(errDecrementOverflow)
	}
	return incrBy(ctx, -decr)
}

var errDecrementOverflow = errors.New("ERR decrement would overflow")

func incrBy(ctx *Context, incr int64) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.keyView()
	newVal := incr
	if ctx.Store.RewriteText(key, func(old, buf []byte) ([]byte, bool) {
		cur, ok := parseRedisInt(old)
		if !ok || (incr > 0 && cur > math.MaxInt64-incr) || (incr < 0 && cur < math.MinInt64-incr) {
			return nil, false
		}
		newVal = cur + incr
		return strconv.AppendInt(buf, newVal, 10), true
	}) {
		ctx.notify(store.NotifyString, "incrby", key)
		return ctx.WriteInteger(newVal)
	}
	err := ctx.Store.ApplyValuePlan(key, func(current store.Value) (store.ValuePlan, error) {
		if current != nil {
			data, ok := stringValueOf(current)
			if !ok {
				return store.ValuePlan{}, store.ErrWrongType
			}
			cur, ok := parseRedisInt(data)
			if !ok {
				return store.ValuePlan{}, ErrNotInteger
			}
			if (incr > 0 && cur > math.MaxInt64-incr) || (incr < 0 && cur < math.MinInt64-incr) {
				return store.ValuePlan{}, ErrOverflow
			}
			newVal = cur + incr
		}
		return store.PlanInteger(newVal), nil
	})
	if err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "incrby", key)
	return ctx.WriteInteger(newVal)
}

func cmdAPPEND(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	suffix := ctx.Arg(1)

	entry, exists := ctx.Store.Peek(key)
	var newData []byte
	enc := store.StringEncAuto
	if !exists {
		newData = suffix
	} else {
		enc = store.StringEncRaw
		cur, ok := stringValueOf(entry.Value())
		if !ok {
			return ctx.WriteError(store.ErrWrongType)
		}
		if int64(len(cur))+int64(len(suffix)) > store.MaxValueSize {
			return ctx.WriteError(errStringTooLong)
		}
		newData = append(growString(entry.Value(), cur, len(cur)+len(suffix)), suffix...)
	}

	if err := ctx.Store.Set(key, &store.StringValue{Data: newData, Enc: enc}, store.SetOptions{KeepTTL: true, KeepTags: true}); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "append", key)
	return ctx.WriteInteger(int64(len(newData)))
}

func cmdSTRLEN(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return ctx.WriteInteger(0)
	}

	data, ok := stringValueOf(entry.Value())
	if !ok {
		return ctx.WriteError(store.ErrWrongType)
	}

	return ctx.WriteInteger(int64(len(data)))
}

func cmdGETRANGE(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	start64, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	end64, ok := parseRedisInt(ctx.Arg(2))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	if start64 < 0 && end64 < 0 && start64 > end64 {
		start64, end64 = 1, 0
	}
	start64 = max(min(start64, math.MaxInt32), math.MinInt32)
	end64 = max(min(end64, math.MaxInt32), math.MinInt32)
	start, end := int(start64), int(end64)

	entry, exists := ctx.Store.Get(key)
	if !exists {
		return ctx.WriteBulkString("")
	}

	data, ok := stringValueOf(entry.Value())
	if !ok {
		return ctx.WriteError(store.ErrWrongType)
	}

	length := len(data)
	if length == 0 {
		return ctx.WriteBulkString("")
	}

	if start < 0 {
		start = length + start
	}
	if end < 0 {
		end = length + end
		if end < 0 {
			end = 0
		}
	}
	if start < 0 {
		start = 0
	}
	if end >= length {
		end = length - 1
	}
	if start > end {
		return ctx.WriteBulkString("")
	}

	return ctx.WriteBulkBytes(data[start : end+1])
}

var errStringTooLong = errors.New("ERR string exceeds maximum allowed size (proto-max-bulk-len)")

func cmdSETRANGE(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	offset, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	if offset < 0 {
		return ctx.WriteError(errors.New("ERR offset is out of range"))
	}
	value := ctx.Arg(2)

	entry, exists := ctx.Store.Peek(key)
	var cur []byte
	var curValue store.Value
	if exists {
		data, ok := stringValueOf(entry.Value())
		if !ok {
			return ctx.WriteError(store.ErrWrongType)
		}
		cur, curValue = data, entry.Value()
	}
	// Writing nothing changes nothing: Redis replies with the current length
	// and does not create a missing key.
	if len(value) == 0 {
		ctx.PropagateAs()
		return ctx.WriteInteger(int64(len(cur)))
	}
	if offset > store.MaxValueSize-int64(len(value)) {
		return ctx.WriteError(errStringTooLong)
	}

	newLen := max(int(offset)+len(value), len(cur))
	var data []byte
	if int(offset) >= len(cur) {
		data = growString(curValue, cur, newLen)
		data = append(data, make([]byte, int(offset)-len(cur))...)
		data = append(data, value...)
	} else {
		data = make([]byte, newLen)
		copy(data, cur)
		copy(data[offset:], value)
	}
	if err := ctx.Store.Set(key, &store.StringValue{Data: data, Enc: store.StringEncRaw}, store.SetOptions{KeepTTL: true, KeepTags: true}); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "setrange", key)
	return ctx.WriteInteger(int64(len(data)))
}

func cmdSETNX(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	value := ctx.Arg(1)

	err := ctx.Store.Set(key, &store.StringValue{Data: value}, store.SetOptions{NX: true})
	if err != nil {
		if errors.Is(err, store.ErrKeyExists) {
			ctx.PropagateAs()
			return ctx.WriteInteger(0)
		}
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "set", key)
	ctx.propagateSetX(key, value, 0)
	return ctx.WriteInteger(1)
}

func cmdSETEX(ctx *Context) error {
	return setExpireGeneric(ctx, true, "setex")
}

func cmdPSETEX(ctx *Context) error {
	return setExpireGeneric(ctx, false, "psetex")
}

func setExpireGeneric(ctx *Context, seconds bool, cmd string) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	whenMs, err := stringExpireMs(ctx.Arg(1), seconds, true, cmd, ctx.commandNow())
	if err != nil {
		return ctx.WriteError(err)
	}
	return setGeneric(ctx, ctx.ArgString(0), ctx.Arg(2), 0, true, whenMs)
}

func cmdMSETNX(ctx *Context) error {
	if ctx.ArgCount() < 2 || ctx.ArgCount()%2 != 0 {
		return ctx.WriteError(arityError("msetnx"))
	}

	ctx.writeEffectsHandled = true
	pairs, err := ctx.stringPairs()
	if err != nil {
		return ctx.WriteError(err)
	}
	defer pairs.release()
	written, err := ctx.Store.SetStringBatch(pairs.list, true)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !written {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	ctx.PropagateAs(ExecutedCommand{Name: "MSET", Args: ctx.Args, DB: ctx.DB})
	return ctx.WriteInteger(1)
}

func cmdGETSET(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	newValue := ctx.Arg(1)

	entry, exists := ctx.Store.Get(key)

	var data []byte
	if exists {
		var ok bool
		data, ok = stringValueOf(entry.Value())
		if !ok {
			return ctx.WriteError(store.ErrWrongType)
		}
	}

	if err := ctx.replaceKey(key, &store.StringValue{Data: newValue}, store.SetOptions{}); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "set", key)
	if !exists {
		return ctx.WriteNullBulkString()
	}

	return ctx.WriteBulkBytes(data)
}

func cmdGETDEL(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	entry, exists := ctx.Store.Get(key)
	if !exists {
		ctx.PropagateAs()
		return ctx.WriteNullBulkString()
	}

	data, ok := stringValueOf(entry.Value())
	if !ok {
		return ctx.WriteError(store.ErrWrongType)
	}

	result := make([]byte, len(data))
	copy(result, data)

	if ctx.Store.Delete(key) {
		ctx.notify(store.NotifyGeneric, "del", key)
	}

	return ctx.WriteBulkBytes(result)
}

func cmdGETEX(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	flags, expireArg, err := parseStringOptions(ctx.Args[1:], false)
	if err != nil {
		return ctx.WriteError(err)
	}

	entry, exists := ctx.Store.Get(key)
	if !exists {
		ctx.PropagateAs()
		return ctx.WriteNullBulkString()
	}
	data, ok := stringValueOf(entry.Value())
	if !ok {
		return ctx.WriteError(store.ErrWrongType)
	}
	var whenMs int64
	if expireArg != nil {
		if whenMs, err = stringOptionsExpireMs(flags, expireArg, "getex", ctx.commandNow()); err != nil {
			return ctx.WriteError(err)
		}
	}

	result := make([]byte, len(data))
	copy(result, data)

	switch {
	case expireArg != nil && whenMs <= ctx.nowMS() && !ctx.Replaying:
		ctx.Store.Delete(key)
		ctx.propagateDelete(key)
		ctx.notify(store.NotifyGeneric, "del", key)
	case expireArg != nil:
		if ctx.Store.SetExpiresAt(key, whenMs) {
			ctx.propagateExpiry(key, whenMs)
			ctx.notify(store.NotifyGeneric, "expire", key)
		} else {
			ctx.PropagateAs()
		}
	case flags&strOptPERSIST != 0:
		if ctx.Store.Persist(key) {
			ctx.PropagateAs(ExecutedCommand{Name: "PERSIST", Args: [][]byte{[]byte(key)}, DB: ctx.DB})
			ctx.notify(store.NotifyGeneric, "persist", key)
		} else {
			ctx.PropagateAs()
		}
	default:
		ctx.PropagateAs()
	}

	return ctx.WriteBulkBytes(result)
}

func cmdINCRBYFLOAT(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	entry, exists := ctx.Store.Peek(key)
	current := new(big.Float).SetPrec(longDoublePrec)
	if exists {
		data, ok := stringValueOf(entry.Value())
		if !ok {
			return ctx.WriteError(store.ErrWrongType)
		}
		if current, ok = parseIncrByFloatArg(data); !ok {
			return ctx.WriteError(ErrNotFloat)
		}
	}
	incr, ok := parseIncrByFloatArg(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotFloat)
	}

	formatted, ok := addLongDouble(current, incr)
	if !ok {
		return ctx.WriteError(ErrFloatOverflow)
	}
	opts := store.SetOptions{KeepTTL: true, KeepTags: true}
	if err := ctx.Store.Set(key, &store.StringValue{Data: []byte(formatted), Enc: store.StringEncNoInt}, opts); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyString, "incrbyfloat", key)
	return ctx.WriteBulkString(formatted)
}

// Redis computes INCRBYFLOAT in C long double, which on x86-64 is the x87
// 80-bit format: a 64-bit mantissa and a binary exponent of at most 16383.
// big.Float at 64 bits with round-to-nearest-even (longDoublePrec and the
// exponent bounds in hash_commands.go) reproduces its parsing and addition
// exactly, so results such as 0.1+0.2 come out as Redis prints them.

// parseIncrByFloatArg reads a number for INCRBYFLOAT: no leading space, no trailing garbage, NaN rejected, and
// out-of-range values rejected.
func parseIncrByFloatArg(b []byte) (*big.Float, bool) {
	if len(b) == 0 || len(b) >= 5*1024 {
		return nil, false
	}
	switch b[0] {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return nil, false
	}
	s := string(b)
	body := strings.ToLower(strings.TrimLeft(s, "+-"))
	if len(s)-len(body) > 1 {
		return nil, false
	}
	if body == "inf" || body == "infinity" {
		return new(big.Float).SetInf(s[0] == '-'), true
	}
	if strings.ContainsRune(body, '_') || strings.HasPrefix(body, "0b") || strings.HasPrefix(body, "0o") || strings.HasPrefix(body, "nan") {
		return nil, false
	}
	f, _, err := big.ParseFloat(cFloat(s), 0, longDoublePrec, big.ToNearestEven)
	if err != nil || f.IsInf() {
		return nil, false
	}
	if f.Sign() != 0 {
		if exp := f.MantExp(nil); exp > longDoubleMaxExp || exp < longDoubleMinExp {
			return nil, false
		}
	}
	return f, true
}

// addLongDouble adds two long doubles and formats the sum with
// 17 decimals, with trailing zeros (and a bare
// trailing dot) removed, and "-0" printed as "0". It reports false when the
// sum is NaN or infinite.
func addLongDouble(x, y *big.Float) (string, bool) {
	if x.IsInf() || y.IsInf() {
		return "", false
	}
	sum := new(big.Float).SetPrec(longDoublePrec).SetMode(big.ToNearestEven).Add(x, y)
	if sum.Sign() != 0 && sum.MantExp(nil) > longDoubleMaxExp {
		return "", false
	}
	out := sum.Text('f', 17)
	if strings.IndexByte(out, '.') >= 0 {
		out = strings.TrimRight(out, "0")
		out = strings.TrimSuffix(out, ".")
	}
	if out == "-0" {
		out = "0"
	}
	return out, true
}

var (
	errLCSWrongType = errors.New("ERR The specified keys must contain string values")
	errLCSLenAndIdx = errors.New("ERR If you want both the length and indexes, please just use IDX.") //nolint:staticcheck // Redis reply text
)

func cmdLCS(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key1 := ctx.ArgString(0)
	key2 := ctx.ArgString(1)

	var s1, s2 string
	for i, k := range []string{key1, key2} {
		entry, ok := ctx.Store.Get(k)
		if !ok {
			continue
		}
		data, isStr := stringValueOf(entry.Value())
		if !isStr {
			return ctx.WriteError(errLCSWrongType)
		}
		if i == 0 {
			s1 = string(data)
		} else {
			s2 = string(data)
		}
	}

	idx := false
	lenOnly := false
	minMatchLen := 1
	withMatchLen := false

	for i := 2; i < ctx.ArgCount(); i++ {
		arg := strings.ToUpper(ctx.ArgString(i))
		switch {
		case arg == "IDX":
			idx = true
		case arg == "LEN":
			lenOnly = true
		case arg == "WITHMATCHLEN":
			withMatchLen = true
		case arg == "MINMATCHLEN" && i+1 < ctx.ArgCount():
			i++
			n, err := redisAtoi64(ctx.ArgString(i))
			if err != nil {
				return ctx.WriteError(ErrNotInteger)
			}
			minMatchLen = int(max(n, 1))
		default:
			return ctx.WriteError(ErrSyntaxError)
		}
	}
	if idx && lenOnly {
		return ctx.WriteError(errLCSLenAndIdx)
	}

	if len(s1) == 0 || len(s2) == 0 {
		if lenOnly {
			return ctx.WriteInteger(0)
		}
		if idx {
			// The requested reply shape applies to empty results too.
			return ctx.WriteValue(resp.PairsValue([]*resp.Value{
				resp.BulkString("matches"),
				resp.ArrayValue([]*resp.Value{}),
				resp.BulkString("len"),
				resp.IntegerValue(0),
			}))
		}
		return ctx.WriteBulkString("")
	}

	m := len(s1)
	n := len(s2)

	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if s1[i-1] == s2[j-1] {
				dp[i][j] = dp[i-1][j-1] + 1
			} else if dp[i-1][j] > dp[i][j-1] {
				dp[i][j] = dp[i-1][j]
			} else {
				dp[i][j] = dp[i][j-1]
			}
		}
	}

	lcsLen := dp[m][n]

	if lenOnly {
		return ctx.WriteInteger(int64(lcsLen))
	}

	if !idx {
		result := make([]byte, 0, lcsLen)
		i, j := m, n
		for i > 0 && j > 0 {
			if s1[i-1] == s2[j-1] {
				result = append([]byte{s1[i-1]}, result...)
				i--
				j--
			} else if dp[i-1][j] > dp[i][j-1] {
				i--
			} else {
				j--
			}
		}
		return ctx.WriteBulkString(string(result))
	}

	type Match struct {
		A1, A2 int
		B1, B2 int
		Len    int
	}
	matches := make([]Match, 0)

	i, j := m, n
	for i > 0 && j > 0 {
		if s1[i-1] == s2[j-1] {
			endI, endJ := i, j
			for i > 0 && j > 0 && s1[i-1] == s2[j-1] {
				i--
				j--
			}
			matchLen := endI - i
			if matchLen >= minMatchLen {
				matches = append(matches, Match{A1: i, A2: endI - 1, B1: j, B2: endJ - 1, Len: matchLen})
			}
		} else if dp[i-1][j] > dp[i][j-1] {
			i--
		} else {
			j--
		}
	}

	result := make([]*resp.Value, 0, len(matches)*2+2)
	result = append(result, resp.BulkString("matches"))
	matchArray := make([]*resp.Value, 0, len(matches))
	for _, match := range matches {
		matchEntry := []*resp.Value{
			resp.ArrayValue([]*resp.Value{
				resp.IntegerValue(int64(match.A1)),
				resp.IntegerValue(int64(match.A2)),
			}),
			resp.ArrayValue([]*resp.Value{
				resp.IntegerValue(int64(match.B1)),
				resp.IntegerValue(int64(match.B2)),
			}),
		}
		if withMatchLen {
			matchEntry = append(matchEntry, resp.IntegerValue(int64(match.Len)))
		}
		matchArray = append(matchArray, resp.ArrayValue(matchEntry))
	}
	result = append(result, resp.ArrayValue(matchArray), resp.BulkString("len"), resp.IntegerValue(int64(lcsLen)))

	return ctx.WriteValue(resp.PairsValue(result))
}
