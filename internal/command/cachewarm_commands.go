package command

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cachestorm/cachestorm/internal/persistence"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func RegisterCacheWarmingCommands(router *Router) {
	router.Register(&CommandDef{Name: "WARM.INVALIDATE", Handler: cmdWARMINVALIDATE})
	router.Register(&CommandDef{Name: "BATCH.GET", Handler: cmdBATCHGET})
	router.Register(&CommandDef{Name: "BATCH.SET", Handler: cmdBATCHSET})
	router.Register(&CommandDef{Name: "BATCH.DEL", Handler: cmdBATCHDEL})
	router.Register(&CommandDef{Name: "BATCH.MGET", Handler: cmdBATCHMGET})
	router.Register(&CommandDef{Name: "BATCH.MSET", Handler: cmdBATCHMSET})
	router.Register(&CommandDef{Name: "BATCH.MDEL", Handler: cmdBATCHMDEL})
	router.Register(&CommandDef{Name: "BATCH.EXEC", Handler: cmdBATCHEXEC})
	router.Register(&CommandDef{Name: "PIPELINE.EXEC", Handler: cmdPIPELINEEXEC})
	router.Register(&CommandDef{Name: "KEY.RENAME", Handler: cmdKEYRENAME})
	router.Register(&CommandDef{Name: "KEY.RENAMENX", Handler: cmdKEYRENAMENX})
	router.Register(&CommandDef{Name: "KEY.COPY", Handler: cmdKEYCOPY})
	router.Register(&CommandDef{Name: "KEY.MOVE", Handler: cmdKEYMOVE})
	router.Register(&CommandDef{Name: "KEY.FREQ", Handler: cmdKEYFREQ})
	router.Register(&CommandDef{Name: "KEY.IDLETIME", Handler: cmdKEYIDLETIME})
}

func cmdWARMINVALIDATE(ctx *Context) error {
	return cmdBATCHDEL(ctx)
}

func cmdBATCHGET(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	results := make([]*resp.Value, ctx.ArgCount())
	for i := 0; i < ctx.ArgCount(); i++ {
		key := ctx.ArgString(i)
		entry, ok := ctx.Store.Get(key)
		if !ok || entry == nil {
			results[i] = resp.NullValue()
		} else {
			results[i] = resp.BulkString(entry.Value().String())
		}
	}

	return ctx.WriteArray(results)
}

// BATCH.SET key value [key value ...] sets every pair or, when one is refused,
// none. It is recorded as the MSET it amounts to.
func cmdBATCHSET(ctx *Context) error {
	if ctx.ArgCount() < 2 || ctx.ArgCount()%2 != 0 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	return recordedAs(ctx, "MSET", func() error {
		pairs := make([]store.StringPair, 0, ctx.ArgCount()/2)
		for i := 0; i < ctx.ArgCount(); i += 2 {
			pairs = append(pairs, store.StringPair{Key: ctx.ArgString(i), Data: ctx.Arg(i + 1)})
		}
		if _, err := ctx.Store.SetStringBatch(pairs, false); err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteOK()
	})
}

func cmdBATCHDEL(ctx *Context) error {
	return recordedAs(ctx, "DEL", func() error { return cmdDEL(ctx) })
}

func cmdBATCHMGET(ctx *Context) error {
	return cmdBATCHGET(ctx)
}

func cmdBATCHMSET(ctx *Context) error {
	return cmdBATCHSET(ctx)
}

func cmdBATCHMDEL(ctx *Context) error {
	return cmdBATCHDEL(ctx)
}

// batchOp is one command of a BATCH.EXEC.
type batchOp struct {
	name  string
	key   string
	value []byte
}

// parseBatchOps reads BATCH.EXEC's commands. On an error it returns the ones
// before it.
func parseBatchOps(args [][]byte) ([]batchOp, error) {
	var ops []batchOp
	for i := 0; i < len(args); {
		op := batchOp{name: strings.ToUpper(string(args[i]))}
		i++
		switch op.name {
		case "GET", "DEL", "EXISTS":
			if i >= len(args) {
				return ops, fmt.Errorf("ERR missing key for %s", op.name)
			}
			op.key = string(args[i])
			i++
		case "SET":
			if i+1 >= len(args) {
				return ops, errors.New("ERR missing key/value for SET")
			}
			op.key, op.value = string(args[i]), args[i+1]
			i += 2
		default:
			return ops, fmt.Errorf("ERR unsupported batch command: %s", op.name)
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// batchOpKeys returns the keys a BATCH.EXEC names.
func batchOpKeys(args [][]byte) []string {
	ops, _ := parseBatchOps(args) //nolint:errcheck // the commands before the bad one are enough
	keys := make([]string, len(ops))
	for i, op := range ops {
		keys[i] = op.key
	}
	return keys
}

// BatchWrites reports whether a BATCH.EXEC has a SET or DEL among its
// commands. One that only reads may run on a read-only replica.
func BatchWrites(args [][]byte) bool {
	ops, _ := parseBatchOps(args) //nolint:errcheck // the commands before the bad one are enough
	for _, op := range ops {
		if op.name == "SET" || op.name == "DEL" {
			return true
		}
	}
	return false
}

// BATCH.EXEC runs GET, SET, DEL and EXISTS commands given one after another.
// Nothing runs when one of them is malformed or names a key that is too long.
// Its writes are recorded as SET and DEL commands, the ones made before a
// failure (out of memory) included.
func cmdBATCHEXEC(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}
	ops, err := parseBatchOps(ctx.Args)
	if err != nil {
		return ctx.WriteError(err)
	}
	for _, op := range ops {
		if op.name == "SET" && len(op.key) > store.MaxKeySize {
			return ctx.WriteError(store.ErrKeyTooLarge)
		}
	}

	var writes []ExecutedCommand
	defer func() { ctx.PropagateAs(writes...) }()
	results := make([]*resp.Value, 0, len(ops))
	for _, op := range ops {
		switch op.name {
		case "GET":
			if entry, ok := ctx.Store.Get(op.key); ok && entry != nil {
				results = append(results, resp.BulkString(entry.Value().String()))
			} else {
				results = append(results, resp.NullValue())
			}
		case "SET":
			if _, err := ctx.Store.SetStringBatch([]store.StringPair{{Key: op.key, Data: op.value}}, false); err != nil {
				return ctx.WriteError(err)
			}
			writes = append(writes, ExecutedCommand{Name: "SET", Args: [][]byte{[]byte(op.key), op.value}, DB: ctx.DB})
			results = append(results, resp.SimpleString("OK"))
		case "DEL":
			n := int64(0)
			if ctx.Store.Delete(op.key) {
				n = 1
				ctx.notify(store.NotifyGeneric, "del", op.key)
				writes = append(writes, ExecutedCommand{Name: "DEL", Args: [][]byte{[]byte(op.key)}, DB: ctx.DB})
			}
			results = append(results, resp.IntegerValue(n))
		case "EXISTS":
			n := int64(0)
			if ctx.Store.Exists(op.key) {
				n = 1
			}
			results = append(results, resp.IntegerValue(n))
		}
	}
	return ctx.WriteArray(results)
}

func cmdPIPELINEEXEC(ctx *Context) error {
	return cmdBATCHEXEC(ctx)
}

func cmdKEYRENAME(ctx *Context) error {
	return recordedAs(ctx, "RENAME", func() error { return cmdRENAME(ctx) })
}

func cmdKEYRENAMENX(ctx *Context) error {
	return recordedAs(ctx, "RENAMENX", func() error { return cmdRENAMENX(ctx) })
}

// KEY.COPY source destination [REPLACE] copies the value alone: the copy has
// neither the source's expiry nor its tags. It is recorded as a RESTORE of
// that value.
func cmdKEYCOPY(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	srcKey := ctx.ArgString(0)
	dstKey := ctx.ArgString(1)

	entry, ok := ctx.Store.Get(srcKey)
	if !ok {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	replace := false
	if ctx.ArgCount() >= 3 {
		replace = strings.ToUpper(ctx.ArgString(2)) == "REPLACE"
	}

	if ctx.Store.Exists(dstKey) && !replace {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	value := entry.Value().Clone()
	payload, err := persistence.EncodeDump(value)
	if err != nil {
		return ctx.WriteError(err)
	}
	if err := ctx.Store.Set(dstKey, value, store.SetOptions{}); err != nil {
		return ctx.WriteError(err)
	}
	ctx.notify(store.NotifyGeneric, "copy_to", dstKey)
	ctx.PropagateAs(ExecutedCommand{Name: "RESTORE", Args: [][]byte{[]byte(dstKey), []byte("0"), payload, []byte("REPLACE")}, DB: ctx.DB})

	return ctx.WriteInteger(1)
}

// KEY.MOVE key namespace renames key to namespace:key, replacing it, and is
// recorded as that RENAME.
func cmdKEYMOVE(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)
	namespace := ctx.ArgString(1)

	nsKey := namespace + ":" + key
	changed, err := ctx.Store.Transfer(key, ctx.Store, nsKey, store.TransferOptions{Replace: true})
	if err == store.ErrKeyNotFound {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	if !changed {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}
	notifyRename(ctx, key, nsKey)
	ctx.PropagateAs(ExecutedCommand{Name: "RENAME", Args: [][]byte{[]byte(key), []byte(nsKey)}, DB: ctx.DB})

	return ctx.WriteInteger(1)
}

func cmdKEYFREQ(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)

	entry, ok := ctx.Store.Get(key)
	if !ok {
		return ctx.WriteNull()
	}

	return ctx.WriteInteger(int64(entry.LFUCount()))
}

func cmdKEYIDLETIME(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	key := ctx.ArgString(0)

	entry, ok := ctx.Store.Get(key)
	if !ok {
		return ctx.WriteNull()
	}

	return ctx.WriteInteger(entry.IdleSeconds())
}
