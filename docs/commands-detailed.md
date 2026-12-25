# CacheStorm Commands Detailed Reference

Complete reference for all 1,606 CacheStorm commands with examples and use cases.

## Table of Contents

- [String Commands](#string-commands)
- [Hash Commands](#hash-commands)
- [List Commands](#list-commands)
- [Set Commands](#set-commands)
- [Sorted Set Commands](#sorted-set-commands)
- [Bitmap Commands](#bitmap-commands)
- [HyperLogLog Commands](#hyperloglog-commands)
- [Geo Commands](#geo-commands)
- [Stream Commands](#stream-commands)
- [JSON Commands](#json-commands)
- [Time Series Commands](#time-series-commands)
- [Search Commands](#search-commands)
- [Graph Commands](#graph-commands)
- [Pub/Sub Commands](#pubsub-commands)
- [Transaction Commands](#transaction-commands)
- [Connection Commands](#connection-commands)
- [Server Commands](#server-commands)
- [Cluster Commands](#cluster-commands)
- [Tag Commands](#tag-commands)
- [Resilience Commands](#resilience-commands)
- [ML Commands](#ml-commands)

---

## String Commands

### SET
Set key to hold the string value.

```
SET key value [EX seconds|PX milliseconds|EXAT timestamp|PXAT milliseconds-timestamp|KEEPTTL] [NX|XX] [GET] [TAGS tag ...]
```

**Parameters:**
- `key` - The key to set
- `value` - The value to store
- `EX seconds` - Set expiration in seconds
- `PX milliseconds` - Set expiration in milliseconds
- `EXAT timestamp` - Set absolute Unix timestamp (seconds)
- `PXAT milliseconds-timestamp` - Set absolute Unix timestamp (milliseconds)
- `KEEPTTL` - Retain the TTL associated with the key
- `NX` - Only set if key does not exist
- `XX` - Only set if key already exists
- `GET` - Return the old value
- `TAGS tag ...` - CacheStorm: Assign tags for invalidation

**Return Value:**
- OK on success
- Nil if NX/XX condition not met
- Old value if GET specified

**Examples:**
```redis
# Basic set
SET mykey "Hello"

# With expiration (60 seconds)
SET session:user:123 "active" EX 60

# Set only if not exists
SET lock:resource "locked" NX EX 10

# Set with tags (CacheStorm extension)
SET user:1 "{\"name\":\"John\"}" TAGS user session

# Compare-and-swap pattern
SET balance:1001 "1000" GET
```

**Complexity:** O(1)

---

### GET
Get the value of key.

```
GET key
```

**Parameters:**
- `key` - The key to get

**Return Value:**
- The value of key
- Nil if key does not exist

**Examples:**
```redis
GET mykey
```

**Complexity:** O(1)

---

### GETDEL
Get the value of key and delete the key.

```
GETDEL key
```

**Return Value:**
- The value of key
- Nil if key does not exist

**Examples:**
```redis
GETDEL temp:token:123
```

**Complexity:** O(1)

---

### GETEX
Get the value of key and optionally set its expiration.

```
GETEX key [EX seconds|PX milliseconds|EXAT timestamp|PXAT milliseconds-timestamp|PERSIST]
```

**Examples:**
```redis
# Get and extend expiration
GETEX session:123 EX 300

# Get and remove expiration
GETEX persistent:key PERSIST
```

**Complexity:** O(1)

---

### MSET
Set multiple keys to multiple values.

```
MSET key value [key value ...]
```

**Examples:**
```redis
MSET key1 "Hello" key2 "World" key3 "CacheStorm"
```

**Complexity:** O(N) where N is the number of keys

---

### MGET
Get the values of all the given keys.

```
MGET key [key ...]
```

**Examples:**
```redis
MGET key1 key2 key3
```

**Return Value:** Array of values, nil for non-existing keys

**Complexity:** O(N) where N is the number of keys

---

### INCR
Increment the integer value of a key by one.

```
INCR key
```

**Examples:**
```redis
SET counter 10
INCR counter    # Returns 11
```

**Complexity:** O(1)

---

### INCRBY
Increment the integer value of a key by the given amount.

```
INCRBY key increment
```

**Examples:**
```redis
INCRBY counter 5    # Add 5
INCRBY counter -3   # Subtract 3
```

---

### DECR / DECRBY
Decrement operations.

```
DECR key
DECRBY key decrement
```

---

### APPEND
Append a value to a key.

```
APPEND key value
```

**Examples:**
```redis
SET mykey "Hello"
APPEND mykey " World"    # Returns 11 (new length)
GET mykey                 # "Hello World"
```

---

### STRLEN
Get the length of the value stored in a key.

```
STRLEN key
```

---

### GETRANGE
Get a substring of the string stored at a key.

```
GETRANGE key start end
```

**Examples:**
```redis
SET mykey "This is a string"
GETRANGE mykey 0 3      # "This"
GETRANGE mykey -3 -1    # "ing"
```

---

### SETRANGE
Overwrite part of a string at key starting at the specified offset.

```
SETRANGE key offset value
```

---

## Hash Commands

### HSET
Set field in the hash stored at key to value.

```
HSET key field value [field value ...]
```

**Examples:**
```redis
# Single field
HSET user:1000 name "John Doe"

# Multiple fields
HSET user:1000 name "John Doe" email "john@example.com" age 30

# With tags (CacheStorm extension)
HSET user:1000 name "John" TAGS user
```

**Return Value:** Number of fields that were added

**Complexity:** O(1) for each field

---

### HGET
Get the value of a hash field.

```
HGET key field
```

---

### HMGET
Get the values of all the given hash fields.

```
HMGET key field [field ...]
```

---

### HGETALL
Get all the fields and values in a hash.

```
HGETALL key
```

**Return Value:** Array of fields and values alternating

**Examples:**
```redis
HGETALL user:1000
# 1) "name"
# 2) "John Doe"
# 3) "email"
# 4) "john@example.com"
```

---

### HDEL
Delete one or more hash fields.

```
HDEL key field [field ...]
```

---

### HEXISTS
Determine if a hash field exists.

```
HEXISTS key field
```

---

### HLEN
Get the number of fields in a hash.

```
HLEN key
```

---

### HKEYS / HVALS
Get all field names / values in a hash.

```
HKEYS key
HVALS key
```

---

### HINCRBY / HINCRBYFLOAT
Increment the integer/float value of a hash field.

```
HINCRBY key field increment
HINCRBYFLOAT key field increment
```

**Examples:**
```redis
HSET product:100 price 10.50
HINCRBYFLOAT product:100 price 5.25    # Returns "15.75"
```

---

### HSETNX
Set the value of a hash field, only if the field does not exist.

```
HSETNX key field value
```

---

### HSTRLEN
Get the length of the value of a hash field.

```
HSTRLEN key field
```

---

### HRANDFIELD
Get one or multiple random fields from a hash.

```
HRANDFIELD key [count [WITHVALUES]]
```

---

### Hash field expiration (Redis 7.4)
Give individual hash fields a time to live. An expired field is never
returned: reads remove it, and a background pass removes it without reads.
When the last field expires the key is deleted. An expired field reaches the
AOF and the replicas as `HDEL`, and HEXPIRE/HPEXPIRE/HEXPIREAT are recorded as
`HPEXPIREAT` with the absolute time, as in Redis.

```
HEXPIRE key seconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HPEXPIRE key milliseconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HEXPIREAT key unix-time-seconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
HPEXPIREAT key unix-time-milliseconds [NX|XX|GT|LT] FIELDS numfields field [field ...]
```

**Return Value:** An array with, per field, `-2` (no such field or key), `0`
(the condition was not met), `1` (the expiry was set) or `2` (the field was
deleted because the time is 0 or in the past).

NX sets only fields without an expiry, XX only fields with one, GT only when
the new time is later (a field without expiry counts as infinite), LT only
when it is earlier. The condition may also come after the FIELDS block, as in
Redis 8.12.

```
HTTL key FIELDS numfields field [field ...]
HPTTL key FIELDS numfields field [field ...]
HEXPIRETIME key FIELDS numfields field [field ...]
HPEXPIRETIME key FIELDS numfields field [field ...]
HPERSIST key FIELDS numfields field [field ...]
```

**Return Value:** Per field `-2` (no such field), `-1` (no expiry), or the
remaining time / the expiry time. HPERSIST replies `1` when it removed an
expiry.

**Examples:**
```redis
HSET session:1 token abc user 42
HEXPIRE session:1 300 FIELDS 1 token     # [1]
HTTL session:1 FIELDS 2 token user       # [300, -1]
HPERSIST session:1 FIELDS 1 token        # [1]
```

HSET and HMSET clear a field's expiry; HINCRBY, HINCRBYFLOAT and HSETNX keep
it. OBJECT ENCODING reports `listpackex` for a small hash that has used field
expiries.

### HGETEX / HSETEX (Redis 8)

```
HGETEX key [EX seconds|PX ms|EXAT unix-time|PXAT unix-time-ms|PERSIST] FIELDS numfields field [field ...]
HSETEX key [FNX|FXX] [EX seconds|PX ms|EXAT unix-time|PXAT unix-time-ms|KEEPTTL] FIELDS numfields field value [field value ...]
```

HGETEX returns the values of the fields (nil for a missing one) and sets or
removes their expiry. HSETEX sets all the fields or, when FNX (none may exist)
or FXX (all must exist) fails, none, and replies `1` or `0`; without an expiry
option it clears the fields' expiries, with KEEPTTL it keeps them.

---

## List Commands

### LPUSH / RPUSH
Prepend/Append one or multiple elements to a list.

```
LPUSH key element [element ...]
RPUSH key element [element ...]
```

**Examples:**
```redis
LPUSH mylist "world"
LPUSH mylist "hello"        # List is now ["hello", "world"]
RPUSH mylist "!"            # List is now ["hello", "world", "!"]
```

**Return Value:** Length of the list after the push

---

### LPOP / RPOP
Remove and return the first/last element of a list.

```
LPOP key [count]
RPOP key [count]
```

**Examples:**
```redis
RPUSH mylist "one" "two" "three"
LPOP mylist                 # Returns "one"
LPOP mylist 2               # Returns ["two", "three"]
```

---

### LLEN
Get the length of a list.

```
LLEN key
```

---

### LRANGE
Get a range of elements from a list.

```
LRANGE key start stop
```

**Examples:**
```redis
RPUSH mylist "one" "two" "three" "four" "five"
LRANGE mylist 0 2           # ["one", "two", "three"]
LRANGE mylist -2 -1         # ["four", "five"]
LRANGE mylist 0 -1          # All elements
```

---

### LINDEX
Get an element from a list by its index.

```
LINDEX key index
```

---

### LSET
Set the value of an element in a list by its index.

```
LSET key index element
```

---

### LREM
Remove elements from a list.

```
LREM key count element
```

**Examples:**
```redis
RPUSH mylist "hello" "hello" "foo" "hello"
LREM mylist -2 "hello"      # Remove 2 "hello" from the end
```

---

### LTRIM
Trim a list to the specified range.

```
LTRIM key start stop
```

---

### LINSERT
Insert an element before or after another element in a list.

```
LINSERT key BEFORE|AFTER pivot element
```

---

### BLPOP / BRPOP
Remove and get the first/last element in a list, or block until one is available.

```
BLPOP key [key ...] timeout
BRPOP key [key ...] timeout
```

**Examples:**
```redis
# Block for up to 5 seconds
BLPOP mylist 5
```

---

### RPOPLPUSH / BRPOPLPUSH
Remove the last element in a list, prepend it to another list.

```
RPOPLPUSH source destination
BRPOPLPUSH source destination timeout
```

---

### LMOVE / BLMOVE
Pop an element from a list, push it to another list.

```
LMOVE source destination LEFT|RIGHT LEFT|RIGHT
BLMOVE source destination LEFT|RIGHT LEFT|RIGHT timeout
```

---

### LPOS
Return the index of matching elements in a list.

```
LPOS key element [RANK rank] [COUNT num-matches] [MAXLEN len]
```

---

## Set Commands

### SADD
Add members to a set.

```
SADD key member [member ...]
```

**Return Value:** Number of elements added

---

### SREM
Remove members from a set.

```
SREM key member [member ...]
```

---

### SMEMBERS
Get all the members in a set.

```
SMEMBERS key
```

---

### SISMEMBER
Determine if a given value is a member of a set.

```
SISMEMBER key member
```

---

### SCARD
Get the number of members in a set.

```
SCARD key
```

---

### SPOP
Remove and return one or multiple random members from a set.

```
SPOP key [count]
```

---

### SRANDMEMBER
Get one or multiple random members from a set.

```
SRANDMEMBER key [count]
```

---

### SINTER / SINTERSTORE
Intersect multiple sets.

```
SINTER key [key ...]
SINTERSTORE destination key [key ...]
```

---

### SUNION / SUNIONSTORE
Add multiple sets.

```
SUNION key [key ...]
SUNIONSTORE destination key [key ...]
```

---

### SDIFF / SDIFFSTORE
Subtract multiple sets.

```
SDIFF key [key ...]
SDIFFSTORE destination key [key ...]
```

---

### SMOVE
Move a member from one set to another.

```
SMOVE source destination member
```

---

### SSCAN
Incrementally iterate Set elements.

```
SSCAN key cursor [MATCH pattern] [COUNT count]
```

---

## Sorted Set Commands

### ZADD
Add members to a sorted set.

```
ZADD key [NX|XX] [GT|LT] [CH] [INCR] score member [score member ...]
```

**Options:**
- `NX` - Only add new elements
- `XX` - Only update existing elements
- `GT` - Only update if new score > current
- `LT` - Only update if new score < current
- `CH` - Return number of changed elements
- `INCR` - Increment score

**Examples:**
```redis
ZADD myzset 1 "one"
ZADD myzset 2 "two" 3 "three"

# Update only if greater
ZADD myzset GT 5 "one"
```

---

### ZRANGE
Return a range of members in a sorted set.

```
ZRANGE key start stop [WITHSCORES] [BYSCORE|BYLEX] [REV] [LIMIT offset count]
```

**Examples:**
```redis
ZADD myzset 1 "one" 2 "two" 3 "three" 4 "four"
ZRANGE myzset 0 -1                    # ["one", "two", "three", "four"]
ZRANGE myzset 0 -1 WITHSCORES         # With scores
ZRANGE myzset 0 -1 REV                # Reverse order
ZRANGE myzset (1 3 BYSCORE            # By score range
```

---

### ZREVRANGE
Return a range of members in a sorted set, ordered from highest to lowest score.

```
ZREVRANGE key start stop [WITHSCORES]
```

---

### ZRANGEBYSCORE / ZREVRANGEBYSCORE
Return a range of members by score.

```
ZRANGEBYSCORE key min max [WITHSCORES] [LIMIT offset count]
ZREVRANGEBYSCORE key max min [WITHSCORES] [LIMIT offset count]
```

---

### ZRANGEBYLEX / ZREVRANGEBYLEX
Return a range of members by lexicographical range.

```
ZRANGEBYLEX key min max [LIMIT offset count]
ZREVRANGEBYLEX key max min [LIMIT offset count]
```

---

### ZCOUNT
Count members in a sorted set with scores within the given values.

```
ZCOUNT key min max
```

---

### ZLEXCOUNT
Count members in a sorted set within a lexicographical range.

```
ZLEXCOUNT key min max
```

---

### ZREM
Remove members from a sorted set.

```
ZREM key member [member ...]
```

---

### ZREMRANGEBYRANK
Remove members from a sorted set within a rank range.

```
ZREMRANGEBYRANK key start stop
```

---

### ZREMRANGEBYSCORE
Remove members from a sorted set within a score range.

```
ZREMRANGEBYSCORE key min max
```

---

### ZREMRANGEBYLEX
Remove members from a sorted set within a lexicographical range.

```
ZREMRANGEBYLEX key min max
```

---

### ZPOPMIN / ZPOPMAX
Remove and return members with the lowest/highest scores.

```
ZPOPMIN key [count]
ZPOPMAX key [count]
```

---

### BZPOPMIN / BZPOPMAX
Remove and return members with the lowest/highest scores, or block until available.

```
BZPOPMIN key [key ...] timeout
BZPOPMAX key [key ...] timeout
```

---

### ZMPOP
Remove and return members from a sorted set.

```
ZMPOP numkeys key [key ...] MIN|MAX [COUNT count]
```

---

### ZMSCORE
Get the score associated with the given members.

```
ZMSCORE key member [member ...]
```

---

### ZRANK / ZREVRANK
Determine the index of a member in a sorted set.

```
ZRANK key member [WITHSCORE]
ZREVRANK key member [WITHSCORE]
```

---

### ZDIFF / ZDIFFSTORE
Subtract multiple sorted sets.

```
ZDIFF numkeys key [key ...] [WITHSCORES]
ZDIFFSTORE destination numkeys key [key ...]
```

---

### ZINTER / ZINTERSTORE
Intersect multiple sorted sets.

```
ZINTER numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX] [WITHSCORES]
ZINTERSTORE destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX]
```

---

### ZUNION / ZUNIONSTORE
Add multiple sorted sets.

```
ZUNION numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX] [WITHSCORES]
ZUNIONSTORE destination numkeys key [key ...] [WEIGHTS weight [weight ...]] [AGGREGATE SUM|MIN|MAX]
```

---

### ZRANDMEMBER
Get one or multiple random elements from a sorted set.

```
ZRANDMEMBER key [count [WITHSCORES]]
```

---

### ZSCAN
Incrementally iterate sorted set elements.

```
ZSCAN key cursor [MATCH pattern] [COUNT count]
```

---

## Bitmap Commands

### SETBIT
Set or clear the bit at offset in the string value stored at key.

```
SETBIT key offset value
```

**Examples:**
```redis
SETBIT mykey 7 1          # Set bit 7 to 1
SETBIT mykey 7 0          # Clear bit 7
```

---

### GETBIT
Returns the bit value at offset in the string value stored at key.

```
GETBIT key offset
```

---

### BITCOUNT
Count set bits in a string.

```
BITCOUNT key [start end [BYTE|BIT]]
```

---

### BITPOS
Find first set or clear bit.

```
BITPOS key bit [start [end [BYTE|BIT]]]
```

---

### BITOP
Perform bitwise operations between strings.

```
BITOP operation destkey key [key ...]
```

**Operations:** AND, OR, XOR, NOT, and Redis 8.2's DIFF (bits of the first key set in none of the others), DIFF1 (bits set in one of the others but not in the first key), ANDOR (bits of the first key set in at least one of the others) and ONE (bits set in exactly one key). DIFF, DIFF1 and ANDOR need at least two source keys.

---

### BITFIELD
Perform arbitrary bitfield integer operations.

```
BITFIELD key [GET type offset] [SET type offset value] [INCRBY type offset increment] [OVERFLOW WRAP|SAT|FAIL]
```

---

## Tag Commands (CacheStorm Extension)

### TAGS
Get tags associated with a key.

```
TAGS key
```

**Return Value:** Array of tags

**Examples:**
```redis
SET user:1 "data" TAGS user session
TAGS user:1
# 1) "user"
# 2) "session"
```

---

### TAGKEYS
Get all keys with a specific tag.

```
TAGKEYS tag
```

**Return Value:** Array of keys

**Examples:**
```redis
SET user:1 "data" TAGS user
SET user:2 "data" TAGS user
SET product:1 "data" TAGS product

TAGKEYS user
# 1) "user:1"
# 2) "user:2"
```

---

### INVALIDATE
Invalidate all keys with a specific tag.

```
INVALIDATE tag [tag ...]
```

**Return Value:** Number of keys invalidated

**Examples:**
```redis
SET user:1 "data" TAGS user
SET user:2 "data" TAGS user
SET session:1 "data" TAGS session

INVALIDATE user
# (integer) 2
```

---

## Graph Commands

Graph commands operate on a named property graph: labeled nodes connected by
directed, typed edges.

A graph is a key: per database, persisted and replicated. `GRAPH.QUERY` runs
read-only Cypher; see the Graph section of `commands.md` for what it accepts.

### GRAPH.CREATE
Create an empty graph. An existing graph is kept.

```
GRAPH.CREATE graphName
```

---

### GRAPH.LIST
List all graph names.

```
GRAPH.LIST
```

---

### GRAPH.DELETE
Delete a graph and all of its nodes and edges.

```
GRAPH.DELETE graphName
```

---

### GRAPH.INFO
Report a graph's name and its node, edge, label, and relation counts.

```
GRAPH.INFO graphName
```

---

### GRAPH.ADDNODE
Add a labeled node with optional properties. Returns the new node ID.

```
GRAPH.ADDNODE graphName label [key value ...]
```

---

### GRAPH.GETNODE
Get a node by ID, or nil if it does not exist.

```
GRAPH.GETNODE graphName nodeID
```

---

### GRAPH.DELNODE
Delete a node and every edge incident to it. Returns 1 on success, 0 if the
node does not exist.

```
GRAPH.DELNODE graphName nodeID
```

---

### GRAPH.ADDEDGE
Add a directed edge between two existing nodes. Returns the new edge ID, or an
error if either node does not exist.

```
GRAPH.ADDEDGE graphName fromID toID relation [key value ...]
```

---

### GRAPH.GETEDGE
Get an edge by ID, or nil if it does not exist.

```
GRAPH.GETEDGE graphName edgeID
```

---

### GRAPH.DELEDGE
Delete an edge. Returns 1 on success, 0 if the edge does not exist.

```
GRAPH.DELEDGE graphName edgeID
```

---

### GRAPH.NEIGHBORS
List the nodes reachable from a node, optionally filtered by edge relation.

```
GRAPH.NEIGHBORS graphName nodeID [relation]
```

---

### GRAPH.QUERY
Run a read-only Cypher query (`MATCH ... [WHERE ...] RETURN ...`). Replies
with the column names, the rows and statistics, as RedisGraph does.
`GRAPH.RO_QUERY` is the same command.

```
GRAPH.QUERY graphName query
GRAPH.QUERY social "MATCH (a:Person)-[:KNOWS]->(b) WHERE a.age > 30 RETURN a.name, count(b) AS friends ORDER BY friends DESC"
```

---

## Pub/Sub Commands

### SUBSCRIBE
Subscribe to channels.

```
SUBSCRIBE channel [channel ...]
```

---

### UNSUBSCRIBE
Unsubscribe from channels.

```
UNSUBSCRIBE [channel [channel ...]]
```

---

### PSUBSCRIBE
Subscribe to channels matching patterns.

```
PSUBSCRIBE pattern [pattern ...]
```

---

### PUNSUBSCRIBE
Unsubscribe from patterns.

```
PUNSUBSCRIBE [pattern [pattern ...]]
```

---

### PUBLISH
Post a message to a channel.

```
PUBLISH channel message
```

---

### SPUBLISH
Post a message to a sharded channel.

```
SPUBLISH channel message
```

---

### SSUBSCRIBE / SUNSUBSCRIBE
Subscribe/unsubscribe to sharded channels.

```
SSUBSCRIBE shardchannel [shardchannel ...]
SUNSUBSCRIBE [shardchannel [shardchannel ...]]
```

---

### PUBSUB
Inspect the state of the Pub/Sub subsystem.

```
PUBSUB subcommand [argument [argument ...]]
```

**Subcommands:**
- `CHANNELS [pattern]` - List active channels
- `NUMSUB [channel ...]` - Count subscribers
- `NUMPAT` - Count pattern subscriptions
- `SHARDCHANNELS [pattern]` - List sharded channels
- `SHARDNUMSUB [shardchannel ...]` - Count sharded subscribers

---

### Keyspace notifications
With `notify-keyspace-events` set (`CONFIG SET notify-keyspace-events KEA`,
or `server.notify_keyspace_events` in the YAML file), every change to the
keyspace is published over Pub/Sub, as in Redis:

- `K`: to `__keyspace@<db>__:<key>`, with the event name as the message;
- `E`: to `__keyevent@<db>__:<event>`, with the key as the message.

At least one of `K` and `E` must be set, together with the classes to
publish: `g` generic (`del`, `expire`, `persist`, `rename_from`/`rename_to`,
`move_from`/`move_to`, `copy_to`, `restore`), `$` strings (`set`, `incrby`,
`incrbyfloat`, `append`, `setrange`, `setbit`, `pfadd`), `l` lists (`lpush`,
`rpush`, `lpop`, `rpop`, `linsert`, `lset`, `lrem`, `ltrim`, `sortstore`),
`s` sets (`sadd`, `srem`, `spop`, `sinterstore`, `sunionstore`, `sdiffstore`),
`h` hashes (`hset`, `hdel`, `hincrby`, `hincrbyfloat`, `hexpire`, `hpersist`,
`hexpired`), `z` sorted sets (`zadd`, `zincr`, `zrem`, `zremrangeby*`,
`zpopmin`/`zpopmax`, `zunionstore`, `zinterstore`, `zdiffstore`,
`zrangestore`, `georadiusstore`, `geosearchstore`), `t` streams (`xadd`,
`xtrim`, `xdel`, `xsetid`, `xgroup-*`), `x` expired, `e` evicted, `m` key
misses of read-only commands (`keymiss`), `n` new keys (`new`), `d` module
events, and `A` for `g$lshzxetd`. CONFIG GET returns the flags in Redis'
canonical form (`KEA` reads back as `AKE`); an unknown character is an error.

Event names, order and conditions follow Redis 7.4: a command that changes
nothing publishes nothing, a container emptied by a command is followed by
`del`, LMOVE publishes the push on the destination before the pop on the
source, and MULTI/EXEC and scripts publish as their commands run. `expired`
fires from lazy and active expiry and `hexpired` from field expiry. A replica
publishes the events of the writes it applies from its master; it does not
expire keys itself, so an expired key is announced there as the `del` the
master sends. Notifications reach this node's subscribers only (also in
cluster mode, where they are not broadcast over the bus), RESP3 clients get
them as push messages, and delivery is fire-and-forget like any Pub/Sub
message. With notifications off (the default) a write pays one atomic load.

---

## Transaction Commands

### MULTI
Mark the start of a transaction block.

```
MULTI
```

---

### EXEC
Execute all commands issued after MULTI.

```
EXEC
```

---

### DISCARD
Discard all commands issued after MULTI.

```
DISCARD
```

---

### WATCH
Watch the given keys to determine execution of the MULTI/EXEC block.

```
WATCH key [key ...]
```

---

### UNWATCH
Forget about all watched keys.

```
UNWATCH
```

---

## Server Commands

### INFO
Get information and statistics about the server.

```
INFO [section]
```

**Sections:** server, clients, memory, persistence, stats, replication, cpu, commandstats, cluster, keyspace, all, default

---

### CONFIG GET / SET
Get/Set configuration parameters.

```
CONFIG GET parameter [parameter ...]
CONFIG SET parameter value [parameter value ...]
CONFIG REWRITE
CONFIG RESETSTAT
```

---

### FLUSHDB / FLUSHALL
Remove all keys from the current/all database(s).

```
FLUSHDB [ASYNC|SYNC]
FLUSHALL [ASYNC|SYNC]
```

---

### DBSIZE
Return the number of keys in the selected database.

```
DBSIZE
```

---

### SAVE / BGSAVE
Synchronously/Asynchronously save the dataset to disk.

```
SAVE
BGSAVE [SCHEDULE]
```

---

### LASTSAVE
Get the UNIX time stamp of the last successful save to disk.

```
LASTSAVE
```

---

### SHUTDOWN
Synchronously save the dataset to disk and then shut down the server.

```
SHUTDOWN [NOSAVE|SAVE] [NOW] [FORCE] [ABORT]
```

---

### MONITOR
Listen for all requests received by the server in real time.

```
MONITOR
```

---

### SLOWLOG
Manage the slow log.

```
SLOWLOG subcommand [argument]
```

---

### TIME
Return the current server time.

```
TIME
```

---

### COMMAND
Get array of Redis command details.

```
COMMAND
COMMAND COUNT
COMMAND INFO command-name [command-name ...]
COMMAND LIST
COMMAND DOCS [command-name [command-name ...]]
COMMAND GETKEYS
COMMAND GETKEYSANDFLAGS
```

---

### LATENCY
Latency monitoring.

```
LATENCY DOCTOR
LATENCY GRAPH event
LATENCY HISTORY event
LATENCY LATEST
LATENCY RESET [event [event ...]]
LATENCY HELP
```

---

## Connection Commands

### AUTH
Authenticate to the server.

```
AUTH [username] password
```

---

### PING
Ping the server.

```
PING [message]
```

---

### SELECT
Change the selected database.

```
SELECT index
```

---

### SWAPDB
Swap two Redis databases.

```
SWAPDB index1 index2
```

---

### ECHO
Echo the given string.

```
ECHO message
```

---

### QUIT
Close the connection.

```
QUIT
```

---

## Cluster Commands

Without `cluster.enabled`, every CLUSTER subcommand, ASKING, READONLY and
READWRITE answer `ERR This instance has cluster support disabled`, as a Redis
server started without `cluster-enabled` does. In cluster mode, the following
work as in Redis 7.4:

- INFO, MYID, MYSHARDID, NODES, SLOTS and SHARDS;
- KEYSLOT, COUNTKEYSINSLOT and GETKEYSINSLOT;
- ADDSLOTS, ADDSLOTSRANGE, DELSLOTS, DELSLOTSRANGE and FLUSHSLOTS;
- SETSLOT, RESET, SAVECONFIG, BUMPEPOCH and SET-CONFIG-EPOCH;
- MEET, FORGET, LINKS, COUNT-FAILURE-REPORTS, REPLICAS/SLAVES and HELP;
- ASKING, READONLY and READWRITE.

REPLICATE and FAILOVER need replica support and return an error in this
release. See the cluster section of `docs/02-configuration.md`.

### CLUSTER INFO
Provides info about Redis Cluster node state.

```
CLUSTER INFO
```

---

### CLUSTER NODES
Get Cluster config for the node.

```
CLUSTER NODES
```

---

### CLUSTER SLOTS
Get array of Cluster slot to node mappings.

```
CLUSTER SLOTS
```

---

### CLUSTER KEYSLOT
Returns the hash slot of the specified key.

```
CLUSTER KEYSLOT key
```

---

### CLUSTER ADDSLOTS / DELSLOTS
Assign/remove slots to current node.

```
CLUSTER ADDSLOTS slot [slot ...]
CLUSTER DELSLOTS slot [slot ...]
```

---

### CLUSTER REPLICATE
Reconfigure a node as a replica of the specified master node.

```
CLUSTER REPLICATE node-id
```

---

### CLUSTER FAILOVER
Force a replica to perform a manual failover.

```
CLUSTER FAILOVER [FORCE|TAKEOVER]
```

---

### CLUSTER MEET
Force a node cluster to handshake with another cluster.

```
CLUSTER MEET ip port
```

---

### CLUSTER RESET
Reset a Redis Cluster node.

```
CLUSTER RESET [HARD|SOFT]
```

---

## Key Commands

### KEYS
Find all keys matching the given pattern.

```
KEYS pattern
```

**Warning:** Use in production with care, use SCAN instead for large datasets.

---

### SCAN
Incrementally iterate the keys space.

```
SCAN cursor [MATCH pattern] [COUNT count] [TYPE type]
```

**Examples:**
```redis
SCAN 0
SCAN 0 MATCH user:*
SCAN 0 COUNT 100
SCAN 0 TYPE hash
```

---

### DEL
Delete a key.

```
DEL key [key ...]
```

---

### UNLINK
Asynchronously delete a key.

```
UNLINK key [key ...]
```

---

### EXISTS
Determine if a key exists.

```
EXISTS key [key ...]
```

---

### EXPIRE / EXPIREAT
Set a key's time to live in seconds / at a timestamp.

```
EXPIRE key seconds [NX|XX|GT|LT]
EXPIREAT key timestamp [NX|XX|GT|LT]
```

---

### PEXPIRE / PEXPIREAT
Set a key's time to live in milliseconds.

```
PEXPIRE key milliseconds [NX|XX|GT|LT]
PEXPIREAT key milliseconds-timestamp [NX|XX|GT|LT]
```

---

### TTL / PTTL
Get the time to live for a key.

```
TTL key
PTTL key
```

---

### EXPIRETIME / PEXPIRETIME
Get the expiration Unix timestamp.

```
EXPIRETIME key
PEXPIRETIME key
```

---

### PERSIST
Remove the expiration from a key.

```
PERSIST key
```

---

### RENAME / RENAMENX
Rename a key.

```
RENAME key newkey
RENAMENX key newkey
```

---

### TYPE
Determine the type stored at key.

```
TYPE key
```

---

### Bitmap growth and BITFIELD

SETBIT and BITFIELD compute their required final data length before allocating a larger bitmap buffer. With noeviction, rejected growth leaves existing bytes, expiry, tags, WATCH version, tracked memory and AOF records unchanged, including inside EXEC and Lua. Eviction policies can remove keys while trying to make room; those removals are journaled. Local eviction on a writable replica invalidates its upstream checkpoint even when the requesting command subsequently fails.

BITFIELD validates every subcommand before applying any of them. GET-only calls leave missing keys absent and produce no AOF effects. BITFIELD_RO provides the explicit readonly command and rejects SET/INCRBY. Encodings use lowercase `i1` through `i64` or `u1` through `u63`; uppercase encodings, u64, invalid integers and out-of-range offsets are rejected on new requests. `#index` scales an offset by its field width. SET and INCRBY support WRAP/SAT/FAIL. Extreme signed SET saturation follows the measured Redis 7.4.11 behavior, including its wrapped bound calculation.

Persisted new BITFIELD effects contain resolved, canonical SET suboperations, including any necessary allocation effect. This avoids replaying relative increments or changed overflow rules. Recovery separately accepts common historical uppercase/u64/noncanonical integer records and retains their earlier SET wrapping behavior. Read-only BITFIELD records from older binaries retain their historical empty-key effect during recovery; new read-only calls are omitted from the log. This does not guarantee recovery for every formerly accepted malformed or oversized command.

Atomic tracked-footprint admission now also covers Store.Set, GetOrCreate and planned HLL/GEOADD writes. SetEntry and core entry transfers also reserve their tracked footprint. Other in-place writers retain their existing rules; their concurrent growth is not proven to obey the reservation invariant. Tracking bounds dataset footprints, not parser buffers, planning structures, transient reallocation copies, total RSS or every extension's state. Very large values, cross-database eviction selection and native runtime/failure models still need broader validation.

---

## Entry transfers

RENAME/RENAMENX/MOVE/COPY perform one source/destination operation. Admission includes the destination key, value, entry and tags, credits any replaced destination, and credits a removed source when both stores share their memory tracker. A neutral move does not need duplicate capacity. With noeviction, rejection preserves live values, expiry/tags, WATCH and journal state. Eviction policies may remove keys while attempting admission; those removals are not rolled back.

COPY reserves before cloning and retains the source's expiry/tags; its value is independent of the source. If the retained source and the new copy cannot jointly fit their shared budget, it rejects before attempting unproductive eviction. Rename/move retain the transferred entry metadata and remove the source only after admission. COPY reads do not change source WATCH state, no-op transfers do not append journal records, and successful destination writes notify its watchers and blocked readers. Core transfers hold the server gate through persistence, which pauses readers during large copies.

SetEntry reports errors to its internal callers instead of silently dropping oversized keys. New COPY requests with destinations beyond CacheStorm's 64 KiB key limit return an error. Trusted replay retains historical oversized COPY no-ops that older binaries acknowledged without creating a destination. Keep original backups; these records never contained a successful destination value to recover. These admission rules implement CacheStorm's tracked-dataset budget; broad Redis maxmemory equivalence and large-copy latency remain separate validation work.

## Geospatial commands

GEOADD stores a sorted set whose scores encode the Redis geohash cells. ZSCORE/ZRANGE/ZREM and DUMP/RESTORE operate on the same values. GEOPOS reports decoded cell centers, GEOHASH returns eleven characters, and distances use Redis's earth model, unit factors and four decimal places. Core coordinate/score/hash and binary transfers are tested against Redis 7.4.11. Native snapshot files remain CacheStorm-specific.

GEOADD validates all coordinate triples and mutually exclusive NX/XX options before changing a key. NaN/out-of-range coordinates are rejected. With noeviction, invalid batches and rejected growth preserve the value, expiry/tags, WATCH and journal. Coordinates in the same geohash cell are no-op updates. Successful writes reserve the tracked sorted-set footprint before publishing a complete map. Geo STORE replacements now also use the shared Store.Set reservation and credit their previous destination footprint. The sorted-set estimate charges more per member than the earlier private geo map; review capacity when upgrading.

GEORADIUS, GEORADIUSBYMEMBER, GEOSEARCH and GEOSEARCHSTORE read sorted sets. Without `ASC`, `DESC` or `COUNT` members come in the order of their scores, and `COUNT n ANY` returns the first n in that order; Redis returns them in the order it scans its boxes. Searches near the poles and across the 180th meridian return every member in the area, where Redis can miss some. STORE/STOREDIST replace their destination, clear its old expiry/tags, and journal the computed result as RESTORE (or DEL for an empty result). Rejected queries preserve the destination. Radius reads do not change WATCH or AOF. GEORADIUS_RO and GEORADIUSBYMEMBER_RO reject store options and work as readonly commands. Destination keys are included in ACL/gate checks, and write replies wait for AOF commit.

Finite legacy native geo snapshots migrate to sorted-set scores on load. Older raw GEOADD AOF records use the corrected representation during replay. This quantizes previously exact private coordinates to cell centers. Historical NaN/out-of-range private geo data is retained in its legacy representation rather than discarded; public GEOADD cannot convert those invalid keys. Preserve original backups and export/repair that data with its matching older binary before replacing it. Older CacheStorm binaries whose geo handlers require the private type cannot query new sorted-set geo data as geo; keep matching binaries and backups for rollback. Old failed batches that already left unjournaled partial data cannot reconstruct those effects from AOF.

Admission/publication currently scan/copy the existing map and spatial queries scan the index; Redis's indexed complexity and large-index capacity are not established. Transient planning/copy/response buffers are outside tracked dataset limits. Eviction modes can remove keys under pressure, following existing journal rules; a rejected request does not roll those evictions back. Broader query grammar, ordering/tie behavior and platform/load validation remain part of the production-readiness work.

## HyperLogLog Commands

```
PFADD key [element ...]
PFCOUNT key [key ...]
PFMERGE destination [source ...]
```

HyperLogLogs use Redis-compatible HYLL binary strings with 16,384 registers, sparse/dense encodings, Redis hashing and cardinality estimation. GET/SET and DUMP/RESTORE can transfer these bytes between Redis 7.4 and CacheStorm. Sparse opcode layout may differ while retaining identical registers and cardinality. Encoding uses the default 3,000-byte sparse threshold; a configurable Redis `hll-sparse-max-bytes` setting is not provided.

PFADD returns 1 when it creates a key or changes registers, otherwise 0. PFMERGE includes existing destination registers and preserves its expiry/tags. Mutation paths use planned memory admission. PFCOUNT over several keys computes a union without creating or modifying them. Single-key PFCOUNT can refresh the cardinality cache, which changes the string bytes and WATCH version; that conditional effect is persisted and replicated. Readonly replicas and readonly scripts can count. If AOF is already unhealthy, PFCOUNT computes the result without updating the cache. A newly encountered persistence failure retains the normal MISCONF behavior.

SAVE, AOF rewrites and full synchronization now retain encoded registers. Older snapshots/rewrites that already replaced an HLL with the literal diagnostic string `HyperLogLog` cannot recover its registers. Restore from original input or an intact PFADD command history. Do not treat an ordinary user string containing that word as an HLL. Historical raw PFADD logs replay using corrected Redis hashing/estimation, so counts can differ from the previous inaccurate implementation.

### DUMP / RESTORE
Serialize/Deserialize the value stored at key.

```
DUMP key
RESTORE key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]
```

DUMP emits a Redis-compatible binary payload for strings (including HYLL data), lists, sets, hashes, sorted sets and streams (listpack nodes, consumer groups, pending entries and consumers, as `RDB_TYPE_STREAM_LISTPACKS_3`), including binary/empty members and full floating-point scores. It excludes the key's TTL. RESTORE validates the payload's RDB version, CRC64 and structure before changing the destination. It accepts Redis 7.4 core encodings, including integer/LZF strings, listpack, intset and quicklist, plus older ziplist/zipmap encodings. RESTORE also reads Redis' three stream encodings and hashes with field-expiry metadata. JSON documents, Bloom filters, cuckoo filters, count-min sketches, top-k lists, t-digests and vector sets are dumped as Redis 8's bundled modules dump them (`ReJSON-RL`, `MBbloom--`, `MBbloomCF`, `CMSk-TYPE`, `TopK-TYPE`, `TDIS-TYPE` and `vectorset` module values), and RESTORE reads those payloads from Redis 8 (RedisJSON's CBOR encoding of Redis 8.10 included) and Redis Stack as well as payloads of older CacheStorm versions. Time series are dumped as RedisTimeSeries dumps them (`TSDB-TYPE`, encoding version 8, without the series' compaction rules and source key, as in Redis), and RESTORE reads RedisTimeSeries' encoding versions 0 to 9 (Redis 8.10) and CacheStorm's former `CStorm-TS` payloads; other modules' values are not covered by this codec; unsupported values/payloads return an error rather than silently losing data.

TTL is relative milliseconds by default; zero means persistent. ABSTTL selects an absolute Unix millisecond deadline. REPLACE is required for an existing destination. Invalid TTL/options, invalid payload and rejected store allocation return an error. IDLETIME and FREQ are mutually exclusive; the configured LRU/LFU policy determines which metadata is used. Effective RESTORE writes propagate with REPLACE and ABSTTL, preserving deadlines through AOF replay, transactions, scripts and delayed replication.

CacheStorm deliberately rejects relative TTL addition that overflows int64 before changing the destination. Redis 7.4.11 acknowledges this boundary input but writes a negative ABSTTL to AOF; a real-process restart test reproduced the acknowledged key being lost during replay. This difference is recorded in the differential harness alongside the existing Lua diagnostic difference; it is not an exact compatibility pass.

Earlier CacheStorm DUMP blobs used a private `CACHSTORM001` delimiter format without a checksum, which could already lose delimiter/empty-member data. New public RESTORE rejects that format. AOF recovery retains a separate legacy decoder for old persisted RESTORE records, including previous v2 files. This cannot reconstruct data already lost by the old serializer. Keep original backups; before upgrading, restore client-side private blobs with the matching old binary and export their ordinary key/value data for import into the new version. Preserve type and expiry metadata during that export.


---

### MOVE
Move a key to another database.

```
MOVE key db
```

---

### COPY
Copy a key.

```
COPY source destination [DB destination-db] [REPLACE]
```

---

### SORT
Sort the elements in a list, set or sorted set.

```
SORT key [BY pattern] [LIMIT offset count] [GET pattern [GET pattern ...]] [ASC|DESC] [ALPHA] [STORE destination]
```

---

### TOUCH
Alters the last access time of a key(s).

```
TOUCH key [key ...]
```

---

### OBJECT
Inspect the internals of Redis objects.

```
OBJECT subcommand [arguments [arguments ...]]
```

---

### RANDOMKEY
Return a random key from the keyspace.

```
RANDOMKEY
```

---

### WAIT
Wait for the synchronous replication of all the write commands sent in the context of the current connection.

```
WAIT numreplicas timeout
```

---

### WAITAOF
Wait for local Redis buffers to be written to the AOF of local Redis and/or AOF of replicas.

```
WAITAOF numlocal numreplicas timeout
```

---

## Resilience Commands

### CIRCUITX.CREATE
Create (or replace) a circuit breaker in the closed state.

```
CIRCUITX.CREATE name failure_threshold timeout_ms [success_threshold]
```

`failure_threshold` consecutive failures open the circuit. After `timeout_ms` an open circuit turns half-open; `success_threshold` (default 1) successes there close it, and any failure reopens it.

---

### CIRCUITX.ALLOW / CIRCUITX.RECORD
Ask before a call and report its outcome.

```
CIRCUITX.ALLOW name
CIRCUITX.RECORD name SUCCESS|FAILURE
```

`ALLOW` replies 1 when the call may proceed and 0 while the circuit is open (counted as a rejection). `RECORD` replies with the state after the outcome: `closed`, `open` or `half-open`.

---

### RATELIMITER.CREATE / RATELIMITER.WAIT
Create a sliding-window rate limiter and wait for a slot.

```
RATELIMITER.CREATE name limit window_ms [strategy]
RATELIMITER.WAIT name timeout_ms
```

`WAIT` blocks until a request fits in the window and replies with the milliseconds waited, or null on timeout. A `timeout_ms` of 0 means the 5-minute cap; inside `MULTI`/`EXEC` it does not block.

---

## ML Commands

### EMBEDDING.CREATE
Create an embedding index.

```
EMBEDDING.CREATE name dimensions [METRIC metric]
```

---

## Command Tips

### Common Patterns

#### Session Management
```redis
SET session:user:123 "{\"id\":123,\"name\":\"John\"}" EX 3600 TAGS session user:123
EXPIRE session:user:123 3600
TTL session:user:123
```

#### Rate Limiting
```redis
INCR rate_limit:ip:192.168.1.1
EXPIRE rate_limit:ip:192.168.1.1 60
```

#### Distributed Lock
```redis
SET lock:resource my_random_value NX EX 10
DEL lock:resource
```

#### Leaderboard
```redis
ZADD leaderboard 1000 "player1" 1500 "player2" 800 "player3"
ZREVRANGE leaderboard 0 9 WITHSCORES
ZINCRBY leaderboard 100 "player1"
```

#### Real-time Analytics
```redis
PFADD visitors:2024-01-01 "user1" "user2" "user3"
PFCOUNT visitors:2024-01-01
```

#### Tag-based Cache Invalidation
```redis
# Set multiple user data with tags
SET user:1 "data" TAGS user session
SET user:2 "data" TAGS user session
SET product:1 "data" TAGS product

# Invalidate all user data
INVALIDATE user

# Invalidate all session data
INVALIDATE session
```

---

*Last updated: 2026-02-25*
*CacheStorm v0.1.27*
*Total Commands: 1,606*
