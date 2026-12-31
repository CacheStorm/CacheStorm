package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/config"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/persistence"
	"github.com/cachestorm/cachestorm/internal/plugin"
	"github.com/cachestorm/cachestorm/internal/replication"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/sentinel"
	"github.com/cachestorm/cachestorm/internal/store"
	"github.com/cachestorm/cachestorm/plugins/metrics"
)

// writeCommands lists commands that mutate state and should be persisted to AOF.
//
// This gate decides durability, so a command that mutates data but is missing
// here is silently NOT appended: the AOF still holds the older command that
// created the value, and replaying it on restart RESURRECTS data the client
// already changed or deleted. Every registered command below was checked
// against the router; the list covers the core data-structure commands plus the
// scripting and JSON/time-series writers, because those mutate through their
// own handlers rather than the string/hash/list/set/zset paths.
//
// Over-inclusion is safe (replaying a read is a no-op) while under-inclusion
// loses data, so ambiguous writers (SORT without STORE) are deliberately listed.
var writeCommands = map[string]bool{
	"SET": true, "SETNX": true, "SETEX": true, "PSETEX": true, "MSET": true, "MSETNX": true,
	"APPEND": true, "INCR": true, "DECR": true, "INCRBY": true, "DECRBY": true, "INCRBYFLOAT": true,
	"GETDEL": true, "GETSET": true, "GETEX": true, "SETRANGE": true, "DELEX": true, "MSETEX": true, "INCREX": true,
	"DEL": true, "UNLINK": true, "RENAME": true, "RENAMENX": true, "EXPIRE": true, "EXPIREAT": true,
	"PEXPIRE": true, "PEXPIREAT": true, "PERSIST": true,
	"COPY": true, "MOVE": true, "MIGRATE": true, "RESTORE": true, "RESTORE-ASKING": true, "SORT": true,
	"FLUSHALL": true, "FLUSHDB": true, "SWAPDB": true, "TRIMSLOTS": true,
	"HSET": true, "HSETNX": true, "HMSET": true, "HDEL": true, "HINCRBY": true, "HINCRBYFLOAT": true,
	"HGETDEL": true, "HGETEX": true, "HSETEX": true, "HEXPIRE": true, "HPEXPIRE": true,
	"HEXPIREAT": true, "HPEXPIREAT": true, "HPERSIST": true,
	"LPUSH": true, "RPUSH": true, "LPOP": true, "RPOP": true, "LSET": true, "LREM": true,
	"LTRIM": true, "LINSERT": true, "RPOPLPUSH": true, "LMOVE": true, "LMOVEM": true, "BLMOVEM": true,
	"LPUSHX": true, "RPUSHX": true, "LMPUSH": true, "LMPOP": true,
	"BLPOP": true, "BRPOP": true, "BRPOPLPUSH": true, "BLMOVE": true, "BLMPOP": true,
	"SADD": true, "SREM": true, "SPOP": true, "SMOVE": true, "SADDEX": true,
	"SEXPIRE": true, "SPEXPIRE": true, "SEXPIREAT": true, "SPEXPIREAT": true, "SPERSIST": true,
	"SDIFFSTORE": true, "SINTERSTORE": true, "SUNIONSTORE": true,
	"ZADD": true, "ZREM": true, "ZINCRBY": true, "ZRANGESTORE": true,
	"ZPOPMIN": true, "ZPOPMAX": true, "ZMPOP": true, "ZMOVE": true, "ZMOVEMEMBER": true, "BZMOVE": true,
	"ZDIFFSTORE": true, "ZINTERSTORE": true, "ZUNIONSTORE": true,
	"ZREMRANGEBYSCORE": true, "ZREMRANGEBYRANK": true, "ZREMRANGEBYLEX": true,
	"BZPOPMIN": true, "BZPOPMAX": true, "BZMPOP": true,
	"VADD": true, "VREM": true, "VSETATTR": true,
	"XADD": true, "XDEL": true, "XDELEX": true, "XACKDEL": true, "XTRIM": true,
	"XACK": true, "XCLAIM": true, "XAUTOCLAIM": true, "XGROUP": true, "XSETID": true, "XREADGROUP": true, "XNACK": true, "XCFGSET": true, "XIDMPRECORD": true,
	"ARSET": true, "ARMSET": true, "ARDEL": true, "ARDELRANGE": true, "ARINSERT": true, "ARRING": true, "ARSEEK": true,
	"PFADD": true, "PFMERGE": true, "PFCOUNT": true, "PFDEBUG": true,
	"SETBIT": true, "BITOP": true, "BITFIELD": true,
	"GEOADD": true, "GEORADIUS": true, "GEORADIUSBYMEMBER": true, "GEOSEARCHSTORE": true,
	"ADDTAG": true, "REMTAG": true, "TAGLINK": true, "TAGUNLINK": true,
	"SETTAG": true, "INVALIDATE": true,
	// Scripting mutates through redis.call inside the handler, so the script is
	// the only replayable record of the effect.
	"EVAL": true, "EVALSHA": true, "FCALL": true,
	// They are recorded as the MSET, SET, DEL, RENAME and RESTORE commands
	// they amount to.
	"BATCH.SET": true, "BATCH.MSET": true, "BATCH.DEL": true, "BATCH.MDEL": true, "BATCH.EXEC": true,
	"PIPELINE.EXEC": true, "WARM.INVALIDATE": true,
	"KEY.COPY": true, "KEY.MOVE": true, "KEY.RENAME": true, "KEY.RENAMENX": true,
	// CacheStorm's queues and stacks (lists in the keyspace), locks and sessions
	// (hashes that expire with them) rate limiters and
	// circuit breakers (hashes).
	"QUEUE.PUSH": true, "QUEUE.POP": true, "QUEUE.CLEAR": true,
	"STACK.PUSH": true, "STACK.POP": true, "STACK.CLEAR": true,
	"LOCK.TRY": true, "LOCK.ACQUIRE": true, "LOCK.RELEASE": true, "LOCK.RENEW": true,
	"RATELIMITER.CREATE": true, "RATELIMITER.TRY": true, "RATELIMITER.WAIT": true,
	"RATELIMITER.RESET": true, "RATELIMITER.DELETE": true,
	"SESSION.CREATE": true, "SESSION.SET": true, "SESSION.DEL": true, "SESSION.DELETE": true,
	"SESSION.REFRESH": true, "SESSION.CLEAR": true,
	"CIRCUIT.CREATE": true, "CIRCUIT.ALLOW": true, "CIRCUIT.SUCCESS": true, "CIRCUIT.FAILURE": true,
	"CIRCUIT.RESET": true, "CIRCUIT.DELETE": true,
	"MSGQUEUE.CREATE": true, "MSGQUEUE.PUBLISH": true, "MSGQUEUE.CONSUME": true, "MSGQUEUE.ACK": true,
	"MSGQUEUE.NACK": true, "MSGQUEUE.REQUEUE": true, "MSGQUEUE.PURGE": true, "MSGQUEUE.DELETE": true,
	"RL.CREATE": true, "RL.ALLOW": true, "RL.DELETE": true, "RL.RESET": true,
	"RATELIMIT.CREATE": true, "RATELIMIT.CHECK": true, "RATELIMIT.RESET": true, "RATELIMIT.DELETE": true,
	"TOKENBUCKET.CREATE": true, "TOKENBUCKET.CONSUME": true, "TOKENBUCKET.RESET": true, "TOKENBUCKET.DELETE": true,
	"LEAKYBUCKET.CREATE": true, "LEAKYBUCKET.ADD": true, "LEAKYBUCKET.DELETE": true,
	"THROTTLE.SET": true, "THROTTLE.CALL": true, "THROTTLE.RESET": true, "THROTTLE.DELETE": true,
	"LOCKX.ACQUIRE": true, "LOCKX.RELEASE": true, "LOCKX.EXTEND": true,
	"LEADER.ELECT": true, "LEADER.RENEW": true, "LEADER.RESIGN": true,
	"CIRCUITX.CREATE": true, "CIRCUITX.OPEN": true, "CIRCUITX.CLOSE": true, "CIRCUITX.HALFOPEN": true,
	"CIRCUITX.RESET": true, "CIRCUITX.DELETE": true, "CIRCUITX.ALLOW": true, "CIRCUITX.RECORD": true,
	"CIRCUITBREAKER.CREATE": true, "CIRCUITBREAKER.STATE": true, "CIRCUITBREAKER.TRIP": true, "CIRCUITBREAKER.RESET": true,
	"SEM.CREATE": true, "SEM.ACQUIRE": true, "SEM.TRYACQUIRE": true, "SEM.RELEASE": true,
	"SEMAPHOREX.CREATE": true, "SEMAPHOREX.ACQUIRE": true, "SEMAPHOREX.RELEASE": true,
	"SESSIONX.CREATE": true, "SESSIONX.DELETE": true, "SESSIONX.SET": true,
	"SERVICE.REGISTER": true, "SERVICE.DEREGISTER": true, "SERVICE.HEARTBEAT": true, "SERVICE.WEIGHT": true, "SERVICE.TAGS": true,
	"DOC.INSERT": true, "DOC.UPDATE": true, "DOC.DELETE": true, "DOC.INDEX": true, "DOC.DROPINDEX": true,
	"AGG.PUSH": true, "AGG.CLEAR": true,
	"VECTOR.CREATE": true, "VECTOR.ADD": true, "VECTOR.DELETE": true, "VECTOR.NORMALIZE": true, "VECTOR.MERGE": true,
	"CRDT.LWW.SET": true, "CRDT.LWW.DELETE": true, "CRDT.GCOUNTER.INCR": true, "CRDT.PNCOUNTER.INCR": true, "CRDT.PNCOUNTER.DECR": true,
	"CRDT.GSET.ADD": true, "CRDT.ORSET.ADD": true, "CRDT.ORSET.REMOVE": true,
	"DEDUP.ADD": true, "DEDUP.CLEAR": true,
	"THRESHOLD.SET": true, "THRESHOLD.DELETE": true, "SWITCH.TOGGLE": true, "SWITCH.ON": true, "SWITCH.OFF": true,
	"BOOKMARK.SET": true, "BOOKMARK.DELETE": true, "DEADLINE.SET": true, "DEADLINE.CANCEL": true,
	"ROUTE.ADD": true, "ROUTE.REMOVE": true, "GATEWAY.CREATE": true, "GATEWAY.DELETE": true, "GATEWAY.ROUTE": true,
	"GRID.CREATE": true, "GRID.SET": true, "GRID.DELETE": true, "GRID.CLEAR": true,
	"GHOST.CREATE": true, "GHOST.WRITE": true, "GHOST.DELETE": true,
	"TAPE.CREATE": true, "TAPE.WRITE": true, "TAPE.SEEK": true, "TAPE.DELETE": true,
	"SLICE.CREATE": true, "SLICE.APPEND": true, "SLICE.DELETE": true,
	"ROLLUPX.CREATE": true, "ROLLUPX.ADD": true, "ROLLUPX.DELETE": true,
	"SECRET.SET": true, "SECRET.DELETE": true, "SECRET.ROTATE": true,
	"CONFIG.SET": true, "CONFIG.DELETE": true, "CONFIG.NAMESPACE": true, "CONFIG.IMPORT": true,
	"TRIE.ADD": true, "TRIE.DELETE": true, "RING.CREATE": true, "RING.ADD": true, "RING.REMOVE": true,
	"ACTOR.CREATE": true, "ACTOR.DELETE": true, "ACTOR.SEND": true, "ACTOR.RECV": true, "ACTOR.CLEAR": true,
	"DAG.CREATE": true, "DAG.ADDNODE": true, "DAG.ADDEDGE": true, "DAG.DELETE": true,
	"VALIDATE.CREATE": true, "VALIDATE.DELETE": true, "VIEW.CREATE": true, "VIEW.DELETE": true,
	"STAGE.CREATE": true, "STAGE.DELETE": true, "STAGE.NEXT": true, "STAGE.PREV": true,
	"CONTEXT.CREATE": true, "CONTEXT.DELETE": true, "CONTEXT.SET": true,
	"CACHEX.CREATE": true, "CACHEX.DELETE": true, "CACHEX.SET": true, "STOREX.CREATE": true, "STOREX.DELETE": true, "STOREX.PUT": true,
	"RECORD.CREATE": true, "RECORD.ADD": true, "RECORD.DELETE": true, "ENTITY.CREATE": true, "ENTITY.DELETE": true, "ENTITY.SET": true,
	"PROFILE.CREATE": true, "PROFILE.DELETE": true, "PROFILE.SET": true,
	"COUNTERX2.CREATE": true, "COUNTERX2.INCR": true, "COUNTERX2.DECR": true, "LEVEL.CREATE": true, "LEVEL.DELETE": true, "LEVEL.SET": true,
	"PERMIT.GRANT": true, "PERMIT.REVOKE": true, "GRANT.CREATE": true, "GRANT.DELETE": true,
	"RELATION.CREATE": true, "RELATION.DELETE": true, "TIMER.CREATE": true, "TIMER.DELETE": true,
	"TOKEN.CREATE": true, "TOKEN.DELETE": true, "TOKEN.REFRESH": true,
	"POOLX.CREATE": true, "POOLX.DELETE": true, "POOLX.ACQUIRE": true, "POOLX.RELEASE": true,
	"BUFFERX.CREATE": true, "BUFFERX.WRITE": true, "BUFFERX.DELETE": true,
	"STREAMX.CREATE": true, "STREAMX.WRITE": true, "STREAMX.DELETE": true, "AUDITX.LOG": true,
	"INDEX.CREATE": true, "INDEX.DELETE": true, "INDEX.ADD": true,
	"PQ.CREATE": true, "PQ.PUSH": true, "PQ.POP": true, "PQ.CLEAR": true,
	"LRU.CREATE": true, "LRU.GET": true, "LRU.SET": true, "LRU.DEL": true, "LRU.CLEAR": true,
	"SLIDINGWINDOW.CREATE": true, "SLIDINGWINDOW.INCR": true, "SLIDINGWINDOW.RESET": true, "SLIDINGWINDOW.DELETE": true,
	"DEBOUNCE.SET": true, "DEBOUNCE.CALL": true, "DEBOUNCE.DELETE": true,
	"BULKHEAD.CREATE": true, "BULKHEAD.ACQUIRE": true, "BULKHEAD.RELEASE": true, "BULKHEAD.DELETE": true,
	"TELEMETRY.RECORD": true,
	"PROMISE.CREATE":   true, "PROMISE.RESOLVE": true, "PROMISE.REJECT": true,
	"FUTURE.CREATE": true, "FUTURE.COMPLETE": true, "FUTURE.CANCEL": true,
	"STREAMPROC.CREATE": true, "STREAMPROC.PUSH": true, "STREAMPROC.POP": true, "STREAMPROC.DELETE": true,
	"EVENTSOURCING.APPEND": true,
	"BACKPRESSURE.CREATE":  true, "BACKPRESSURE.CHECK": true,
	"THROTTLEX.CREATE": true, "THROTTLEX.CHECK": true,
	"DEBOUNCEX.CREATE": true, "DEBOUNCEX.CALL": true, "DEBOUNCEX.CANCEL": true, "DEBOUNCEX.FLUSH": true,
	"COALESCE.CREATE": true, "COALESCE.ADD": true, "COALESCE.CLEAR": true,
	"AGGREGATOR.CREATE": true, "AGGREGATOR.ADD": true, "AGGREGATOR.RESET": true,
	"WINDOWX.CREATE": true, "WINDOWX.ADD": true,
	"JOINX.CREATE": true, "JOINX.ADD": true, "JOINX.DELETE": true,
	"SHUFFLE.CREATE": true, "SHUFFLE.ADD": true, "SHUFFLE.GET": true,
	"PARTITIONX.CREATE": true, "PARTITIONX.ADD": true,
	"SPATIAL.CREATE": true, "SPATIAL.ADD": true, "SPATIAL.DELETE": true,
	"CHAIN.CREATE": true, "CHAIN.ADD": true,
	"ANALYTICS.INCR": true, "ANALYTICS.DECR": true, "ANALYTICS.CLEAR": true,
	"ROLLUP.CREATE": true, "ROLLUP.ADD": true, "ROLLUP.DELETE": true,
	"COOLDOWN.SET": true, "COOLDOWN.CHECK": true, "COOLDOWN.RESET": true, "COOLDOWN.DELETE": true,
	"QUOTA.SET": true, "QUOTA.CHECK": true, "QUOTA.USE": true, "QUOTA.RESET": true, "QUOTA.DELETE": true,
	"FEATURE.SET": true, "FEATURE.DEL": true, "FEATURE.INCR": true,
	"EMBEDDING.CREATE": true, "EMBEDDING.DELETE": true,
	"TENSOR.CREATE": true, "TENSOR.ADD": true, "TENSOR.RESHAPE": true, "TENSOR.DELETE": true,
	"DATASET.CREATE": true, "DATASET.ADD": true, "DATASET.DELETE": true,
	"MLXPERIMENT.CREATE": true, "MLXPERIMENT.LOG": true, "MLXPERIMENT.DELETE": true,
	"HYPERPARAM.SET": true, "HYPERPARAM.DELETE": true,
	"SAMPLE.CREATE": true, "SAMPLE.ADD": true, "SAMPLE.RESET": true,
	"HISTOGRAM.CREATE": true, "HISTOGRAM.ADD": true, "HISTOGRAM.RESET": true,
	"POOL.CREATE": true, "POOL.GET": true, "POOL.PUT": true, "POOL.CLEAR": true,
	"ARRAY.PUSH": true, "ARRAY.POP": true, "ARRAY.SHIFT": true, "ARRAY.UNSHIFT": true, "ARRAY.SPLICE": true,
	"ARRAY.REVERSE": true, "ARRAY.SORT": true, "ARRAY.UNIQUE": true, "ARRAY.MERGE": true,
	"OBJECT.FROMENTRIES": true, "OBJECT.MERGE": true, "OBJECT.PICK": true, "OBJECT.OMIT": true, "OBJECT.SET": true, "OBJECT.DELETE": true,
	"CACHE.LOCK": true, "CACHE.UNLOCK": true, "CACHE.REFRESH": true, "CACHE.BULKDEL": true, "CACHE.CLEAR": true,
	"CAPTCHA.GENERATE": true, "CAPTCHA.VERIFY": true,
	"SEQUENCE.NEXT": true, "SEQUENCE.RESET": true, "SEQUENCE.SET": true,
	"GRAPH.CREATE": true, "GRAPH.DELETE": true, "GRAPH.ADDNODE": true, "GRAPH.DELNODE": true, "GRAPH.ADDEDGE": true, "GRAPH.DELEDGE": true,
	"STATEM.CREATE": true, "STATEM.DELETE": true, "STATEM.ADDSTATE": true, "STATEM.ADDTRANS": true, "STATEM.TRIGGER": true, "STATEM.RESET": true,
	"CHAINED.SET": true, "CHAINED.DEL": true,
	"FLAG.CREATE": true, "FLAG.DELETE": true, "FLAG.ENABLE": true, "FLAG.DISABLE": true, "FLAG.TOGGLE": true, "FLAG.ADDVARIANT": true,
	"COUNTER.SET": true, "COUNTER.INCR": true, "COUNTER.DECR": true, "COUNTER.INCRBY": true, "COUNTER.DECRBY": true,
	"COUNTER.DELETE": true, "COUNTER.RESET": true, "COUNTER.RESETALL": true,
	"ID.CREATE": true, "ID.NEXT": true, "ID.NEXTN": true, "ID.SET": true, "ID.DELETE": true,
	"SLIDING.CREATE": true, "SLIDING.CHECK": true, "SLIDING.RESET": true, "SLIDING.DELETE": true,
	"BUCKETX.CREATE": true, "BUCKETX.TAKE": true, "BUCKETX.RETURN": true, "BUCKETX.REFILL": true, "BUCKETX.DELETE": true,
	"IDEMPOTENCY.SET": true, "IDEMPOTENCY.DELETE": true,
	"EXPERIMENT.CREATE": true, "EXPERIMENT.DELETE": true, "EXPERIMENT.ASSIGN": true, "EXPERIMENT.TRACK": true,
	"ROLLOUT.CREATE": true, "ROLLOUT.DELETE": true, "ROLLOUT.PERCENTAGE": true,
	"ALERT.CREATE": true, "ALERT.TRIGGER": true, "ALERT.ACKNOWLEDGE": true, "ALERT.RESOLVE": true,
	"COUNTERX.CREATE": true, "COUNTERX.INCR": true, "COUNTERX.DECR": true, "COUNTERX.RESET": true, "COUNTERX.DELETE": true,
	"GAUGE.CREATE": true, "GAUGE.SET": true, "GAUGE.INCR": true, "GAUGE.DECR": true, "GAUGE.DELETE": true,
	"TRACE.START": true, "TRACE.SPAN": true, "TRACE.END": true,
	"LOGX.WRITE": true, "LOGX.CLEAR": true,
	"APIKEY.CREATE": true, "APIKEY.VALIDATE": true, "APIKEY.REVOKE": true,
	"QUOTAX.CREATE": true, "QUOTAX.CHECK": true, "QUOTAX.RESET": true, "QUOTAX.DELETE": true,
	"METER.CREATE": true, "METER.RECORD": true, "METER.DELETE": true,
	"TENANT.CREATE": true, "TENANT.DELETE": true, "TENANT.CONFIG": true,
	"LEASE.CREATE": true, "LEASE.RENEW": true, "LEASE.REVOKE": true,
	"HEAP.PUSH": true, "HEAP.POP": true, "HEAP.DELETE": true,
	"BLOOMX.CREATE": true, "BLOOMX.ADD": true, "BLOOMX.DELETE": true,
	"SKETCH.CREATE": true, "SKETCH.UPDATE": true, "SKETCH.DELETE": true,
	"RINGBUFFER.CREATE": true, "RINGBUFFER.WRITE": true, "RINGBUFFER.DELETE": true,
	"WINDOW.CREATE": true, "WINDOW.ADD": true, "WINDOW.DELETE": true,
	"FREQ.CREATE": true, "FREQ.ADD": true, "FREQ.DELETE": true,
	"PARTITION.CREATE": true, "PARTITION.ADD": true, "PARTITION.DELETE": true,
	"VECTOR_CLOCK.CREATE": true, "VECTOR_CLOCK.INCREMENT": true, "VECTOR_CLOCK.MERGE": true,
	"JSON.SET": true, "JSON.DEL": true, "JSON.FORGET": true, "JSON.MSET": true, "JSON.MERGE": true,
	"JSON.NUMINCRBY": true, "JSON.NUMMULTBY": true, "JSON.NUMPOWBY": true, "JSON.TOGGLE": true, "JSON.CLEAR": true,
	"JSON.ARRAPPEND": true, "JSON.ARRINSERT": true, "JSON.ARRPOP": true, "JSON.ARRTRIM": true, "JSON.STRAPPEND": true,
	"TS.ADD": true, "TS.CREATE": true, "TS.DEL": true, "TS.ALTER": true,
	"TS.INCRBY": true, "TS.DECRBY": true, "TS.MADD": true, "TS.CREATERULE": true, "TS.DELETERULE": true,
	"BF.RESERVE": true, "BF.ADD": true, "BF.MADD": true, "BF.INSERT": true,
	"CF.RESERVE": true, "CF.ADD": true, "CF.ADDNX": true, "CF.INSERT": true, "CF.INSERTNX": true, "CF.DEL": true,
	"BF.LOADCHUNK": true, "CF.LOADCHUNK": true, "CF.COMPACT": true,
	"CMS.INITBYDIM": true, "CMS.INITBYPROB": true, "CMS.INCRBY": true, "CMS.MERGE": true,
	"TOPK.RESERVE": true, "TOPK.ADD": true, "TOPK.INCRBY": true,
	"TDIGEST.CREATE": true, "TDIGEST.ADD": true, "TDIGEST.RESET": true, "TDIGEST.MERGE": true,
	"FT.CREATE": true, "FT.DROPINDEX": true, "FT.ADD": true, "FT.SAFEADD": true, "FT.DEL": true, "FT.ALTER": true, "FT.SUGADD": true, "FT.SUGDEL": true, "FT.SYNUPDATE": true, "FT.DICTADD": true, "FT.DICTDEL": true, "FT.DROP": true, "FT._CREATEIFNX": true, "FT._ALTERIFNX": true, "FT._DROPIFX": true,
	"FT._DROPINDEXIFX": true, "FT._ALIASADDIFNX": true, "FT._ALIASDELIFX": true,
	"FT.ALIASADD": true, "FT.ALIASDEL": true, "FT.ALIASUPDATE": true,
}

// persistedCommand reports whether cmd is appended to the AOF. Besides the
// writeCommands, that is the SCRIPT and FUNCTION subcommands that change the
// script cache or the function libraries: EVALSHA and FCALL are persisted as
// themselves, so they replay only if the script or library they name is
// restored before them (and a flush must be replayed so a later failed call
// stays failed).
func persistedCommand(cmd string, args [][]byte) bool {
	return traitsOfName(cmd).has(ntWrite) || scriptPersisted(cmd, args)
}

// scriptPersisted reports whether a SCRIPT or FUNCTION subcommand changes
// what is persisted.
func scriptPersisted(cmd string, args [][]byte) bool {
	if len(args) == 0 || (cmd != "SCRIPT" && cmd != "FUNCTION" && cmd != "HIMPORT" && cmd != "BLESS") {
		return false
	}
	sub := strings.ToUpper(string(args[0]))
	switch cmd {
	case "HIMPORT":
		// HIMPORT SET writes a key (and goes out as RESTORE); the other
		// subcommands change only the connection's fieldsets.
		return sub == "SET"
	case "BLESS":
		// BLESS SET and CLEAR change a key's flag; GET and SCAN read.
		return sub == "SET" || sub == "CLEAR"
	case "SCRIPT":
		return sub == "LOAD" || sub == "FLUSH"
	case "FUNCTION":
		return sub == "LOAD" || sub == "CREATE" || sub == "DELETE" || sub == "FLUSH" || sub == "RESTORE"
	}
	return false
}

type Server struct {
	acceptWG sync.WaitGroup
	// loops run the commands of plain connections; nil without them.
	loops         *eventLoops
	listenTCP     func(string, string) (net.Listener, error)
	lifecycleMu   sync.Mutex
	started       bool
	startFailed   bool
	stopped       bool
	stopErr       error
	dataDirectory string
	dataLease     *persistence.DataDirectoryLock
	cfg           *config.Config
	listener      net.Listener
	router        *command.Router
	store         *store.Store
	httpServer    *HTTPServer
	pluginMgr     *plugin.Manager
	metricsPlugin *metrics.MetricsPlugin
	metricsServer *http.Server
	// aofW is the AOF writer, nil while the AOF is off; CONFIG SET
	// appendonly switches it while the server runs, so it is read through
	// aof().
	aofW atomic.Pointer[persistence.AOFWriter]
	// aofWanted is the AOF state CONFIG SET appendonly last asked for, and
	// aofPolicy the appendfsync policy; aofToggleMu runs switches and
	// rewrites one at a time.
	aofWanted   atomic.Bool
	aofPolicy   atomic.Int32
	aofToggleMu sync.Mutex
	conns       sync.Map
	connID      atomic.Int64
	connCount   atomic.Int64
	stopping    atomic.Bool
	stopCh      chan struct{}
	wg          sync.WaitGroup
	// sentinelCancel stops the Sentinel peer listener started in Start().
	sentinelCancel context.CancelFunc
	// dbs holds the numbered databases; database 0 starts out as store.
	dbs *store.Databases
	// repl is the replication state: master side and master link.
	repl *replication.Manager
	// gate orders every write with its propagation to the AOF and the
	// replicas, and lets a full resync snapshot the data between writes.
	gate       writeGate
	snapshotMu sync.Mutex
	backup     *backupManager
	slotMoves  *slotMover
	// fanout sends the cluster-wide tag commands to the other masters.
	fanout            *tagFanout
	snapshotWG        sync.WaitGroup
	snapshotRunning   bool
	snapshotClosing   bool
	snapshotLastTime  int64
	snapshotLastError error
	// snapshotStarted, snapshotTook and rdbSaves are what INFO persistence
	// reports about saves; snapshotTook is -1 before the first one.
	snapshotStarted time.Time
	snapshotTook    time.Duration
	rdbSaves        int64
	// rdbConsecutiveFailures is INFO's rdb_saves_consecutive_failures: the
	// snapshots that failed since the last that succeeded.
	rdbConsecutiveFailures int64
	// snapshotLastAt is when the last successful save started, which the
	// save rules measure from.
	snapshotLastAt time.Time
	// saveRules are the save rules in effect, which CONFIG SET save
	// changes; snapshotReset wakes the loop to pick them up.
	saveRules     atomic.Pointer[[]saveRule]
	snapshotReset chan struct{}
	snapshotWrite func(*persistence.RDBParts) error
	// The AOF rewrite state is guarded by snapshotMu.
	aofRewriteRunning    bool
	aofRewriteLastError  error
	aofRewriteBase       int64
	aofRewrites          int64
	aofRewriteStarted    time.Time
	aofRewriteTook       time.Duration
	aofRewriteFailures   int64
	aofRewriteMinSize    atomic.Int64
	aofRewritePercentage atomic.Int64
	// maxClients and idleTimeout are the live values of maxclients and
	// timeout, which CONFIG SET can change while clients are connected.
	maxClients  atomic.Int64
	idleTimeout atomic.Int64
	// runID, startedAt, rates and rejectedConns feed INFO.
	runID         string
	startedAt     time.Time
	rates         rateSampler
	rejectedConns atomic.Int64
	// tracker implements CLIENT TRACKING.
	tracker *tracker
	// pause implements CLIENT PAUSE.
	pause pauseState
	// monitor holds the MONITOR connections.
	monitor monitors
	// shutdownCh is closed by SHUTDOWN; see ShutdownRequested.
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

func New(cfg *config.Config) (result *Server, retErr error) {
	var lease *persistence.DataDirectoryLock
	if cfg.Persistence.Enabled {
		var err error
		lease, err = persistence.LockDataDirectory(cfg.Persistence.DataDir)
		if err != nil {
			return nil, err
		}
	}
	var s *Server
	defer func() {
		if result == nil {
			if s != nil && s.httpServer != nil {
				s.httpServer.cancel()
			}
			if lease != nil {
				retErr = errors.Join(retErr, lease.Close())
			}
		}
	}()

	s = &Server{
		cfg:    cfg,
		store:  store.NewStore(),
		router: command.NewRouter(),
		stopCh: make(chan struct{}),

		snapshotTook:   -1,
		aofRewriteTook: -1,
	}
	s.backup = newBackupManager(s)
	s.slotMoves = newSlotMover(s)

	s.dataLease = lease
	if lease != nil {
		s.dataDirectory = lease.Directory()
	}

	if cfg.Cluster.Enabled {
		if err := s.openCluster(); err != nil {
			return nil, err
		}
	}

	s.router.SetFunctionRegistry(command.NewFunctionRegistry(s.store))
	s.router.SetSearchIndexes(search.NewIndexManager())

	// The plugin manager exists unconditionally: command hooks and store
	// event hooks (evict/expire/tag-invalidate) dispatch to whatever is
	// registered; an empty manager is a no-op.
	s.pluginMgr = plugin.NewManager()

	// Wire the metrics plugin (command hooks + standalone Prometheus endpoint)
	// when enabled; see config: plugins.metrics.{enabled,port,path}.
	if cfg.Plugins.Metrics.Enabled {
		s.metricsPlugin = metrics.New(true)
		if err := s.pluginMgr.Register(s.metricsPlugin); err != nil {
			return nil, err
		}
	}

	// Bridge the store's lifecycle events (eviction, expiry, tag
	// invalidation) to the registered plugin consumers.
	s.store.SetHooks(s.withFieldExpiryHooks(s.storeHooks()))

	// Slow log: honor the configured enabled flag, threshold, and size.
	store.GlobalSlowLog.SetEnabled(cfg.Plugins.SlowLog.Enabled)
	if d, err := time.ParseDuration(cfg.Plugins.SlowLog.Threshold); err == nil && d >= 0 {
		store.GlobalSlowLog.SetThreshold(d)
	}
	if cfg.Plugins.SlowLog.MaxEntries > 0 {
		store.GlobalSlowLog.MaxSize = cfg.Plugins.SlowLog.MaxEntries
	}

	// Memory tracking is always configured, so CONFIG SET maxmemory can
	// impose a limit at runtime; a zero limit tracks usage without enforcing.
	maxMem, err := config.ParseMemorySize(cfg.Memory.MaxMemory)
	if err != nil || maxMem < 0 {
		maxMem = 0
	}
	policy, ok := store.ParseEvictionPolicy(cfg.Memory.EvictionPolicy)
	if !ok {
		policy = store.EvictionAllKeysLRU
	}
	s.store.ConfigureMemory(maxMem, policy, cfg.Memory.WarningPct, cfg.Memory.CriticalPct, cfg.Memory.SampleSize)
	applyGoMemoryLimit(maxMem)
	if maxMem > 0 {
		logger.Info().
			Int64("max_memory_bytes", maxMem).
			Str("eviction_policy", policy.String()).
			Msg("memory limits configured")
	}

	command.RegisterStringCommands(s.router)
	command.RegisterServerCommands(s.router)
	command.RegisterKeyCommands(s.router)
	command.RegisterHashCommands(s.router)
	command.RegisterListCommands(s.router)
	command.RegisterSetCommands(s.router)
	command.RegisterTagCommands(s.router)
	command.RegisterNamespaceCommands(s.router)
	command.RegisterClusterCommands(s.router)
	command.RegisterClientCommands(s.router)
	command.RegisterConfigCommands(s.router)
	command.RegisterTransactionCommands(s.router)
	command.RegisterSortedSetCommands(s.router)
	command.RegisterPubSubCommands(s.router)
	command.RegisterBitmapCommands(s.router)
	command.RegisterHyperLogLogCommands(s.router)
	command.RegisterStreamCommands(s.router)
	command.RegisterGeoCommands(s.router)
	command.RegisterScriptCommands(s.router)
	command.RegisterDebugCommands(s.router)
	command.RegisterCacheCommands(s.router)
	command.RegisterFunctionCommands(s.router)
	command.RegisterModuleCommands(s.router)
	command.RegisterSentinelCommands(s.router)
	// Feed the loaded `sentinel` config section into the command layer, which
	// builds the singleton lazily on the first SENTINEL command. Without this
	// the values in config.Sentinel would never reach a Sentinel instance.
	command.ConfigureSentinel(sentinel.Config{
		ID:           cfg.Sentinel.ID,
		Addr:         cfg.Sentinel.Addr,
		Port:         cfg.Sentinel.Port,
		Quorum:       cfg.Sentinel.Quorum,
		DownAfter:    cfg.Sentinel.DownAfterDuration(),
		FailoverTime: cfg.Sentinel.FailoverTimeDuration(),
		Seeds:        cfg.Sentinel.Seeds,
	})
	command.RegisterJSONCommands(s.router)
	command.RegisterTSCommands(s.router)
	command.RegisterSearchCommands(s.router)
	command.RegisterSuggestCommands(s.router)
	command.RegisterProbabilisticCommands(s.router)
	command.RegisterRedisBloomChunkCommands(s.router)
	command.RegisterVectorSetCommands(s.router)
	command.RegisterArrayCommands(s.router)
	command.RegisterHImportCommands(s.router)
	command.RegisterBackupCommands(s.router)
	command.RegisterGraphCommands(s.router)
	command.RegisterDigestCommands(s.router)
	command.RegisterUtilityCommands(s.router)
	command.RegisterMonitoringCommands(s.router)
	command.RegisterCacheWarmingCommands(s.router)
	command.RegisterStatsCommands(s.router)
	command.RegisterSchedulerCommands(s.router)
	command.RegisterEventCommands(s.router)
	command.RegisterUtilityExtCommands(s.router)
	command.RegisterTemplateCommands(s.router)
	command.RegisterWorkflowCommands(s.router)
	command.RegisterDataStructuresCommands(s.router)
	command.RegisterEncodingCommands(s.router)
	command.RegisterActorCommands(s.router)
	command.RegisterMVCCCommands(s.router)
	command.RegisterIntegrationCommands(s.router)
	command.RegisterExtendedCommands(s.router)
	command.RegisterMoreCommands(s.router)
	command.RegisterExtraCommands(s.router)
	command.RegisterAdvancedCommands2(s.router)
	command.RegisterResilienceCommands(s.router)
	command.RegisterMLCommands(s.router)
	for name := range s.router.Commands() {
		if !command.ExtensionCommandEnabled(name, s.extensionCommands()) {
			s.router.Unregister(name)
		}
	}
	names := make([]string, 0, 1300)
	for name := range s.router.Commands() {
		names = append(names, name)
	}
	resp.InternCommandNames(names, command.LendsArgs)
	shareNameTraits(names)

	// Database 0 is s.store; the others are created on first use and share
	// its Pub/Sub hub, memory tracker and hooks, configured above.
	s.dbs = store.NewDatabases(s.store, cfg.Server.Databases)
	notifyFlags, ok := store.ParseNotifyFlags(cfg.Server.NotifyKeyspaceEvents)
	if !ok {
		return nil, fmt.Errorf("invalid notify_keyspace_events %q", cfg.Server.NotifyKeyspaceEvents)
	}
	s.store.SetNotifyFlags(notifyFlags)
	s.maxClients.Store(int64(cfg.Server.MaxConnections))
	s.idleTimeout.Store(int64(cfg.Server.ReadTimeoutDuration()))
	if cfg.Replication.IsReplica() {
		s.dbs.SetPassiveExpiry(true)
	}

	if err := s.newReplication(cfg); err != nil {
		return nil, err
	}

	if cfg.Server.RequirePass != "" {
		s.router.SetRequirePass(cfg.Server.RequirePass)
	}

	if cfg.HTTP.Enabled {
		bind := cfg.HTTP.Bind
		if bind == "" {
			bind = cfg.Server.Bind
		}
		// An unparsable window falls back to the one-minute default.
		window, err := time.ParseDuration(cfg.HTTP.RateWindow)
		if err != nil {
			window = 0
		}
		httpCfg := &HTTPConfig{
			Enabled:    cfg.HTTP.Enabled,
			Bind:       bind,
			Port:       cfg.HTTP.Port,
			Password:   cfg.HTTP.Password,
			CORSOrigin: cfg.HTTP.CORSOrigin,
			RateLimit:  cfg.HTTP.RateLimit,
			RateWindow: window,
			Protected:  cfg.Server.ProtectedMode,
		}
		s.httpServer = NewHTTPServer(s.store, s.router, httpCfg)
		s.httpServer.dbs = s.dbs
		s.httpServer.connCount = func() int64 { return s.connCount.Load() }
		s.httpServer.srv = s
	}

	// Configure AOF persistence
	s.aofPolicy.Store(int32(persistence.SyncPolicyFromString(cfg.Persistence.AOFSync)))
	aofFound := false
	legacyAOF := false
	if cfg.Persistence.Enabled && cfg.Persistence.AOF {
		dataDir := s.persistenceDirectory()
		if err := os.MkdirAll(dataDir, 0755); err != nil {
			return nil, err
		}
		aofCfg := persistence.AOFConfig{
			Enabled:    true,
			Filename:   "appendonly.aof",
			DataDir:    dataDir,
			SyncPolicy: persistence.SyncPolicyFromString(cfg.Persistence.AOFSync),
		}
		s.aofW.Store(persistence.NewAOFWriter(aofCfg))
		s.aofWanted.Store(true)

		// Load existing AOF data. A torn tail left by a crash is cut off so
		// the next append does not land after it; anything else that fails to
		// parse is corruption, and starting empty would hide the loss while
		// new writes went on being appended to the unreadable file.
		aofPath := filepath.Join(dataDir, "appendonly.aof")
		if info, err := os.Stat(aofPath); err == nil {
			aofFound = true
			preamble, err := s.loadAOFPreamble(aofPath)
			if err != nil {
				return nil, err
			}
			reader := persistence.NewAOFReader()
			commands, valid, err := reader.LoadValidFrom(aofPath, preamble)
			if err != nil {
				return nil, fmt.Errorf("AOF %s is corrupt: %w", aofPath, err)
			}
			if len(commands) > 0 {
				lastDB, err := s.replayAOF(commands, reader.Version == persistence.AOFVersion || preamble > 0)
				if err != nil {
					return nil, fmt.Errorf("replay AOF %s: %w", aofPath, err)
				}
				// Appends continue where the file left off, so the writer
				// starts in the database the replay ended in.
				s.aof().SetCurrentDB(lastDB)
				if tracker := s.store.MemoryTracker(); tracker != nil && tracker.Max() > 0 && tracker.Usage() > tracker.Max() {
					return nil, errors.New("AOF loaded dataset exceeds maxmemory")
				}
				logger.Info().Int("commands", len(commands)).Msg("AOF data restored")
			}
			if valid < info.Size() {
				logger.Warn().
					Int64("size", info.Size()).
					Int64("valid", valid).
					Msg("AOF ends with an incomplete command, truncating it")
				if err := truncateRecoveredAOF(aofPath, valid); err != nil {
					return nil, fmt.Errorf("truncate AOF %s: %w", aofPath, err)
				}
			}
			legacyAOF = reader.Version == 0 && valid > 0 || preamble > 0
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("stat AOF: %w", err)
		} else if found, err := s.loadRedisMultiPartAOF(dataDir); err != nil {
			return nil, err
		} else if found {
			// The dataset Redis left is written to CacheStorm's own AOF
			// below; Redis' files stay as they are.
			aofFound, legacyAOF = true, true
			if tracker := s.store.MemoryTracker(); tracker != nil && tracker.Max() > 0 && tracker.Usage() > tracker.Max() {
				return nil, errors.New("AOF loaded dataset exceeds maxmemory")
			}
		}

		if err := s.loadReplicationState(dataDir); err != nil {
			return nil, err
		}
		if legacyAOF {
			if cfg.Replication.IsReplica() {
				s.repl.MarkLocalWrite()
			}
			src, err := s.persistenceSource(s.dbs)
			if err != nil {
				return nil, err
			}
			if err := s.aof().Rewrite(src); err != nil {
				return nil, fmt.Errorf("upgrade legacy AOF: %w", err)
			}
		}
	}

	if err := s.configureSnapshots(!aofFound); err != nil {
		return nil, err
	}
	if err := s.configureAOFRewrite(); err != nil {
		return nil, err
	}
	if err := s.verifyClusterData(); err != nil {
		return nil, err
	}
	s.router.SetConfigHooks(s.configHooks())
	s.runID = newRunID()
	s.startedAt = time.Now()
	s.router.SetServerStatus(s.serverStatus)
	s.tracker = newTracker()
	s.router.SetTrackingHooks(s.tracker.hooks(s))
	s.router.SetClientHooks(s.clientHooks())
	s.shutdownCh = make(chan struct{})
	s.router.SetShutdownHook(s.requestShutdown)
	s.router.SetScriptMonitor(s.feedScriptCall)
	s.router.SetWaitAOFHook(s.waitAOF)
	s.router.SetBackupController(s.backup)

	s.installCommitHooks()

	return s, nil
}

// installCommitHooks hands every write the router executes to the AOF, when
// it is on, and to the replication stream. While the AOF is on a write is
// checked first and its reply held until it is appended; CONFIG SET
// appendonly installs them again when it switches the AOF.
func (s *Server) installCommitHooks() {
	var checkPersistence func(string, [][]byte) error
	if s.aof() != nil {
		checkPersistence = func(_ string, _ [][]byte) error { return s.persistenceError() }
	}
	s.router.SetCommitHooks(checkPersistence, func(ctx *command.Context, db int, cmd string, args [][]byte) error {
		upperCmd := command.CanonicalName(cmd)
		if !traitsOfName(upperCmd).has(ntWrite) && !scriptPersisted(upperCmd, args) {
			return nil
		}
		s.invalidateTracked(ctx.ClientID, upperCmd, args)
		if !ctx.FromMaster && upperCmd != "PFCOUNT" {
			s.repl.MarkLocalWrite()
		}
		if aof := s.aof(); aof != nil {
			if err := aof.AppendDB(db, upperCmd, args); err != nil {
				logger.Error().Err(err).Str("cmd", cmd).Msg("AOF append failed")
				return errAOFUnavailable
			}
			if err := s.commitAOF(aof, ctx.DeferSync); err != nil {
				return err
			}
		}
		if b := s.backup.recorder(); b != nil {
			b.Append(db, upperCmd, args)
		}
		s.cancelSlotMigrationOnFlush(db, upperCmd)
		ctx.AddSlotBytesOut(s.repl.Feed(db, upperCmd, args))
		return nil
	},

		// EXEC runs its queue outside the per-command hook; its writes are
		// recorded here as one MULTI ... EXEC block, as are a script's effects.
		func(ctx *command.Context, cmds []command.ExecutedCommand) error {
			writes := make([]command.ExecutedCommand, 0, len(cmds))
			for _, c := range cmds {
				upperCmd := strings.ToUpper(c.Name)
				if persistedCommand(upperCmd, c.Args) {
					writes = append(writes, command.ExecutedCommand{Name: upperCmd, Args: c.Args, DB: c.DB})
					s.invalidateTracked(ctx.ClientID, upperCmd, c.Args)
				}
			}
			if len(writes) == 0 {
				return nil
			}
			if !ctx.FromMaster && hasLogicalWrites(writes) {
				s.repl.MarkLocalWrite()
			}
			if aof := s.aof(); aof != nil {
				aofWrites := make([]persistence.Command, len(writes))
				for i, c := range writes {
					aofWrites[i] = persistence.Command{Name: c.Name, Args: c.Args, DB: c.DB}
				}
				if err := aof.AppendTransaction(aofWrites); err != nil {
					logger.Error().Err(err).Msg("AOF transaction append failed")
					return errAOFUnavailable
				}
				if err := s.commitAOF(aof, ctx.DeferSync); err != nil {
					return err
				}
			}
			if b := s.backup.recorder(); b != nil {
				cmds := make([]persistence.Command, len(writes))
				for i, c := range writes {
					cmds[i] = persistence.Command{Name: c.Name, Args: c.Args, DB: c.DB}
				}
				b.AppendTransaction(cmds)
			}
			ctx.AddSlotBytesOut(s.repl.FeedTransaction(writes))
			return nil
		})
}

// aof returns the AOF writer, nil while the AOF is off.
func (s *Server) aof() *persistence.AOFWriter {
	if s == nil {
		return nil
	}
	return s.aofW.Load()
}

func (s *Server) Start(_ context.Context) (retErr error) {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.stopping.Load() || s.startFailed {
		return errors.New("server cannot start after shutdown or failed persistent startup; construct a new server")
	}
	if s.started {
		return errors.New("server is already started")
	}
	startupComplete := false
	defer func() {
		if !startupComplete && s.dataLease != nil {
			s.stopSnapshots()
			s.repl.Stop()
			s.dbs.StopExpiry()
			s.startFailed = true
			retErr = errors.Join(retErr, s.dataLease.Close())
			s.dataLease = nil
		}
	}()
	// Start AOF writer if configured
	if aof := s.aof(); aof != nil {
		if err := aof.Start(); err != nil {
			return err
		}
		defer func() {
			if !startupComplete {
				retErr = errors.Join(retErr, aof.StopWithError())
			}
		}()
	}

	addr := net.JoinHostPort(s.cfg.Server.Bind, strconv.Itoa(s.cfg.Server.Port))

	var listener net.Listener
	var err error

	if s.cfg.Server.TLSCertFile != "" && s.cfg.Server.TLSKeyFile != "" {
		tlsCfg, tlsErr := serverTLSConfig(&s.cfg.Server)
		if tlsErr != nil {
			return tlsErr
		}
		listener, err = tls.Listen("tcp", addr, tlsCfg)
		if err != nil {
			return err
		}
		logger.Info().Str("addr", addr).Msg("CacheStorm server started (TLS)")
	} else {
		listen := s.listenTCP
		if listen == nil {
			listen = net.Listen
		}
		listener, err = listen("tcp", addr)
		if err != nil {
			return err
		}
		logger.Info().Str("addr", addr).Msg("CacheStorm server started")
	}

	s.listener = listener
	s.router.SetPort(s.ListeningPort())
	if err := s.announceCluster(); err != nil {
		listener.Close()
		return fmt.Errorf("cluster: %w", err)
	}
	if s.router.Cluster() != nil {
		go s.slotMoves.run(s.stopCh)
	}
	defer func() {
		if !startupComplete {
			s.stopClusterBus()
		}
	}()

	// Active expiration: remove expired keys without requiring reads.
	s.dbs.StartExpiry()
	s.wg.Go(func() { s.dbs.CoolLoop(s.stopCh) })

	// The CPU samples slow commands are measured against, ten a second.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		store.GlobalSlowLog.SampleCPU()
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
				store.GlobalSlowLog.SampleCPU()
			}
		}
	}()

	s.repl.Start()
	if rc := s.cfg.Replication; rc.IsReplica() {
		if err := s.repl.ReplicaOf(rc.MasterHost, rc.MasterPort); err != nil {
			listener.Close()
			s.repl.Stop()
			return fmt.Errorf("replication: %w", err)
		}
	}

	s.loops = newEventLoops(s.cfg.Server.EventLoops)
	s.acceptWG.Add(1)
	go func() {
		defer s.acceptWG.Done()
		s.acceptLoop()
	}()

	if s.httpServer != nil {
		go func() {
			defer logger.RecoverPanic("http-server")
			logger.Info().
				Int("port", s.cfg.HTTP.Port).
				Msg("HTTP admin server started")
			if err := s.httpServer.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error().Err(err).Msg("HTTP server error")
			}
		}()
	}

	if s.metricsPlugin != nil {
		s.startMetricsServer()
	}

	if s.cfg.Sentinel.Enabled {
		s.startSentinel()
	}

	s.startSnapshotLoop()
	s.startAOFRewriteLoop()
	s.startRateSampler()
	s.startHeapFeedback()
	s.startIdleTrim()

	startupComplete = true
	s.started = true
	return nil
}

// startMetricsServer serves the metrics plugin's Prometheus exposition on
// the configured plugins.metrics.{port,path} and keeps its gauges current.
func (s *Server) startMetricsServer() {
	mux := http.NewServeMux()
	started := time.Now()
	mux.HandleFunc(s.cfg.Plugins.Metrics.Path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writePrometheusMetrics(w, readServerMetrics(s.dbs, s.store, s.connCount.Load(), started))
	})

	s.metricsServer = &http.Server{
		Addr:    net.JoinHostPort(s.cfg.Server.Bind, strconv.Itoa(s.cfg.Plugins.Metrics.Port)),
		Handler: mux,
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer logger.RecoverPanic("metrics-server")
		logger.Info().
			Int("port", s.cfg.Plugins.Metrics.Port).
			Str("path", s.cfg.Plugins.Metrics.Path).
			Msg("metrics server started")
		if err := s.metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error().Err(err).Msg("metrics server error")
		}
	}()

	// Refresh the advertised counters and gauges periodically.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
				s.updateMetricsGauges()
			}
		}
	}()
}

// updateMetricsGauges pushes current store and connection counters into the
// metrics plugin so the Prometheus exposition reflects live state.
func (s *Server) updateMetricsGauges() {
	s.metricsPlugin.SetKeysTotal(s.dbs.KeyCount())
	s.metricsPlugin.SetMemoryBytes(s.dbs.MemUsage())
	s.metricsPlugin.SetConnectedClients(s.connCount.Load())
	s.metricsPlugin.SetHitCount(store.GlobalMetrics.TotalHits.Load())
	s.metricsPlugin.SetMissCount(store.GlobalMetrics.TotalMisses.Load())
	s.metricsPlugin.SetEvictedCount(store.GlobalMetrics.TotalEvictions.Load())
	s.metricsPlugin.SetExpiredCount(store.GlobalMetrics.TotalExpirations.Load())
	t := s.dbs.TagStats()
	s.metricsPlugin.SetTagStats(t.Tags, t.Members, t.Invalidations, t.InvalidatedKeys)
}

func (s *Server) acceptLoop() {
	// backoff paces retries after a failed Accept. A persistent failure such
	// as running out of file descriptors returns at once on every call, so
	// retrying immediately spun a core and flooded the log.
	var backoff time.Duration
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		conn, err := s.listener.Accept()
		if err != nil {
			if s.stopping.Load() {
				return
			}
			if backoff == 0 {
				backoff = 5 * time.Millisecond
			} else if backoff *= 2; backoff > time.Second {
				backoff = time.Second
			}
			logger.Error().Err(err).Dur("retry_in", backoff).Msg("accept error")
			select {
			case <-s.stopCh:
				return
			case <-time.After(backoff):
			}
			continue
		}
		backoff = 0

		// Enforce MaxConnections. Redis tells the client why it is refused.
		maxConns := s.maxClients.Load()
		if maxConns > 0 && s.connCount.Load() >= maxConns {
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			s.rejectedConns.Add(1)
			if _, err := conn.Write([]byte("-ERR max number of clients reached\r\n")); err != nil {
				logger.Debug().Err(err).Msg("refused connection closed before the error was sent")
			}
			conn.Close()
			continue
		}

		if s.cfg.Server.ProtectedMode && s.router.RequirePass() == "" && !isLoopbackAddr(conn.RemoteAddr().String()) {
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err := conn.Write([]byte("-DENIED " + protectedModeMessage + "\r\n")); err != nil {
				logger.Debug().Err(err).Msg("refused connection closed before the error was sent")
			}
			conn.Close()
			continue
		}

		connID := s.connID.Add(1)
		s.connCount.Add(1)
		store.GlobalMetrics.RecordConnection()
		c := newConnection(connID, conn, s.store, s.router, s.pluginMgr, connectionOptions{
			keepAlive:       time.Duration(s.cfg.Server.TCPKeepAlive) * time.Second,
			readBufferSize:  s.cfg.Server.ReadBufferSize,
			writeBufferSize: s.cfg.Server.WriteBufferSize,
		})
		c.dbs = s.dbs
		c.srv = s
		c.sink.beforeWrite = func() error {
			if aof := s.aof(); aof != nil && aof.Unsynced(aof.Appended()) {
				c.detachLoop()
			}
			return s.writeOutAOF()
		}
		c.sink.unsynced = func(mark int64) bool {
			aof := s.aof()
			return aof != nil && aof.Unsynced(mark)
		}

		// Apply configured timeouts
		if wt := s.cfg.Server.WriteTimeoutDuration(); wt > 0 {
			c.writeTimeout = wt
		}

		onEnd := func() {
			store.GlobalMetrics.RecordDisconnection()
			s.connCount.Add(-1)
			s.conns.Delete(connID)
			s.wg.Done()
		}
		onLoop := s.loops.adopt(c, onEnd)
		s.conns.Store(connID, c)
		s.wg.Add(1)
		if onLoop {
			c.loop.start()
			continue
		}
		go func() {
			defer onEnd()
			c.Handle()
		}()
	}
}

// startSentinel launches the Sentinel monitor and gossip loops and listens for
// Sentinel peer traffic (SENTINEL MONITOR, PING, INFO from other sentinels) on
// the configured sentinel port. Serve blocks, so it runs on its own goroutine
// and closes its listener when its context is cancelled in Stop(). A bind
// failure is logged rather than fatal: the data server works without peer
// gossip.
func (s *Server) startSentinel() {
	logger.Warn().Msg("the built-in sentinel role is experimental: it tracks masters but does not reconfigure servers on failover; use Redis Sentinel for automatic failover")
	if err := command.StartSentinel(); err != nil {
		logger.Warn().Err(err).Msg("sentinel not started")
	}
	sentinelCtx, sentinelCancel := context.WithCancel(context.Background())
	s.sentinelCancel = sentinelCancel
	go func() {
		defer logger.RecoverPanic("sentinel-serve")
		// Serve only returns when the listener dies: either a bind failure or
		// the Accept error raised when shutdown closes it. Either way, log it.
		logger.Warn().Err(command.ServeSentinel(sentinelCtx)).Msg("sentinel peer listener stopped")
	}()
}

func (s *Server) Stop(ctx context.Context) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.stopped {
		return s.stopErr
	}
	defer func() { s.stopped = true }()
	s.stopping.Store(true)
	close(s.stopCh)
	s.backup.stop()
	s.slotMoves.stop()
	if s.fanout != nil {
		s.fanout.close()
	}

	// 1. Stop accepting new connections
	if s.listener != nil {
		s.listener.Close()
	}
	s.acceptWG.Wait()
	logger.Info().Msg("stopped accepting new connections")
	s.stopClusterBus()

	// 1a. Stop replication: the master link and every attached replica, so
	// no write arrives from the master while the server drains.
	s.repl.Stop()

	// 1b. Stop the Sentinel monitor and gossip loops. Stop joins both via
	// wg.Wait, so they cannot outlive the server.
	command.StopSentinel()

	// 1c. Close the Sentinel peer listener so Serve returns and its port is
	// released before the server goes away.
	if s.sentinelCancel != nil {
		s.sentinelCancel()
	}

	// 2. Stop HTTP server
	var httpShutdownErr error
	if s.httpServer != nil {
		if err := s.httpServer.Stop(); err != nil {
			httpShutdownErr = err
			logger.Error().Err(err).Msg("HTTP server stop error")
		}
	}

	// 2b. Stop the metrics endpoint and plugins
	if s.metricsServer != nil {
		metricsCtx, metricsCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := s.metricsServer.Shutdown(metricsCtx); err != nil {
			logger.Error().Err(err).Msg("metrics server stop error")
		}
		metricsCancel()
	}
	if s.pluginMgr != nil {
		if err := s.pluginMgr.CloseAll(); err != nil {
			logger.Error().Err(err).Msg("plugin close error")
		}
	}

	// Stop active expiration with the server.
	s.dbs.StopExpiry()

	// 3. Let every connection finish the command it is running, then close.
	// Idle clients would otherwise hold the drain for its whole timeout.
	s.conns.Range(func(_, value any) bool {
		if c, ok := value.(*Connection); ok {
			c.Drain()
		}
		return true
	})

	// Wait for in-flight requests to complete (with timeout)
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	drainTimeout := 10 * time.Second
	drainCtx, drainCancel := context.WithTimeout(ctx, drainTimeout)
	defer drainCancel()

	drained := false
	select {
	case <-done:
		drained = true
		logger.Info().Msg("all connections drained gracefully")
	case <-drainCtx.Done():
		// 4. Force close remaining connections after drain timeout
		logger.Warn().Msg("drain timeout reached, force closing connections")
		s.conns.Range(func(_, value any) bool {
			if c, ok := value.(*Connection); ok {
				c.Close()
			}
			return true
		})

		// Fresh context: parent ctx is already expired (that's why we're here), so a new base is needed
		forceCtx, forceCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer forceCancel()
		select {
		case <-done:
			drained = true
		case <-forceCtx.Done():
			logger.Error().Msg("some connections did not close cleanly")
		}
	}

	s.stopSnapshots()
	if drained {
		s.loops.stop()
	}
	drained = drained && httpShutdownErr == nil
	if !drained {
		if aof := s.aof(); aof != nil {
			httpShutdownErr = errors.Join(httpShutdownErr, aof.Flush())
		}
		s.stopErr = errors.Join(httpShutdownErr, errors.New("shutdown incomplete; persistence remains owned until process exit"))
		logger.Error().Err(s.stopErr).Msg("CacheStorm shutdown incomplete")
		return s.stopErr
	}

	var persistenceErr error
	if aof := s.aof(); aof != nil {
		persistenceErr = aof.StopWithError()
		if persistenceErr == nil {
			persistenceErr = s.saveReplicationState()
		}
		if persistenceErr != nil {
			logger.Error().Err(persistenceErr).Msg("persistence shutdown failed")
		}
	}

	if s.dataLease != nil {
		persistenceErr = errors.Join(persistenceErr, s.dataLease.Close())
		s.dataLease = nil
	}
	s.stopErr = persistenceErr
	logger.Info().Msg("CacheStorm server stopped")
	return persistenceErr
}

// Store returns database 0.
func (s *Server) Store() *store.Store {
	return s.dbs.DB(0)
}

// Databases returns every database the server serves.
func (s *Server) Databases() *store.Databases {
	return s.dbs
}

func (s *Server) replayAOF(commands []persistence.Command, loading ...bool) (int, error) {
	deferExpiry := len(loading) > 0 && loading[0]
	if deferExpiry {
		s.dbs.ForEach(func(_ int, st *store.Store) { st.BeginLoading() })
		defer s.dbs.ForEach(func(_ int, st *store.Store) { st.EndLoading() })
	}
	db := 0
	apply := func(cmd persistence.Command, index int) error {
		name := command.CanonicalName(cmd.Name)
		if name != "SELECT" && !persistedCommand(name, cmd.Args) {
			return fmt.Errorf("AOF command %d (%s) is not a persistence command", index+1, name)
		}
		ctx := command.NewContext(name, cmd.Args, s.dbs.DB(db), nil)
		ctx.DB, ctx.DBs, ctx.InExec = db, s.dbs, true
		ctx.Replaying = deferExpiry
		ctx.LegacyReplay = !deferExpiry
		err := s.router.ExecuteSilent(ctx)
		if err == nil && ctx.Writer.Errors() > 0 {
			err = errors.New("command returned an error reply")
		}
		if err != nil {
			return fmt.Errorf("AOF command %d (%s), database %d: %w", index+1, name, db, err)
		}
		db = ctx.DB
		return nil
	}
	var pending []persistence.Command
	txStart := -1
	for i, cmd := range commands {
		switch command.CanonicalName(cmd.Name) {
		case "MULTI":
			if len(cmd.Args) != 0 || txStart >= 0 {
				return db, fmt.Errorf("invalid MULTI at AOF command %d", i+1)
			}
			pending, txStart = pending[:0], i
			continue
		case "EXEC", "DISCARD":
			if len(cmd.Args) != 0 || txStart < 0 {
				return db, fmt.Errorf("invalid transaction marker at AOF command %d", i+1)
			}
			if command.CanonicalName(cmd.Name) == "EXEC" {
				for j, c := range pending {
					if err := apply(c, txStart+j+1); err != nil {
						return db, err
					}
				}
			}
			pending, txStart = pending[:0], -1
			continue
		}
		if txStart >= 0 {
			pending = append(pending, cmd)
			continue
		}
		if err := apply(cmd, i); err != nil {
			return db, err
		}
	}
	return db, nil
}
