package command

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Redis 8.12's BLESS: BLESS SET|CLEAR key NO-EVICT, BLESS GET key and BLESS
// SCAN cursor NO-EVICT [COUNT count]. A key blessed NO-EVICT is never
// evicted (see store/bless.go for how long the blessing lasts).

var (
	errBlessNoKey     = errors.New("ERR no such key")
	errBlessCountType = errors.New("ERR value is not an integer or out of range")
	errBlessCountLow  = errors.New("ERR value is out of range, value must between 1 and 9223372036854775807")
)

func registerBlessCommands(router *Router) {
	router.Register(&CommandDef{Name: "BLESS", Handler: cmdBLESS})
}

func cmdBLESS(ctx *Context) error {
	// The subcommand and its argument count are checked from the command
	// table before this runs.
	switch strings.ToUpper(ctx.ArgString(0)) {
	case "SET":
		return blessSet(ctx, true)
	case "CLEAR":
		return blessSet(ctx, false)
	case "GET":
		blessed, exists := ctx.Store.NoEvict(ctx.ArgString(1))
		if !exists {
			return ctx.WriteError(errBlessNoKey)
		}
		if !blessed {
			return ctx.WriteArray([]*resp.Value{})
		}
		return ctx.WriteArray([]*resp.Value{resp.BulkString("NO-EVICT")})
	case "SCAN":
		return blessScan(ctx)
	}
	return ctx.WriteError(errUnknownSubcommand(ctx.ArgString(0), "BLESS"))
}

func blessSet(ctx *Context, on bool) error {
	if !strings.EqualFold(ctx.ArgString(2), "NO-EVICT") {
		ctx.PropagateAs()
		return ctx.WriteError(ErrSyntaxError)
	}
	key := ctx.ArgString(1)
	// BLESS SET is DENYOOM, CLEAR is not, so a key can be unblessed to make
	// room.
	if on && ctx.Store.CheckWriteMemoryFor(key) != nil {
		ctx.PropagateAs()
		return ctx.WriteError(errOOM)
	}
	changed, exists := ctx.Store.SetNoEvict(key, on)
	if !exists {
		ctx.PropagateAs()
		return ctx.WriteError(errBlessNoKey)
	}
	if !changed {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	event := "unbless"
	if on {
		event = "bless"
	}
	ctx.notify(store.NotifyGeneric, event, key)
	return ctx.WriteInteger(1)
}

// blessScan pages through the database's blessed keys. The cursor is the
// position in their byte order (Redis walks its index's hash order), and a
// page holds up to COUNT keys.
func blessScan(ctx *Context) error {
	cursor, ok := parseScanCursor(ctx.ArgString(1))
	if !ok {
		return ctx.WriteError(errInvalidCursor)
	}
	if !strings.EqualFold(ctx.ArgString(2), "NO-EVICT") {
		return ctx.WriteError(ErrSyntaxError)
	}
	count := int64(1024)
	switch ctx.ArgCount() {
	case 3:
	case 5:
		if !strings.EqualFold(ctx.ArgString(3), "COUNT") {
			return ctx.WriteError(ErrSyntaxError)
		}
		n, err := strconv.ParseInt(ctx.ArgString(4), 10, 64)
		if err != nil {
			return ctx.WriteError(errBlessCountType)
		}
		if n < 1 {
			return ctx.WriteError(errBlessCountLow)
		}
		count = n
	default:
		return ctx.WriteError(ErrSyntaxError)
	}
	keys := ctx.Store.BlessedKeys()
	var page []string
	next := uint64(0)
	if cursor < uint64(len(keys)) {
		end := uint64(len(keys))
		if count < math.MaxInt64 && cursor+uint64(count) < end {
			end = cursor + uint64(count)
			next = end
		}
		page = keys[cursor:end]
	}
	out := make([]*resp.Value, len(page))
	for i, k := range page {
		out[i] = resp.BulkString(k)
	}
	return ctx.WriteArray([]*resp.Value{
		resp.BulkString(strconv.FormatUint(next, 10)),
		resp.ArrayValue(out),
	})
}
