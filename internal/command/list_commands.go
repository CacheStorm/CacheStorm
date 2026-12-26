package command

import (
	"bytes"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

var errListNoSuchKey = errors.New("ERR no such key")

func RegisterListCommands(router *Router) {
	router.Register(&CommandDef{Name: "LPUSH", Handler: cmdLPUSH})
	router.Register(&CommandDef{Name: "RPUSH", Handler: cmdRPUSH})
	router.Register(&CommandDef{Name: "LPUSHX", Handler: cmdLPUSHX})
	router.Register(&CommandDef{Name: "RPUSHX", Handler: cmdRPUSHX})
	router.Register(&CommandDef{Name: "LPOP", Handler: cmdLPOP})
	router.Register(&CommandDef{Name: "RPOP", Handler: cmdRPOP})
	router.Register(&CommandDef{Name: "LLEN", Handler: cmdLLEN})
	router.Register(&CommandDef{Name: "LRANGE", Handler: cmdLRANGE})
	router.Register(&CommandDef{Name: "LINDEX", Handler: cmdLINDEX})
	router.Register(&CommandDef{Name: "LSET", Handler: cmdLSET})
	router.Register(&CommandDef{Name: "LREM", Handler: cmdLREM})
	router.Register(&CommandDef{Name: "LTRIM", Handler: cmdLTRIM})
	router.Register(&CommandDef{Name: "RPOPLPUSH", Handler: cmdRPOPLPUSH})
	router.Register(&CommandDef{Name: "LINSERT", Handler: cmdLINSERT})
	router.Register(&CommandDef{Name: "LMOVE", Handler: cmdLMOVE})
	router.Register(&CommandDef{Name: "BLMOVE", Handler: cmdBLMOVE})
	router.Register(&CommandDef{Name: "LMOVEM", Handler: cmdLMOVEM})
	router.Register(&CommandDef{Name: "BLMOVEM", Handler: cmdBLMOVEM})
	router.Register(&CommandDef{Name: "BLPOP", Handler: cmdBLPOP})
	router.Register(&CommandDef{Name: "BRPOP", Handler: cmdBRPOP})
	router.Register(&CommandDef{Name: "BRPOPLPUSH", Handler: cmdBRPOPLPUSH})
	router.Register(&CommandDef{Name: "LPOS", Handler: cmdLPOS})
	router.Register(&CommandDef{Name: "LMPOP", Handler: cmdLMPOP})
	router.Register(&CommandDef{Name: "LMPUSH", Handler: cmdLMPUSH})
	router.Register(&CommandDef{Name: "BLMPOP", Handler: cmdBLMPOP})
}

func getList(ctx *Context, key string) (*store.ListValue, error) {
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return nil, nil
	}

	list, ok := entry.Value.(*store.ListValue)
	if !ok {
		return nil, store.ErrWrongType
	}

	return list, nil
}

// listPush implements LPUSH and RPUSH. A missing key is created already
// holding the elements, so a blocked client is never woken by an empty list.
func listPush(ctx *Context, left bool) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	argCount := ctx.ArgCount() - 1
	list, created, err := lockOrInstall(ctx, key, func() *store.ListValue {
		elements := make([][]byte, argCount)
		for i := 0; i < argCount; i++ {
			if left {
				// LPUSH inserts in reverse order: the last argument ends up at the head.
				elements[i] = ctx.Arg(argCount - i)
			} else {
				elements[i] = ctx.Arg(i + 1)
			}
		}
		list := &store.ListValue{}
		if left {
			list.PushFront(elements...)
		} else {
			list.PushBack(elements...)
		}
		return list
	})
	if err != nil {
		return ctx.WriteError(err)
	}
	event := "rpush"
	if left {
		event = "lpush"
	}
	if created {
		ctx.notify(store.NotifyList, event, key)
		return ctx.WriteInteger(int64(argCount))
	}

	if left {
		items := make([][]byte, argCount)
		for i := 0; i < argCount; i++ {
			items[i] = ctx.Arg(argCount - i)
		}
		list.PushFront(items...)
	} else {
		items := make([][]byte, argCount)
		for i := 0; i < argCount; i++ {
			items[i] = ctx.Arg(i + 1)
		}
		list.PushBack(items...)
	}
	length := int64(list.Len())
	list.Unlock()

	ctx.notify(store.NotifyList, event, key)
	ctx.Store.KeyNotifier().NotifyKey(key)
	return ctx.WriteInteger(length)
}

func cmdLPUSH(ctx *Context) error {
	return listPush(ctx, true)
}

func cmdRPUSH(ctx *Context) error {
	return listPush(ctx, false)
}

func cmdLPUSHX(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	argCount := ctx.ArgCount() - 1
	items := make([][]byte, argCount)
	for i := 0; i < argCount; i++ {
		items[i] = ctx.Arg(argCount - i)
	}
	list.PushFront(items...)
	length := int64(list.Len())
	list.Unlock()

	ctx.notify(store.NotifyList, "lpush", key)
	ctx.Store.KeyNotifier().NotifyKey(key)
	return ctx.WriteInteger(length)
}

func cmdRPUSHX(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	items := make([][]byte, 0, ctx.ArgCount()-1)
	for i := 1; i < ctx.ArgCount(); i++ {
		items = append(items, ctx.Arg(i))
	}
	list.PushBack(items...)
	length := int64(list.Len())
	list.Unlock()

	ctx.notify(store.NotifyList, "rpush", key)
	ctx.Store.KeyNotifier().NotifyKey(key)
	return ctx.WriteInteger(length)
}

// listPopGeneric implements LPOP and RPOP with the optional count.
func listPopGeneric(ctx *Context, left bool) error {
	n := ctx.ArgCount()
	if n < 1 || n > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	hasCount := n == 2
	count := 1
	if hasCount {
		var err error
		if count, err = parsePositiveCount(ctx.ArgString(1)); err != nil {
			return ctx.WriteError(err)
		}
	}

	key := ctx.ArgString(0)
	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		if hasCount {
			return ctx.WriteNullArray()
		}
		return ctx.WriteNullBulkString()
	}
	if hasCount && count == 0 {
		list.Unlock()
		ctx.PropagateAs()
		return ctx.WriteArray([]*resp.Value{})
	}

	if list.Len() == 0 {
		list.Unlock()
		ctx.PropagateAs()
		if hasCount {
			return ctx.WriteNullArray()
		}
		return ctx.WriteNullBulkString()
	}
	if count > list.Len() {
		count = list.Len()
	}
	var popped [][]byte
	if left {
		popped = list.PopFront(count)
	} else {
		popped = list.PopBack(count)
	}
	empty := list.Len() == 0
	list.Unlock()

	ctx.notify(store.NotifyList, popEvent(left), key)
	if empty {
		deleteIfEmpty(ctx, key, list)
	}

	if !hasCount {
		return ctx.WriteBulkBytes(popped[0])
	}
	items := make([]*resp.Value, len(popped))
	for i, v := range popped {
		items[i] = resp.BulkBytes(v)
	}
	return ctx.WriteArray(items)
}

func cmdLPOP(ctx *Context) error {
	return listPopGeneric(ctx, true)
}

func cmdRPOP(ctx *Context) error {
	return listPopGeneric(ctx, false)
}

func cmdLLEN(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	list, err := getList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		return ctx.WriteInteger(0)
	}

	list.RLock()
	length := int64(list.Len())
	list.RUnlock()

	return ctx.WriteInteger(length)
}

func cmdLRANGE(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	start, err := redisAtoi(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	stop, err := redisAtoi(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}

	list, err := getList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		return ctx.WriteArray([]*resp.Value{})
	}

	list.RLock()

	length := list.Len()
	if length == 0 {
		reply := []*resp.Value{}
		list.RUnlock()
		return ctx.WriteArray(reply)
	}

	if start < 0 {
		start = length + start
	}
	if stop < 0 {
		stop = length + stop
	}

	if start < 0 {
		start = 0
	}
	if stop >= length {
		stop = length - 1
	}
	if start > stop {
		reply := []*resp.Value{}
		list.RUnlock()
		return ctx.WriteArray(reply)
	}

	// The reply is written as the elements are walked, under the list's
	// lock, instead of as a Value per element.
	defer list.RUnlock()
	w := ctx.Writer
	w.WriteArrayHeader(stop - start + 1)
	list.Range(start, false, func(i int, el []byte) bool {
		if i > stop {
			return false
		}
		w.WriteBulkItem(el)
		return true
	})
	return w.Flush()
}

func cmdLINDEX(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	list, err := getList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		return ctx.WriteNullBulkString()
	}
	index64, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		return ctx.WriteError(ErrNotInteger)
	}
	index := int(index64)

	list.RLock()

	length := list.Len()
	if index < 0 {
		index = length + index
	}
	if index < 0 || index >= length {
		list.RUnlock()
		return ctx.WriteNullBulkString()
	}

	reply := list.At(index)
	list.RUnlock()
	return ctx.WriteBulkBytes(reply)
}

func cmdLSET(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	value := ctx.Arg(2)

	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		return ctx.WriteError(errListNoSuchKey)
	}
	index64, ok := parseRedisInt(ctx.Arg(1))
	if !ok {
		list.Unlock()
		return ctx.WriteError(ErrNotInteger)
	}
	index := int(index64)
	list.TryGrow(value)

	length := list.Len()
	if index < 0 {
		index = length + index
	}
	if index < 0 || index >= length {
		list.Unlock()
		return ctx.WriteError(ErrIndexOutOfRange)
	}

	list.SetAt(index, value)
	list.Unlock()
	ctx.notify(store.NotifyList, "lset", key)
	return ctx.WriteOK()
}

func cmdLREM(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	count, err := redisAtoi(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	value := ctx.Arg(2)

	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	var idx []int
	if count >= 0 {
		list.Range(0, false, func(i int, elem []byte) bool {
			if bytes.Equal(elem, value) {
				idx = append(idx, i)
			}
			return count == 0 || len(idx) < count
		})
	} else {
		list.Range(list.Len()-1, true, func(i int, elem []byte) bool {
			if bytes.Equal(elem, value) {
				idx = append(idx, i)
			}
			return count == math.MinInt || len(idx) < -count
		})
		for i, j := 0, len(idx)-1; i < j; i, j = i+1, j-1 {
			idx[i], idx[j] = idx[j], idx[i]
		}
	}
	removed := len(idx)

	list.DeleteAt(idx)
	empty := list.Len() == 0
	list.Unlock()

	if removed > 0 {
		ctx.notify(store.NotifyList, "lrem", key)
	} else if !empty {
		ctx.PropagateAs()
	}
	if empty {
		deleteIfEmpty(ctx, key, list)
	}

	return ctx.WriteInteger(int64(removed))
}

func cmdLINSERT(ctx *Context) error {
	if ctx.ArgCount() != 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	position := strings.ToUpper(ctx.ArgString(1))
	pivot := ctx.Arg(2)
	value := ctx.Arg(3)

	if position != "BEFORE" && position != "AFTER" {
		return ctx.WriteError(ErrSyntaxError)
	}

	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		return ctx.WriteInteger(0)
	}

	defer list.Unlock()

	list.TryGrow(value)
	pivotIdx := -1
	list.Range(0, false, func(i int, elem []byte) bool {
		if bytes.Equal(elem, pivot) {
			pivotIdx = i
			return false
		}
		return true
	})

	if pivotIdx == -1 {
		ctx.PropagateAs()
		return ctx.WriteInteger(-1)
	}

	list.InsertAt(pivotIdx, value, position == "AFTER")
	ctx.notify(store.NotifyList, "linsert", key)
	return ctx.WriteInteger(int64(list.Len()))
}

func cmdLTRIM(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	start, err := redisAtoi(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	stop, err := redisAtoi(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}

	list, err := lockList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		ctx.PropagateAs()
		return ctx.WriteOK()
	}

	length := list.Len()
	if length == 0 {
		list.Unlock()
		ctx.notify(store.NotifyList, "ltrim", key)
		ctx.PropagateAs()
		return ctx.WriteOK()
	}

	if start < 0 {
		start = length + start
	}
	if stop < 0 {
		stop = length + stop
	}

	if start < 0 {
		start = 0
	}
	if stop >= length {
		stop = length - 1
	}
	if start > stop || start >= length {
		list.ReplaceElements(make([][]byte, 0))
		list.Unlock()
		ctx.notify(store.NotifyList, "ltrim", key)
		deleteIfEmpty(ctx, key, list)
		return ctx.WriteOK()
	}

	// Trimming nothing is not recorded, as Redis counts what LTRIM removed.
	trimmed := start > 0 || stop < length-1
	list.Trim(start, stop)
	list.Unlock()
	ctx.notify(store.NotifyList, "ltrim", key)
	if !trimmed {
		ctx.PropagateAs()
	}
	return ctx.WriteOK()
}

func cmdRPOPLPUSH(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	value, ok, err := tryListMove(ctx, ctx.ArgString(0), ctx.ArgString(1), "RIGHT", "LEFT")
	if err != nil {
		return ctx.WriteError(err)
	}
	if !ok {
		ctx.PropagateAs()
		return ctx.WriteNullBulkString()
	}
	return ctx.WriteBulkBytes(value)
}

func cmdLMOVE(ctx *Context) error {
	if ctx.ArgCount() != 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	whereFrom := strings.ToUpper(ctx.ArgString(2))
	whereTo := strings.ToUpper(ctx.ArgString(3))

	// Both directions are syntax, so validate them before touching any state.
	if whereFrom != "LEFT" && whereFrom != "RIGHT" {
		return ctx.WriteError(ErrSyntaxError)
	}
	if whereTo != "LEFT" && whereTo != "RIGHT" {
		return ctx.WriteError(ErrSyntaxError)
	}

	value, ok, err := tryListMove(ctx, ctx.ArgString(0), ctx.ArgString(1), whereFrom, whereTo)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !ok {
		ctx.PropagateAs()
		return ctx.WriteNullBulkString()
	}
	return ctx.WriteBulkBytes(value)
}

func cmdBLMOVE(ctx *Context) error {
	if ctx.ArgCount() != 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	srcKey := ctx.ArgString(0)
	dstKey := ctx.ArgString(1)
	whereFrom := strings.ToUpper(ctx.ArgString(2))
	whereTo := strings.ToUpper(ctx.ArgString(3))
	if whereFrom != "LEFT" && whereFrom != "RIGHT" {
		return ctx.WriteError(ErrSyntaxError)
	}
	if whereTo != "LEFT" && whereTo != "RIGHT" {
		return ctx.WriteError(ErrSyntaxError)
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(4))
	if err != nil {
		return ctx.WriteError(err)
	}
	return blockingListMove(ctx, srcKey, dstKey, whereFrom, whereTo, timeout)
}

// blockingListMove is the shared body of BLMOVE and BRPOPLPUSH. A timeout
// replies with a null array, as Redis does.
func blockingListMove(ctx *Context, srcKey, dstKey, whereFrom, whereTo string, timeout time.Duration) error {
	value, ok, err := tryListMove(ctx, srcKey, dstKey, whereFrom, whereTo)
	if err != nil {
		return ctx.WriteError(err)
	}
	if ok {
		propagateListMove(ctx, srcKey, dstKey, whereFrom, whereTo)
		return ctx.WriteBulkBytes(value)
	}
	var moveErr error
	waitSrc := func(keys []string, d time.Duration) (string, bool) { return srcKey, ctx.waitForKey(srcKey, d) }
	moved := blockOnKeys(ctx, []string{srcKey}, timeout, waitSrc, func(string) bool {
		value, ok, moveErr = tryListMove(ctx, srcKey, dstKey, whereFrom, whereTo)
		return ok || moveErr != nil
	})
	if moveErr != nil {
		return ctx.WriteError(moveErr)
	}
	if !moved {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	propagateListMove(ctx, srcKey, dstKey, whereFrom, whereTo)
	return ctx.WriteBulkBytes(value)
}

// propagatePop records a blocking or multi-key pop as Redis does: as the
// plain pop on the key it took from, which replays the same on a replica or
// from the AOF whichever of the keys it waited on were filled since.
func propagatePop(ctx *Context, name, key string, count int) {
	args := [][]byte{[]byte(key)}
	if count > 0 {
		args = append(args, []byte(strconv.Itoa(count)))
	}
	ctx.PropagateAs(ExecutedCommand{Name: name, Args: args, DB: ctx.DB})
}

// propagateListMove records BLMOVE and BRPOPLPUSH as the LMOVE and RPOPLPUSH
// they ran as, so a replica or an AOF load does not wait on the source.
func propagateListMove(ctx *Context, src, dst, whereFrom, whereTo string) {
	if ctx.Command == "BRPOPLPUSH" {
		ctx.PropagateAs(ExecutedCommand{Name: "RPOPLPUSH", Args: [][]byte{[]byte(src), []byte(dst)}, DB: ctx.DB})
		return
	}
	ctx.PropagateAs(ExecutedCommand{Name: "LMOVE", Args: [][]byte{[]byte(src), []byte(dst), []byte(whereFrom), []byte(whereTo)}, DB: ctx.DB})
}

var (
	errTimeoutNotFloat   = errors.New("ERR timeout is not a float or out of range")
	errTimeoutNegative   = errors.New("ERR timeout is negative")
	errTimeoutOutOfRange = errors.New("ERR timeout is out of range")
)

// blockForever is the wait used for a zero timeout, which Redis treats as
// "block until data arrives".
const blockForever = time.Duration(1) << 62

// parseBlockTimeout reads how many seconds a blocking command waits, 0 being
// for ever. Part of a millisecond counts as a whole one.
func parseBlockTimeout(arg string) (time.Duration, error) {
	seconds, ok := parseLongDouble(arg)
	if !ok {
		return 0, errTimeoutNotFloat
	}
	f, _ := seconds.Float64()
	ms := math.Ceil(f * 1000)
	switch {
	case ms >= math.MaxInt64:
		return 0, errTimeoutOutOfRange
	case ms < 0:
		return 0, errTimeoutNegative
	case ms == 0 || ms >= float64(blockForever/time.Millisecond):
		return blockForever, nil
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// WaitMillis is how long a command told to wait ms milliseconds waits, which
// must end at a time the clock can show.
func WaitMillis(ms int64) (time.Duration, error) {
	if ms > math.MaxInt64-time.Now().UnixMilli() {
		return 0, errTimeoutOutOfRange
	}
	return time.Duration(min(ms, int64(blockForever/time.Millisecond))) * time.Millisecond, nil
}

// pushToList adds value, popped from a list, at the head (left) or tail of
// the list at key, creating the list when the key is missing.
func pushToList(ctx *Context, key string, value []byte, left bool) error {
	list, created, err := lockOrInstall(ctx, key, func() *store.ListValue {
		list := &store.ListValue{}
		list.PushMoved(value, left)
		return list
	})
	if err != nil || created {
		return err
	}
	list.PushMoved(value, left)
	list.Unlock()
	ctx.Store.KeyNotifier().NotifyKey(key)
	return nil
}

// tryListMove moves one element from srcKey to dstKey. It reports false
// when the source is missing or empty, and WRONGTYPE for either key before
// anything is popped.
func tryListMove(ctx *Context, srcKey, dstKey, whereFrom, whereTo string) ([]byte, bool, error) {
	srcList, err := getList(ctx, srcKey)
	if err != nil {
		return nil, false, err
	}
	if srcList == nil {
		return nil, false, nil
	}
	if _, err := getList(ctx, dstKey); err != nil {
		return nil, false, err
	}

	if srcList, err = lockList(ctx, srcKey); err != nil || srcList == nil {
		return nil, false, err
	}
	if srcList.Len() == 0 {
		srcList.Unlock()
		return nil, false, nil
	}

	if srcKey == dstKey {
		// Rotating a list in place, under the same lock.
		value := srcList.Rotate(whereFrom == "LEFT", whereTo == "LEFT")
		srcList.Unlock()
		ctx.notify(store.NotifyList, pushEvent(whereTo == "LEFT"), dstKey)
		ctx.notify(store.NotifyList, popEvent(whereFrom == "LEFT"), srcKey)
		return value, true, nil
	}

	var value []byte
	if whereFrom == "LEFT" {
		value = srcList.PopFront(1)[0]
	} else {
		value = srcList.PopBack(1)[0]
	}
	srcEmpty := srcList.Len() == 0
	srcList.Unlock()
	srcDeleted := srcEmpty && ctx.Store.DeleteIfEmpty(srcKey, srcList)

	if err := pushToList(ctx, dstKey, value, whereTo == "LEFT"); err != nil {
		return nil, false, err
	}
	// Redis pushes onto the destination before it announces the pop.
	ctx.notify(store.NotifyList, pushEvent(whereTo == "LEFT"), dstKey)
	ctx.notify(store.NotifyList, popEvent(whereFrom == "LEFT"), srcKey)
	if srcDeleted {
		ctx.notify(store.NotifyGeneric, "del", srcKey)
	}
	return value, true, nil
}

// listPopFirst pops one element from the first non-empty list among keys.
// A key of another type met before it is a WRONGTYPE error, as Redis checks
// the keys of BLPOP/BRPOP in order before blocking.
func listPopFirst(ctx *Context, keys []string, left bool) (string, []byte, error) {
	for _, key := range keys {
		list, err := lockList(ctx, key)
		if err != nil {
			return "", nil, err
		}
		if list == nil {
			continue
		}
		if list.Len() == 0 {
			list.Unlock()
			continue
		}
		var value []byte
		if left {
			value = list.PopFront(1)[0]
		} else {
			value = list.PopBack(1)[0]
		}
		isEmpty := list.Len() == 0
		list.Unlock()
		ctx.notify(store.NotifyList, popEvent(left), key)
		if isEmpty {
			deleteIfEmpty(ctx, key, list)
		}
		return key, value, nil
	}
	return "", nil, nil
}

// blockOnKeys waits on keys and calls try with each notified key until try
// succeeds, the timeout expires or the client goes away; it reports whether
// try succeeded. try takes the value's lock itself, so nothing is read
// before the lock. The deadline is kept across retries.
func blockOnKeys(ctx *Context, keys []string, timeout time.Duration, wait func([]string, time.Duration) (string, bool), try func(key string) bool) bool {
	var deadline time.Time
	if timeout < blockForever {
		deadline = time.Now().Add(timeout)
	}
	for {
		remaining := blockForever
		if !deadline.IsZero() {
			remaining = time.Until(deadline)
			if remaining <= 0 {
				return false
			}
		}
		key, ok := wait(keys, remaining)
		if !ok {
			return false
		}
		if try(key) {
			return true
		}
	}
}

// blockingListPop is the shared body of BLPOP and BRPOP.
func blockingListPop(ctx *Context, left bool) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	keys := make([]string, 0, ctx.ArgCount()-1)
	for i := 0; i < ctx.ArgCount()-1; i++ {
		keys = append(keys, ctx.ArgString(i))
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(ctx.ArgCount() - 1))
	if err != nil {
		return ctx.WriteError(err)
	}

	key, value, err := listPopFirst(ctx, keys, left)
	if err != nil {
		return ctx.WriteError(err)
	}
	if value == nil {
		popped := blockOnKeys(ctx, keys, timeout, ctx.waitForKeys, func(k string) bool {
			var popErr error
			key, value, popErr = listPopFirst(ctx, []string{k}, left)
			return popErr == nil && value != nil
		})
		if !popped {
			ctx.PropagateAs()
			return ctx.WriteNullArray()
		}
	}
	name := "RPOP"
	if left {
		name = "LPOP"
	}
	propagatePop(ctx, name, key, 0)
	return ctx.WriteArray([]*resp.Value{
		resp.BulkString(key),
		resp.BulkBytes(value),
	})
}

func cmdBLPOP(ctx *Context) error {
	return blockingListPop(ctx, true)
}

func cmdBRPOP(ctx *Context) error {
	return blockingListPop(ctx, false)
}

func cmdBRPOPLPUSH(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	timeout, err := parseBlockTimeout(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(err)
	}
	return blockingListMove(ctx, ctx.ArgString(0), ctx.ArgString(1), "RIGHT", "LEFT", timeout)
}

var (
	errLPosRankZero = errors.New("ERR RANK can't be zero: use 1 to start from the first match, 2 from the second ... or use negative to start from the end of the list")
	errLPosCount    = errors.New("ERR COUNT can't be negative")
	errLPosMaxlen   = errors.New("ERR MAXLEN can't be negative")
	errLPosRank     = errors.New("ERR value is out of range, value must between -9223372036854775807 and 9223372036854775807")
)

func cmdLPOS(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	element := ctx.Arg(1)

	var rank int64 = 1
	var count int64 = -1
	var maxlen int64
	for i := 2; i < n; i++ {
		opt := strings.ToUpper(ctx.ArgString(i))
		more := i+1 < n
		switch {
		case opt == "RANK" && more:
			i++
			v, err := redisAtoi64(ctx.ArgString(i))
			if err != nil {
				return ctx.WriteError(ErrNotInteger)
			}
			if v == math.MinInt64 {
				return ctx.WriteError(errLPosRank)
			}
			if v == 0 {
				return ctx.WriteError(errLPosRankZero)
			}
			rank = v
		case opt == "COUNT" && more:
			i++
			v, err := redisAtoi64(ctx.ArgString(i))
			if err != nil || v < 0 {
				return ctx.WriteError(errLPosCount)
			}
			count = v
		case opt == "MAXLEN" && more:
			i++
			v, err := redisAtoi64(ctx.ArgString(i))
			if err != nil || v < 0 {
				return ctx.WriteError(errLPosMaxlen)
			}
			maxlen = v
		default:
			return ctx.WriteError(ErrSyntaxError)
		}
	}

	list, err := getList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if list == nil {
		if count != -1 {
			return ctx.WriteArray([]*resp.Value{})
		}
		return ctx.WriteNull()
	}

	fromTail := rank < 0
	if fromTail {
		rank = -rank
	}

	list.RLock()
	length := int64(list.Len())
	var matches []int64
	var seen, scanned int64
	from := 0
	if fromTail {
		from = int(length) - 1
	}
	list.Range(from, fromTail, func(i int, el []byte) bool {
		if maxlen != 0 && scanned >= maxlen {
			return false
		}
		scanned++
		if !bytes.Equal(el, element) {
			return true
		}
		seen++
		if seen < rank {
			return true
		}
		matches = append(matches, int64(i))
		return count != -1 && (count <= 0 || int64(len(matches)) < count)
	})
	list.RUnlock()

	if count == -1 {
		if len(matches) == 0 {
			return ctx.WriteNull()
		}
		return ctx.WriteInteger(matches[0])
	}
	items := make([]*resp.Value, len(matches))
	for i, m := range matches {
		items[i] = resp.IntegerValue(m)
	}
	return ctx.WriteArray(items)
}

func cmdLMPOP(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	keys, dir, count, err := parseListMPop(ctx, 0)
	if err != nil {
		return ctx.WriteError(err)
	}
	reply, err := tryListMPop(ctx, keys, dir, count)
	if err != nil {
		return ctx.WriteError(err)
	}
	if reply == nil {
		ctx.PropagateAs()
		return ctx.WriteNullArray()
	}
	return ctx.WriteValue(reply)
}

// parseListMPop parses the "numkeys key [key ...] LEFT|RIGHT [COUNT count]"
// tail shared by LMPOP and BLMPOP, starting at argument index from, with
// Redis' error replies.
func parseListMPop(ctx *Context, from int) ([]string, string, int, error) {
	n := ctx.ArgCount()
	if n < from+1 {
		return nil, "", 0, arityError(ctx.Command)
	}
	numKeys, err := redisAtoi64(ctx.ArgString(from))
	if err != nil || numKeys < 1 {
		return nil, "", 0, errNumKeysPositive
	}
	// numKeys is compared with what is left, not added to from: a huge
	// count would overflow the sum.
	if numKeys >= int64(n-from-1) {
		return nil, "", 0, ErrSyntaxError
	}
	whereIdx := int64(from) + numKeys + 1

	keys := make([]string, numKeys)
	for i := range keys {
		keys[i] = ctx.ArgString(from + 1 + i)
	}

	dir := strings.ToUpper(ctx.ArgString(int(whereIdx)))
	if dir != "LEFT" && dir != "RIGHT" {
		return nil, "", 0, ErrSyntaxError
	}

	count := -1
	for j := int(whereIdx) + 1; j < n; j++ {
		if count == -1 && strings.EqualFold(ctx.ArgString(j), "COUNT") && j+1 < n {
			v, err := redisAtoi64(ctx.ArgString(j + 1))
			if err != nil || v < 1 {
				return nil, "", 0, errPopCountPositive
			}
			if v > math.MaxInt32 {
				v = math.MaxInt32
			}
			count = int(v)
			j++
			continue
		}
		return nil, "", 0, ErrSyntaxError
	}
	if count == -1 {
		count = 1
	}
	return keys, dir, count, nil
}

// tryListMPop pops up to count elements from the first non-empty list among
// keys. It returns nil when every list is empty.
func tryListMPop(ctx *Context, keys []string, dir string, count int) (*resp.Value, error) {
	for _, key := range keys {
		list, err := lockList(ctx, key)
		if err != nil {
			return nil, err
		}
		if list == nil {
			continue
		}
		if list.Len() == 0 {
			list.Unlock()
			continue
		}
		elements := make([]*resp.Value, 0, min(count, list.Len()))
		for i := 0; i < count && list.Len() > 0; i++ {
			var value []byte
			if dir == "LEFT" {
				value = list.PopFront(1)[0]
			} else {
				value = list.PopBack(1)[0]
			}
			elements = append(elements, resp.BulkBytes(value))
		}
		isEmpty := list.Len() == 0
		list.Unlock()
		ctx.notify(store.NotifyList, popEvent(dir == "LEFT"), key)
		if isEmpty {
			deleteIfEmpty(ctx, key, list)
		}
		return resp.ArrayValue([]*resp.Value{
			resp.BulkString(key),
			resp.ArrayValue(elements),
		}), nil
	}
	return nil, nil
}

func cmdLMPUSH(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}

	key := ctx.ArgString(0)
	elements := make([][]byte, 0, ctx.ArgCount()-1)
	for i := 1; i < ctx.ArgCount(); i++ {
		elements = append(elements, ctx.Arg(i))
	}

	list, err := lockOrCreateList(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}

	list.PushFront(elements...)
	length := int64(list.Len())
	list.Unlock()

	ctx.notify(store.NotifyList, "lpush", key)
	ctx.Store.KeyNotifier().NotifyKey(key)
	return ctx.WriteInteger(length)
}

func cmdBLMPOP(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	timeout, err := parseBlockTimeout(ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	keys, dir, count, err := parseListMPop(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}

	reply, err := tryListMPop(ctx, keys, dir, count)
	if err != nil {
		return ctx.WriteError(err)
	}
	if reply == nil {
		popped := blockOnKeys(ctx, keys, timeout, ctx.waitForKeys, func(k string) bool {
			var popErr error
			reply, popErr = tryListMPop(ctx, []string{k}, dir, count)
			return popErr == nil && reply != nil
		})
		if !popped {
			ctx.PropagateAs()
			return ctx.WriteNullArray()
		}
	}
	name := "RPOP"
	if dir == "LEFT" {
		name = "LPOP"
	}
	propagatePop(ctx, name, string(reply.Array[0].Bulk), len(reply.Array[1].Array))
	return ctx.WriteValue(reply)
}

func pushEvent(left bool) string {
	if left {
		return "lpush"
	}
	return "rpush"
}

func popEvent(left bool) string {
	if left {
		return "lpop"
	}
	return "rpop"
}
