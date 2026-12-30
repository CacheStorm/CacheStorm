# CacheStorm Commands Reference

CacheStorm registers about 1,200 commands across 50+ modules: the Redis 7.4 command set plus CacheStorm extensions. Compatibility with Redis is measured by the differential harness in `tests/compat`.

The stateless utility namespaces (`STR`, `MATH`, `TIMESTAMP`, `UUID`, `ULID`, `SNOWFLAKE`, `DIGEST`, `CRYPTO`, `COMPRESS`, `DECOMPRESS`, `CBOR`, `MSGPACK`, `CSV`, `XML`, `YAML`, `URL`, `DIFF`, `MASK`, `SANITIZE`, `EVAL`, `PARALLEL`) are served only with `extension_commands: all`; see "Extension commands" in 02-configuration.md.

Every command name in this reference is verified against the registered command
set: 1,289 documented, 0 phantoms, 0 missing.

Counts in the table below are the commands listed in each section; `SET` and `COMMAND` are also repeated
under Tag-Based Invalidation and Command Help but counted only once, under Core Redis.

## Command Categories

| Category | Commands | Description |
|----------|----------|-------------|
| [Core Redis](#core-redis-commands) | 208 | Standard Redis commands |
| [JSON](#json-commands) | 13 | JSON document operations |
| [Time Series](#time-series-commands) | 12 | Time-series data |
| [Search](#search-commands) | 39 | Full-text and vector search, auto-complete, spelling |
| [Graph](#graph-commands) | 12 | Graph database |
| [Probabilistic](#probabilistic-commands) | 19 | Bloom filters, sketches |
| [Resilience](#resilience-commands) | 21 | Circuit breakers, rate limits |
| [Data Processing](#data-processing-commands) | 15 | Aggregation, joins |
| [Machine Learning](#machine-learning-commands) | 13 | Models, embeddings |
| [Namespace](#namespace-commands) | 1 | Multi-tenant namespaces |
| [Tag Management](#tag-based-invalidation-commands) | 3 | Tag-based cache invalidation |
| [Workflow](#workflow-commands) | 12 | State machines |
| [Advanced](#advanced-commands) | 48 | Advanced data structures |
| [Encoding](#encoding-commands) | 31 | Data encoding/decoding |
| [Digest](#digest-commands) | 17 | Hashing and crypto |
| [Events](#event-commands) | 21 | Event sourcing |
| [Utilities](#utility-commands) | 54 | Various utilities |
| [Integration](#integration-commands) | 66 | External integrations |
| [String Processing](#string-processing-commands) | 20 | String analysis and text manipulation |
| [Sessions](#session-commands) | 13 | Server-side session storage |
| [CRDT](#crdt-commands) | 14 | Conflict-free replicated data types |
| [Validation](#validation-commands) | 14 | Reusable value validation rules |
| [Key Management](#key-management-commands) | 6 | Key lifecycle operations |
| [Batch](#batch-commands) | 7 | Grouped operation submission |
| [Vector](#vector-commands) | 10 | Vector embeddings and similarity search |
| [T-Digest](#t-digest-commands) | 15 | Streaming quantile sketches |
| [Message Queue](#message-queue-commands) | 10 | Queue with acknowledgements and dead letters |
| [Documents](#document-commands) | 10 | Document storage and queries |
| [Analytics](#analytics-commands) | 9 | Counters and aggregates |
| [Circuit Breakers](#circuit-breaker-commands) | 9 | Failure/success state tracking |
| [Service Discovery](#service-discovery-commands) | 8 | Service registration and discovery |
| [Profiles](#profile-commands) | 5 | User profile records |
| [Extended families](#extended-command-families) | 509 | 58 unprefixed commands and 101 further families |
| **Total registered** | **1,289** | |

---

## Core Redis Commands

### String Commands

```
SET key value [EX seconds|PX milliseconds|EXAT timestamp|PXAT milliseconds-timestamp|KEEPTTL] [NX|XX] [GET] [TAGS tag ...]
GET key
DEL key [key ...]
EXISTS key [key ...]
EXPIRE key seconds [NX|XX|GT|LT]
TTL key
PERSIST key
INCR key
DECR key
INCRBY key increment
DECRBY key decrement
APPEND key value
GETRANGE key start end
SETRANGE key offset value
STRLEN key
MSET key value [key value ...]
MGET key [key ...]
SETNX key value
SETEX key seconds value
PSETEX key milliseconds value
GETSET key value
```

### Hash Commands

```
HSET key field value [field value ...]
HGET key field
HMSET key field value [field value ...]
HMGET key field [field ...]
HGETALL key
HDEL key field [field ...]
HEXISTS key field
HLEN key
HKEYS key
HVALS key
HINCRBY key field increment
HINCRBYFLOAT key field increment
HSETNX key field value
HSTRLEN key field
HRANDFIELD key [count [WITHVALUES]]
HEXPIRE key seconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HPEXPIRE key milliseconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HEXPIREAT key unix-time-seconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HPEXPIREAT key unix-time-milliseconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HTTL key FIELDS numfields field [field ...]
HPTTL key FIELDS numfields field [field ...]
HEXPIRETIME key FIELDS numfields field [field ...]
HPEXPIRETIME key FIELDS numfields field [field ...]
HPERSIST key FIELDS numfields field [field ...]
HGETEX key [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|PERSIST] FIELDS numfields field [field ...]
HSETEX key [FNX|FXX] [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|KEEPTTL] FIELDS numfields field value [field value ...]
```

Hash fields can expire on their own (Redis 7.4 hash field expiration).
HEXPIRE and friends reply per field: `-2` no such field, `0` the NX/XX/GT/LT
condition was not met, `1` the expiry was set, `2` the field was deleted
because the time is already past. HTTL/HPTTL/HEXPIRETIME/HPEXPIRETIME reply
`-2` for a missing field and `-1` for a field without expiry; HPERSIST replies
`-2`, `-1` or `1`. An expired field is never returned; it is removed on access
or by the background expiry, and the key goes away with its last field. HSET,
HMSET and HSETEX without KEEPTTL clear a field's expiry; HINCRBY,
HINCRBYFLOAT and HSETNX keep it. The options and the FIELDS
block of HEXPIRE and friends, HGETEX and HSETEX may come in any order, as in
Redis 8.12. An expired field counts nowhere, while Redis still counts it in
HLEN, HDEL and HEXPIRE until something removes it.

### List Commands

```
LPUSH key element [element ...]
RPUSH key element [element ...]
LPOP key [count]
RPOP key [count]
LLEN key
LRANGE key start stop
LINDEX key index
LSET key index element
LREM key count element
LTRIM key start stop
LINSERT key BEFORE|AFTER pivot element
BLPOP key [key ...] timeout
BRPOP key [key ...] timeout
RPOPLPUSH source destination
BRPOPLPUSH source destination timeout
LMOVE source destination LEFT|RIGHT LEFT|RIGHT
BLMOVE source destination LEFT|RIGHT LEFT|RIGHT timeout
LPOS key element [RANK rank] [COUNT num-matches] [MAXLEN len]
```

### Set Commands

```
SADD key member [member ...]
SREM key member [member ...]
SMEMBERS key
SISMEMBER key member
SCARD key
SPOP key [count]
SRANDMEMBER key [count]
SINTER key [key ...]
SINTERSTORE destination key [key ...]
SUNION key [key ...]
SUNIONSTORE destination key [key ...]
SDIFF key [key ...]
SDIFFSTORE destination key [key ...]
SMOVE source destination member
SSCAN key cursor [MATCH pattern] [COUNT count]
SADDEX key [MNX|MXX] [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|KEEPTTL] MEMBERS nummembers member [member ...]
SEXPIRE key seconds [NX|XX|GT|LT] MEMBERS nummembers member [member ...]
SPEXPIRE key milliseconds [NX|XX|GT|LT] MEMBERS nummembers member [member ...]
SEXPIREAT key unix-time-seconds [NX|XX|GT|LT] MEMBERS nummembers member [member ...]
SPEXPIREAT key unix-time-milliseconds [NX|XX|GT|LT] MEMBERS nummembers member [member ...]
STTL key MEMBERS nummembers member [member ...]
SPTTL key MEMBERS nummembers member [member ...]
SEXPIRETIME key MEMBERS nummembers member [member ...]
SPEXPIRETIME key MEMBERS nummembers member [member ...]
SPERSIST key MEMBERS nummembers member [member ...]
```

Set members can expire on their own (Redis 8.12 set member expiration).
The SEXPIRE family replies per member: `-2` no such member, `0` the
NX/XX/GT/LT condition was not met (a member without an expiry counts as an
infinite one for GT and LT), `1` the expiry was set, `2` the member was
deleted because the time is already past; the condition and the MEMBERS
block may come in any order. STTL/SPTTL/SEXPIRETIME/SPEXPIRETIME reply `-2`
for a missing member and `-1` for one without expiry; SPERSIST replies `-2`,
`-1` or `1`. SADDEX adds the members, giving them the expiry (or, without
an expiry option, removing theirs unless KEEPTTL); MNX adds only if none of
the members exists and MXX only if all do, and it replies `1` when a member
was added, deleted or got another expiry, `0` otherwise. An expiry in the
past deletes the members.

A member whose expiry has passed is logically expired, as in Redis: the
reads skip it without removing it (SMEMBERS, SSCAN, SINTER, SUNION, SDIFF
and their CARD forms, SORT), SISMEMBER, SMISMEMBER and SMOVE remove the
member they look up, SADD, SADDEX, SPOP, SRANDMEMBER and the STORE commands
first remove all the expired members of the sets they work on, and active
expiry removes them in the background. Until then SCARD, keysizes and
DEBUG DIGEST-VALUE still count them. Each removal is propagated to replicas
and the AOF as an SREM, and announced as `sexpired` (`del` with the last
member). SMOVE moves a member with its expiry, and the STORE commands keep the
expiries of the members they store (the nearest for SINTERSTORE, the
farthest for SUNIONSTORE, the first set's for SDIFFSTORE). A small set with
member expiries is a `listpackex`, its members ordered by expiry as Redis
orders them; DUMP, RESTORE and RDB files use Redis 8.12's encodings (RDB
version 17), so payloads and files move between CacheStorm and Redis 8.12
either way.

Known differences: INFO keyspace `subexpiry` counts the sets that have a
member expiry now, where Redis keeps counting a set until the active expiry
cycle visits it at the expiry time it was registered with, when SREM, SMOVE
or a lookup removed the member that expires first. A hash table set lists its members (and,
among members expiring at the same millisecond, removes them) in another
order than Redis' dict, as for every hash table set. Redis removes the
expired members of a hash table set with more than 16 member expiries in
the order of its expiry buckets; CacheStorm by time, then by when each got
its expiry.

### Sorted Set Commands

```
ZADD key [NX|XX] [GT|LT] [CH] [INCR] score member [score member ...]
ZREM key member [member ...]
ZSCORE key member
ZINCRBY key increment member
ZCARD key
ZRANGE key start stop [WITHSCORES] [BYSCORE|BYLEX] [REV] [LIMIT offset count]
ZREVRANGE key start stop [WITHSCORES]
ZRANGEBYSCORE key min max [WITHSCORES] [LIMIT offset count]
ZREVRANGEBYSCORE key max min [WITHSCORES] [LIMIT offset count]
ZRANGEBYLEX key min max [LIMIT offset count]
ZREVRANGEBYLEX key max min [LIMIT offset count]
ZCOUNT key min max
ZLEXCOUNT key min max
ZREMRANGEBYSCORE key min max
ZREMRANGEBYLEX key min max
ZPOPMIN key [count]
ZPOPMAX key [count]
BZPOPMIN key [key ...] timeout
BZPOPMAX key [key ...] timeout
ZMPOP numkeys key [key ...] MIN|MAX [COUNT count]
ZMOVE source destination MIN|MAX|BYSCORE min max [COUNT count]   # Redis 8.12: moves members with their scores; nil when nothing moved
BZMOVE source destination MIN|MAX timeout [COUNT count]          # waits for the source; recorded as the ZMOVE it made
ZMOVEMEMBER source destination [NX|XX] MEMBERS num-members member [member ...]   # NX/XX on the destination; a member left out stays
ZMSCORE key member [member ...]
ZRANK key member [WITHSCORE]
ZREVRANK key member [WITHSCORE]
ZDIFF numkeys key [key ...] [WITHSCORES]
ZDIFFSTORE destination numkeys key [key ...]
ZINTER numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX|COUNT] [WITHSCORES]
ZINTERSTORE destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX|COUNT]
ZINTERCARD numkeys key [key ...] [LIMIT limit]
ZUNION numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX|COUNT] [WITHSCORES]
ZUNIONSTORE destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX|COUNT]
ZRANDMEMBER key [count [WITHSCORES]]
ZSCAN key cursor [MATCH pattern] [COUNT count]
```

### Bitmap Commands

```
SETBIT key offset value
GETBIT key offset
BITCOUNT key [start end [BYTE|BIT]]
BITPOS key bit [start [end [BYTE|BIT]]]
BITRANGEINTARRAY key start end [BIT|BYTE] [LIMIT count] [ZEROS]   # Redis 8.12: offsets of the set (ZEROS: clear) bits in the range
BITOP AND|OR|XOR|NOT|DIFF|DIFF1|ANDOR|ONE destkey key [key ...]
BITFIELD key [GET type offset] [SET type offset value] [INCRBY type offset increment] [OVERFLOW WRAP|SAT|FAIL]
BITFIELD_RO key [GET type offset ...]
```

### HyperLogLog Commands

```
PFADD key [element ...]
PFCOUNT key [key ...]
PFMERGE destkey [sourcekey ...]
PFDEBUG GETREG|ENCODING|TODENSE|DECODE key
PFSELFTEST
```

### Geo Commands

```
GEOADD key [NX|XX] [CH] longitude latitude member [longitude latitude member ...]
GEODIST key member1 member2 [M|KM|FT|MI]
GEOHASH key member [member ...]
GEOPOS key member [member ...]
GEORADIUS key longitude latitude radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC] [STORE key] [STOREDIST key]
GEORADIUSBYMEMBER key member radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC] [STORE key] [STOREDIST key]
GEORADIUS_RO key longitude latitude radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC]
GEORADIUSBYMEMBER_RO key member radius M|KM|FT|MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC|DESC]
GEOSEARCH key [FROMMEMBER m] [FROMLONLAT lon lat] [BYRADIUS rad M|KM|FT|MI] [BYBOX w h M|KM|FT|MI] [ASC|DESC] [COUNT count [ANY]] [WITHCOORD] [WITHDIST] [WITHHASH]
GEOSEARCHSTORE destination source [FROMMEMBER m] [FROMLONLAT lon lat] [BYRADIUS rad M|KM|FT|MI] [BYBOX w h M|KM|FT|MI] [ASC|DESC] [COUNT count [ANY]] [STOREDIST]
```

### Stream Commands

```
XADD key [NOMKSTREAM] [KEEPREF|DELREF|ACKED] [MAXLEN|MINID [=|~] threshold [LIMIT count]] id field value [field value ...]
XDEL key id [id ...]
XDELEX key [KEEPREF|DELREF|ACKED] IDS numids id [id ...]
XLEN key
XRANGE key start end [COUNT count]
XREVRANGE key end start [COUNT count]
XREAD [COUNT count] [BLOCK milliseconds] STREAMS key [key ...] id [id ...]
XGROUP CREATE key group id|$ [MKSTREAM]
XGROUP CREATECONSUMER key group consumer
XGROUP DELCONSUMER key group consumer
XGROUP DESTROY key group
XGROUP SETID key group id|$
XREADGROUP GROUP group consumer [COUNT count] [BLOCK milliseconds] [NOACK] STREAMS key [key ...] id [id ...]
XACK key group id [id ...]
XACKDEL key group [KEEPREF|DELREF|ACKED] IDS numids id [id ...]
XCLAIM key group consumer min-idle-time id [id ...] [IDLE ms] [TIME ms-unix-time] [RETRYCOUNT count] [FORCE] [JUSTID]
XAUTOCLAIM key group consumer min-idle-time start [COUNT count] [JUSTID]
XPENDING key group [[IDLE min-idle-time] start end count [consumer]]
XTRIM key MAXLEN|MINID [=|~] threshold [LIMIT count] [KEEPREF|DELREF|ACKED]
XINFO STREAM key [FULL [COUNT count]]
XINFO GROUPS key
XINFO CONSUMERS key group
XSETID key id|$ [ENTRIESADDED entries-added] [MAXDELETEDID max-deleted-id]
```

### Key Commands

```
KEYS pattern
SCAN cursor [MATCH pattern] [COUNT count] [TYPE type]
TYPE key
DUMP key
RESTORE key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]
RESTORE-ASKING key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]
EXPIRETIME key
PEXPIRETIME key
EXPIRE key seconds [NX|XX|GT|LT]
PEXPIRE key milliseconds [NX|XX|GT|LT]
RENAME key newkey
RENAMENX key newkey
MOVE key db
COPY source destination [DB db] [REPLACE]
BLESS SET|CLEAR key NO-EVICT                 # Redis 8.12: protect a key from eviction (1 if the flag changed)
BLESS GET key                                # [NO-EVICT] or []
BLESS SCAN cursor NO-EVICT [COUNT count]     # the database's blessed keys
OBJECT subcommand key [arguments ...]
TOUCH key [key ...]
UNLINK key [key ...]
WAIT numreplicas timeout
WAITAOF numlocal numreplicas [timeout]
RANDOMKEY
```

### Transaction Commands

```
MULTI
EXEC
DISCARD
WATCH key [key ...]
UNWATCH
```

### Pub/Sub Commands

```
SUBSCRIBE channel [channel ...]
UNSUBSCRIBE [channel [channel ...]]
PSUBSCRIBE pattern [pattern ...]
PUNSUBSCRIBE [pattern [pattern ...]]
PUBLISH channel message
SPUBLISH channel message
SSUBSCRIBE shardchannel [shardchannel ...]
SUNSUBSCRIBE shardchannel [shardchannel ...]
PUBSUB subcommand [argument [argument ...]]
```

### Server Commands

```
BGREWRITEAOF
BGSAVE
SAVE
LASTSAVE
CONFIG GET parameter [parameter ...]
CONFIG SET parameter value [parameter value ...]
CONFIG REWRITE
CONFIG RESETSTAT
DBSIZE
DEBUG OBJECT key
DEBUG DIGEST
DEBUG DIGEST-VALUE key [key ...]
DEBUG SET-ACTIVE-EXPIRE 0|1
DEBUG COLD-AFTER seconds|-1
DEBUG SLEEP seconds
DEBUG POPULATE count [prefix [size]]
DEBUG PROTOCOL string|integer|double|bignum|null|array|set|map|attrib|push|verbatim|true|false
DEBUG ERROR message
DEBUG LOG message
DEBUG STRUCTSIZE
DEBUG HELP
DEBUG SEGFAULT
FLUSHALL [ASYNC|SYNC]
FLUSHDB [ASYNC|SYNC]
INFO [section]
LOLWUT [VERSION version]
MEMORY DOCTOR
MEMORY HELP
MEMORY MALLOC-STATS
MEMORY PURGE
MEMORY STATS
MEMORY USAGE key [SAMPLES count]
MODULE LIST
MODULE LOAD path [arg [arg ...]]
MODULE UNLOAD name
MONITOR
FAILOVER [TO host port [FORCE]] [ABORT] [TIMEOUT milliseconds]
REPLICAOF host port
ROLE
SHUTDOWN [NOSAVE|SAVE] [NOW] [FORCE] [ABORT]
SLAVEOF host port
SLOWLOG subcommand [argument]
SWAPDB index index
SYNC
TIME
COMMAND
COMMAND COUNT
COMMAND DOCS [command-name [command-name ...]]
COMMAND INFO command-name [command-name ...]
COMMAND LIST
LATENCY DOCTOR
LATENCY GRAPH event
LATENCY HELP
LATENCY HISTORY event
LATENCY LATEST
LATENCY RESET [event [event ...]]
ACL LIST
ACL USERS
ACL GETUSER username
ACL SETUSER username [rule [rule ...]]
ACL DELUSER username [username ...]
ACL CAT [category]
ACL GENPASS [bits]
ACL WHOAMI
ACL LOG [count|RESET]
ACL HELP
ACL LOAD
ACL SAVE
```

Key rules also hold for commands that reach keys they do not name. An `FT.*` command on an index needs read permission on all keys under each of the index's prefixes, given by one pattern per prefix (`%R~doc:*` for the prefix `doc:`); `FT.DROPINDEX ... DD` needs write permission too. `TS.MGET`, `TS.MRANGE` and `TS.MREVRANGE` are refused when a series they match may not be read, and `SORT`'s `BY` and `GET` patterns must be covered as a whole. As in Redis, `KEYS`, `SCAN`, `RANDOMKEY` and `TS.QUERYINDEX` show the names of all keys, so refuse them (`-keys -scan -randomkey -ts.queryindex`) to users who may not see those.

CacheStorm's own commands that walk the keyspace show a user the keys they may read: the `LIST` commands (`CONFIG.LIST`, `SECRET.LIST`, `APIKEY.LIST`, `SESSION.LIST`, `COUNTER.LIST` ...), `COUNTER.GETALL`, `SESSION.COUNT`, `CACHE.BULKGET` and `CACHE.EXPORT`. `COUNTER.RESETALL`, `CACHE.BULKDEL` and `CACHE.CLEAR` change the keys the user may read and write. `INVALIDATE` needs write permission on every key of its tags, and is otherwise refused with `NOPERM` without deleting any; in a cluster the node deletes its own keys, then asks the other masters for theirs and stops there, saying how many it deleted, when the user may not write one of them. `TAGKEYS`, like `KEYS`, and the `HOTKEYS [count]` form show the names of all keys: refuse them (`-tagkeys -hotkeys`) to users who may not see those.

Redis 8's module parameters are there too: `search-*` (the RediSearch settings `FT.CONFIG` reads and writes, kept in step with it), `ts-*` (RedisTimeSeries: the retention, chunk size, duplicate policy, encoding and ignore thresholds new series take, and `ts-compaction-policy`, whose rules `TS.ADD` and `TS.INCRBY` give the series they create) and `bf-*`/`cf-*` (RedisBloom: the error rate, capacity, bucket size, iterations and expansions of the filters `BF.ADD` and `CF.ADD` create), with Redis 8.12's defaults, ranges and errors; and RedisJSON 8.12's `json-auto-create-deep-paths` and `json-legacy-rdb-depth-limit` (`yes`/`no`, default `no`; see [JSON Commands](#json-commands)).

---

## JSON Commands

These follow RedisJSON, the JSON module built into Redis 8, and are checked against Redis 8.12 (`scripts/diff-fuzz-json.py` and `scripts/diff-fuzz-jsonpath.py` compare random command sequences and paths, in RESP2 and RESP3), as they were against 8.2 and 8.10 before; where RedisJSON changed behaviour since 8.2, CacheStorm follows the newer release. A document is a key of type `ReJSON-RL`, saved, replicated and expired like any key.

Keyspace notifications come in the module class (`d`) as `json.` and the command's name (`json.set`, `json.arrpop`, ...; `JSON.FORGET` sends `json.del`), when the write changed the document or found what it works on, as in RedisJSON; a command that fails sends none.

A path that starts with `$.` or `$[` (or is `$`) is JSONPath: `.key`, `['key']`, `["a","b"]`, `*`, `..` (descendants), `[n]` and negative indexes, `[n,m]`, slices `[start:end:step]` (a positive step), and filters such as `[?(@.price < 10 && @.tag == 'x')]`. The same paths are valid as in Redis 8.12: an unquoted key takes only ASCII letters, digits and `` - _ ` + # % $ ^ / : `` (other keys need brackets, so `$.aé` is an error), spaces may separate tokens, brackets nest at most 128 deep, and a path that does not parse is refused with CacheStorm's own text, `Error occurred at position N: expected ...` (Redis starts it the same way and then lists the rules of its grammar), the position counted in the path as `$` or `$.` in front of a legacy one makes it. Filters compare with `==`, `!=`, `<`, `<=`, `>`, `>=` and `=~` (regular expression), test membership and sets with `in`, `nin`, `subsetof`, `anyof`, `noneof`, `size`/`sizeof` and `empty`, combine with `&&`, `||` and `!`, take array and object literals, arithmetic (`@.a * 2 + 1`, operators between spaces) and functions (`length`, `count`, `value`, `ceiling`, `floor`, `abs`, `concat`, `sum`, `min`, `max`, `avg`, `stddev`, `keys`, `append`, `first`, `last`, `index`, `match`, `search`), also as methods (`@.tags.length()`); `$.obj~` lists an object's keys. Such a path answers per match: JSON.GET returns a JSON array of the matches, other commands an array with one reply per match (nil for a match of the wrong type). A computed expression instead of a path (`$.a + 1`, `length($.arr)`, `$.obj.keys()`, `($.a + $.b) / 2`) is answered by JSON.GET, JSON.MGET and JSON.RESP with the array of its values; every other command refuses it with `ERR computed/projection expressions are only supported by JSON.GET/JSON.MGET/JSON.RESP`. Any other path is the legacy syntax (`.a.b[0]`, `a.b`, `.` for the document, `$a` a key named `$a`), which RedisJSON reads as `$.a.b[0]`, and answers for its first match, with an error when nothing matches. As in RedisJSON, an index before the start of an array selects its first element. A filter tests the children of an array or object, never a scalar itself (Redis 8.10; 8.2 tested the scalar, so `$..[?(...)]` matched values twice). Most commands look at the key before they parse the path, so a missing key answers as it would for any path; JSON.GET with several paths leaves out one that does not parse, and JSON.MGET answers nil for every key when its path does not parse. Two Redis oddities are not copied: it drops the spaces a quoted string starts with, so `$[' a']` selects the key `a` there and ` a` cannot be named, and an element taken from a literal array compares unequal to everything (`first([1,2]) == 1`). `scripts/diff-fuzz-jsonpath.py` compares random paths and expressions with Redis.

Writes follow RedisJSON's rules. `JSON.SET`, `JSON.MERGE` and `JSON.MSET` on a path that selects nothing create the value only when the path is static (keys and single indexes) and ends in a key of an existing object; a path with wildcards, descent, slices or filters fails with `Err wrong static path`, one ending in an index with `ERR array index out of range`, and `XX` simply replies nil. A command writing several matches reaches each one again from the document root, so when an earlier match's change removed or retyped a later one it stops with `ERR Path does not exist` or `WRONGTYPE`, keeping the changes already made. `JSON.ARRINSERT`, `JSON.ARRPOP` and `JSON.ARRTRIM` edit overlapping matches in RedisJSON 8.10's order (deeper paths and higher indexes first), so each path stays valid; the replies stay in match order. `JSON.MSET` replies nil unless every path wrote something (8.10; 8.2 replied OK), and a document `JSON.MERGE` creates is the value as given, nulls included. `JSON.DEL` counts only the outermost of nested matches, removes object keys in RedisJSON's mutation order (keys ascending), which decides the key order its swap-removal leaves, and a deletion that leaves the document an empty object or array deletes the key. `JSON.CLEAR` counts only non-empty containers and non-zero numbers, picked before it clears any, so a value a union names twice counts twice. Two RedisJSON 8.12 bugs are not copied: `JSON.CLEAR` and `JSON.MERGE` on an element of an all-number array fail with `ERR bad object type` there, and `JSON.DEL $.a[0,0]` deletes two elements.

**Creating missing levels (RedisJSON 8.12).** With `CONFIG SET json-auto-create-deep-paths yes` (default `no`) the writes create the missing object levels along their path instead of replying nil or failing, as Redis 8.12 does. Only the trailing run of plain object keys of a path is created (`.b`, `['b']`, `..b`); everything before it is evaluated on the document as it is, and each match is walked down those keys: a match where they all exist is updated, one that stops at a missing key gets the rest of the chain, built under the deepest object that exists, and one where a value that is not an object is in the way is left alone. Wildcards, filters, unions, slices and indexes are never created themselves, and neither is an array element. `JSON.SET k $.a.b.c 5` on `{"a":{}}` gives `{"a":{"b":{"c":5}}}`; `JSON.SET k $.users[*].settings.theme '"dark"'` adds it to every user. `JSON.SET`, `JSON.MERGE` and `JSON.MSET` put their value at the end of each created chain (with `NX` only the missing targets are written, and the reply is nil when they all exist; `XX` creates nothing); on a key that does not exist they build the document from a path of object keys alone (`JSON.SET new $.a.b 1` stores `{"a":{"b":1}}`; any other path still fails with `ERR new objects must be created at the root`), and they take a legacy path that is not static (`..v`). `JSON.NUMINCRBY`, `JSON.STRAPPEND`, `JSON.ARRAPPEND` and `JSON.ARRINSERT` at index 0 create a missing target holding `0`, `""` or `[]` and then apply themselves to it; `JSON.NUMMULTBY`, `JSON.NUMPOWBY` and `JSON.ARRINSERT` at another index create nothing, and an existing target of the wrong type keeps its usual reply. Everything is checked before the document changes: the operand of a seeded command (`bad input number`, `WRONGTYPE ... expected string`, a JSON syntax error), an increment that would overflow at any target (`ERR numeric overflow`), and the depth, so that a write whose result would nest 128 levels deep anywhere fails with `ERR recursion limit exceeded` and creates nothing (`JSON.MSET` replies nil for that triplet and writes the others). Overlapping chains (`$..a.a.b`) are combined into one, and a branch below a value the write replaces is dropped; when overlapping chains would put keys into a scalar value the write fails with `ERR bad object type`. Targets are taken from the document as it was, so a created value never changes what a filter matched; duplicate matches (`$['b','b'].n`) share one created chain, and a seeded command applies itself once per match, as to an existing value. `JSON.MSET` checks a key's later triplets only for syntax, as earlier ones may create what they write into, and each is resolved against the document the triplets before it left. Redis replicates such a write as the command, so a replica or AOF whose setting is off creates nothing and its documents diverge; CacheStorm records a write that created something (or used a legacy path that is not static, or wrote a key twice in one `JSON.MSET`) as the documents it left (`JSON.SET key $ doc`, or one `JSON.MSET`), and a write that changed nothing as nothing, so replicas and the AOF end up with the same documents whatever their own setting. `json-legacy-rdb-depth-limit` makes RedisJSON refuse documents nested 128 levels deep in its legacy RDB format (RedisJSON 1.x, encoding version 0); CacheStorm does not load that format at all (such a file is refused, naming the type and encoding version), so the setting only exists for `CONFIG GET` and `CONFIG SET`.

Documents keep their keys in insertion order; deleting a key moves the last key into its place, as RedisJSON does. Integers and floats stay distinct (`1` and `1.0`, and `-0` is the float `-0.0`), and floats print as RedisJSON prints them (`1e16`, `0.000015`, `1e-6`). A number is stored as the double nearest to it and `JSON.GET` returns the digits that were sent, up to 17 of them; RedisJSON lands one unit off for about one in ten numbers of 16 or 17 digits (`120.00000000465661` becomes `120.0000000046566`). Integer arithmetic is exact, as in RedisJSON 8.10: a result past the 64-bit range is refused with `ERR numeric overflow` (8.2 wrapped around), inside an array of integers only it may grow into an unsigned 64-bit value, and an integer `NUMPOWBY` with a negative exponent is refused the same way. Values nest at most 128 levels.

Arguments RedisJSON reads as text must be UTF-8 (`Couldn't parse as UTF-8 string` otherwise); a read command's path that is not counts as no path, and `JSON.GET` stops reading its arguments at the first one that is not.

`FORMAT` on `JSON.SET` and `JSON.MERGE` names the value's encoding: `JSON` or `STRING` (JSON text, the default) or `BSON`, a BSON document whose first value is stored, as relaxed extended JSON for the BSON types JSON lacks (`{"$oid": ...}`, `{"$date": ...}`, `{"$binary": ...}`, `{"$numberDecimal": ...}` ...), as RedisJSON converts it; a subdocument holding an extended JSON key (`{"$numberLong": "5"}`) is read as the value it describes. The whole document has to be well formed, and the error of malformed input (`ERR invalid BSON at byte 11: ...`) is CacheStorm's own. Doubles are kept exactly; Redis changes the last digit of some. `FORMAT` on `JSON.GET` (RESP3) and `JSON.ARRPOP` picks the reply: `STRING` (JSON text), `STRINGS` (one per match, `JSON.ARRPOP`'s default), `EXPAND1` (an array per match, nested values as JSON text) or `EXPAND` (native RESP3 values).

Not followed: RedisJSON 8.10 keeps an array of numbers of one kind as a typed array, which shows in arithmetic on it. It stores an array of floats that all fit a half or single float as that type and rounds results to it (`[2.5]` plus `0.1` gives `2.599609375`), and it keeps an array untyped once it held a non-number, so integer arithmetic there stops at the signed 64-bit range. CacheStorm keeps doubles and decides by the array's current content (it packs arrays of integers or of doubles too, which shows in nothing but their memory). Typed arrays also show in filters: RedisJSON compares a number it copies out of a typed array unequal to the same number stored elsewhere (`$[?@ == $.ints[0]]` misses a matching value outside such an array), where CacheStorm compares the values. Regular expressions (`=~`, `match`, `search`) run on Go's regexp, with `\d`, `\w`, `\s` and their opposites as Unicode classes, as in Redis; `\b` stays ASCII, and a nested repetition such as `a++`, which Rust takes, matches nothing. `JSON.SET ... FPHA` (8.10) is not supported.

```
JSON.SET key path value [NX|XX] [FORMAT JSON|STRING|BSON]
JSON.GET key [INDENT indent] [NEWLINE newline] [SPACE space] [FORMAT STRING|EXPAND1|EXPAND] [path [path ...]]
JSON.MGET key [key ...] path
JSON.MSET key path value [key path value ...]
JSON.MERGE key path value [FORMAT JSON|STRING|BSON]   # RFC 7386 merge patch
JSON.DEL key [path]
JSON.FORGET key [path]
JSON.TYPE key [path]
JSON.NUMINCRBY key path number
JSON.NUMMULTBY key path number
JSON.NUMPOWBY key path number          # deprecated in RedisJSON, still served
JSON.STRAPPEND key [path] value
JSON.STRLEN key [path]
JSON.ARRAPPEND key path value [value ...]
JSON.ARRINDEX key path value [start [stop]]
JSON.ARRINSERT key path index value [value ...]
JSON.ARRLEN key [path]
JSON.ARRPOP key [FORMAT STRINGS|EXPAND1|EXPAND] [path [index]]
JSON.ARRTRIM key path start stop
JSON.OBJKEYS key [path]
JSON.OBJLEN key [path]
JSON.TOGGLE key path
JSON.CLEAR key [path]
JSON.RESP key [path]
JSON.DEBUG MEMORY key [path] | HELP
```

---

## Time Series Commands

These follow RedisTimeSeries, the time series module built into Redis 8, and are checked against Redis 8.12 (`scripts/diff-fuzz-ts.py`). A series is a key of type `TSDB-TYPE`: it lives in the selected database, expires, is deleted, renamed and flushed like any key, and is saved in snapshots and the AOF (with its settings and compaction rules) and replicated.

```
TS.CREATE key [RETENTION ms] [ENCODING COMPRESSED|UNCOMPRESSED] [CHUNK_SIZE size] [DUPLICATE_POLICY policy] [IGNORE maxTimeDiff maxValDiff] [LABELS label value ...]
TS.ALTER key [RETENTION ms] [CHUNK_SIZE size] [DUPLICATE_POLICY policy] [IGNORE maxTimeDiff maxValDiff] [LABELS label value ...]
TS.ADD key timestamp|* value [RETENTION ms] [ENCODING ...] [CHUNK_SIZE size] [DUPLICATE_POLICY policy] [ON_DUPLICATE policy] [IGNORE ...] [LABELS ...]
TS.MADD key timestamp value [key timestamp value ...]
TS.INCRBY key addend [TIMESTAMP timestamp] [RETENTION ms] [UNCOMPRESSED] [CHUNK_SIZE size] [LABELS ...]
TS.DECRBY key subtrahend [TIMESTAMP timestamp] [...]
TS.DEL key fromTimestamp toTimestamp
TS.GET key [LATEST]
TS.MGET [LATEST] [WITHLABELS | SELECTED_LABELS label ...] FILTER filter ...
TS.RANGE key from to [LATEST] [FILTER_BY_TS ts ...] [FILTER_BY_VALUE min max] [COUNT count] [[ALIGN align] AGGREGATION aggregator bucketDuration [BUCKETTIMESTAMP -|+|~] [EMPTY]]
TS.REVRANGE key from to [same options]
TS.MRANGE from to [range options] [WITHLABELS | SELECTED_LABELS label ...] FILTER filter ... [GROUPBY label REDUCE reducer]
TS.MREVRANGE from to [same options]
TS.CREATERULE sourceKey destKey AGGREGATION aggregator bucketDuration [alignTimestamp]
TS.DELETERULE sourceKey destKey
TS.INFO key [DEBUG]
TS.QUERYINDEX filter ...
TS.QUERYLABELS LABELS|VALUES label [FILTER filterExpr ...]
TS.READ key timestamp [BLOCK milliseconds min_count] [MAX_COUNT count]   # RedisTimeSeries 8.10 and later: samples from timestamp (- all, + the newest, $ after it); BLOCK waits for min_count (0 ms: no limit; an error in MULTI or a script if it would wait), the timeout answers with what there is
TS.NRANGE|TS.NREVRANGE numkeys key [key ...] from to [range options] [AGGREGATION aggregators [aggregators ...] bucketDuration ...]
```

Samples stay in timestamp order; an older sample is inserted in place unless it falls outside the retention period. A duplicate timestamp follows the series' `DUPLICATE_POLICY` (`BLOCK` by default; `FIRST`, `LAST`, `MIN`, `MAX`, `SUM`) or `ON_DUPLICATE`. Aggregators are `avg`, `sum`, `min`, `max`, `range`, `count`, `first`, `last`, `std.p`, `std.s`, `var.p`, `var.s`, `twa` and `countnan` and `countall` (added in Redis 8.10); `TS.RANGE`, `TS.REVRANGE` and `TS.MRANGE` (without `GROUPBY`) take up to 16 of them separated by commas (`AGGREGATION avg,max 60000`), each row then giving one value per aggregator. As since Redis 8.10, a sample may be NaN (`nan`, `+nan`, `-nan` in any case): the aggregators and `GROUPBY` reducers leave NaN out (but `countnan` and `countall`), a bucket only NaN samples fell in is not reported, `FILTER_BY_VALUE` never passes one, `TS.INCRBY` refuses to add to one, `MIN`, `MAX` and `SUM` refuse to merge one with a number, and the other duplicate policies keep the number. A deleted series' rules and source references are dropped the next time `TS.INFO`, `TS.CREATERULE`, `TS.DELETERULE` or a write opens the series that names it, as in RedisTimeSeries. A compaction rule aggregates the source's samples per bucket into the destination when a sample of a later bucket arrives; a sample added at or before the newest one, and `TS.DEL`, recompute the buckets they touch, as in RedisTimeSeries. Rules do not chain: a destination cannot be the source of another rule. Aggregated buckets are RedisTimeSeries 8.12's, the same in either direction: `twa` interpolates each bucket's edges from the neighbouring samples, even outside the query range, passing over NaN but not over a bucket with nothing else; `first` and `last` are the oldest and newest sample whatever the order; with `EMPTY` the buckets between samples get the aggregators' empty values (0 for `count` and `sum`, NaN for most, the last number before the bucket for `last`, an interpolated value for `twa`), and so do the buckets from the range's start and to its end where the series has a sample on both sides of them (so an open range is not filled out to nothing). Two of Redis's replies are not copied: next to NaN samples its `twa` and `last` depend on the direction and on the bucket read before, and it leaves all empty buckets at the ends out when `ALIGN` is past the start of the range. A `TS.REVRANGE` feeds each bucket newest first, as RedisTimeSeries does, which can change a sum's last digit. Samples past the retention period stay in their chunk, as in RedisTimeSeries, until a new chunk is made and the whole chunk is past it: until then queries, compaction rules and `TS.INFO` leave them out, `TS.DEL` counts them, and a longer `RETENTION` (`TS.ALTER`) shows them again. Samples are divided into chunks as in Redis, which `TS.INFO`'s `chunkCount` and `DEBUG` show: an older sample goes into the chunk it falls in, which is split in two once it has grown past 1.2 times the chunk size. After such a split appended samples still fill the newest chunk up to its size, where Redis starts another, so there can be fewer chunks. `memoryUsage` is the memory the series takes in CacheStorm (16 bytes a sample, as samples are packed only when saved), not what Redis would use. `TS.GET` replies with the newest sample; Redis can reply with an older one from a compaction written out of order. Filters are `label=value`, `label!=value`, `label=`, `label!=` and `label=(v1,v2)`; at least one must be a `label=value` matcher, and `TS.MGET`, `TS.MRANGE` and `TS.QUERYINDEX` scan the database's keys. Sample values reply as simple strings in RedisTimeSeries' format (`1.5`, `5E-1`, `1E16`) to RESP2 clients and as doubles to RESP3 clients, where `TS.MGET`, `TS.MRANGE` and `TS.INFO` reply with maps and `TS.QUERYINDEX` with a set. `TS.MRANGE` takes `FILTER` after its other options and `GROUPBY` last.

---

## Search Commands

These follow RediSearch, the search module built into Redis 8, and were checked against Redis 8.12 (RediSearch 8.12.1). An index covers the HASH keys (or, with `ON JSON`, the JSON documents) under its prefixes: a document is searchable as soon as it is written and disappears when its key is deleted, expires or is evicted. As in Redis, indexes are created in database 0 only (`Cannot create index on db != 0`), and `FLUSHALL` or a `FLUSHDB` of any database drops every index. Index definitions and aliases are saved in snapshots and the AOF and replicated; the documents are the keys themselves.

```
FT.CREATE index [ON HASH|JSON] [PREFIX count prefix ...] [FILTER expression] [LANGUAGE lang] [LANGUAGE_FIELD field]
    [SCORE score] [SCORE_FIELD field] [PAYLOAD_FIELD field] [INDEXALL ENABLE|DISABLE] [MAXTEXTFIELDS] [TEMPORARY seconds]
    [NOOFFSETS] [NOHL] [NOFIELDS] [NOFREQS] [SKIPINITIALSCAN] [STOPWORDS count word ...]
    SCHEMA {identifier [AS attribute] {TEXT [NOSTEM] [WEIGHT w] [PHONETIC dm:xx] [WITHSUFFIXTRIE] [INDEXEMPTY] [INDEXMISSING]
            | TAG [SEPARATOR c] [CASESENSITIVE] [WITHSUFFIXTRIE] [INDEXEMPTY] [INDEXMISSING] | NUMERIC [INDEXMISSING] | GEO [INDEXMISSING]
            | GEOSHAPE [FLAT|SPHERICAL] [INDEXMISSING]
            | VECTOR {FLAT|HNSW} count TYPE {FLOAT32|FLOAT64|FLOAT16|BFLOAT16|INT8|UINT8} DIM n DISTANCE_METRIC {L2|IP|COSINE} [name value ...]}
            [SORTABLE [UNF]] [NOINDEX]} ...
FT.ALTER index [SKIPINITIALSCAN] SCHEMA ADD field options ...
FT.DROPINDEX index [DD]
FT.DROP index [KEEPDOCS]
FT._CREATEIFNX | FT._ALTERIFNX | FT._DROPIFX | FT._DROPINDEXIFX | FT._ALIASADDIFNX | FT._ALIASDELIFX ...
FT.SEARCH index query [NOCONTENT] [VERBATIM] [NOSTOPWORDS] [WITHSCORES] [WITHPAYLOADS] [WITHSORTKEYS] [FILTER field min max] [GEOFILTER field lon lat radius m|km|mi|ft]
    [INKEYS count key ...] [INFIELDS count field ...] [RETURN count field [AS name] ...] [SORTBY field [ASC|DESC]] [LIMIT offset num] [PARAMS count name value ...] [DIALECT n]
    [WITHCURSOR [COUNT n] [MAXIDLE ms]] [_REQUIRED_FIELDS count name ...]
FT.AGGREGATE index query [VERBATIM] [ADDSCORES] [LOAD count field [AS name] ... | LOAD *] [GROUPBY count property ... [REDUCE fn count arg ... [AS name]] ...]
    [SORTBY count property [ASC|DESC] ... [MAX n]] [APPLY expression AS name] [FILTER expression] [LIMIT offset num] [PARAMS count name value ...] [DIALECT n]
    [WITHCURSOR [COUNT n] [MAXIDLE ms]] [_REQUIRED_FIELDS count name ...]
FT.CURSOR READ index cursor [COUNT n] | DEL index cursor | GC index 0
FT.SYNUPDATE index group [SKIPINITIALSCAN] term ...
FT.SYNDUMP index
FT.SYNADD index term ...                 # refused, as in Redis 8.2: FT.SYNUPDATE replaces it
FT.SPELLCHECK index query [DISTANCE 1-4] [TERMS INCLUDE|EXCLUDE dict] ... [DIALECT n] [PARAMS count name value ...]
FT.DICTADD dict term [term ...]
FT.DICTDEL dict term [term ...]
FT.DICTDUMP dict
FT.SUGADD key string score [INCR] [PAYLOAD payload]
FT.SUGGET key prefix [FUZZY] [MAX n] [WITHSCORES] [WITHPAYLOADS] [TRIM]
FT.SUGDEL key string
FT.SUGLEN key
FT.EXPLAIN index query [DIALECT n] [PARAMS count name value ...]
FT.EXPLAINCLI index query [DIALECT n] [PARAMS count name value ...]
FT.PROFILE index SEARCH|AGGREGATE [LIMITED] QUERY query [args ...]
FT.PROFILE index HYBRID [LIMITED] QUERY SEARCH query ... VSIM @field $vector ...
FT.MGET index key [key ...]
FT.CONFIG GET|HELP option|* | SET option value
FT.TAGVALS index field
FT.ALIASADD alias index
FT.ALIASUPDATE alias index
FT.ALIASDEL alias
FT.ALIASLIST index
FT.INFO index
FT._LIST [WITHCLUSTERSTATE]               # RediSearch 8.10: each index with its state, "ok"
FT.HYBRID index [2] SEARCH query [SCORER scorer] [YIELD_SCORE_AS name]
    VSIM @field $param [KNN count K k [EF_RUNTIME n] [SHARD_K_RATIO r] | RANGE count RADIUS r [EPSILON e]]
    [FILTER [count] expression [POLICY ADHOC|BATCHES] [BATCH_SIZE n]] [YIELD_SCORE_AS name]
    [COMBINE RRF count [CONSTANT c] [WINDOW w] | COMBINE LINEAR count [ALPHA a BETA b] [WINDOW w]] [YIELD_SCORE_AS name]
    [LOAD count field [AS name] ... | LOAD *] [APPLY expression [AS name]] [FILTER expression] [GROUPBY count property ... [REDUCE ...]]
    [SORTBY count property [ASC|DESC] ...] [NOSORT] [LIMIT offset num] [PARAMS count name value ...] [TIMEOUT ms]
    [FORMAT STRING|EXPAND] [EXPLAINSCORE]                                           # RediSearch 8.12
```

`FT.HYBRID` (RediSearch 8.4, here as Redis 8.12 has it) runs a text query and a vector query over an index and fuses their results. The text subquery (dialect 2 or the default if higher) keeps its `WINDOW` (20) best documents by score; the vector subquery is a KNN (`K` 10 by default, at most `WINDOW`) or a `RANGE`, over the documents its `FILTER` query matches, with the distance normalized to a score (`1/(1+d)` for L2, `(1+d)/2` for IP, `(2-d)/2` for COSINE). `COMBINE RRF` (the default, `CONSTANT` 60) scores a document with the sum of `1/(constant+rank)` over the lists it is in; `COMBINE LINEAR` with `ALPHA` (0.3) times its text score plus `BETA` (0.7) times its vector score. Each result has `__key` and `__score` (or the `YIELD_SCORE_AS` name, and the subqueries' own yields), or the `LOAD`ed fields; `APPLY`, `FILTER`, `GROUPBY`, `SORTBY` and `LIMIT` then run as in `FT.AGGREGATE`, and the results come sorted by score, 10 unless `LIMIT` (`NOSORT` keeps the merger's order, its hash table's). The reply is `total_results`, `results`, `warnings` (an evaluation error such as a missing value ends the rows with a warning) and `execution_time` (milliseconds, measured by CacheStorm), as a map in RESP3. `WITHCURSOR` and `WITHSCORES` are refused (`WITHCURSOR: Unknown argument`), as RediSearch 8.12 takes them only from its coordinator. Arguments, errors (with RediSearch's codes, `SEARCH_SYNTAX ...`) and their order follow RediSearch's parser, checked against Redis 8.12.0 by `scripts/diff-fuzz-hybrid.py`; the vector parameters are resolved as the vector library resolves them, with its messages. A filtered KNN keeps the k nearest as RediSearch 8.12's top-k heap keeps them (equal distances by document id), and every row a `FILTER` step drops comes off `total_results`. The text subquery scores as RediSearch 8.12 does: BM25's IDF in double precision, tags as 0, and a union a skip stops on keeps every child at that document. `EXPLAINSCORE` gives the fusion's explanation with the text scorer's own tree under `Text scorer: NAME`, as in RediSearch 8.12. Known differences: `GROUPBY` groups come in an order of their own where RediSearch hashes them with a key drawn at startup (so its order, and which groups a `LIMIT` keeps, changes from run to run); `LOAD *` fields come in the text subquery's order where RediSearch's worker threads may finish either subquery first; with `POLICY BATCHES` (or `BATCH_SIZE`) equal distances may rank in another order than the vector library's batches give them; an HNSW field is searched exactly, where Redis's graph search is approximate; NaN distances (COSINE with a zero vector) and a NaN text score may order or print (`-nan`) differently.

Sort keys (`WITHSORTKEYS`) and the values `_REQUIRED_FIELDS` asks for (the argument RediSearch's coordinator sends its shards) come as RediSearch 8.12 sends them: a number as `#` and the number as `%.17g` prints it (`#3`, `#inf`), a string as `$` and the string, and nil for a missing value, a null or an array. A SORTABLE field reads the document's sorting vector (its text lowercased unless `UNF`, nil where the document has no value of it; a document with no sortable value at all has no vector, and the row is read), a NUMERIC field's text is read as a number, a JSON value is its first value, and a value `APPLY` wrote is read as written. In `FT.SEARCH` the values follow the sort key in RESP2 and are a `required_fields` map in RESP3; with `WITHSORTKEYS` the first name is the sort key's and is skipped. In `FT.AGGREGATE` a name that is no loaded or schema SORTABLE key gives nil. A cursor's read moves only the rows it sends, so its total is that of Redis: the documents read for it less those a `FILTER` dropped by then, the groups of a `GROUPBY`, 0 in the later reads of a sorted or grouped reply, and with `WITHCOUNT` a count that goes on from read to read. An error in a step comes with the read that reaches its row. A row whose document was written or deleted since the first read is passed over when it is read or loaded; a write to a field outside the index leaves it. With search-workers on (`WORKERS`, 16 by default), a `LOAD` that reads documents is RediSearch's safe loader: it reads every row it may (all of them before a `SORTBY`, a `GROUPBY` or a reply without a cursor, a read's `COUNT` otherwise) before one goes on, so an error or a missing value in a step before it comes before one in a step after it.

The default dialect is 1, as in Redis (`search-default-dialect`, `FT.CONFIG SET DEFAULT_DIALECT`; clients such as go-redis ask for dialect 2 on each query). Queries group as in Redis: in dialect 1 `a b|c` is `(a b)|c`, `-a b` is `NOT(a b)` and `@f:a b` scopes both words; in dialect 2 `-a b` is `NOT(a) b`, `@f:a b` scopes the first, and a union of three texts or more is whole before a field that follows it (`a|b|c @f:d` is `(a|b|c) @f:d`, while `a|b @f:c` is `a|(b @f:c)`) and may not have a field among its later members. Syntax errors name the same offset and text. A query may nest 5,000 levels deep. Dialect 1 has terms, `a|b`, `-expr`, `~expr` (optional), `"exact phrase"`, `prefix*`, `*suffix`, `*infix*`, `%fuzzy%` (one to three `%` for the edit distance), parentheses, `@field:expr`, `@a|b:expr`, `@num:[min max]` with `(` for exclusive bounds and `-inf`/`+inf`, `@tag:{a | b}`, `@geo:[lon lat radius unit]`, `expr => {$weight: n}`, and `*` for every document. As in RediSearch, an index with a TEXT field `WITHSUFFIXTRIE` answers `*suffix`, `*infix*` and `w'pattern'` from its suffix trie: only that field's terms (every term it has held, as RediSearch never takes one out), in the trie's order, which decides the term a union of them stops at; such a query limited to another TEXT field fails with `Contains query on fields without WITHSUFFIXTRIE support`, in `FT.EXPLAIN` too. `scripts/diff-fuzz-search.py` compares random documents and queries with Redis 8.2 (scores to the last digit) and 8.12 (the documents found). `FT.EXPLAIN` prints the parse tree as Redis does. Dialect 2 and later add `$name` parameters from `PARAMS`, `@num>5`-style comparisons, `ismissing(@field)`, `w'pattern'` wildcards, quoted phrases that keep their stop words, and vector queries. A VECTOR field indexes a blob of `DIM` numbers of its `TYPE` (or a JSON array); a key whose blob has the wrong size, like one whose NUMERIC field is not a number, is left out of the index, as in Redis. `*=>[KNN k @field $blob [AS name]]` returns the k nearest documents, or `(filter)=>[KNN ...]` the k nearest of those the filter matches, with the distance as `__field_score` (or `name`); `@field:[VECTOR_RANGE radius $blob]` matches the documents within a distance and yields it with `=>{$YIELD_DISTANCE_AS: name}`. Distances are squared L2, `1 - inner product`, or cosine distance of unit vectors, computed as RediSearch's vector library computes them — in order below 16 dimensions and in the AVX or AVX-512 kernels' lane order above — so they agree with Redis on the same CPU to the last bit. FLAT and HNSW indexes are both searched exactly. Terms are lower-cased and English stop words dropped; a stop word may not open a quoted phrase, as in Redis. Words are expanded with their synonym groups (`FT.SYNUPDATE`; a document indexes `~group` with each word of a group, and a query adds it to the word's union) and their stems unless `VERBATIM`, as RediSearch's expander adds them (`+stem` and the stem): RediSearch's Snowball 2.1.0 stemmers, translated from its C, for the query's `LANGUAGE` or the index's (Arabic, Armenian, Basque, Catalan, Danish, Dutch, English, Finnish, French, German, Greek, Hindi, Hungarian, Indonesian, Irish, Italian, Lithuanian, Nepali, Norwegian, Portuguese, Romanian, Russian, Serbian, Spanish, Swedish, Tamil, Turkish and Yiddish; Chinese is not stemmed, and is not segmented as RediSearch's friso does). Without `SKIPINITIALSCAN`, `FT.SYNUPDATE` indexes the documents again; with it, documents written before keep the synonyms they were written with. `FT.CREATE ... SKIPINITIALSCAN` leaves out the keys that exist until they are written again; `FT.SYNDUMP` lists the terms in the order they were added, where Redis uses its hash table's order. Results are ranked with the query's `SCORER`, or `search-default-scorer`: RediSearch's `BM25STD` (the default), `BM25STD.NORM` (each score over the highest), `BM25STD.TANH`, the older `BM25`, `TFIDF`, `TFIDF.DOCNORM`, `DISMAX`, `DOCSCORE` and `HAMMING` (0, as no document has a payload), named in capitals as RediSearch registers them (`SCORER tfidf` is `No such scorer tfidf`), with RediSearch's formulas, including the slop `TFIDF` and `BM25` divide by (the distance between the terms an intersection matched). `BM25STD` is computed as Redis computes it (with glibc's logarithm, to the last bit, for the IDF): field-weighted term frequencies and document lengths, single-precision constants, a prefix or fuzzy term scoring its first matching term in term order, and tags scored per value. Documents with equal scores, and equal SORTBY values, come in document id order, the order their keys were last written. A document's fields are replied in the order the query first met them, the SORTBY field first, and RESP3 clients get RediSearch's map replies. Aggregation reducers are `COUNT`, `COUNT_DISTINCT`, `COUNT_DISTINCTISH`, `SUM`, `AVG`, `MIN`, `MAX`, `STDDEV`, `QUANTILE`, `TOLIST`, `FIRST_VALUE [BY property [ASC|DESC]]` and `RANDOM_SAMPLE`; `QUANTILE` is exact, where Redis answers within 1%, and groups come in the order of their first rows. `APPLY` and `FILTER` expressions are lexed, parsed and evaluated as RediSearch does: a signed number is one token (`@n-1` is a syntax error, `@n - 1` is not), unknown punctuation is skipped, comparisons do not chain, `NULL` is a value, strings compare as strings, a number against a numeric string as numbers and against any other string fails (`Error converting string`), `NULL` sorts lowest, `%` is `fmod`, and the functions are RediSearch's: `lower`, `upper`, `substr`, `format`, `split`, `to_number`, `to_str`, `exists`, `case`, `startswith`, `contains`, `strlen`, `log`, `log2`, `exp`, `floor`, `ceil`, `abs`, `sqrt`, `timefmt`, `parsetime`, `hour`, `minute`, `day`, `month`, `monthofyear`, `year`, `dayofmonth`, `dayofweek`, `dayofyear`, `geodistance` and `matched_terms` (the query terms the document matched, null after a sort or a group). The evaluator's error status carries from row to row, as in RediSearch: an error set before the first row is replied comes back as the reply, a later one ends the rows. The SORTBY and LIMIT between two GROUPBYs form one step, run where the first of them stands, as in RediSearch: a SORTBY keeps the first offset+num rows, or 10 without a LIMIT or MAX, and a FILTER after a LIMIT filters the page. A step may read only what earlier steps loaded or made, the query's yields, and (before the first GROUPBY) SORTABLE fields, or any field after `LOAD *`; SORTBY, GROUPBY and reducers also load schema fields themselves. Anything else is refused before the query runs with RediSearch's errors (``Property `x` not loaded nor in pipeline``, ``No such property `x` ``), and a row's fields come in the order the pipeline made them, the fields a step read first. An expression that reads a property a row lacks stops the reply at that row, as in Redis. Rows go through the `APPLY`, `FILTER` and `LOAD` steps, and a `LIMIT` among them, one row at a time, as through RediSearch's result processors: the error status carries from row to row in that order, and a full page reads no more documents. Argument errors come before the query's syntax errors, and both before a step's build errors (``Property `x` specified more than once``). An `APPLY` without `AS` names its value after the expression. `LOAD *` leaves the values a step writes and sends the fields it adds after the steps' own, in the order it first met them. `scripts/diff-fuzz-aggregate.py` compares random pipelines with Redis 8.12 (with `FUZZ_ROWSETS=1` a reply's rows as a multiset, as 8.12's group order changes from run to run). `WITHCURSOR` replies with the first `COUNT` rows (1000 by default) and a cursor id that `FT.CURSOR READ` continues from; as in RediSearch, a streamed aggregation's chunk counts the documents read for it, a sorted or grouped one and FT.SEARCH send their total with the first chunk, documents written or deleted between reads are skipped, an index keeps at most 128 cursors, and idle cursors close after `MAXIDLE` (at most 300 seconds) when cursors are next swept or on `FT.CURSOR GC`. Scores of queries that combine clauses are Redis': an intersection sums its children in the order of their estimated sizes, and a union those that matched, except that a prefix, suffix, pattern or fuzzy term counts the first of its terms the document holds (past `UNION_ITERATOR_HEAP` terms Redis picks another one of them). A TEXT field with `PHONETIC dm:en` (or `fr`, `pt`, `es`) also indexes each word of three letters or more by its Double Metaphone code, and a term queried over it finds the words that sound alike (`Jon` and `John`) unless `$phonetic: false`. `SLOP n` and `INORDER` (or `$slop`, `$inorder` on a parenthesised group) keep an intersection's terms within n other words of each other, in order, counted over the indexed words of all the TEXT fields as RediSearch counts them: an empty value takes a position, and the values of a multi-value JSON field lie `MULTI_TEXT_SLOP` (100) apart. Once the schema names a field with `AS`, a JSON TEXT field whose path may give its values in no defined order (a wildcard, slice, union, filter or `..`) refuses them. `INDEXEMPTY` indexes a field's empty value, which `@field:''` (dialect 2) finds. A `GEOSHAPE [FLAT|SPHERICAL]` field holds a WKT `POINT` or `POLYGON` (holes allowed); `@field:[WITHIN|CONTAINS|INTERSECTS|DISJOINT $shape]` compares it with a shape given in `PARAMS`, with boost.geometry's meaning; an invalid polygon is not indexed, and as a query shape is refused with boost.geometry's message. SPHERICAL edges are great circles, where Redis uses geodesics: shapes that touch within a few hundredths of a degree may compare differently. A NUMERIC field's values are kept in order, in runs of at most 512, so a filter finds its documents by binary search; a deleted or rewritten document's values leave at once. A GEO field files its points in the same way under the number of the cell they fall in (as Redis' 52-bit geohashes); `@geo:[lon lat radius unit]` (and `GEOFILTER`) reads the cells of the boxes that cover the circle, and a point matches when the middle of its cell is within the radius by the haversine distance (a mile is 1609.34 meters). `FT.PROFILE` shows one `NUMERIC` or `GEO` iterator per filter, named by the least and greatest value of the runs it touches and estimated by the documents in them. That is Redis' output while a field has few distinct values; Redis cuts larger fields into a tree of ranges and shows a union of them. `FT.INFO` counts a run as a block, and `search-_numeric-ranges-parents` is accepted and changes nothing. A term's documents sit in blocks of 100 and a tag value's in blocks of 1000, as in RediSearch's inverted indexes: a document goes to the last block until it is full, and a deleted one leaves its block part full (the garbage collector rewrites a block from the documents left, and drops one left empty), which `FT.INFO`'s `total_inverted_index_blocks` counts. A hash write reindexes a document (under a new id) only when the fields it changed include one the index reads, as RediSearch 8.12 takes its keyspace events: a write of other fields (or `HDEL` of a missing field, `HSETNX` of a present one) leaves an indexed document and its id as they were, a write of only the `SCORE_FIELD`, `PAYLOAD_FIELD` or `VECTOR` fields (`search-optimize-partial-update`) updates it in place when the key has no expiry, and `HEXPIRE` and `HPERSIST` reindex only an index with `INDEXMISSING` fields or a field gaining its first expiry; a key the index holds no document of yet is indexed by any write, and an index with a `FILTER`, a JSON document or a `LANGUAGE_FIELD` change is always reindexed. Known differences: a geo filter beside words does not take part in `SLOP` and `INORDER` (Redis then finds nothing), `WITHOUTCOUNT` with a `FILTER` before a `SORTBY` of a number keeps the rows Redis loses, tags or numbers joined by `|` do not add to the distance between terms that `TFIDF` and `BM25` divide by, `%word%` finds the words within the Levenshtein distance asked, where Redis also finds some one edit further, `FT._LIST` comes in a different order and `FT.INFO`'s memory figures are estimates, the date functions of a timestamp C cannot convert (infinite or NaN) return null where RediSearch reads uninitialized memory, and a value an `APPLY` copied from a property sorts and lists as in RediSearch 8.10 (8.2 sorts such values as equal and its `TOLIST` loses them). `HIGHLIGHT [FIELDS n field ...] [TAGS open close]` marks the words the query matched in the returned fields, and `SUMMARIZE [FIELDS n field ...] [FRAGS n] [LEN n] [SEPARATOR s]` keeps the best passages around them, with `LEN` words of context, as Redis does; a field without a match is left as it is, or cut to its first words when summarized. On a JSON index they need a `RETURN` that names the fields, each with a path that gives one value. `INKEYS` is an id list the query is intersected with, as in RediSearch, and `SLOP`/`INORDER` are checked on what each intersection matched. `WITHSCORES EXPLAINSCORE` replies each score with RediSearch 8.12's explanation tree (`[score, explanation]`), as each scorer builds it; `EXPLAINSCORE` without `WITHSCORES` is refused. The query's options come before the steps (`LOAD`, `APPLY`, `FILTER`, `GROUPBY`); `SORTBY`, `LIMIT`, `PARAMS`, `DIALECT`, `TIMEOUT` and `FORMAT` may stand among either, and malformed arguments fail with Redis 8.12's errors in its order. `EXPANDER` names what a word is joined with: `SBSTEM` its stem, `SYNONYM` its synonyms, `PHONETIC` its sound, `DEFAULT` all three and any other name nothing; `FT.SEARCH` runs `APPLY`, `LOAD` and `FILTER` steps given after its options as RediSearch does: in order, with the sorter and pager where `SORTBY` or `LIMIT` first stands, their keys replied before the document's fields. `FT.AGGREGATE ... WITHSCORES` sends each row's score. On a JSON index, dialect 3 and later reply each value as all its path's matches in a JSON array, and `FORMAT EXPAND` (RESP3) as RESP3 values, numbers as integers or doubles. A SORTABLE JSON field (always UNF) is read from the sorting vector as RediSearch 8.12 fills it: a path's single value as it is (whatever the path, and nothing for a null), an array or several values as their first value paired with the matches; from dialect 3 on every read of the field comes from there, and before it only the `SORTBY` field returned under its own name (an array's first value). Such a pair (RediSearch's trio) groups, compares, deduplicates in `TOLIST` and computes as its first value, and a `GROUPBY` key or `FIRST_VALUE` keeps it whole: dialect 3 replies its matches serialized and `FORMAT EXPAND` as RESP3 values, while inside a `TOLIST` list, or copied by an `APPLY`, it replies serialized in every dialect. In expressions it is neither a string nor a number: string arguments refuse it (`Invalid type (7)`), it tests false, `to_str()` and `upper()` read its first value and `geodistance()` gives `nan`. From dialect 4 on (if `DIALECT` comes before any `LOAD`, `APPLY`, `FILTER` or `GROUPBY`; or with `WITHOUTCOUNT`) `FT.SEARCH` is optimized as in RediSearch 8.12: a query that needs neither scores nor a sort replies in the index's order, and the total is the page's length. In `FT.AGGREGATE` too the total is then that of the page (10 without a `LIMIT`), and a `LIMIT` without a `SORTBY` gives the best scored rows of a query with words; `WITHCOUNT` counts every row in both, on each read of a cursor. `FT.CREATE` and `FT.ALTER` read their arguments as RediSearch's index parser does: the options in any order (the last `ON` and `PREFIX` count), each field type with its own options, then `SORTABLE [UNF]` and `NOINDEX` (any other word starts the next field), numbers as Redis' `string2ll` and `string2d` read them, with RediSearch's errors in its order; `FT.INFO` lists the index options and the rule as Redis does. The rule works as in RediSearch: `FILTER` keeps out of the index the documents its expression is false for (or cannot be evaluated on), `SCORE_FIELD` gives each document its score, `PAYLOAD_FIELD` its payload (`WITHPAYLOADS`, the `HAMMING` scorer against the query's `PAYLOAD`), and `LANGUAGE_FIELD` its language, whose stemmer stems its text (the index's `LANGUAGE` otherwise).

Each index keeps a compact parsed form of its documents (index terms with their weighted frequencies, numbers, tags, and the raw values of SORTABLE fields) with term and tag postings, built on the first query and updated as keys are written, so a query reads only the documents its terms, tags, numeric ranges and circles select (of clauses that must all match, the one that selects the fewest); a query that matches most documents examines every document of the index. That takes roughly 600–800 bytes per small document; `INFO search` reports it as `search_used_memory_indexes`. It is not counted in `used_memory`, so `maxmemory` does not cover it. Sorting by a field that is neither SORTABLE nor NUMERIC reads each matching key. `FT.CONFIG` has RediSearch 8.12's 70 options with their help texts, defaults and validation; `DEFAULT_DIALECT`, `MINPREFIX`, `MAXPREFIXEXPANSIONS`, `MINSTEMLEN`, `UNION_ITERATOR_HEAP`, `CURSOR_MAX_IDLE`, `INDEX_CURSOR_LIMIT`, `MAXSEARCHRESULTS` and `MAXAGGREGATERESULTS` take effect, the others are kept for clients that read them. `FT.PROFILE` runs a query and describes it as RediSearch does: the iterator tree with each iterator's reads and estimated matches (deleted documents' ids are not read, where Redis reads and skips them), and the result processors with the results each passed on, counted as RediSearch's pull-driven pipeline counts them (a `LIMIT` or a failing `FILTER` stops the reading early); a KNN shows the vector search mode RediSearch 8.12 picks (the ad hoc or the batches search, with its batches) and a vector range the lazy id list it reads. `FT.PROFILE ... HYBRID` profiles an `FT.HYBRID` as 8.12 does: each subquery as a shard pipeline (the text one sorting its window by score, the vector one yielding and normalizing its distances, a loader per `LOAD` step, a depleter the merger reads its window from) and the coordinator's merger and tail; the profile follows the reply's fields in RESP2 and is its `Profile` field in RESP3. Without search workers (`search-workers 0`) the profiles leave out `Total GIL time` and the loaders are plain `Loader`s, as in 8.12. Times are measured for the whole command and its parsing only. `FT.DROP` deletes the documents unless `KEEPDOCS`; the `_IFNX`/`_IFX` variants succeed when there is nothing to do, as RediSearch's coordinator expects. `FT.SPELLCHECK` suggests, for each query term the index lacks (stop words included, as RediSearch parses the query without a stop word list), the index terms and INCLUDE dictionary terms within DISTANCE edits, as RediSearch's Levenshtein automaton finds them (a word whose last letter is one edit too many still matches), scored by the documents holding them; EXCLUDE dictionaries silence a term. Dictionaries (`FT.DICTADD`) belong to the server, persist and replicate, and FLUSHALL clears them, as in Redis. `FT.SUGADD` keeps an auto-complete dictionary in a key of type `trietype0`, RediSearch's trie: `FT.SUGGET` returns the best five (or `MAX`) strings starting with the prefix, compared case-folded, or within one edit with `FUZZY`, scored and ordered as Redis scores and orders them (an exact match first, longer strings lower, fuzzy matches lower again); checked against Redis 8.2 on random dictionaries. The dictionary is saved, replicated and dumped like other keys. `FT.ADD` (and its alias `FT.SAFEADD`), `FT.DEL` and `FT.GET` remain from RediSearch 1, as in Redis 8.12: `FT.ADD index id score [REPLACE] [PARTIAL] [NOCREATE] [IF expr] [LANGUAGE l] [PAYLOAD p] FIELDS ...` writes the document as a hash at its id, with a score other than 1, the language and the payload as `__score`, `__language` and `__payload`, which the index's rule then reads (`FT.INFO` shows them); `REPLACE` writes over a document (`PARTIAL` keeps its other fields), `NOCREATE` only updates one, and `IF` only when its expression, over the document's schema fields, holds (`NOADD` otherwise), with RediSearch 8.12's errors in its order.

---

## Graph Commands

```
GRAPH.CREATE graphName
GRAPH.LIST
GRAPH.DELETE graphName
GRAPH.INFO graphName
GRAPH.ADDNODE graphName label [key value ...]
GRAPH.GETNODE graphName nodeID
GRAPH.DELNODE graphName nodeID
GRAPH.ADDEDGE graphName fromID toID relation [key value ...]
GRAPH.GETEDGE graphName edgeID
GRAPH.DELEDGE graphName edgeID
GRAPH.NEIGHBORS graphName nodeID [relation]
GRAPH.QUERY graphName query
GRAPH.RO_QUERY graphName query
```

A graph is a hash key marked by a `__graph` field: nodes are its fields `n:<id>` and edges `e:<id>`, so a graph belongs to the selected database, is saved in the RDB and the AOF (recorded as `HSET`, `HDEL` and `DEL`), is replicated, and goes with `DEL` and `FLUSHALL`; a key holding anything else answers `WRONGTYPE`. Ids count up from 1 and are not reused. Property values are strings. `GRAPH.ADDNODE` and `GRAPH.ADDEDGE` make the graph when it is missing; deleting a node deletes its edges.

`GRAPH.QUERY` (and `GRAPH.RO_QUERY`) runs a read-only subset of Cypher and replies as RedisGraph does: the column names, the rows, and two statistics lines. Nodes reply as `[[id, n], [labels, [label]], [properties, [[key, value], ...]]]` and edges as `[[id, n], [type, t], [src_node, n], [dest_node, n], [properties, ...]]`. A query is `MATCH pattern[, pattern ...] [MATCH ...] [WHERE condition] RETURN [DISTINCT] item [AS name], ... [ORDER BY item [ASC|DESC], ...] [SKIP n] [LIMIT n]`:

- Patterns: `(n:Label {key: value})`, joined by `-[r:TYPE|OTHER {key: value}]->`, `<-[...]-` or `-[...]-` (either direction; `-->`, `<--` and `--` without brackets). Each part is optional. A relationship is matched once per row, as Cypher requires.
- Conditions: `=`, `<>`, `<`, `<=`, `>`, `>=`, `IN [list]`, `CONTAINS`, `STARTS WITH`, `ENDS WITH`, `IS [NOT] NULL`, `AND`, `OR`, `XOR`, `NOT`, arithmetic, and the functions `id`, `labels`, `type`, `toLower`, `toUpper`, `toString`, `toInteger`, `toFloat`, `size` and `abs`. A string property compares with a number as the number it reads as, so `n.age > 30` works on `age "34"`.
- RETURN items: expressions, and the aggregates `count(*)`, `count([DISTINCT] x)`, `sum`, `avg`, `min`, `max` and `collect`, which group by the other items.

Writing clauses (`CREATE`, `MERGE`, `SET`, `DELETE`, `REMOVE`), `OPTIONAL MATCH`, `WITH`, `UNWIND`, parameters and variable-length relationships are refused with an error; write with the GRAPH commands above. A query whose MATCH finds more than 250,000 rows fails.

---

## Vector Set Commands

Redis 8's vector sets, with their commands, replies and saved format, on CacheStorm's own index: a key of type `vectorset` holding elements, each with a vector and optional JSON attributes, indexed by an HNSW graph for similarity search.

```
VADD key [REDUCE dim] FP32 blob|VALUES n v1 ... vn element [CAS] [NOQUANT|Q8|BIN] [EF build-ef] [SETATTR json] [M links]
VSIM key ELE element|FP32 blob|VALUES n v1 ... vn [WITHSCORES] [WITHATTRIBS] [COUNT n] [EPSILON d] [EF search-ef] [FILTER expr] [FILTER-EF n] [TRUTH] [NOTHREAD]
VREM key element
VEMB key element [RAW]
VCARD key
VDIM key
VINFO key
VLINKS key element [WITHSCORES]
VSETATTR key element json
VGETATTR key element
VRANDMEMBER key [count]
VISMEMBER key element
VRANGE key start end [count]
```

Vectors are normalized and stored as Redis stores them: 8-bit quantized by default (`Q8`), or as floats (`NOQUANT`) or signs (`BIN`), so `VEMB`, `VEMB RAW` and `DEBUG DIGEST-VALUE` are Redis's (checked against 8.2 and 8.12). Similarity scores are Redis's within 6e-8, the last bit of a 32-bit float, by which 8.2 and 8.12 also differ from each other. `TRUTH` searches exhaustively. Without it the search goes through an HNSW graph built and searched by CacheStorm's own code, so `VLINKS` and the elements an approximate search misses are not Redis's, and elements with equal scores may come in another order. Every element of the graph stays reachable whatever is added and removed, and `FILTER-EF` bounds the elements whose neighbors a filtered search explores.

`FILTER` takes Redis's expression language (`.year > 1950 and .genre in ["a", "b"]`, arithmetic, `**`, string and tuple membership) over the element's JSON attributes, with Redis's coercions. It takes a little more than Redis: `null` in parentheses, `!!x`, numbers of any length, and `\uXXXX` escapes in attributes, which match the character they name. It refuses expressions with the operator after its operands (`1 2 +`), which Redis lets through.

`REDUCE` projects vectors with Redis's deterministic matrix.

Vector sets are saved in snapshots and DUMP payloads in Redis 8's `vectorset` encoding, graph included, so they move to and from Redis 8 by RDB file, full sync, DUMP/RESTORE and MIGRATE; the AOF rewrite stores them with RESTORE. `VADD`, `VREM` and `VSETATTR` are replicated; unlike Redis, a `VADD` that updates an existing element is replicated too. As in Redis, `COPY` refuses a vector set (`ERR not supported for this module key`) and removing the last element deletes the key. Searches run concurrently with each other and wait for writes to the same set.

---

## Probabilistic Commands

These follow RedisBloom, the probabilistic module built into Redis 8: the same syntax, replies and error texts (some of which, as in RedisBloom, carry no `ERR` prefix). Each structure is a key of its own type (`TYPE` reports `MBbloom--`, `MBbloomCF`, `CMSk-TYPE`, `TopK-TYPE` and `TDIS-TYPE` for t-digests). They live in the selected database, expire, are deleted and flushed like any key, and are saved in snapshots and the AOF, replicated, and moved by DUMP/RESTORE and MIGRATE. The structures are RedisBloom's own: the same MurmurHash functions, sizes, layouts, eviction and compression, so each false positive, each item a top-k list drops and each t-digest centroid is the one Redis gives (checked against 8.2 and 8.12) (top-k decay draws random numbers, so with a decay below 1 the drops can still differ). RESP3 clients get booleans, maps and doubles where RedisBloom sends them. One structure may take at most 512 MB; a larger request fails with `ERR Insufficient memory to create filter`.

### Bloom Filter

A scalable filter: the first sub-filter has half the requested error rate (capped at 0.25) and, when the newest holds its capacity, a larger one (by the expansion factor, 2 by default) with half the error rate of the last is added. `NONSCALING` or `EXPANSION 0` makes a full filter refuse new items. `BF.ADD`/`BF.MADD` create a filter of capacity 100 at error rate 0.01 when the key is absent.

```
BF.RESERVE key error_rate capacity [EXPANSION expansion] [NONSCALING]
BF.ADD key item                       # 1 if added, 0 if it may already exist
BF.MADD key item [item ...]
BF.INSERT key [CAPACITY c] [ERROR e] [EXPANSION x] [NOCREATE] [NONSCALING] ITEMS item [item ...]
BF.EXISTS key item
BF.MEXISTS key item [item ...]
BF.CARD key
BF.INFO key [CAPACITY | SIZE | FILTERS | ITEMS | EXPANSION]
BF.SCANDUMP key iterator              # [next iterator, chunk]; start at 0, done at 0
BF.LOADCHUNK key iterator data        # replays SCANDUMP's chunks, here or on Redis 8
BF.DEBUG key
```

### Cuckoo Filter

One-byte fingerprints in buckets of `BUCKETSIZE` (2 by default); the bucket count is capacity divided by the bucket size, rounded to a power of two, and the expansion is rounded up to one too. When an item finds no place after `MAXITERATIONS` relocations, a filter `EXPANSION` times larger is added, or with `EXPANSION 0` the add fails with `Filter is full` (`CF.INSERT` and `CF.INSERTNX` reply `-1` for that item instead). Deleting compacts later filters into earlier ones once deletions pass a tenth of the items; a filter may have at most 32 sub-filters. `CF.ADD` creates a filter of capacity 1000 when the key is absent.

```
CF.RESERVE key capacity [BUCKETSIZE bucketsize] [MAXITERATIONS maxiterations] [EXPANSION expansion]
CF.ADD key item
CF.ADDNX key item
CF.INSERT key [CAPACITY capacity] [NOCREATE] ITEMS item [item ...]
CF.INSERTNX key [CAPACITY capacity] [NOCREATE] ITEMS item [item ...]
CF.EXISTS key item
CF.MEXISTS key item [item ...]
CF.COUNT key item
CF.DEL key item
CF.INFO key
CF.COMPACT key                        # moves fingerprints into older filters, dropping emptied ones
CF.SCANDUMP key iterator
CF.LOADCHUNK key iterator data
CF.DEBUG key
```

`SCANDUMP` and `LOADCHUNK` use RedisBloom's chunk formats byte for byte, so a filter dumped from Redis 8 loads here and one dumped here loads into Redis 8.

### Count-Min Sketch

Counters of `CELL_SIZE` bytes (RedisBloom 8.12): 1, 2, 4 (the default) or 8, holding up to 255, 65,535, 4,294,967,295 or 9,223,372,036,854,775,807. `CMS.INFO` reports a size other than 4 as `cell_size` (Redis 8.12 always does, which clients written before it, go-redis up to 9.7 among them, fail on), and `CMS.MERGE` refuses sketches of different sizes (`CMS: cell size is not equal`). An increment may be negative. One that would take any of the item's counters past its maximum or below zero, or the sketch's total past 2^63-1 or below zero, changes nothing and is reported for that item as `CMS: INCRBY overflow` or `CMS: INCRBY underflow`; the other items of the command still count. A `CMS.MERGE` whose weighted sums leave the counters' range fails with `CMS: MERGE overflow` and changes nothing. Sketches with the default size are saved and dumped as RedisBloom has always saved them, so Redis before 8.12 loads them; the other sizes use 8.12's format.

```
CMS.INITBYDIM key width depth [CELL_SIZE 1|2|4|8]
CMS.INITBYPROB key error probability [CELL_SIZE 1|2|4|8]
CMS.INCRBY key item increment [item increment ...]
CMS.QUERY key item [item ...]
CMS.MERGE destination numkeys source [source ...] [WEIGHTS weight [weight ...]]
CMS.INFO key
```

### Top-K

HeavyKeeper with `depth` rows of `width` decaying counters (defaults 8, 7 and 0.9) and RedisBloom's min-heap of the `topk` items. `TOPK.ADD` and `TOPK.INCRBY` reply with the item each addition pushed out of the list, or nil. `TOPK.COUNT` of a listed item counts only the counters at or above the list's smallest count.

```
TOPK.RESERVE key topk [width depth decay]
TOPK.ADD key item [item ...]
TOPK.INCRBY key item increment [item increment ...]
TOPK.QUERY key item [item ...]
TOPK.COUNT key item [item ...]
TOPK.LIST key [WITHCOUNT]
TOPK.INFO key
```

---

## Resilience Commands

### Circuit Breaker

```
CIRCUITX.CREATE name failure_threshold timeout_ms [success_threshold]   # create or replace a closed circuit; OK
CIRCUITX.ALLOW name                  # 1 if a call may proceed, 0 while open (counts a rejection); an open circuit turns half-open after timeout_ms
CIRCUITX.RECORD name SUCCESS|FAILURE # record a call outcome; replies with the resulting state
CIRCUITX.OPEN name                   # force open; OK
CIRCUITX.CLOSE name                  # force closed; OK
CIRCUITX.HALFOPEN name               # force half-open; OK
CIRCUITX.STATUS name                 # name, state, failures, successes, failure_threshold, success_threshold, timeout, retry_after
CIRCUITX.METRICS name                # total_failures, total_successes, rejected, failure_rate
CIRCUITX.RESET name                  # close and clear counters; OK
CIRCUITX.DELETE name                 # 1 if deleted, 0 if absent
```

Failures in the closed state open the circuit at `failure_threshold`; any failure in half-open reopens it, and `success_threshold` successes in half-open close it.

A circuit is a hash key holding `state`, `failures`, `successes`, `failure_threshold`, `success_threshold`, `timeout`, `last_failure`, `last_state_change` (unix ms), `total_failures`, `total_successes` and `rejected`: per database, persisted and replicated, so an open circuit stays open across a restart. Changes are recorded in the AOF as `HSET`. A key holding anything else answers `WRONGTYPE`.

### Rate Limiter

```
RATELIMITER.CREATE name limit window_ms [strategy]   # at most limit (1-100000) requests in any window; creates or replaces; OK
RATELIMITER.TRY name                 # [allowed(1|0), remaining, window_ms]
RATELIMITER.WAIT name timeout_ms     # blocks until a slot frees; ms waited, or null on timeout
RATELIMITER.RESET name               # clear recorded requests; OK
RATELIMITER.STATUS name              # name, limit, current, strategy
RATELIMITER.DELETE name               # 1 if deleted, 0 if absent
# A RATELIMITER is a hash key (limit, window, strategy, next, and one field per
# slot holding a request time in ms): per database, persisted, replicated, and
# removed by DEL and FLUSHALL. A request is recorded as one small HSET.
# WAIT does not wait inside MULTI or scripts.
```

### Bulkhead

A bulkhead is a hash key marked by `__bulkhead` (its maximum) with `current` and `rejected`; the waiting count is per server. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
BULKHEAD.CREATE name max_concurrent  # OK
BULKHEAD.ACQUIRE name [timeout_ms]   # 1 when a permit is taken; without a timeout replies 0 at once if full, with one blocks up to timeout_ms, then 0
BULKHEAD.RELEASE name                # OK; error if no permit is held
BULKHEAD.STATUS name                 # name, current, max, waiting, rejected
BULKHEAD.DELETE name                 # 1 if deleted, 0 if absent
```

The blocking commands in this section (and `PROMISE.AWAIT`, `FUTURE.GET`) treat a `timeout_ms` of 0 as the 5-minute cap, never wait longer than that, and do not block inside `MULTI`/`EXEC`.

---

## Data Processing Commands

An aggregator keeps the count, sum, min and max of its values; a WINDOWX window is a ring of its last values; a join keeps each key's left and right values; a PARTITIONX log keeps each partition's values. Each is a hash key marked by a field naming its kind. It is per database, persisted and replicated, and changes are recorded as Redis commands.

### Aggregation

```
AGGREGATOR.CREATE name sum|avg|min|max|count  # replacing one at name; OK
AGGREGATOR.ADD name value            # OK
AGGREGATOR.GET name                  # the aggregate with six decimals (count as an integer); "0" when empty
AGGREGATOR.RESET name                # forget the values; OK
```

### Windowing

```
WINDOWX.CREATE name size             # the last size values, replacing one at name; OK
WINDOWX.ADD name value               # OK
WINDOWX.GET name                     # values with six decimals, oldest first
WINDOWX.AGGREGATE name sum|avg
```

### Stream Joins

```
JOINX.CREATE name                    # inner join on a key; type/condition args are rejected
JOINX.ADD name LEFT|RIGHT key value  # add a value to one side under key; OK
JOINX.GET name [key]                 # one [key k left l right r] row per matching pair, by key; optional key limits the rows
JOINX.DELETE name                    # 1 if deleted, 0 if absent
```

### Partitioning

```
PARTITIONX.CREATE name count         # replacing one at name; OK
PARTITIONX.ADD name key value        # append to the partition key hashes to; replies the partition
PARTITIONX.GET name index            # values in order
```

---


## Machine Learning Commands

Each object below is a hash key marked by a field naming its kind (`__feature`, `__embedding`, `__tensor`, `__dataset`, `__mlxperiment`, `__hyperparam`). It is per database, persisted and replicated, and changes are recorded as `HSET`, `HDEL` and `DEL`. Numbers must be finite and are replied with six decimals.

### Feature Commands

```
FEATURE.SET entity name value        # OK
FEATURE.GET entity name              # null if absent
FEATURE.DEL entity name              # 1 if deleted, 0 if absent
FEATURE.INCR entity name delta       # new value
FEATURE.VECTOR entity                # [name, value] pairs sorted by name
```

### Embedding Commands

```
EMBEDDING.CREATE id value [value ...]  # create or replace; OK
EMBEDDING.GET id                     # values; null if absent
EMBEDDING.DELETE id                  # 1 if deleted, 0 if absent
```

### Tensor Commands

```
TENSOR.CREATE name dim [dim ...] | value [value ...]  # the dims must multiply to the value count
TENSOR.GET name                      # shape, data; null if absent
TENSOR.ADD name other                # add other to name element-wise; OK
TENSOR.RESHAPE name dim [dim ...]    # same value count; OK
TENSOR.DELETE name                   # 1 if deleted, 0 if absent
```

---

## Tag-Based Invalidation Commands

Tags group keys so they can be deleted together. A key's tags live with the
key: they follow it through `RENAME`, `COPY`, `MOVE`, `MIGRATE`, slot
migration, snapshots, the AOF and replication, survive in-place writes
(`APPEND`, `SETRANGE`, `INCR`...), and go when a write replaces the value
(`SET` without `TAGS`, `GETSET`), as the TTL does.

```
SET key value [EX s|PX ms|EXAT ts|PXAT ms-ts|KEEPTTL] [NX|XX] [GET] [TAGS tag [tag ...]]
                                     # TAGS comes last; the tags replace the key's
SETTAG key value tag [tag ...]       # SET with tags, no expiry
ADDTAG key tag [tag ...]             # add tags to an existing key; how many were new
REMTAG key tag [tag ...]             # remove tags; how many it had
TAGS key                             # the key's tags
TAGKEYS tag [LOCAL]                  # the keys with the tag
TAGCOUNT tag [LOCAL]                 # how many keys have the tag
INVALIDATE tag [tag ...] [CASCADE] [LOCAL]
                                     # delete every key with any of the tags; the
                                     # number deleted. CASCADE (any case) also
                                     # reaches the tags linked below them
TAGLINK parent child [LOCAL]         # make child a tag below parent
TAGUNLINK parent child [LOCAL]       # remove that one link
TAGCHILDREN tag                      # the tags directly below tag, sorted
```

`INVALIDATE` is atomic: when it returns, every key the tags had when it ran
is gone, and a key tagged meanwhile is either deleted or written after it. It
publishes a `del` keyspace notification for each key it deletes, drops their
documents from search indexes, and reaches replicas and the AOF as `DEL`s of
those keys.

### In a cluster

The tag commands act on the whole cluster from whichever node receives them,
so a client sends `INVALIDATE` once, as it would to a single server:

- `INVALIDATE` runs on the node, then on every other master, and answers the
  total number of keys deleted. Each master's part is atomic on that master;
  the masters are not invalidated at one instant (Redis Cluster has no
  cross-node atomicity either). Replicas get the deletes from their masters.
- `TAGKEYS` and `TAGCOUNT` answer for every master's keys. On a replica they
  ask the masters, its own included.
- `LOCAL` keeps a command on the node it is sent to. So does running it
  inside `MULTI`/`EXEC` or a script, whose commands run on one node.
- A master that does not answer within `cluster-tag-fanout-timeout`
  milliseconds (default 1000; `CONFIG SET` changes it) makes the command
  fail with `TAGFANOUT`, naming what was done and the masters not reached,
  for example `-TAGFANOUT 812 keys deleted; not reached: <node-id> (i/o
  timeout)`. The commands are idempotent: send it again. A master the cluster
  has marked failed is not asked; its replica takes its keys over.
- The hierarchy is one for the cluster. The master of slot 0 orders its
  changes: another node forwards `TAGLINK`/`TAGUNLINK` to it, and it checks
  for cycles, numbers the change and hands it to every master, which pass it
  to their replicas. The nodes also send a digest of their hierarchy with
  every cluster bus `PING`; a node whose digest differs from another's
  fetches that node's hierarchy and keeps, link by link, the newer change.
  So a master that was down or partitioned while links changed, or a change
  made with `LOCAL`, catches up within a few seconds. `TAGSYNC` is the
  command the nodes fetch it with, refused to clients.

The node waits for the other masters after releasing its own locks, so it
keeps serving other clients meanwhile, and two nodes invalidating at once do
not wait on each other.

### Hierarchy

The hierarchy is a graph without cycles: a tag may sit below several parents,
and `TAGLINK` refuses a link of a tag to itself or to one of its own
ancestors (`ERR the link would make the tag its own descendant`). It is saved
with snapshots and the AOF and sent to replicas.

The tag commands have entries in `COMMAND INFO` and `COMMAND DOCS` and belong
to ACL categories like Redis' commands: `SETTAG`, `ADDTAG`, `REMTAG`,
`INVALIDATE`, `TAGLINK` and `TAGUNLINK` are `@write`, the others `@read`, and
`SETTAG`, `ADDTAG`, `REMTAG` and `TAGS` take their key's ACL key permission.
The writes are refused in read-only scripts (`EVAL_RO`, `FCALL_RO`), count
towards the save rules, and those that may grow memory are refused with
`OOM` over `maxmemory` under `noeviction`.

`INFO tags` (or `INFO everything`) reports:

| Field | Meaning |
|---|---|
| `tags` | tags that have at least one key |
| `tag_memberships` | (tag, key) pairs |
| `tag_links` | links of the hierarchy |
| `invalidations` | `INVALIDATE` commands run since the last `CONFIG RESETSTAT` |
| `invalidated_keys` | keys they deleted |
| `invalidate_max_usec` | the longest one, in microseconds |

An `INVALIDATE` that takes `latency-monitor-threshold` or longer is recorded
as the `invalidate` event of `LATENCY`. The metrics endpoint exports
`cachestorm_tags`, `cachestorm_tag_memberships`,
`cachestorm_tag_invalidations_total` and
`cachestorm_tag_invalidated_keys_total`.

---

## Command Help

For detailed help on any command:

```redis
COMMAND INFO SET
COMMAND DOCS GET
```

Or visit the [CacheStorm documentation](https://github.com/cachestorm/cachestorm/docs) for comprehensive guides.

---

## Notes

- All Redis commands are fully compatible with standard Redis clients
- Extended commands follow the same RESP protocol
- Commands with `.` prefix are CacheStorm-specific extensions
- Use `COMMAND LIST` to see all available commands at runtime

---

## Namespace Commands

CacheStorm supports multi-tenant namespaces for data isolation.

```
SELECT index
```

---

## Workflow Commands

### State Machine

A state machine is a hash key marked by `__statem` (its initial state) with `current`, a field `s:<state>` per state (1 when final) and one per transition. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
STATEM.CREATE name initial           # name, initial, current; an existing machine is kept
STATEM.DELETE name                   # 1 if deleted, 0 if absent
STATEM.ADDSTATE name state [TRUE|FALSE]  # TRUE makes it final; OK
STATEM.ADDTRANS name from to event   # replaces the event's transition from that state; OK
STATEM.TRIGGER name event            # the new state; error when no transition matches
STATEM.CURRENT name
STATEM.CANTRIGGER name event         # 1 or 0
STATEM.EVENTS name                   # events valid from the current state, sorted
STATEM.RESET name                    # back to the initial state; OK
STATEM.ISFINAL name                  # 1 or 0
STATEM.INFO name                     # name, current, initial, is_final
STATEM.LIST                          # machines of the selected database, sorted
```

---

## Advanced Commands

The objects below are keys, per database, persisted and replicated, recorded in the AOF as `HSET`, `HDEL`, `ZADD`, `ZREM` and `DEL`; their `LIST` commands cover the selected database and reply sorted. An actor, DAG, secret, configuration namespace or ring is a hash key marked by a field naming its kind (`__actor`, `__dag`, `__secret`, `__config`, `__ring`); a trie is a sorted set of its words, all scored 0.

### Actor Model

An actor's mailbox is a queue in its hash: the fields `m:<seq>` between `head` and `tail`.

```
ACTOR.CREATE name                    # empty mailbox, replacing one at name; OK
ACTOR.DELETE name                    # 1 if deleted, 0 if absent
ACTOR.SEND name message              # mailbox length after the send
ACTOR.RECV name                      # oldest message, removed; null when empty
ACTOR.POKE name                      # oldest message, kept; null when empty
ACTOR.PEEK name                      # same as POKE
ACTOR.LEN name                       # messages waiting, 0 for an unknown actor
ACTOR.LIST                           # actor names
ACTOR.CLEAR name                     # empty the mailbox; OK
```

### DAG (Directed Acyclic Graph)

```
DAG.CREATE name                      # create or replace an empty DAG; OK
DAG.DELETE name                      # 1 if deleted, 0 if absent
DAG.ADDNODE name node                # 1 if added, 0 if it exists
DAG.ADDEDGE name from to             # both nodes must exist; an edge that would close a cycle is rejected; OK
DAG.TOPO name                        # topological order, ties broken by name
DAG.PARENTS name node                # sorted direct parents
DAG.CHILDREN name node               # sorted direct children
DAG.LIST                             # DAG names
```

### Parallel Processing

```
PARALLEL.MAP key command
PARALLEL.REDUCE operation arg2 value [value ...]
PARALLEL.FILTER key command
```

### Secrets Management

Values are stored as given, not encrypted; protect them with ACLs and, at rest, with disk encryption.

```
SECRET.SET key value                 # set the value, starting at version 1 or adding a version; OK
SECRET.GET key                       # value or null
SECRET.DELETE key                    # 1 if deleted, 0 if absent
SECRET.LIST                          # secret keys
SECRET.ROTATE key newValue           # existing secrets only; replies the new version
SECRET.VERSION key                   # version, updated_at; null if absent
```

### Configuration

A namespace is a hash key whose fields are its settings (`__config` is reserved); it goes with its last setting.

```
CONFIG.SET ns key value              # OK
CONFIG.GET ns key                    # value or null
CONFIG.DELETE ns key                 # 1 if deleted, 0 if absent
CONFIG.LIST [ns]                     # key, value pairs of ns, or ns:key, value pairs of every namespace, sorted
CONFIG.NAMESPACE ns                  # create an empty namespace; OK
CONFIG.IMPORT ns key value [key value ...]  # number of settings set
CONFIG.EXPORT ns                     # key, value pairs, sorted
```

### Data Structures

```
TRIE.ADD name word                   # recorded as ZADD name 0 word; OK
TRIE.SEARCH name word                # 1 if the word was added
TRIE.PREFIX name prefix              # 1 if a word starts with prefix
TRIE.DELETE name word                # recorded as ZREM; 1 if removed, 0 if absent
TRIE.AUTOCOMPLETE name prefix        # words starting with prefix, sorted

RING.CREATE name replicas            # consistent-hash ring, replicas = virtual nodes per node (1-1024), replacing one at name; OK
RING.ADD name node                   # node count after the add
RING.GET name key                    # node that owns key; null if the ring is empty
RING.NODES name                      # nodes sorted by name
RING.REMOVE name node                # 1 if removed, 0 if absent

SEM.CREATE name max                  # create or replace with max permits; OK
SEM.ACQUIRE name permits [timeout_ms] # blocks until permits are free: 1 acquired, 0 on timeout; 0 or omitted waits indefinitely; no blocking inside MULTI/EXEC
SEM.TRYACQUIRE name permits          # never blocks; 1 acquired, 0 otherwise
SEM.RELEASE name permits             # OK; error if it would exceed max
SEM.VALUE name                       # value, max, waiters
```

A `SEM` semaphore is a hash key holding `value` (free permits) and `max`: per database, persisted and replicated, so permits taken before a restart stay taken; changes are recorded as `HSET`. A key holding anything else answers `WRONGTYPE`.

---

## Encoding Commands

```
MSGPACK.ENCODE json                  # one JSON document to MessagePack bytes
MSGPACK.DECODE msgpack               # raw MessagePack bytes to JSON text


URL.ENCODE string
URL.DECODE string

XML.ENCODE tag value                 # <tag>escaped value</tag>
XML.DECODE xml                       # one text-only element; [tag, text]

YAML.ENCODE json                     # one JSON document to YAML
YAML.DECODE yaml                     # one YAML document to JSON text

CBOR.ENCODE json                     # one JSON document to CBOR bytes
CBOR.DECODE cbor                     # raw CBOR bytes to JSON text

CSV.ENCODE rows [DELIMITER delim]
CSV.DECODE csv [DELIMITER delim]

UUID.GEN [VERSION version]
UUID.VALIDATE uuid
UUID.VERSION uuid

ULID.GEN
ULID.EXTRACT ulid

TIMESTAMP.NOW                        # unix, unix_milli, iso
TIMESTAMP.PARSE input                # unix seconds/ms, RFC 3339, 2006-01-02 or "2006-01-02 15:04:05" (UTC); unix, iso
TIMESTAMP.FORMAT unix_seconds layout # Go reference layout, server-local time zone
TIMESTAMP.ADD unix_seconds unit amount   # unit: second|minute|hour|day|week|month|year
TIMESTAMP.DIFF unix1 unix2 unit      # unix2 - unix1 in second|minute|hour|day|millisecond|microsecond|nanosecond
TIMESTAMP.STARTOF unix_seconds unit  # UTC start of the second|minute|hour|day|week (Sunday)|month|year
TIMESTAMP.ENDOF unix_seconds unit    # last second of that UTC period

DIFF.TEXT text1 text2                # Myers line diff: added, removed, unchanged counts and the diff lines (" ", "-", "+")
DIFF.JSON json1 json2                # added, removed, changed top-level keys

```

A `POOL` is a hash key marked by `__pool` (its maximum size) with `head`, `tail` and the items `i<n>`. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`.

```
POOL.CREATE name max_size            # create or replace an empty pool; OK
POOL.GET name                        # take the oldest item; null if absent or empty
POOL.PUT name item                   # 1, or 0 when full; error if absent
POOL.CLEAR name                      # empty the pool; OK
POOL.STATS name                      # name, size, max_size, available; null if absent
```

---

## Digest Commands

```
DIGEST.MD5 data
DIGEST.SHA1 data
DIGEST.SHA256 data
DIGEST.SHA512 data
DIGEST.HMAC algorithm key data
DIGEST.HMACMD5 key data
DIGEST.HMACSHA1 key data
DIGEST.HMACSHA256 key data
DIGEST.HMACSHA512 key data
DIGEST.CRC32 data
DIGEST.ADLER32 data
DIGEST.BASE64ENCODE data
DIGEST.BASE64DECODE data
DIGEST.HEXENCODE data
DIGEST.HEXDECODE data

CRYPTO.HASH algorithm data
CRYPTO.HMAC algorithm key data
```

---

## Event Commands

### Event Sourcing

```
EVENT.EMIT name [field value ...]    # id, name, timestamp
EVENT.GET name [limit]               # newest events for name (limit defaults to 10), each with id, name, timestamp and data
EVENT.LIST                           # newest 100 events of any name
EVENT.CLEAR                          # drop every event; OK
```

### Compression

```
COMPRESS.RLE data
DECOMPRESS.RLE data
COMPRESS.LZ4 data
DECOMPRESS.LZ4 data
COMPRESS.CUSTOM algorithm data [LEVEL level]
```

### Queue & Stack

A queue or a stack is a list key: a queue pushes at the tail and pops at the head, a stack pushes and pops at the tail. Being keys, they belong to the selected database, are saved in the RDB and the AOF, are replicated, and go with `DEL`, `FLUSHDB` and `FLUSHALL`; the list commands (`LRANGE`, `LLEN`, `BLPOP`, ...) work on them, and a name holding another type answers `WRONGTYPE`. `CREATE` only checks the name, since a list exists while it has elements; `CLEAR` deletes it.

```
QUEUE.CREATE name                # OK
QUEUE.PUSH name item [item ...]  # length after the push (RPUSH)
QUEUE.POP name                   # head item or null (LPOP)
QUEUE.PEEK name                  # head item or null
QUEUE.LEN name
QUEUE.CLEAR name                 # OK

STACK.CREATE name
STACK.PUSH name item [item ...]  # RPUSH
STACK.POP name                   # RPOP
STACK.PEEK name                  # top item or null
STACK.LEN name
STACK.CLEAR name
```

---

## Utility Commands

### Rate Limiting

Each limiter is a hash key holding its settings and state (times in unix milliseconds): per database, persisted and replicated like any key, removed by `DEL` and `FLUSHALL`, and recorded in the AOF as `HSET` (and `DEL` when replaced), so Redis loads it. A key holding anything else answers `WRONGTYPE`; a missing limiter is an error except where noted.

An integer token bucket: `refillRate` tokens come back every whole `intervalMs`, up to `maxTokens`. Fields `max_tokens`, `refill_rate`, `interval_ms`, `tokens`, `last_refill`.

```
RL.CREATE key maxTokens refillRate intervalMs  # create or replace, full; OK
RL.ALLOW key tokens        # [allowed 1/0, tokens left, unix seconds of the next refill]
RL.GET key                 # tokens, max_tokens, refill_rate, interval_ms; null if missing
RL.DELETE key              # 1 or 0
RL.RESET key               # refill to the maximum; 1, or 0 if missing
```

### Distributed Locks

A lock is a hash key with the fields `holder`, `token` and `renewals` that expires with the lock, as a Redis lock is a key set with `NX PX`. It belongs to the selected database, is saved in the RDB and the AOF with its absolute deadline (recorded as `HSET` and `PEXPIREAT`, so a restart or a replica keeps the deadline it was given), is replicated, and is released by `DEL`, `FLUSHDB` and `FLUSHALL`; `PTTL` and `HGETALL` read it. A key holding anything but a lock answers `WRONGTYPE`. TTLs are positive milliseconds.

```
LOCK.TRY key holder token ttlMs                # 1 taken (or renewed by its holder), 0 held by another
LOCK.ACQUIRE key holder token ttlMs timeoutMs  # as TRY, waiting up to timeoutMs (0 = no wait; no wait inside MULTI or scripts)
LOCK.RELEASE key holder token                  # 1 released, 0 not held by this holder and token
LOCK.RENEW key holder token ttlMs              # 1 renewed, 0 not held by this holder and token
LOCK.INFO key                                  # holder, expires_at (Unix s), ttl_ms, renewals; null when free
LOCK.ISLOCKED key
```

### ID Generation

An ID sequence is a hash key marked by `__id` (its current number) with `increment`, `prefix`, `suffix` and `padding`. It is per database, persisted and replicated, so IDs keep rising across restarts; changes are recorded as `HSET` and `DEL`.

```
ID.CREATE name start increment [PREFIX p] [SUFFIX s] [PADDING n]  # first ID is start; replaces; OK
ID.NEXT name                         # the next ID
ID.NEXTN name count                  # count IDs, at most 65536
ID.CURRENT name                      # [last ID, its number]; null if absent
ID.SET name value                    # OK
ID.DELETE name                       # 1 if deleted, 0 if absent
```

```
SNOWFLAKE.NEXT [NODE node]
SNOWFLAKE.PARSE id
```

### Audit Logging

```
AUDIT.LOG command [key] [arg ...]    # add a manual entry; replies its id
AUDIT.GET id                         # id, timestamp, command, key, args, client_ip, user, success, duration_us; null if absent
AUDIT.GETRANGE start_ms end_ms       # entries whose timestamp (ms) is in the inclusive range
AUDIT.GETBYCMD command [limit]       # newest first, limit defaults to 100; case-sensitive (recorded names are uppercase)
AUDIT.GETBYKEY key [limit]           # newest first, limit defaults to 100
AUDIT.CLEAR                          # OK
AUDIT.COUNT                          # number of entries
AUDIT.STATS                          # total, success, failed, enabled, max_size, per-command counts
AUDIT.ENABLE                         # record every dispatched command (off by default); OK
AUDIT.DISABLE                        # OK
```

When enabled, every dispatched command is recorded with its first argument as the key and up to 16 further arguments (each capped at 128 bytes); `success` is false when the command replied with an error. AUTH, HELLO, ACL, CONFIG and MIGRATE are recorded by name only, without arguments. The log keeps the newest 10,000 entries.

### Feature Flags

A flag is a hash key marked by `__flag` (1 when enabled) with `description`, `created_at`, `updated_at` and each variant as `v:<key>`. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
FLAG.CREATE name [description]       # a disabled flag, replacing one at name; name, enabled
FLAG.DELETE name                     # 1 if deleted, 0 if absent
FLAG.GET name                        # name, enabled, description, created_at, updated_at; null if absent
FLAG.ENABLE name                     # 1, or 0 if absent
FLAG.DISABLE name
FLAG.TOGGLE name
FLAG.ISENABLED name                  # 1 or 0
FLAG.LIST                            # flags of the selected database, sorted
FLAG.LISTENABLED
FLAG.ADDVARIANT name key value       # OK; error if absent
FLAG.GETVARIANT name key             # null if absent
```

### Counters

A counter is a hash key marked by `__counter` (its value). It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`, and an increment that would overflow is refused.

```
COUNTER.GET name                     # 0 if absent
COUNTER.SET name value               # OK
COUNTER.INCR name                    # new value
COUNTER.DECR name
COUNTER.INCRBY name increment
COUNTER.DECRBY name decrement
COUNTER.DELETE name                  # 1 if deleted, 0 if absent
COUNTER.LIST                         # counters of the selected database, sorted
COUNTER.GETALL                       # name, value pairs, sorted
COUNTER.RESET name                   # OK; error if absent
COUNTER.RESETALL                     # every counter of the selected database to 0; OK
```

### Memory Management

```
MEMORY.TRIM
MEMORY.FRAG
MEMORY.PURGE
```

---

## Integration Commands

### Circuit Breaker

The same circuit as `CIRCUITX`, under a smaller command set; `CIRCUITX.*` commands work on it too.

```
CIRCUITBREAKER.CREATE name threshold timeoutMs   # create or replace a closed circuit (success threshold 1); OK
CIRCUITBREAKER.STATE name                        # name, state, failures, successes; open turns half-open after timeoutMs
CIRCUITBREAKER.TRIP name                         # record a failure; OK
CIRCUITBREAKER.RESET name                        # close it; OK
```

### Rate Limit

Each limiter is a hash key holding its settings and state (times in unix milliseconds): per database, persisted and replicated like any key, removed by `DEL` and `FLUSHALL`, and recorded in the AOF as `HSET` (and `DEL` when replaced), so Redis loads it. A key holding anything else answers `WRONGTYPE`; a missing limiter is an error except where noted.

A fixed window of `window` ms allowing `limit` requests per id. The hash holds `limit`, `window`, `window_start` and a field `c:<id>` per id seen in the current window; the first request of a new window drops the old counters.

```
RATELIMIT.CREATE name limit window   # create or replace; OK
RATELIMIT.CHECK name id              # [allowed 1/0, requests left, ms until the window ends]
RATELIMIT.RESET name                 # clear the counters; OK
RATELIMIT.DELETE name                # 1 or 0
```

### Cache Operations

A CACHE lock is a `LOCKX` lock: the hash key named, holding the holder and expiring with the lock (persisted, replicated, recorded as `HSET` and `PEXPIREAT`). Name the lock apart from the cached value, such as `lock:user:1`.

```
CACHE.LOCK key holder ttl_ms         # 1, or 0 when another holder has it; the same holder renews
CACHE.UNLOCK key holder              # 1 if the holder released it, else 0
CACHE.LOCKED key                     # 1 while held, else 0
CACHE.REFRESH key holder ttl_ms      # 1 if the holder's lock got the new TTL, else 0
```

### Array Operations

An array is a list key, so `LRANGE` and the other list commands read and change it; writes are recorded as `RPUSH`, `LPUSH`, `RPOP`, `LPOP` and, for the commands that rewrite it, `DEL` and `RPUSH`.

```
ARRAY.PUSH key value [value ...]     # new length
ARRAY.POP key                        # last item; null if empty
ARRAY.SHIFT key                      # first item; null if empty
ARRAY.UNSHIFT key value [value ...]  # put the values first, in the order given; new length
ARRAY.SLICE key start end            # items start..end-1
ARRAY.SPLICE key start count [value ...]  # the removed items
ARRAY.REVERSE key                    # OK
ARRAY.SORT key [ASC|DESC]            # by bytes; OK
ARRAY.UNIQUE key                     # keep the first of each item; how many it removed
ARRAY.MERGE dest src                 # append src's items to dest; dest's length
ARRAY.INTERSECT key1 key2            # key1's distinct items key2 has
ARRAY.DIFF key1 key2                 # key1's items key2 lacks
ARRAY.INDEXOF key value              # -1 if absent
ARRAY.LASTINDEXOF key value
ARRAY.INCLUDES key value             # 1 or 0
```

### Object Operations

An object is a hash key, so `HGETALL` and the other hash commands read and change it; writes are recorded as `HSET`, `HDEL` and `DEL`. Replies list the fields sorted.

```
OBJECT.KEYS key
OBJECT.VALUES key
OBJECT.ENTRIES key                   # field, value pairs
OBJECT.FROMENTRIES key field value [field value ...]  # replace the object; OK
OBJECT.MERGE dest src                # copy src's fields into dest; how many
OBJECT.PICK key field [field ...]    # keep only those fields; how many it kept
OBJECT.OMIT key field [field ...]    # remove those fields; how many
OBJECT.HAS key field                 # 1 or 0
OBJECT.GET key field                 # null if absent
OBJECT.SET key field value           # OK
OBJECT.DELETE key field              # 1 or 0
```

### Math Operations

```
MATH.ADD a b
MATH.SUB a b
MATH.MUL a b
MATH.DIV a b
MATH.MOD a b
MATH.POW base exp
MATH.SQRT x
MATH.ABS x
MATH.MIN a b [c ...]
MATH.MAX a b [c ...]
MATH.FLOOR x
MATH.CEIL x
MATH.ROUND x [DECIMALS decimals]
MATH.RANDOM [MIN min] [MAX max]
MATH.SUM key
MATH.AVG key
MATH.MEDIAN key
MATH.STDDEV value value [value ...]
```

### Geo Operations

```
GEO.ENCODE lat lon [PRECISION precision]
GEO.DECODE hash
GEO.DISTANCE lat1 lon1 lat2 lon2 [UNIT unit]
GEO.BOUNDINGBOX lat lon radius [UNIT unit]
```

### Captcha

A captcha is a hash key named by its id, marked by `__captcha` (the answer), that expires after five minutes; it is persisted and replicated.

```
CAPTCHA.GENERATE [length]            # 1-64 digits, 6 by default; id and answer
CAPTCHA.VERIFY id answer             # 1 and the captcha is used up when right, else 0
```

### Sequence

A sequence is a string key holding an integer, so `GET` and `INCRBY` read and change it; writes are recorded as `INCRBY` and `SET`.

```
SEQUENCE.NEXT name [increment]       # new value
SEQUENCE.CURRENT name                # 0 if absent
SEQUENCE.RESET name                  # set to 0; OK
SEQUENCE.SET name value              # OK
```

---

## String Processing Commands

String manipulation and text analysis on stored values.

```
STR.CONTAINS key substring
STR.ENDSWITH key suffix
STR.FORMAT format [arg ...]
STR.INDEX key substring
STR.JOIN separator part [part ...]
STR.LASTINDEX key substring
STR.LINES key
STR.PADLEFT key width padChar
STR.PADRIGHT key width padChar
STR.REPEAT key count
STR.REPLACE key old new
STR.REVERSE key
STR.SPLIT key delimiter
STR.STARTSWITH key prefix
STR.TITLE key
STR.TRIM key
STR.TRIMLEFT key
STR.TRIMRIGHT key
STR.TRUNCATE key length
STR.WORDS key
```

---

## Session Commands

Server-side session storage. A session is a hash key, named by its id, that expires with the session: its data fields sit beside a marker field, `__session_created` (the creation time in ms), which `SESSION.ALL` and `SESSION.GET` hide and `SESSION.SET` refuses. It belongs to the selected database, is saved in the RDB and the AOF with its absolute deadline (recorded as `HSET`, `HDEL`, `DEL` and `PEXPIREAT`), is replicated, and goes away at its deadline or with `DEL` and `FLUSHALL`. A key holding anything but a session answers `WRONGTYPE`. TTLs are positive milliseconds.

```
SESSION.CREATE id ttlMs        # create or replace, empty; [id, ttl]
SESSION.GET id field           # value or null
SESSION.SET id field value     # OK; keeps the deadline
SESSION.DELETE id [field]      # 1 removed, 0 not there (SESSION.DEL is the same)
SESSION.EXISTS id
SESSION.TTL id                 # ms left, -2 for no session
SESSION.REFRESH id ttlMs       # new deadline; OK
SESSION.ALL id                 # field, value, ...; null for no session
SESSION.CLEAR id               # remove the data, keep the session and deadline; OK
SESSION.LIST                   # sessions of the selected database (walks its keys, like KEYS)
SESSION.COUNT
SESSION.CLEANUP                # 0: expired sessions are removed by their expiry
```

---

## CRDT Commands

Conflict-free replicated data types for multi-node convergence. Each is a key, per database, persisted and replicated: an LWW register is a hash (`value`, `ts`); a G-counter a hash marked `__gcounter` with a field per node; a PN-counter a hash marked `__pncounter` with `p:<node>` and `n:<node>`; a G-set a set; an OR-set a hash marked `__orset` with a field per live tag and per tombstone. Changes are recorded as `HSET`, `HDEL`, `SADD` and `DEL`.

```
CRDT.GCOUNTER.INCR name node_id [amount]  # amount >= 0 (default 1); that node's new count
CRDT.GCOUNTER.GET name               # sum over nodes
CRDT.PNCOUNTER.INCR name node_id     # +1 for node_id; OK
CRDT.PNCOUNTER.DECR name node_id     # -1 for node_id; OK
CRDT.PNCOUNTER.GET name              # increments minus decrements
CRDT.GSET.ADD name value             # 1 if added, 0 if present
CRDT.GSET.GET name                   # members, sorted
CRDT.ORSET.ADD name value [tag]      # add an observed tag (generated if omitted); replies the tag
CRDT.ORSET.REMOVE name value [tag ...] # tombstone the given tags, or every observed tag; number of live tags removed
CRDT.ORSET.GET name                  # sorted values with at least one live tag
CRDT.ORSET.TAGS name value           # sorted live tags of value
CRDT.LWW.SET key value [timestamp]   # written only if timestamp (default now, ns) is newer; OK
CRDT.LWW.GET key                     # value or null
CRDT.LWW.DELETE key                  # 1 if deleted, 0 if absent
```

---

## Vector Commands

Vector embeddings with cosine similarity search. A store is a hash key holding its dimension in `__vector`, `__normalize` (`1` when it keeps vectors at unit length), and each vector as the field `v:<id>` of little-endian float64s. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`. Searches scan the store; for indexed search use `FT.SEARCH` with a vector field.

```
VECTOR.CREATE name dim [NORMALIZE]   # dim 1-65536; replaces a store already at name; OK
VECTOR.ADD name id dim value [value ...]  # exactly dim finite values; replaces the vector; OK
VECTOR.GET name id                   # components with six decimals, or null
VECTOR.DELETE name id                # 1 if deleted, 0 if absent
VECTOR.SEARCH name k dim value [value ...]  # k most similar: id and score, best first, ties by id
VECTOR.SIMILARITY name id1 id2       # cosine similarity
VECTOR.MERGE name id1 id2 [newid]    # store the mean as newid (id1_id2 by default); replies the id
VECTOR.NORMALIZE name id             # scale the vector to unit length; OK
VECTOR.DIMENSIONS name
VECTOR.STATS name                    # name, dimensions, vectors, normalize
```

---

## T-Digest Commands

Streaming quantile sketches using RedisBloom syntax, replies and error texts (doubles as bulk strings, or RESP3 doubles), with RedisBloom's estimates to the digit where samples do not repeat, and within the same error where they do. A missing key is an error. A t-digest is a key of type `TDIS-TYPE`, saved, replicated and expired like the other probabilistic structures.

```
TDIGEST.CREATE key [COMPRESSION compression]   # default 100; error if key exists; OK
TDIGEST.ADD key value [value ...]    # OK
TDIGEST.MERGE destination_key numkeys source_key [source_key ...] [COMPRESSION compression] [OVERRIDE]  # OK
TDIGEST.QUANTILE key quantile [quantile ...]   # one double per quantile (0..1)
TDIGEST.CDF key value [value ...]    # one double per value
TDIGEST.RANK key value [value ...]   # estimated rank per value (-1 below min, -2 if empty)
TDIGEST.REVRANK key value [value ...] # estimated reverse rank per value
TDIGEST.BYRANK key rank [rank ...]   # value per rank (inf past the end, nan if empty)
TDIGEST.BYREVRANK key reverse_rank [reverse_rank ...]  # value per reverse rank (-inf past the end)
TDIGEST.TRIMMED_MEAN key low_cut_quantile high_cut_quantile  # mean between the two quantiles
TDIGEST.MIN key                      # nan if empty
TDIGEST.MAX key                      # nan if empty
TDIGEST.MEAN key                     # CacheStorm extension; nan if empty
TDIGEST.RESET key                    # empty the sketch, keep compression; OK
TDIGEST.INFO key                     # Compression, Capacity, Merged/Unmerged nodes and weight, Observations, Total compressions, Memory usage
```

---

## Message Queue Commands

A work queue with acknowledgements, a visibility timeout, retries and dead letters, kept in a stream key read through the consumer group `msgqueue`. It is per database, persisted and replicated like any stream, and its changes are recorded in the AOF as `XADD`, `XCLAIM`, `XACK`, `XDEL` and `XGROUP`, so Redis loads it. None of the commands block.

```
MSGQUEUE.CREATE name [max_retries]   # create or replace (default 3 retries); OK; WRONGTYPE if name holds anything but a queue
MSGQUEUE.PUBLISH name body           # replies the message id, a stream ID
MSGQUEUE.CONSUME name [visibility_timeout_ms]  # take a message (default 5000 ms visibility): id, body, retries; null if empty
MSGQUEUE.ACK name id                 # 1 if acked (the message is deleted), 0 if not in flight
MSGQUEUE.NACK name id                # 1 queued for redelivery, 2 dead-lettered after max_retries, 0 if not in flight
MSGQUEUE.REQUEUE name id             # move a dead letter back with retries reset; 1 or 0
MSGQUEUE.DEADLETTER name             # dead-lettered messages
MSGQUEUE.PURGE name                  # drop the messages waiting for delivery; number dropped
MSGQUEUE.DELETE name                 # 1 if deleted, 0 if absent
MSGQUEUE.STATS name                  # name, pending, processing, dead_letters, max_retries
```

A consumed message that is not acknowledged within its visibility timeout is treated as NACKed. CONSUME hands out messages waiting for redelivery, oldest first, before new ones.

The stream's first entry, `0-1`, holds `max_retries` and is never delivered. In the group, a message being processed belongs to the consumer `vt:<timeout>`, one waiting for redelivery to `retry` (or to a `vt:` consumer whose timeout passed), and a dead letter to `dead` (or to a `vt:` consumer whose timeout passed with no retries left); its retry count is its delivery count less the delivery under way. `XINFO`, `XPENDING` and `XRANGE` show the queue as it is.

---

## Document Commands

Document storage with field queries and aggregation. A store is a hash key marked by the field `__doc`: each document is the field `d:<id>` holding a JSON object, each declared index the field `i:<field>`. It is per database, persisted and replicated; inserts and updates are recorded as `HSET`, deletes as `HDEL`. Queries by field scan the store's documents.

```
DOC.INSERT name id field value [field value ...]  # insert or replace a document; replies the id
DOC.FIND name [field value]          # all documents, or those where field equals value, sorted by id
DOC.FINDONE name field value         # first match by id, or null
DOC.UPDATE name id [field value ...] # merge fields into the document; OK
DOC.DELETE name id                   # 1 if deleted, 0 if absent
DOC.COUNT name                       # number of documents
DOC.AGGREGATE name count|fields      # document count, or sorted field names in use
DOC.DISTINCT name field              # sorted distinct values of field
DOC.INDEX name field                 # declare an index on field (creates the store); OK
DOC.DROPINDEX name field             # 1 if dropped, 0 if no such index
```

---

## Circuit Breaker Commands

Circuit breaker state and failure/success counters for resilient calls. A breaker is a hash key with the fields `state`, `failures`, `successes`, `failure_threshold`, `success_threshold`, `timeout_ms`, `last_failure`, `last_success` and `last_state_change` (times in ms): per database, persisted, replicated, and removed by `DEL` and `FLUSHALL`. Each change is recorded as an `HSET` of the fields' new values, so Redis can load the AOF.

```
CIRCUIT.CREATE name failureThreshold successThreshold timeoutMs  # creates it closed; an existing breaker is kept; name, state
CIRCUIT.STATE name               # closed | open | half-open
CIRCUIT.ALLOW name               # 1 while closed or half-open; while open, 1 (and half-open) once timeoutMs passed since the last failure
CIRCUIT.SUCCESS name             # OK; successThreshold successes close a half-open breaker
CIRCUIT.FAILURE name             # OK; failureThreshold failures open a closed breaker, one reopens a half-open one
CIRCUIT.RESET name               # closed, counts cleared; OK
CIRCUIT.DELETE name              # 1 if deleted, 0 if absent
CIRCUIT.LIST                     # name, state, ... for the selected database (walks its keys, like KEYS)
CIRCUIT.STATS name               # the fields above; last_* in Unix seconds
```

---

## Validation Commands

Reusable validation rules and value checkers. A rule is a hash key marked by `__validate` (its pattern); it is per database, persisted and replicated.

```
VALIDATE.CREATE name regex           # store an RE2 rule (unanchored unless ^...$); OK
VALIDATE.LIST                        # rule names
VALIDATE.DELETE name                 # 1 if deleted, 0 if absent
VALIDATE.CHECK name value            # 1 if value matches the rule
VALIDATE.ALPHA value                 # non-empty ASCII letters
VALIDATE.ALPHANUM value              # non-empty ASCII letters and digits
VALIDATE.EMAIL value                 # bare addr-spec with a dotted domain, at most 254 bytes
VALIDATE.URL value                   # absolute scheme://host URL
VALIDATE.IP value                    # IPv4 or IPv6, no zones
VALIDATE.FLOAT value                 # optional sign, digits, at most one '.'; no exponent
VALIDATE.INT value                   # optional sign and digits
VALIDATE.LENGTH value min max        # byte length within min..max
VALIDATE.RANGE value min max         # numeric value within min..max (exact comparison)
VALIDATE.JSON value                  # valid JSON
```

The checkers reply 1 when the value is valid and 0 otherwise.

---

## Key Management Commands

Key lifecycle operations that go beyond the core Redis surface.

```
KEY.COPY source destination [REPLACE] # copies the value without its expiry or tags; 1 if copied
KEY.RENAME key newkey                 # RENAME
KEY.RENAMENX key newkey               # RENAMENX
KEY.MOVE key namespace                # renames key to namespace:key, replacing it; 1 if moved
KEY.IDLETIME key                      # seconds since the last access, nil for an absent key
KEY.FREQ key                          # access counter, nil for an absent key
```

---

## Batch Commands

Several operations in one command.

```
BATCH.GET key [key ...]              # the values, nil for an absent key
BATCH.MGET key [key ...]             # the same
BATCH.SET key value [key value ...]  # sets every pair, or none when one is refused
BATCH.MSET key value [key value ...] # the same
BATCH.DEL key [key ...]              # how many were deleted
BATCH.MDEL key [key ...]             # the same
BATCH.EXEC command [command ...]     # an array with each command's reply
```

A command of `BATCH.EXEC` is `GET key`, `SET key value`, `DEL key` or `EXISTS key`, one after another: `BATCH.EXEC SET a 1 GET a DEL b`. Nothing runs when one of them is malformed.

The `BATCH.*`, `KEY.*`, `PIPELINE.EXEC` and `WARM.INVALIDATE` writes are recorded in the AOF and sent to replicas as the `MSET`, `SET`, `DEL`, `RENAME` or `RESTORE` they amount to.

---

## Analytics Commands

Counters and aggregates for tracking usage over time. A series is a hash key marked by `__analytics` with its `count`, `sum`, `min` and `max`; it is per database, persisted and replicated, and changes are recorded as `HSET` and `DEL`.

```
ANALYTICS.INCR name value            # record value; replies the count
ANALYTICS.DECR name value            # record -value; replies the count
ANALYTICS.GET name                   # count, sum, min, max; null if absent
ANALYTICS.COUNT name                 # 0 if absent
ANALYTICS.SUM name                   # "0" if absent; two decimals
ANALYTICS.AVG name
ANALYTICS.MIN name
ANALYTICS.MAX name
ANALYTICS.CLEAR name                 # delete the series; OK
```

---

## Service Discovery Commands

Register services and instances for discovery and health tracking. A service is a hash key named after it, marked by the field `__service`, with one field per instance id holding the instance as JSON (`address`, `port`, `weight`, `tags`, `last_seen`, `registered`). It is per database, persisted and replicated; changes are recorded as `HSET` and `HDEL`, and the key goes with its last instance. An instance is healthy while its last heartbeat (or registration) is under 30 seconds old.

```
SERVICE.REGISTER name id address port [weight]  # port 0-65535, weight default 100; replaces the instance; OK
SERVICE.DEREGISTER name id           # 1 if removed, 0 if absent
SERVICE.DISCOVER name                # healthy instances sorted by id: id, address, port, weight, tags
SERVICE.HEALTHY name                 # ids of the healthy instances, sorted
SERVICE.HEARTBEAT name id            # OK, or an error for an unknown instance
SERVICE.TAGS name id tag [tag ...]   # replace the instance's tags; OK
SERVICE.WEIGHT name id weight        # OK
SERVICE.LIST                         # service names of the selected database, sorted
```

---

## Profile Commands

Store and read user profile records. A profile is a hash key named by its generated id, marked by `__profile` (the user), whose other fields are its attributes. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
PROFILE.CREATE user                  # replies the profile's id
PROFILE.SET id key value             # OK
PROFILE.GET id                       # id, user, then the attributes sorted by key
PROFILE.LIST                         # profile ids
PROFILE.DELETE id                    # 1 if deleted, 0 if absent
```

---

## Extended Command Families

The sections below list every remaining registered command family. Unlike the command groups above, these keep their state in the server process, outside the keyspace: it is not saved in snapshots or the AOF, not replicated, shared by every database, and not removed by `DEL` or `FLUSHALL`. Use them for process-local coordination, not for data that must survive a restart.

Command names are reproduced exactly as registered in `internal/command`.

Argument signatures are given for some families; for the rest, check the command handler for syntax.

---
## Unprefixed Commands

Commands without a dotted namespace prefix (58 commands).

```
ADDTAG
ASKING
AUTH
BLMPOP
BZMPOP
CLIENT
CLUSTER
CLUSTERINFO
CLUSTERNODES
CLUSTERSLOTS
ECHO
EVAL
EVAL_RO
EVALSHA
EVALSHA_RO
EXPIREAT
FCALL
FCALL_RO
FUNCTION
GETDEL
GETEX
HELLO
HGETDEL
HOTKEYS
HSCAN
INCRBYFLOAT
LCS
LMPOP
LMPUSH
LPUSHX
MEMINFO
MIGRATE
MSETNX
PEXPIREAT
PING
PSYNC
PTTL
QUIT
READONLY
READWRITE
REMTAG
REPLCONF
RESET
RPUSHX
SCRIPT
SENTINEL
SETTAG
SINTERCARD
SMISMEMBER
SORT
SORT_RO
SUBSTR
TAGCHILDREN
TAGCOUNT
TAGLINK
TAGUNLINK
ZRANGESTORE
ZREMRANGEBYRANK
```

---
## Aggregation Commands

A series is a list key of numbers, readable with `LRANGE`; it is per database, persisted and replicated. `AGG.PUSH` is recorded as `RPUSH` and `AGG.CLEAR` as `DEL`. Results have two decimals.

```
AGG.PUSH key value [value ...]       # append numbers; replies the length
AGG.SUM key                          # sum, or 0 when empty
AGG.AVG key                          # mean, or "0" when empty
AGG.MIN key                          # smallest, or "0" when empty
AGG.MAX key                          # largest, or "0" when empty
AGG.COUNT key                        # number of values
AGG.CLEAR key                        # delete the series; OK
```

---
## Alerting Commands

An alert is a hash marked by `__alert` (its status) with `id`, `message`, `created_at` and its last 1000 status changes. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
ALERT.CREATE name message            # create or replace with status active; OK
ALERT.TRIGGER name                   # status firing; OK
ALERT.ACKNOWLEDGE name               # status acknowledged; OK
ALERT.RESOLVE name                   # status resolved; OK
ALERT.LIST                           # name and status of every alert
ALERT.HISTORY name                   # id, name, message, status, created_at and every status transition (last 1000)
```

---
## API Keys Commands

An API key is a hash named by the generated key, marked by `__apikey` (its name), with `created_at`, `usage` and `active`. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
APIKEY.CREATE name                   # replies the new key
APIKEY.VALIDATE key                  # 1 for an active key, counting the use
APIKEY.REVOKE key                    # deactivate; 1 if it existed
APIKEY.USAGE key                     # uses counted
APIKEY.LIST                          # key, name, active of each key
```

---
## Auditx Commands

An audit log is a log like `STREAMX`, marked by `__auditx`, whose entries are JSON objects. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
AUDITX.LOG log action user [resource]  # append, creating the log; OK
AUDITX.GET log                       # timestamp, action, user, resource of each entry
AUDITX.SEARCH log query              # entries whose action, user or resource equals query
AUDITX.LIST                          # log names
```

---
## Backpressure Commands

A backpressure gauge is a hash key of `high_water`, `low_water`, `current` and `paused`. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
BACKPRESSURE.CHECK
BACKPRESSURE.CREATE
BACKPRESSURE.STATUS
```

---
## Bloom Filters Commands

A filter is a hash marked by `__bloomx` (its size in bits) with `hashes` and one field `b<i>` per set bit. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
BLOOMX.CREATE name size hashes       # size up to 2^26, hashes 1-64; replacing one at name; OK
BLOOMX.ADD name item                 # 1
BLOOMX.CHECK name item               # 1 if possibly present, 0 if absent
BLOOMX.INFO name                     # name, size, hashes
BLOOMX.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Bookmark Commands

A bookmark is a hash key marked by `__bookmark` (its value) with `created_at`. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
BOOKMARK.SET key value               # OK
BOOKMARK.GET key                     # value or null
BOOKMARK.DELETE key                  # 1 if deleted, 0 if absent
BOOKMARK.LIST                        # bookmark keys of the selected database, sorted
```

---
## Buckets Commands

A bucket is a hash of `capacity`, `tokens`, `refill` (tokens per interval), `interval` and `last_check`. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
BUCKETX.CREATE name capacity refill interval_ms  # full bucket, replacing one at name; OK
BUCKETX.TAKE name n                  # [1, tokens left] when it took n, else [0, tokens]
BUCKETX.RETURN name n                # give back n, up to the capacity; replies the tokens
BUCKETX.REFILL name                  # fill the bucket; OK
BUCKETX.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Bufferx Commands

A buffer is a string key, so `GET` and `STRLEN` read it; writes are recorded as `SET` and `APPEND`. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
BUFFERX.CREATE name size             # empty, replacing one at name; size is accepted for compatibility; OK
BUFFERX.WRITE name data              # append; existing buffers only; OK
BUFFERX.READ name                    # contents, or null
BUFFERX.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Cache Management Commands

`CACHE.*` command family (5 commands).

```
CACHE.BULKDEL
CACHE.BULKGET
CACHE.CLEAR
CACHE.EXPORT
CACHE.STATS
```

---
## Cachex Commands

A cache is a hash key marked by `__cachex` whose other fields are its entries. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
CACHEX.CREATE name                   # empty, replacing one at name; OK
CACHEX.SET name key value            # existing caches only; OK
CACHEX.GET name key                  # value or null
CACHEX.LIST                          # cache names
CACHEX.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Chaining Commands

A chain is a hash key marked by `__chain` (its length) with block i as the field i. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
CHAIN.CREATE name                    # create or replace an empty chain; OK
CHAIN.ADD name data                  # append a SHA-256 linked block; replies its index
CHAIN.GET name index                 # index, timestamp, data, hash, prev_hash; null if out of range
CHAIN.LAST name                      # index, data, hash of the last block; null if empty
CHAIN.LENGTH name                    # number of blocks
CHAIN.VALIDATE name                  # 1 if every block's hash and link recompute correctly, else 0
```

---
## Chained Commands

A root is a hash key whose fields are its paths, read and changed like an `OBJECT`; writes are recorded as `HSET`, `HDEL` and `DEL`.

```
CHAINED.SET root path value          # OK
CHAINED.GET root path                # null if absent
CHAINED.DEL root path                # 1 if deleted, 0 if absent
```

---
## Coalescing Commands

A coalescer is a log in a hash key marked by `__coalesce`; `GET` replies its first value. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
COALESCE.ADD
COALESCE.CLEAR
COALESCE.CREATE
COALESCE.GET
```

---
## Connection Commands

`CONNECTION.*` command family (4 commands).

```
CONNECTION.COUNT
CONNECTION.INFO
CONNECTION.KILL
CONNECTION.LIST
```

---
## Context Commands

A context is a hash key marked by `__context` whose other fields are its values. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
CONTEXT.CREATE name                  # empty, replacing one at name; OK
CONTEXT.SET name key value           # existing contexts only; OK
CONTEXT.GET name key                 # value or null
CONTEXT.LIST                         # context names
CONTEXT.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Cooldown Commands

A cooldown is a hash key marked by `__cooldown` (its duration in ms) with `last_used`. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
COOLDOWN.SET key duration_ms         # create or replace; OK
COOLDOWN.CHECK key                   # 1 and restart the cooldown when it is over (or absent), else [0, remaining_ms]
COOLDOWN.RESET key                   # end the cooldown; 1, or 0 if absent
COOLDOWN.DELETE key                  # 1 if deleted, 0 if absent
COOLDOWN.LIST                        # key, duration pairs of the selected database, sorted
```

---
## Counter Metrics Commands

A counter is a hash marked by `__counterx` (its value). It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
COUNTERX.CREATE name [initial]       # replacing one at name; OK
COUNTERX.INCR name [by]              # creating the counter at 0; replies the value
COUNTERX.DECR name [by]              # creating the counter at 0; replies the value
COUNTERX.GET name                    # value, 0 for an unknown counter
COUNTERX.RESET name                  # set to 0; OK
COUNTERX.DELETE name                 # 1 if deleted, 0 if absent
```

---
## Counterx2 Commands

A counter is a hash key marked by `__counterx2` (its value). It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
COUNTERX2.CREATE name [initial]      # replacing one at name; OK
COUNTERX2.INCR name [by]             # creating the counter at 0; replies the value
COUNTERX2.DECR name [by]             # creating the counter at 0; replies the value
COUNTERX2.GET name                   # value, 0 for an unknown counter
COUNTERX2.LIST                       # name and value of each counter
```

---
## Datasets Commands

A dataset is a hash key marked by `__dataset` (its length) with item i as the field i. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
DATASET.CREATE name                  # create or replace an empty dataset; OK
DATASET.ADD name item                # new length
DATASET.GET name                     # items; null if absent
DATASET.SPLIT name ratio [SEED seed] # train and test item arrays, floor(len*ratio) in train; SEED shuffles deterministically
DATASET.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Deadline Commands

A deadline is a hash key marked by `__deadline` (its unix ms time) with `callback`; it stays until cancelled. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
DEADLINE.SET id ttl_ms [callback]   # deadline ttl_ms from now; OK
DEADLINE.CHECK id                    # ms left, 0 once passed, -1 if unknown
DEADLINE.CANCEL id                   # 1 if deleted, 0 if absent
DEADLINE.LIST                        # deadline ids of the selected database, sorted
```

---
## Debounce Commands

A debounce is a hash key marked by `__debounce` (its value) with `due`, the unix ms time after which it fires. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
DEBOUNCE.SET key value delay_ms      # (re)arm, replacing one at key; OK
DEBOUNCE.GET key                     # value, or null
DEBOUNCE.CALL key                    # when due, removes it and replies [1, value]; before, [0, ms left]; none, [0, 0]
DEBOUNCE.DELETE key                  # 1 if deleted, 0 if absent
```

---
## Debouncex Commands

A debouncer is a hash key of `delay`, `last_call`, `pending` and `arg`. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
DEBOUNCEX.CREATE name delay_ms       # OK
DEBOUNCEX.CALL name arg              # remember arg as the latest call and restart the delay; OK
DEBOUNCEX.CANCEL name                # drop the pending call; OK
DEBOUNCEX.FLUSH name [FORCE]         # the pending arg once delay_ms has passed since the last CALL (at once with FORCE); null otherwise
```

---
## Deduplication Commands

A dedup set is a hash key with one field per seen id, each expiring on its own (hash field expiration), so `HTTL` and `HGETALL` read it. It is per database, persisted and replicated; `DEDUP.ADD` is recorded as `HSET` and `HPEXPIREAT`, `DEDUP.CLEAR` as `DEL`.

```
DEDUP.ADD key id [ttl_ms]            # 1 if id was not seen (it is now, for ttl_ms, default 3600000), 0 if seen
DEDUP.CHECK key id                   # 1 while id is seen
DEDUP.EXPIRE key                     # 0: expired ids are removed by the server
DEDUP.CLEAR key                      # forget every id; replies how many were seen
```

---
## Entity Commands

An entity is a hash key marked by `__entity` (its type) whose other fields are its attributes. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
ENTITY.CREATE id type                # replacing one at id; OK
ENTITY.SET id key value              # OK
ENTITY.GET id                        # id, type, then the attributes sorted by key
ENTITY.LIST                          # entity ids
ENTITY.DELETE id                     # 1 if deleted, 0 if absent
```

---
## Script Evaluation Commands

`EVAL.*` command family (7 commands).

```
EVAL.EXPR expression                 # arithmetic with + - * / % ^, unary signs and parentheses; no variables or functions
EVAL.JSONPATH json path              # $ with .name, ['name'] and [index] steps; JSON text, or null if not found
EVAL.FORMAT format [arg ...]         # {} takes the next arg, {N} the Nth
EVAL.TEMPLATE template name value [name value ...]  # replace {{ name }} placeholders
EVAL.REGEX pattern text              # 1 if the RE2 pattern matches, else 0
EVAL.REGEXMATCH pattern text         # all matches
EVAL.REGEXREPLACE pattern replacement text  # replace every match; $1 and ${name} expand
```

---
## Event Sourcing Commands

An event stream is a log in a hash key marked by `__eventsourcing`; entry i is version i+1. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
EVENTSOURCING.APPEND
EVENTSOURCING.GET
EVENTSOURCING.REPLAY
```

---
## Experimentation Commands

An experiment is a hash marked by `__experiment` (its variants) with each user's variant and each user's event counts. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
EXPERIMENT.CREATE name variant [variant ...]  # create or replace; OK
EXPERIMENT.ASSIGN name user_id       # sticky, hash-based variant
EXPERIMENT.TRACK name user_id event  # record an event for an assigned user; OK
EXPERIMENT.RESULTS name              # assignments, then per variant its users and, per event, count, users and conversion_rate
EXPERIMENT.LIST                      # experiment names
EXPERIMENT.DELETE name               # 1 if deleted, 0 if absent
```

---
## Freq Commands

A frequency table is a hash marked by `__freq` with `i:<item>` holding each count. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
FREQ.CREATE name                     # empty, replacing one at name; OK
FREQ.ADD name item [count]           # replies the item's count
FREQ.COUNT name item
FREQ.TOP name [k]                    # k most frequent (default 10), ties by item
FREQ.DELETE name                     # 1 if deleted, 0 if absent
```

---
## Future Commands

A future is a hash key named by its generated id, marked by `__future` (pending, completed or cancelled), with `value`; `FUTURE.GET` with a timeout wakes when it is settled. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
FUTURE.CREATE                        # new pending future; replies its id
FUTURE.COMPLETE id value             # OK; error unless pending
FUTURE.CANCEL id                     # OK; error unless pending
FUTURE.GET id [timeout_ms]           # value when completed, error when cancelled, null while pending; with timeout_ms blocks up to that long
```

---
## Gateway Commands

A gateway is a hash key named by a generated id, marked by `__gateway` (its name), with `created_at` and its routes as `r:<pattern>` fields. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
GATEWAY.CREATE name                  # replies the new gateway's id
GATEWAY.ROUTE id pattern target      # OK
GATEWAY.DELETE id                    # 1 if deleted, 0 if absent
GATEWAY.LIST                         # id and name of each gateway, sorted by id
```

---
## Gauge Metrics Commands

A gauge is a hash marked by `__gauge` (its value). It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
GAUGE.CREATE name [value]            # default 0; OK
GAUGE.SET name value                 # OK
GAUGE.INCR name [by]                 # creating the gauge at 0; replies the value with six decimals
GAUGE.DECR name [by]                 # creating the gauge at 0; replies the value with six decimals
GAUGE.GET name                       # value with six decimals, "0" for an unknown gauge
GAUGE.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Ghost Entries Commands

A ghost is a log: a hash key marked by `__ghost` (the entry count) with the entries as the fields `0`, `1`, ... It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
GHOST.CREATE id                      # empty log, replacing one at id; OK
GHOST.WRITE id data                  # append; OK
GHOST.READ id                        # entries in order
GHOST.DELETE id                      # 1 if deleted, 0 if absent
```

---
## Grant Commands

A grant is a hash key named by its generated id, marked by `__grant` (the user), with `resource` and the space-separated `actions`. `GRANT.CHECK` scans the database's grants; `PERMIT` keeps a user's permissions in one key. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
GRANT.CREATE user resource action [action ...]  # replies the grant's id; action * grants every action
GRANT.CHECK user resource action     # 1 if a grant allows it
GRANT.LIST                           # id, user, resource of each grant
GRANT.DELETE id                      # 1 if deleted, 0 if absent
```

---
## Grid Index Commands

A grid is a hash key marked by `__grid` with `width`, `height` and each set cell as `c:<x>,<y>`. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
GRID.CREATE name width height        # empty grid, replacing one at name; OK
GRID.SET name x y value              # 0 <= x < width, 0 <= y < height; OK
GRID.GET name x y                    # value or null
GRID.QUERY name                      # set cells by row then column: coord, value
GRID.CLEAR name                      # unset every cell; OK
GRID.DELETE name                     # 1 if deleted, 0 if absent
```

---
## Health Commands

`HEALTH.*` command family (3 commands).

```
HEALTH.CHECK                         # status, timestamp, uptime_seconds
HEALTH.LIVENESS                      # OK
HEALTH.READINESS                     # OK, or a NOTREADY error while a replica's master link is down or a sync is in progress
```

---
## Heap Commands

A heap is a min-heap of integers kept as a sorted set scored by value, with a sequence number as each member so a value may be pushed twice. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
HEAP.PUSH name value                 # integer within +-2^53; replies the size
HEAP.POP name                        # smallest value, removed; null when empty
HEAP.PEEK name                       # smallest value; null when empty
HEAP.SIZE name
HEAP.DELETE name                     # 1 if deleted, 0 if absent
HEAP.STATS                           # Go runtime heap statistics
HEAP.GC                              # run the Go garbage collector
```

---
## Histogram Commands

A histogram is a hash key marked by `__histogram` with `min`, `max`, `width`, `count`, `sum` and each bucket that has values as `b<index>` (bucket -1 holds values below min, the last bucket values from max on). It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
HISTOGRAM.CREATE key min max [width]  # min < max, width > 0 (default 1); create or replace; OK
HISTOGRAM.ADD key value [value ...]  # replies how many were added
HISTOGRAM.GET key                    # "[lo,hi)", count pairs, lowest first
HISTOGRAM.MEAN key
HISTOGRAM.RESET key                  # empty, keeping the range; OK
HISTOGRAM.INFO key                   # min, max, bucket_width, count, mean
```

---
## Hyperparam Commands

A parameter set is a hash key marked by `__hyperparam`. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
HYPERPARAM.SET name param value      # OK
HYPERPARAM.GET name param            # null if absent
HYPERPARAM.DELETE name               # 1 if deleted, 0 if absent
```

---
## Idempotency Commands

An idempotency key is a hash marked by `__idempotency` (the response) with `status` and `created_at` that expires with its TTL. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
IDEMPOTENCY.SET key response ttl_ms  # error if the key is live; OK
IDEMPOTENCY.GET key                  # response, or null once expired
IDEMPOTENCY.CHECK key                # 1 while live
IDEMPOTENCY.LIST                     # live keys
IDEMPOTENCY.DELETE key               # 1 if deleted, 0 if absent
```

---
## Indexing Commands

An index is a hash key marked by `__index` with each indexed key as the field `k:<key>` holding its ids as a JSON array. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
INDEX.CREATE name                    # empty, replacing one at name; OK
INDEX.ADD name key id                # existing indexes only; OK
INDEX.SEARCH name key                # ids in the order added
INDEX.LIST                           # index names
INDEX.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Json Commands

`JSON.*` command family (1 command).

```
JSON.MSET
```

---
## Leader Commands

An election is a hash key holding `leader` (empty when there is none), `term`, `expires_at` (unix ms) and the leaders of the last hundred terms as fields `h:<term>`: per database, persisted and replicated like any key, recorded in the AOF as `HSET` (`DEL` and `HSET` for a new term). A key holding anything else answers `WRONGTYPE`.

```
LEADER.ELECT name candidate [ttl_ms]   # new term when there is no live leader (ttl default 10000): elected 1 term n, or elected 0 current_leader
LEADER.RENEW name candidate [ttl_ms]   # 1 if candidate leads and was extended, 0 if not; error if the election is missing
LEADER.RESIGN name candidate           # 1 if candidate led and stepped down, 0 if not
LEADER.CURRENT name                    # leader, term, expires_at; null when there is no live leader
LEADER.HISTORY name                    # leaders of the last hundred terms, oldest first
```

---
## Leaky Bucket Commands

Each limiter is a hash key holding its settings and state (times in unix milliseconds): per database, persisted and replicated like any key, removed by `DEL` and `FLUSHALL`, and recorded in the AOF as `HSET` (and `DEL` when replaced), so Redis loads it. A key holding anything else answers `WRONGTYPE`; a missing limiter is an error except where noted.

`capacity` units, of which `leak_rate` come back every whole second. Fields `capacity`, `leak_rate`, `remaining`, `last_leak`.

```
LEAKYBUCKET.CREATE name capacity leak_rate   # create or replace, empty; OK
LEAKYBUCKET.ADD name amount                  # 1 if amount fits, 0 if not
LEAKYBUCKET.AVAILABLE name                   # units free
LEAKYBUCKET.DELETE name                      # 1 or 0
```

---
## Leases Commands

A lease is a hash marked by `__lease` (its holder) that expires with the lease, so an expired lease can be taken again. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
LEASE.CREATE id holder ttl_ms        # error while the lease is live; OK
LEASE.RENEW id ttl_ms                # expire ttl_ms from now; OK
LEASE.GET id                         # id, holder, expires_at; null when absent
LEASE.LIST                           # live lease ids
LEASE.REVOKE id                      # 1 if deleted, 0 if absent
```

---
## Level Commands

A level is a hash key marked by `__level` (the current level) with `max`. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
LEVEL.CREATE name max                # create or replace at level 0; OK
LEVEL.SET name level                 # level must be 0..max; OK
LEVEL.GET name                       # current, max
LEVEL.LIST                           # sorted level names
LEVEL.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Distributed Locks Commands

LOCK with the holder as its own token: the same hash key, so `LOCK.INFO` reads a LOCKX lock and the lock expires with its key.

```
LOCKX.ACQUIRE key holder ttl_ms   # 1 taken (or renewed by its holder), 0 held by another
LOCKX.RELEASE key holder          # 1 released, 0 not held by holder
LOCKX.EXTEND key holder ttl_ms    # 1 given a new deadline, 0 not held by holder
LOCKX.STATUS key                  # locked 0, or locked 1, holder, expires_at (unix ms)
```

---
## Logx Commands

A log is a hash marked by `__logx` (the entry count) with the entries as the fields `0`, `1`, ... (JSON). It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
LOGX.WRITE log level message         # append, creating the log; OK
LOGX.READ log [limit]                # last limit entries (default 100): timestamp, level, message
LOGX.SEARCH log text                 # entries whose message contains text
LOGX.STATS log                       # name, entries
LOGX.CLEAR log                       # delete the log; replies how many entries it held
```

---
## LRU Cache Commands

An LRU cache is a hash key marked by `__lru` (its capacity) with each entry as `v:<key>` and the tick of its last use as `t:<key>`; `LRU.GET` counts as a use, so it is recorded too. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
LRU.CREATE name capacity             # empty, replacing one at name; OK
LRU.SET name key value               # 1 if it evicted the least recently used entry, else 0
LRU.GET name key                     # value or null; marks the key used
LRU.DEL name key                     # 1 if deleted, 0 if absent
LRU.KEYS name                        # keys, most recently used first
LRU.STATS name                       # size, capacity, usage (percent)
LRU.CLEAR name                       # empty the cache; OK
```

---
## Masking Commands

`MASK.*` command family (4 commands).

```
MASK.CARD
MASK.EMAIL
MASK.IP
MASK.PHONE
```

---
## Meter Commands

A meter is a hash marked by `__meter` (its unit) with the `total` and `count` of the values recorded. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
METER.CREATE name unit               # replacing one at name; OK
METER.RECORD name value              # OK
METER.GET name                       # name, unit, total, count
METER.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Metrics Commands

`METRICS.*` command family (3 commands).

```
METRICS.CMD
METRICS.GET
METRICS.RESET
```

---
## ML Experimentation Commands

An experiment is a hash key marked by `__mlxperiment` with a field per metric. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
MLXPERIMENT.CREATE name              # create or replace; OK
MLXPERIMENT.LOG name metric value    # error if absent; OK
MLXPERIMENT.METRICS name             # metric, value pairs sorted by metric
MLXPERIMENT.DELETE name              # 1 if deleted, 0 if absent
```

---
## Partitioning Commands

A partitioned log is a hash marked by `__partition` (the partition count) with `n:<p>` holding partition p's length and `v:<p>:<i>` its values. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
PARTITION.CREATE name count          # replacing one at name; OK
PARTITION.ADD name key value         # append to the partition key hashes to; replies the partition
PARTITION.GET name partition         # values in order
PARTITION.LIST name                  # partition, count of each partition
PARTITION.DELETE name                # 1 if deleted, 0 if absent
```

---
## Permit Commands

A user's permissions are a hash key named after the user, marked by `__permit`, with one field `resource:action` per permission. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
PERMIT.GRANT user resource action    # OK
PERMIT.REVOKE user resource action   # 1 if revoked, 0 if absent
PERMIT.CHECK user resource action    # 1 if granted
PERMIT.LIST user                     # user:resource:action of each permission
```

---
## Pipeline Commands

`PIPELINE.*` command family (1 commands).

```
PIPELINE.EXEC command [command ...]  # BATCH.EXEC under another name
```

---
## Poolx Commands

A pool is a hash key marked by `__poolx` (its size) whose resources are `resource-0` to `resource-<size-1>`; one in use is the field `u:<resource>`. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
POOLX.CREATE name size               # replacing one at name; OK
POOLX.ACQUIRE name                   # lowest-numbered free resource, or null
POOLX.RELEASE name resource          # 1 if it was in use, else 0
POOLX.STATUS name                    # name, size, available, in_use
POOLX.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Priority Queue Commands

A priority queue is a sorted set scored by priority whose members are a 20-digit sequence number, a colon and the value, so equal priorities pop in the order pushed and a value may be queued twice. The lowest priority pops first. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
PQ.PUSH name value priority          # priority within +-2^53; replies the queue length
PQ.POP name                          # removes and replies [value, priority], or null
PQ.PEEK name                         # [value, priority] of the next item, or null
PQ.LEN name
PQ.GETALL name                       # value, priority pairs in pop order
PQ.CREATE name                       # empty the queue; OK
PQ.CLEAR name                        # empty the queue; OK
```

---
## Profilex Commands

`PROFILEX.*` command family (1 command).

```
PROFILEX.LIST
```

---
## Promise Tracking Commands

A promise is a hash key named by its generated id, marked by `__promise` (pending, resolved or rejected), with `value` and `error`; `PROMISE.AWAIT` wakes when it is settled. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
PROMISE.CREATE                       # new pending promise; replies its id
PROMISE.RESOLVE id value             # OK; error unless pending
PROMISE.REJECT id reason             # OK; error unless pending
PROMISE.STATUS id                    # id, status (pending|resolved|rejected)
PROMISE.AWAIT id timeout_ms          # blocks until settled: value, error "promise rejected: reason", or null on timeout
```

---
## Quota Control Commands

A quota is a hash key marked by `__quota` (its window in ms, 0 never rolls over) with `limit`, `used` and `reset_at`. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
QUOTA.SET key limit window_ms        # create or replace; OK
QUOTA.CHECK key                      # limit, used, remaining, reset_at
QUOTA.USE key amount                 # 1 if it fits, else 0
QUOTA.RESET key                      # used = 0; 1, or 0 if absent
QUOTA.DELETE key                     # 1 if deleted, 0 if absent
QUOTA.LIST                           # key, limit, used of the selected database, sorted
```

---
## Quotax Commands

A quota is a hash of `limit`, `used`, `period` (ms, 0 never resets) and `reset_at`. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
QUOTAX.CREATE name limit period_ms   # replacing one at name; OK
QUOTAX.CHECK name amount             # [1, remaining] when it fits (and uses it), else [0, remaining]
QUOTAX.USAGE name                    # used, limit, remaining
QUOTAX.RESET name                    # start a new period; OK
QUOTAX.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Record Commands

A record is a hash key named by its generated id, marked by `__record` (its name), whose other fields are its values. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
RECORD.CREATE name                   # replies the new record's id
RECORD.ADD id key value              # OK
RECORD.GET id                        # id, name, then the values sorted by key
RECORD.DELETE id                     # 1 if deleted, 0 if absent
```

---
## Relation Commands

A relation is a hash key named by its generated id, marked by `__relation` (its type), with `from` and `to`. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
RELATION.CREATE from to type        # replies the relation's id
RELATION.GET id                      # id, from, to, type
RELATION.LIST                        # relation ids
RELATION.DELETE id                   # 1 if deleted, 0 if absent
```

---
## Ring Buffer Commands

A ring buffer is a hash marked by `__ringbuffer` (its size) with `head`, `count` and the slots `s<i>`, so a write sets one slot. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
RINGBUFFER.CREATE name size          # replacing one at name; OK
RINGBUFFER.WRITE name value          # overwrite the oldest when full; OK
RINGBUFFER.READ name                 # values, oldest first
RINGBUFFER.SIZE name                 # size, count
RINGBUFFER.DELETE name               # 1 if deleted, 0 if absent
```

---
## Rollout Commands

A rollout is a hash marked by `__rollout` (its percentage). It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
ROLLOUT.CREATE name [percentage]     # 0-100, default 0, replacing one at name; OK
ROLLOUT.PERCENTAGE name percentage   # OK
ROLLOUT.CHECK name user              # 1 when a hash of the user falls within the percentage
ROLLOUT.LIST                         # name and percentage of each rollout
ROLLOUT.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Rollups Commands

A rollup is a hash key marked by `__rollup` (its interval) with each bucket as a field named by its start. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
ROLLUP.CREATE name interval          # interval > 0; create or replace; OK
ROLLUP.ADD name timestamp value      # add to the bucket floor(timestamp/interval)*interval; OK
ROLLUP.GET name timestamp            # the bucket's sum, two decimals
ROLLUP.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Rollupx Commands

A rollup is a hash key marked by `__rollupx` with the `count` and `sum` of its values. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
ROLLUPX.CREATE name                  # OK
ROLLUPX.ADD name value               # OK
ROLLUPX.GET name                     # mean with six decimals, "0" when empty
ROLLUPX.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Route Commands

A route table is a hash key marked by `__route` with each route as `p:<pattern>`; the key goes with its last route. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
ROUTE.ADD name pattern target        # OK
ROUTE.REMOVE name pattern            # 1 if removed, 0 if absent
ROUTE.MATCH name path                # target of the route equal to path, else of the first glob pattern matching it in pattern order, else null
ROUTE.LIST name                      # pattern, target pairs sorted by pattern
```

---
## Sample Commands

A reservoir is a hash key marked by `__sample` (its size) with `count` and the slots `0`, `1`, ...; the slot a value replaces is chosen at random and recorded, so a replica and a restart hold the same sample. It is per database, persisted and replicated; changes are recorded as `HSET` and `DEL`.

```
SAMPLE.CREATE key size               # size <= 0 means 1000; create or replace; OK
SAMPLE.ADD key value [value ...]     # replies how many were offered
SAMPLE.GET key                       # the sampled values
SAMPLE.INFO key                      # size (values held), total_count
SAMPLE.RESET key                     # OK
```

---
## Sanitize Commands

`SANITIZE.*` command family (4 commands).

```
SANITIZE.HTML
SANITIZE.JSON
SANITIZE.SQL
SANITIZE.STRING
```

---
## Semaphores Commands

A semaphore counting permits taken, as a hash key holding `current` and `max` (persisted and replicated; changes recorded as `HSET`).

```
SEMAPHOREX.CREATE name max          # create or replace, none taken; OK
SEMAPHOREX.ACQUIRE name [n]         # take n permits (default 1): 1, or 0 when fewer are free; never blocks
SEMAPHOREX.RELEASE name [n]         # give back n permits, never below none taken; OK
SEMAPHOREX.STATUS name              # name, current, max, available
```

---
## Sessionx Commands

A session is a hash key named by its id that expires with the session, holding `__sessionx_user` and `__sessionx_created` beside its data (field names starting with `__sessionx_` are reserved). It is per database, persisted with its deadline and replicated; changes are recorded as `HSET` and `PEXPIREAT`. `SESSIONX.LIST` covers the selected database.

```
SESSIONX.CREATE user ttl_ms          # replies the session id
SESSIONX.SET id field value [field value ...]  # merge data; does not extend the TTL; OK
SESSIONX.GET id                      # id, user, created_at, expires_at, ttl, data; error once expired
SESSIONX.LIST                        # sorted live session ids
SESSIONX.DELETE id                   # 1 if deleted, 0 if absent or expired
```

---
## Shuffle Commands

A shuffle is a hash key marked by `__shuffle` with each value as `e:<seq>`; `GET` removes a random one. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
SHUFFLE.ADD
SHUFFLE.CREATE
SHUFFLE.GET
```

---
## Sketch Commands

A count-min sketch is a hash marked by `__sketch` (its width) with `depth` and one field `c<row>:<col>` per nonzero cell. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
SKETCH.CREATE name width depth       # width times depth up to 2^22; replacing one at name; OK
SKETCH.UPDATE name item count        # OK
SKETCH.QUERY name item               # estimated count
SKETCH.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Slice Commands

A slice is a log like `GHOST`, marked by `__slice`. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
SLICE.CREATE name                    # empty slice, replacing one at name; OK
SLICE.APPEND name value [value ...]  # append, creating the slice; OK
SLICE.GET name                       # values in order
SLICE.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Sliding Commands

A sliding window limiter is a `RATELIMITER` (at most limit requests in any window), so `RATELIMITER.STATUS` reads it too. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
SLIDING.CREATE name limit window_ms  # limit 1-100000, replacing one at name; OK
SLIDING.CHECK name                   # [1, remaining, window_ms] when allowed, else [0, 0, ms until one is]
SLIDING.STATS name                   # name, limit, window_ms, current
SLIDING.RESET name                   # forget the requests; OK
SLIDING.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Slidingwindow Commands

A sliding window counter is a hash key marked by `__slidingwindow` (the window in ms) with `limit` and, for each key counted, its counts in the current and previous windows; a key's count is their sum. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
SLIDINGWINDOW.CREATE name window_ms limit  # replacing one at name; OK
SLIDINGWINDOW.INCR name key          # [1, count in the current window] when under the limit, else [0, count]
SLIDINGWINDOW.COUNT name [key]       # count of key, or of every key
SLIDINGWINDOW.RESET name             # forget every count; OK
SLIDINGWINDOW.DELETE name            # 1 if deleted, 0 if absent
```

---
## Slow Log Commands

`SLOWLOG.*` command family (4 commands).

```
SLOWLOG.CONFIG
SLOWLOG.GET
SLOWLOG.LEN
SLOWLOG.RESET
```

---
## Spatial Index Commands

An index is a hash key marked by `__spatial` with each point as a field named by its id (`lat lon data`). It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`.

```
SPATIAL.CREATE name                  # create or replace an empty index; OK
SPATIAL.ADD name id lat lon [data]   # OK
SPATIAL.NEARBY name lat lon radius_km  # id, distance pairs, nearest first
SPATIAL.WITHIN name min_lat min_lon max_lat max_lon  # ids, sorted
SPATIAL.DELETE name id               # 1 if deleted, 0 if absent
SPATIAL.LIST                         # index names of the selected database, sorted
```

---
## Stage Commands

A stage is a hash key marked by `__stage` (the current stage) with `total`. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
STAGE.CREATE name total             # at stage 0, replacing one at name; OK
STAGE.NEXT name                      # advance, at most to total; replies the stage
STAGE.PREV name                      # go back, at least to 0; replies the stage
STAGE.LIST                           # name, current, total of each stage
STAGE.DELETE name                    # 1 if deleted, 0 if absent
```

---
## Stats Commands

`STATS.*` command family (5 commands).

```
STATS.ALL                            # uptime, connections, command, hit/miss, key, memory, traffic, error, eviction and expiration totals
STATS.CLIENTS                        # connected_clients, total_connections
STATS.CPU                            # used_cpu_sys, used_cpu_user
STATS.KEYSPACE                       # total_keys, per-type key counts, expires, avg_ttl (ms)
STATS.MEMORY                         # used_memory, used_memory_human, peak_memory, used_memory_rss, total_allocated, fragmentation_ratio
```

---
## Storex Commands

A store is a hash key marked by `__storex` whose other fields are its entries. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
STOREX.CREATE name                   # empty, replacing one at name; OK
STOREX.PUT name key value            # existing stores only; OK
STOREX.GET name key                  # value or null
STOREX.LIST                          # store names
STOREX.DELETE name                   # 1 if deleted, 0 if absent
```

---
## Streamproc Commands

A stream is a queue in a hash key marked by `__streamproc`: the values `m:<seq>` from `head` to `tail`. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
STREAMPROC.CREATE
STREAMPROC.DELETE
STREAMPROC.PEEK
STREAMPROC.POP
STREAMPROC.PUSH
```

---
## Streamx Commands

A stream is a log: a hash key marked by `__streamx` (the entry count) with the entries as the fields `0`, `1`, ... It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
STREAMX.CREATE name                  # empty, replacing one at name; OK
STREAMX.WRITE name data              # append; existing streams only; OK
STREAMX.READ name                    # entries in order
STREAMX.DELETE name                  # 1 if deleted, 0 if absent
```

---
## Switching Commands

A switch is a hash key marked by `__switch` (`1` on, `0` off). It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
SWITCH.ON name                       # OK
SWITCH.OFF name                      # OK
SWITCH.TOGGLE name                   # replies the new state, 1 or 0
SWITCH.STATE name                    # 1 if on, 0 if off or unknown
SWITCH.LIST                          # name and on/off of each switch, sorted
```

---
## Append-only Tape Log Commands

A tape is a log like `GHOST`, marked by `__tape`, with a read position `pos`. It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
TAPE.CREATE name                     # empty tape, replacing one at name; OK
TAPE.WRITE name data                 # append; OK
TAPE.READ name                       # entry at the position, or null
TAPE.SEEK name pos                   # 0 <= pos < entries; OK
TAPE.DELETE name                     # 1 if deleted, 0 if absent
```

---
## Telemetry Commands

A series is a log of JSON points in a hash key marked by `__telemetry`. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
TELEMETRY.QUERY
TELEMETRY.RECORD
```

---
## Multi-tenancy Commands

A tenant is a hash marked by `__tenant` (its name) with `created_at` and its settings as `c:<key>`. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
TENANT.CREATE id name                # replacing one at id; OK
TENANT.CONFIG id key value           # OK
TENANT.GET id                        # id, name, created_at
TENANT.LIST                          # tenant ids
TENANT.DELETE id                     # 1 if deleted, 0 if absent
```

---
## Threshold Commands

A threshold is a hash key marked by `__threshold` (its value). It is per database, persisted and replicated; changes are recorded as `HSET`, `HDEL` and `DEL`, and the `LIST` commands cover the selected database.

```
THRESHOLD.SET name value             # integer; OK
THRESHOLD.CHECK name value           # 1 if value >= the threshold, else 0 (also for an unknown name)
THRESHOLD.DELETE name                # 1 if deleted, 0 if absent
THRESHOLD.LIST                       # name and value of each threshold, sorted
```

---
## Throttling Commands

Each limiter is a hash key holding its settings and state (times in unix milliseconds): per database, persisted and replicated like any key, removed by `DEL` and `FLUSHALL`, and recorded in the AOF as `HSET` (and `DEL` when replaced), so Redis loads it. A key holding anything else answers `WRONGTYPE`; a missing limiter is an error except where noted.

At most one call per interval. Fields `interval_ms`, `last_call`.

```
THROTTLE.SET key interval_ms   # create or replace; OK
THROTTLE.CALL key              # [1, 0] when the call may go, [0, ms to wait] when not
THROTTLE.RESET key             # allow the next call at once; OK
THROTTLE.DELETE key            # 1 or 0
```

---
## Throttlex Commands

A throttle is a hash key of `rate_ms` and `last_sent`. It is per database, persisted and replicated, and changes are recorded as Redis commands.

```
THROTTLEX.CHECK
THROTTLEX.CREATE
THROTTLEX.STATUS
```

---
## Timers Commands

A timer is a hash key named by its generated id, marked by `__timer` (its name), with `duration` and `start` in ms. It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
TIMER.CREATE name duration_ms        # replies the timer's id
TIMER.STATUS id                      # id, running, remaining_ms
TIMER.LIST                           # timer ids
TIMER.DELETE id                      # 1 if deleted, 0 if absent
```

---
## Token Management Commands

A token is a hash key named by its generated id, marked by `__token` (the user), that expires with the token (recorded as `PEXPIREAT`). It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
TOKEN.CREATE user ttl_ms             # replies the token's id
TOKEN.VALIDATE id                    # 1 while the token lives
TOKEN.REFRESH id ttl_ms              # expire ttl_ms from now; OK
TOKEN.LIST                           # live token ids
TOKEN.DELETE id                      # 1 if deleted, 0 if absent
```

---
## Token Bucket Commands

Each limiter is a hash key holding its settings and state (times in unix milliseconds): per database, persisted and replicated like any key, removed by `DEL` and `FLUSHALL`, and recorded in the AOF as `HSET` (and `DEL` when replaced), so Redis loads it. A key holding anything else answers `WRONGTYPE`; a missing limiter is an error except where noted.

A token bucket refilled continuously, `refill_rate` tokens a second, up to `max_tokens`; amounts may be fractional. Fields `max_tokens`, `refill_rate`, `tokens`, `last_refill`.

```
TOKENBUCKET.CREATE name max_tokens refill_rate   # create or replace, full; OK
TOKENBUCKET.CONSUME name tokens                  # 1 if taken, 0 if not enough
TOKENBUCKET.AVAILABLE name                       # tokens now, two decimals
TOKENBUCKET.RESET name                           # refill to the maximum; OK
TOKENBUCKET.DELETE name                          # 1 or 0
```

---
## Trace Commands

A trace is a hash marked by `__trace` (its status) with `spans` and each span as `s:<i>` (JSON). It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
TRACE.START id                       # running trace, replacing one at id; OK
TRACE.SPAN id name span_id           # open a span; OK
TRACE.END id                         # complete the trace and close its open spans; OK
TRACE.GET id                         # id, status, spans
TRACE.LIST                           # trace ids
```

---
## Vector Clocks Commands

A vector clock is a hash key marked by `__vclock` with one counter field per node; it is per database, persisted and replicated, and changes are recorded as `HSET`.

```
VECTOR_CLOCK.CREATE name node        # a clock with node at 0, replacing one at name; OK
VECTOR_CLOCK.INCREMENT name node     # tick node (creating the clock); replies its counter
VECTOR_CLOCK.COMPARE a b             # equal, before, after or concurrent
VECTOR_CLOCK.MERGE a b               # raise a's counters to b's; OK
VECTOR_CLOCK.GET name                # node, counter pairs sorted by node
```

---
## Views Commands

A view is a hash key marked by `__view` (its definition). It is per database, persisted and replicated; changes are recorded as Redis commands (`HSET`, `HDEL`, `DEL`), and the `LIST` commands cover the selected database and reply sorted.

```
VIEW.CREATE name definition          # replacing one at name; OK
VIEW.GET name                        # definition, or an error if absent
VIEW.DELETE name                     # 1 if deleted, 0 if absent
VIEW.LIST                            # view names
```

---
## Cache Warming Commands

`WARM.*` command family (1 commands).

```
WARM.INVALIDATE key [key ...]        # deletes the keys; how many were deleted
```

---
## Window Functions Commands

A window is a ring of the last size numbers added, marked by `__window`. It is per database, persisted and replicated, changes are recorded as Redis commands, and the `LIST` commands cover the selected database and reply sorted.

```
WINDOW.CREATE name size              # replacing one at name; OK
WINDOW.ADD name value                # OK
WINDOW.GET name                      # values with six decimals, oldest first
WINDOW.AGGREGATE name sum|avg|min|max
WINDOW.DELETE name                   # 1 if deleted, 0 if absent
```

*Last updated: 2026-10-12*
*CacheStorm v0.3.0*
*Total Commands: 1,289 (verified against the registered command set)*
