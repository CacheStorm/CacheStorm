package command

import (
	"errors"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/search"
)

// errOOM is Redis' reply to a command that may grow memory while used memory
// is over maxmemory.
var errOOM = errors.New("OOM command not allowed when used memory > 'maxmemory'.") //nolint:staticcheck // Redis reply text, clients match it verbatim

// errExecAbortOOM is the reply to an EXEC refused for memory: Redis discards
// the transaction and reports why.
var errExecAbortOOM = errors.New("EXECABORT Transaction discarded because of: " + errOOM.Error()) //nolint:staticcheck // Redis reply text

var (
	readonlyCommands = make(map[string]bool)
	denyOOMCommands  = make(map[string]bool)
)

func init() {
	for name, spec := range redisCommandSpecs {
		for _, f := range spec.Flags {
			switch f {
			case "readonly":
				readonlyCommands[name] = true
			case "denyoom":
				denyOOMCommands[name] = true
			}
		}
	}
}

// reaccountWrittenKeys charges the memory the command's keys gained or lost
// in place. Store.Set accounts whole values only, so without this a list,
// hash, set, sorted set or stream grown by RPUSH, HSET, SADD, ZADD or XADD
// was never charged and maxmemory did not bound it. Every command Redis does
// not flag readonly is covered, including CacheStorm's own; a key that did
// not change costs a read-locked lookup.
// wholeValueWriters only ever install whole new values or remove keys, which
// Store.Set, value plans and deletes charge as they happen; they never change
// a value in place, so there is nothing to reaccount after them. SADD,
// LPUSH, RPUSH, HSET, HMSET, HSETNX, ZADD and ZINCRBY change their value only through
// a value plan, which charges the value's exact footprint as it installs it.
var wholeValueWriters = map[string]bool{
	"SADD": true, "LPUSH": true, "RPUSH": true, "HSET": true, "HMSET": true, "HSETNX": true,
	"ZADD": true, "ZINCRBY": true,
	"SET": true, "SETNX": true, "SETEX": true, "PSETEX": true, "GETSET": true,
	"MSET": true, "MSETNX": true, "INCR": true, "INCRBY": true, "DECR": true,
	"DECRBY": true, "INCRBYFLOAT": true, "GETDEL": true, "GETEX": true,
	"DEL": true, "UNLINK": true, "EXPIRE": true, "PEXPIRE": true,
	"EXPIREAT": true, "PEXPIREAT": true, "PERSIST": true,
}

func reaccountWrittenKeys(ctx *Context) {
	traitsOf(ctx.Command).reaccountWrittenKeys(ctx, false)
}

// reaccountWrittenKeys charges the keys a write named for their new size
// and has the search indexes read them again, unless the write failed: a
// command answered with an error left its keys as they were, and an index
// created with SKIPINITIALSCAN must not take in a key it only touched.
func (t *commandTraits) reaccountWrittenKeys(ctx *Context, failed bool) {
	events := ctx.hashEvents
	ctx.hashEvents = nil
	if ctx.Store == nil || t.readonly {
		return
	}
	indexes := searchIndexesFor(ctx).All()
	if failed || t.reindex == reindexNever {
		indexes = nil
	}
	if key, ok := t.soleFirstKey(ctx.Args); ok {
		if !t.wholeValue {
			ctx.Store.ReaccountKey(key)
		}
		if len(indexes) > 0 {
			t.touchIndexes(ctx, indexes, events, nil)
		}
		return
	}
	if t.wholeValue && len(indexes) == 0 {
		return
	}
	keys := ctx.CommandKeys()
	if !t.wholeValue {
		ctx.Store.Reaccount(keys...)
	}
	if len(indexes) > 0 {
		t.touchIndexes(ctx, indexes, events, keys)
	}
}

// touchIndexes marks the keys a command wrote for indexes: keys, or the
// command's first argument when that is nil.
func (t *commandTraits) touchIndexes(ctx *Context, indexes []*search.Index, events []searchHashEvent, keys []string) {
	for _, idx := range indexes {
		if t.reindex == reindexEvents {
			touchHashEvents(ctx, idx, events)
			continue
		}
		if keys == nil {
			// The index keeps the key, which the argument is only a view of.
			if view := ctx.keyView(); idx.Covers(view) {
				t.touchIndex(ctx, idx, strings.Clone(view), t.reindex != reindexKept)
			}
			continue
		}
		if t.reindex == reindexRenamed && len(keys) == 2 {
			idx.TouchRenamed(ctx.Store, keys[0], keys[1])
			continue
		}
		for i, k := range keys {
			// COPY reindexes its destination only; a command RediSearch
			// does not reindex for leaves the document its id.
			t.touchIndex(ctx, idx, k, t.reindex == reindexKeys || t.reindex == reindexSecond && i == 1)
		}
	}
}

func (t *commandTraits) touchIndex(ctx *Context, idx *search.Index, key string, reindexes bool) {
	if reindexes {
		idx.Touch(ctx.Store, key)
		idx.Indexed(ctx.Store, key)
	} else {
		idx.TouchKept(ctx.Store, key)
	}
}

// reindexKind is what a command's writes mean to the search indexes.
type reindexKind uint8

const (
	// reindexKeys: every key it names is read again.
	reindexKeys reindexKind = iota
	// reindexNever: it marks its keys itself.
	reindexNever
	// reindexEvents: the hash events it published tell.
	reindexEvents
	// reindexRenamed: the first of its two keys became the second.
	reindexRenamed
	// reindexSecond: only its second key.
	reindexSecond
	// reindexKept: its keys keep their documents.
	reindexKept
)

func reindexKindOf(name string) reindexKind {
	switch {
	case selfIndexingCommands[name]:
		return reindexNever
	case hashEventCommands[name]:
		return reindexEvents
	case name == "RENAME" || name == "RENAMENX":
		return reindexRenamed
	case name == "COPY":
		return reindexSecond
	case noReindexCommands[name]:
		return reindexKept
	}
	return reindexKeys
}

// hashEventCommands are the hash commands whose events name the fields
// they changed: RediSearch 8.12 reindexes a key for one only by those
// fields, and not at all when it published none.
var hashEventCommands = map[string]bool{
	"HSET": true, "HMSET": true, "HSETNX": true, "HINCRBY": true, "HINCRBYFLOAT": true,
	"HDEL": true, "HGETDEL": true, "HSETEX": true, "HGETEX": true, "HPERSIST": true,
	"HEXPIRE": true, "HPEXPIRE": true, "HEXPIREAT": true, "HPEXPIREAT": true,
}

// touchHashEvents marks the keys of a hash command's events for idx, each
// event as RediSearch 8.12 takes it: a full reindex, one only of a key it
// holds no document of, or an expiry change that keeps the document.
func touchHashEvents(ctx *Context, idx *search.Index, events []searchHashEvent) {
	for _, e := range events {
		if !idx.Covers(e.key) {
			continue
		}
		switch idx.HashUpdateFor(ctx.Store, e.key, e.ev) {
		case search.HashFull:
			idx.Touch(ctx.Store, e.key)
			idx.Indexed(ctx.Store, e.key)
		case search.HashExpiry:
			idx.TouchKept(ctx.Store, e.key)
		default:
			// A document that fails to index is not indexed, and a write
			// of fields it does not read cannot mend it: RediSearch tries
			// it again, and counts the failure again.
			idx.TouchCond(ctx.Store, e.key)
			idx.Indexed(ctx.Store, e.key)
		}
	}
}

// selfIndexingCommands mark the keys they write for the search indexes
// themselves: marking them again would number one write twice.
var selfIndexingCommands = map[string]bool{"FT.ADD": true, "FT.SAFEADD": true, "FT.DEL": true}

// noReindexCommands write keys without RediSearch reindexing them: it
// reindexes a document on its hash and JSON events, RESTORE and COPY,
// but only updates an expiry (EXPIRE, PERSIST) or moves a document
// (RENAME), and CacheStorm's tags are no part of a document. Their
// documents' failures are not counted again.
var noReindexCommands = map[string]bool{
	"EXPIRE": true, "PEXPIRE": true, "EXPIREAT": true, "PEXPIREAT": true, "PERSIST": true,
	"RENAME": true, "RENAMENX": true, "MOVE": true,
	"SETTAG": true, "ADDTAG": true, "REMTAG": true, "TAGLINK": true, "TAGUNLINK": true,
}

// overMemoryFor reports whether cmd must be refused because used memory is
// over maxmemory and eviction could not bring it back, as Redis refuses
// commands flagged denyoom before running them.
//
// An extension command that may grow memory is refused the same way, and
// also when the live heap is past the limit: its registry is not counted in
// used_memory, so it could otherwise grow until the process runs out of
// memory.
func overMemoryFor(ctx *Context, cmd string) bool {
	return traitsOf(cmd).overMemory(ctx)
}

func (t *commandTraits) overMemory(ctx *Context) bool {
	if ctx.Store == nil {
		return false
	}
	if t.denyOOM {
		return ctx.Store.CheckWriteMemoryFor(firstKeyOf(ctx)) != nil
	}
	if !t.mayGrow {
		return false
	}
	mt := ctx.Store.MemoryTracker()
	if mt == nil || mt.Max() <= 0 {
		return false
	}
	return ctx.Store.CheckWriteMemoryFor(firstKeyOf(ctx)) != nil || heapOverLimit(mt.Max())
}

// firstKeyOf is the first key ctx's command names, which an eviction it
// makes room with may take without asking for the key's lock: the command
// holds it. It is looked up only when memory is over the limit.
func firstKeyOf(ctx *Context) string {
	// A limit of 0 is no limit: memory is never over it.
	mt := ctx.Store.MemoryTracker()
	if mt == nil {
		return ""
	}
	if limit := mt.Limit(); limit <= 0 || mt.Usage() <= limit {
		return ""
	}
	if keys := ctx.CommandKeys(); len(keys) > 0 {
		return keys[0]
	}
	return ""
}

// execDeniedForMemory reports whether an EXEC must be refused for memory: a
// transaction that queued any denyoom command is, like Redis does.
func execDeniedForMemory(ctx *Context) bool {
	if ctx.Store == nil || ctx.Transaction == nil {
		return false
	}
	for _, qc := range ctx.Transaction.GetQueued() {
		if overMemoryFor(ctx, qc.cmd) {
			return true
		}
	}
	return false
}

// extensionKeepVerbs are the extension command verbs (the part after the
// last dot) that read or remove state. Every other extension command may
// grow it, and most keep it in registries outside the keyspace, which
// used_memory does not count.
var extensionKeepVerbs = map[string]bool{
	"GET": true, "MGET": true, "GETALL": true, "BULKGET": true, "LIST": true, "INFO": true,
	"STATUS": true, "STATS": true, "CHECK": true, "COUNT": true, "LEN": true, "LENGTH": true,
	"SIZE": true, "CARD": true, "EXISTS": true, "MEXISTS": true, "PEEK": true, "SEARCH": true,
	"QUERY": true, "READ": true, "RANGE": true, "REVRANGE": true, "KEYS": true, "VALUES": true,
	"MIN": true, "MAX": true, "SUM": true, "AVG": true, "MEAN": true, "MEDIAN": true,
	"CURRENT": true, "STATE": true, "HISTORY": true, "METRICS": true, "USAGE": true,
	"VERSION": true, "VALIDATE": true, "VERIFY": true, "EXPORT": true, "TTL": true, "TYPE": true,
	"ENCODE": true, "DECODE": true, "POP": true, "DEL": true, "DELETE": true, "MDEL": true,
	"BULKDEL": true, "REMOVE": true, "CLEAR": true, "PURGE": true, "RESET": true,
	"RESETALL": true, "RELEASE": true, "UNLOCK": true, "REVOKE": true, "CANCEL": true,
	"DEREGISTER": true, "DROPINDEX": true, "TRIM": true, "FLUSH": true, "CLEANUP": true,
	"DELNODE": true, "DELEDGE": true, "ALIASDEL": true, "ACK": true, "CLOSE": true,
}

// extensionMayGrow reports whether cmd is an extension command (MODULE.VERB,
// not one of Redis') that may grow memory.
func extensionMayGrow(cmd string) bool {
	dot := strings.LastIndexByte(cmd, '.')
	if dot < 0 {
		return false
	}
	if _, redis := redisCommandSpecs[cmd]; redis {
		return false
	}
	return !extensionKeepVerbs[cmd[dot+1:]]
}

// heapSample caches the live heap size so the check costs a runtime/metrics
// read at most every heapSampleEvery.
var heapSample struct {
	at   atomic.Int64
	live atomic.Uint64
}

const heapSampleEvery = int64(100 * time.Millisecond)

func liveHeap() uint64 {
	now := time.Now().UnixNano()
	if last := heapSample.at.Load(); now-last >= heapSampleEvery && heapSample.at.CompareAndSwap(last, now) {
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)
		if s[0].Value.Kind() == metrics.KindUint64 {
			heapSample.live.Store(s[0].Value.Uint64())
		}
	}
	return heapSample.live.Load()
}

// heapOverLimit reports whether the live heap is past the room maxmemory
// leaves for the dataset (the Go memory limit the server derives from it),
// which only state used_memory does not count can cause.
func heapOverLimit(max int64) bool {
	return max > 0 && liveHeap() > uint64(max+max/4+64<<20)
}
