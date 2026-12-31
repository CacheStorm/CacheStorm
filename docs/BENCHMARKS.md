# Benchmarks

End-to-end throughput over TCP, measured with `redis-benchmark` from the `redis:7.4-alpine` image. The figures compare builds against each other on one machine; they are not a capacity guarantee for other hardware.

## Environment

- AMD Ryzen 7 PRO 6850H (8 cores, 16 threads), Linux, Go 1.26.10
- Server and benchmark client on the same host, loopback, `--network host`
- CacheStorm with HTTP, metrics and persistence off, `protected_mode: false`, log level `warn`
- Redis 7.4.11 with `--save '' --appendonly no`
- 50 clients. SET, GET and INCR send 100,000 requests; LPUSH and LPOP send 50,000. P1 is unpipelined, P16 pipelines 16 commands

```bash
docker run --rm --network host redis:7.4-alpine \
  redis-benchmark -p <port> -q -n 100000 -c 50 -P 16 -t set,get,incr
docker run --rm --network host redis:7.4-alpine \
  redis-benchmark -p <port> -q -n 50000 -c 50 -P 16 -t lpush,lpop
```

## Server CPU per command, 2026-12-31

µs of CPU the server used per command, 50 clients, 10,000 random keys, values of 16 bytes, median of 4 or 5 interleaved runs on a machine with other work on it (differences below 15% say nothing). "Before" is a goroutine per connection, "now" event loops.

| Command | No pipelining: before | now | Redis 8.12 | Pipelines of 16: before | now | Redis 8.12 |
|---|---|---|---|---|---|---|
| `GET` | 25.9 | 14.0 | 13.9 | 2.64 | 2.00 | 1.32 |
| `SET` | 27.6 | 14.9 | 14.6 | 3.04 | 2.40 | 1.24 |
| `HSET` | 25.6 | 19.9 | 15.4 | 3.28 | 2.28 | 1.24 |
| `INCR` | 25.9 | 17.9 | 15.0 | | | |
| `RPUSH` | | | | 3.12 | 2.24 | 1.28 |
| `SADD` | | | | 4.92 | 4.28 | 1.76 |

The commands were never the larger part of it. A `PING` cost as much as a `GET`, and the same build limited to one processor used half the CPU: a request woke a goroutine, mostly on another core, which cost more than running the command. One loop serves about a million pipelined `GET`s a second at 1.0 to 1.4 µs each. A second loop used to be added as soon as the first had no idle time, though a single `redis-benchmark` thread could not send much more; now a loop stays only if at least 10% more gets done with it. In runs of 3 to 4 million `GET`s that took 1.4 µs in place of 1.9 for one client thread, and 1.6 in place of 2.0 for four, which got 1.8 to 2.3 million a second (2.3 to 2.7 before; the last tenth of the rate cost most). `server.event_loops: 1` spends the least CPU per command.

With four client threads and no pipelining the server now answers 200,000 `GET`s a second, 150,000 before (Redis 86,000).

### Sets

After the members of big sets were laid out in shared buffers, on the same day and by the same method. `SADD` adds random members to 10,000 sets with one event loop and pipelines of 16; the others work on two sets of 5,000 members of 13 bytes.

| Command | Before | Now | Redis 8.12 |
|---|---|---|---|
| `SADD` | 3.5 to 3.7 µs | 2.9 to 3.2 | 1.9 to 2.1 |
| `SINTER` | 4,900 µs | 490 | 450 |
| `SUNION` | 5,400 µs | 540 | 1,370 |
| `SDIFF` with a missing key | 5,300 µs | 360 | 1,070 |
| `SINTERSTORE` | 2,100 µs | 520 | 1,010 |
| `SUNIONSTORE` | 1,900 µs | 510 | 1,110 |

## Results, 2026-10-27 (requests per second, pipelined)

`redis-benchmark` without `-r` sends every SET, GET and INCR to the single key
`key:__rand_int__`, so the earlier SET figures measured one hot key rather
than a workload. These runs add `-r 1000000` (one million distinct keys,
1,000,000 requests, 50 clients, `-P 16`):

```bash
docker run --rm --network host redis:7.4-alpine \
  redis-benchmark -p <port> -q -n 1000000 -r 1000000 -c 50 -P 16 -t set,get,incr,lpush,hset
```

| Command | CacheStorm | Redis 7.4.11 | CacheStorm p50 | Redis p50 |
|---|---|---|---|---|
| SET | 869,565 | 627,353 | 0.50 ms | 1.10 ms |
| GET | 1,016,260 | 753,580 | 0.38 ms | 0.91 ms |
| INCR | 933,707 | 634,518 | 0.45 ms | 1.08 ms |
| LPUSH (one key) | 476,872 | 445,038 | 1.48 ms | 1.66 ms |
| HSET (one key, ~630k fields) | 351,741 | 557,725 | 2.09 ms | 1.28 ms |

Across many keys CacheStorm uses several cores and outruns single-threaded
Redis with half its median latency. `redis-benchmark` sends LPUSH to `mylist`
and HSET to `myhash` whatever `-r` is, so those rows are a single hot key:
every write to one key holds that key's stripe of the write gate.

Two changes lifted the hot-key rows (LPUSH from 307k, HSET from 197k). A
connection keeps its stripe across consecutive pipelined commands on the same
stripes, so a 16-command pipeline hands the gate to another connection once
instead of 16 times; the hold is never kept across a socket write, a blocking
command or a read that would wait for the network, and at most 64 commands
share one hold. The per-command path also stopped allocating a transaction
and an address string and stopped taking a process-wide lock for the
connection registry.

A third change took LPUSH past Redis (429k to 477k) and HSET from 319k to
352k. With fifty connections queued on one stripe for over a millisecond, Go's
sync.Mutex hands the lock to parked goroutines in FIFO order, and each
wakeup cost more than the 16 commands the hold then covers. A connection now
retries the stripe a bounded number of times, yielding in between, before it
parks; 64 retries measured best, 16 left half the gain and 256 starved the
holder. HSET's own path also stopped allocating a closure per call, and a
write no longer looks its key up twice. HSET on one hash with hundreds of
thousands of fields remains the known gap: each write is a lookup in one
large Go map, which Redis' encodings handle with fewer cache misses, and a
single key's writes run one at a time on any server.

The table is the median of three runs.

## Results, 2026-10-25 (single key, superseded)

| Command | CacheStorm P1 | Redis P1 | CacheStorm P16 | Redis P16 |
|---|---|---|---|---|
| SET | 59,559 | 57,110 | 286,533 | 666,667 |
| GET | 57,703 | 59,032 | 641,026 | 636,943 |
| INCR | 57,670 | – | 236,407 | – |
| LPUSH | 57,937 | 53,050 | 297,619 | 350,877 |
| LPOP | 58,893 | – | 308,642 | – |

Unpipelined, both servers are bound by round trips and perform alike.

## Tags against Redis 7.4, 2026-11-26

The tag workload on Redis 7.4.12 (`redis:7.4-alpine`, `--network host`, no persistence) the way it is usually done there — a set of keys per tag, `SET` plus `SADD` for a tagged write, and a Lua script running `SMEMBERS` then `DEL` in chunks of 5,000 for an invalidation — against `SET ... TAGS` and `INVALIDATE` on CacheStorm, from the same Go load generator on the same host (8-core Ryzen 7 PRO 6850H, loaded by other work, so single runs vary by ±15%).

| Workload | Redis 7.4.12 | CacheStorm |
|---|---|---|
| Tagged writes, 8 connections × 32 pipelined, one of 1,000 tags | 425k/s | 713k/s |
| Cache mix per 10 operations: 8 `GET`, 1 tagged write, 1 invalidation of a 10-key entity tag (8 connections) | 686k ops/s | 1,180k ops/s |
| Invalidate a 10-key tag, median of 301 / p90 | 122 µs / 182 µs | 92 µs / 126 µs |
| Invalidate a 1,000-key tag, median | 625 µs | 332 µs |
| Invalidate a 50,000-key tag, median | 31.8 ms | 4.7 ms |
| Invalidate a 200,000-key tag, median | 149 ms | 23 ms |
| Memory per key, 16-byte value, untagged: allocated / RSS | 87 B / 86 B | 124 B / 136 B |
| Memory per key, 16-byte value, one of 200 tags: allocated / RSS | 120 B / 117 B | 151 B / 186 B |

Since 0.5.4 an untagged key of this shape takes about 80 B of live heap (95 B in 0.5.3) and one with a widely shared tag about 110 B: the keyspace is a hash table of CacheStorm's own, and an entry holds its key and a short value in one allocation.

Big hashes and sets since 0.5.4, in bytes of live heap an element (0.5.3 and Redis 8.12 in brackets; fields `f<n>` with values `element-<n>`, members `element-<n>`):

| Elements | Hash | Set | Set of integers |
|---|---|---|---|
| 200 | 20 (158, 21) | 29 (74, 30) | 2.4 |
| 1,000 | 36 (120, 38) | 29 (73, 30) | 23 (66, 22) |
| 5,000 | 37 (100, 49) | 29 (60, 41) | 28 (59, 33) |

Sorted sets after 0.5.4, members of 15 bytes with random integer scores, in bytes of live heap a member (0.5.4 and Redis 8.12 in brackets): 200 members 41 (59, 50), 500 40 (57, 37), 1,000 40 (58, 31), 5,000 40 (59, 27).

Small collections after 0.5.4, 100,000 keys of 16 bytes with 10 elements each (`element-<n>`, fields `f<n>`, scores 0 to 9, integers of 2 or 4 bytes), in bytes a key of allocated memory / RSS. A collection nobody used for 10 seconds is cold:

| | In use | Cold | Redis 8.12 |
|---|---|---|---|
| List | 261 / 285 | 181 / 213 | 183 / 175 |
| Hash | 293 / 307 | 213 / 230 | 215 / 208 |
| Set | 261 / 277 | 181 / 195 | 183 / 179 |
| Set of integers | 189 / 238 | 111 / 117 | 98 / 94 |
| Sorted set | 261 / 295 | 181 / 190 | 215 / 209 |

JSON after 0.5.4, 60,000 keys of 14 bytes, in bytes of `used_memory` a key. A document whose text and key are within 478 bytes and that nobody used for 10 seconds is cold; `vector32` is too long for that:

| | 0.5.4 | In use | Cold | Redis 8.12 |
|---|---|---|---|---|
| Record of 8 members, 190 bytes of text | 822 | 619 | 236 | 382 |
| `vector32`: an array of 32 floats | 1,217 | 432 | 432 | 422 |
| `{"n":1}` | 189 | 172 | 72 | 94 |

Documents of 1.9 MB, ms of server CPU for `JSON.SET` / `JSON.GET` of the whole, and MB of memory:

| | 0.5.4 | Now | Redis 8.12 | 0.5.4 | Now | Redis 8.12 |
|---|---|---|---|---|---|---|
| 11,000 records | 19 / 8 | 15 / 4.5 | 10.5 / 4.1 | 6.0 | 6.0 | 5.4 |
| 100,000 floats | 22 / 11 | 5.5 / 8 | 6 / 5.7 | 3.1 | 0.8 | 3.3 |
| 250,000 integers | 38 / 8 | 8 / 3.5 | 8 / 4.3 | 7.8 | 1.0 | 3.3 |
| 1,800 texts of 1 KB | 6.4 / 5.5 | 2.7 / 1.5 | 1.2 / 1.9 | 2.0 | 2.0 | 2.0 |

Search after 0.5.4, 6,000 documents of 300 words, one client, ms of server CPU / of time a query, best of three interleaved runs on a busy machine; "before" is the commit before these changes:

| | Before | Now | Redis 8.12 |
|---|---|---|---|
| `w1 w5`, 100 documents | 2.1 / 1.0 | 1.0 / 0.8 | 0.7 / 0.9 |
| the same with `HIGHLIGHT` | 4.8 / 2.6 | 1.9 / 1.6 | 1.1 / 1.4 |
| the same with `SUMMARIZE` | 3.9 / 2.6 | 2.3 / 1.9 | 1.4 / 1.8 |
| `w1 w5` with `HIGHLIGHT`, 10 documents | 0.7 / 0.5 | 0.4 / 0.4 | 0.6 / 0.6 |
| `w10*` (110 words) with `HIGHLIGHT`, 100 documents | 7.9 / 7.2 | 3.2 / 2.7 | 3.0 / 3.5 |
| `FT.AGGREGATE i * LOAD 1 @n LIMIT 0 10` | 9.9 / 2.5 | 0.6 / 0.4 | 3.0 / 3.3 |
| `w1 w5` by `TFIDF`, ten best | 0.5 / 0.5 | 0.5 / 0.5 | 0.6 / 0.6 |

While Redis runs the script every other client waits, as it waits while CacheStorm's whole-gate invalidation runs; the waits follow the invalidation times above. Memory is where Redis is still ahead, on the key itself: a tag costs a key 25 bytes on CacheStorm and 33 on Redis, but an untagged string key 124 bytes against 87 (Go's map slot, the 48-byte entry and the separately allocated key and value), and the Go heap keeps more free memory around the live data than jemalloc does. Memory is measured after `MEMORY PURGE`, as the change in the allocator's figure (`used_memory_heap` on CacheStorm, `allocator_allocated` on Redis) and in RSS while 200,000 keys are added.

`redis-benchmark` (from the same image, one million random keys, 50 clients, pipelines of 16) on the same run: SET 830k vs 436k/s, GET 878k vs 626k/s, INCR 876k vs 650k/s, LPUSH 552k vs 443k/s; `HSET`, which `redis-benchmark` sends to one hash, 450k vs 580k/s. On one hot key the 50 connections queue on one stripe of the write gate and most of the time goes to handing it from goroutine to goroutine, which single-threaded Redis never does.

### One hot key, 2026-11-26

`redis-benchmark` without `-r` sends every test to one key (`key:__rand_int__` is a literal there), so it is the first thing a Redis user sees. All writes to that key queue on one stripe of the write gate. Each connection used to take the stripe in turn: the woken goroutine had to be scheduled while the stripe sat idle, and the key's data then moved to another core, which nearly doubled the cost of the command (0.72 µs per `INCR` on one connection, 1.33 µs with 50 taking turns). Now a write that finds its stripe busy queues the part of the command that needs the stripe, and the connection holding it runs the queued writes before it lets go (flat combining), so the key stays on one core and the stripe stays busy. The checks before a command (that it exists, its arity, authentication, the ACL) also moved out of the gate outside cluster mode, and `INCR` and integer replies stopped allocating.

50 clients, pipelines of 16, no `-r`, Redis 7.4.12 in Docker on the host network; median of three interleaved runs, thousands of requests per second:

| Command | Redis 7.4 | CacheStorm 0.5.1 | Now |
|---|---|---|---|
| SET | 873 | 591 | 748 |
| GET | 1,067 | 937 | 1,030 |
| INCR | 975 | 551 | 696 |
| RPUSH | 863 | 595 | 727 |
| LPOP | 1,088 | 660 | 863 |
| SADD | 845 | 628 | 656 |
| HSET | 708 | 450 | 571 |
| ZADD | 807 | 613 | 764 |

The machine was not idle (load average around 7), and Redis's own figures moved by up to 40% between runs, so the ratios are rough; the gain over 0.5.1, measured alternately in the same runs, is 20-30%. The remaining gap is the cost of a command on the holding core: it reads each queued connection's context, arguments and reply buffer from another core's cache. With random keys (`-r 1000000`) nothing got slower: SET 825k (Redis 589k), INCR 750k (604k), LPUSH 741k (448k).

The tag set of each tag was a Go `map[string]struct{}`, about 55 bytes per member at the sizes tags have; it is now a slice of the key strings, open-addressed and grown by half (a plain slice up to 8 members), about 25 bytes per member. That also made `SET ... TAGS` 36% faster and invalidating 50,000 keys a third faster, as the members are read from one array.

## Large invalidations, 2026-11-26

An `INVALIDATE` of more than 256 keys holds the whole write gate, so its length is how long every other client waits. Measured as the longest `GET` of four clients running beside it, which matched the invalidation's own time:

| Tag size | 0.5.0 | Now |
|---|---|---|
| 1,000 keys | 0.9 ms | 0.25 ms (alone) |
| 10,000 keys | 3.1 ms | 1.5 ms |
| 50,000 keys | 10.5–13 ms | 5.3–6.5 ms |
| 200,000 keys | 44–49 ms | 21–24 ms |

What changed: bucketing the keys by shard runs on the worker goroutines too (it was a sequential pass hashing every key while everything else waited); the workers' result slices are sized up front; the keys are not looked for again in the tag that was just invalidated (the index dropped it already, and a key with that one tag now costs no tag-index work at all); batches from 512 keys (was 2,048) use the workers, as below that the sequential path was slower; and the `DEL`s recorded for replicas and the AOF use the key strings' bytes instead of copying them. An `INVALIDATE` reaching up to 256 keys (was 32) and at most three quarters of the 256 gate stripes holds only those stripes, so other clients keep running beside it: with two clients invalidating 50-key tags in a loop, six other pipelining clients wrote 12% more.

## Tags, 2026-11-23

Tag writes and invalidation (0.4.0 and 0.5.0), from a Go load generator with 8 connections each pipelining 32 commands against a server on the same host; operations per second unless noted.

| Operation | Before | After |
|---|---|---|
| `SETTAG key value t u` | 290k | ~800k |
| `ADDTAG key t` | 340k | ~950k |
| `INVALIDATE` of a 10-key tag | 88k | ~270k |
| 8 `GET` + `SETTAG` + `INVALIDATE` per 10 commands | 635k commands/s | 1.45M commands/s |
| `INVALIDATE` of a 50,000-key tag | 37 ms | ~9 ms |
| `DEL` of untagged keys with 1,050 tags in the database | 61k | 1.24M |
| Memory a tag costs a key | ~110 B | ~55 B |

For comparison, the usual Redis pattern — a set per tag, and a Lua script running `SMEMBERS` then `DEL` — took about 36 ms for the 50,000-key tag when run on CacheStorm itself (no Redis server was available for this round; the script's work is the same on both).

An `INVALIDATE` reaching at most 32 keys locks only those keys' stripes of the write gate, so other clients keep writing while it runs; a larger one holds the whole gate, and a batch of 2,048 keys or more is deleted by up to 8 goroutines over separate shards. In-process equivalents:

```bash
go test ./internal/command/ -run '^$' -bench 'Invalidate|TagWrites' -benchmem
```

## Snapshot pauses, 2026-10-27

One million 100-byte strings (138 MB of AOF). Writes wait for the encode
step; the transfer to a replica and, for BGSAVE, the disk write and checksum
run after the gate is released.

| Operation | Before | After |
|---|---|---|
| AOF rewrite (encode, write, fsync, swap) | 3.4 s | 0.48 s |
| Replica full sync (encode) | 2.2 s | 0.5 s |
| BGSAVE (encode) | 1.4 s | 0.52 s |

The pause still grows linearly with the dataset (about 0.5 µs per key).

## History

| Change | SET P16 | GET P16 | LPUSH P1 | LPUSH P16 |
|---|---|---|---|---|
| 58d78e2 (before the production-readiness work) | 215,054 | 258,398 | 1,574 | 2,297 |
| LPUSH prepends in amortised O(1) (6942e2a) | 313,480 | 371,747 | 55,556 | 352,113 |
| Replication write gate (6799516) | 71,429 | 404,858 | 54,054 | 73,421 |
| Gate without allocations, replies written after the gate (64155a3) | 286,533 | 641,026 | 57,937 | 297,619 |

LPUSH used to copy the whole list on every call, which made a list built with LPUSH quadratic. The replication merge put a socket write and several allocations inside every write's critical section; moving the reply out of the gate and batching a pipeline's replies into one write recovered that and more.

## Microbenchmarks

`benchmarks/` holds Go benchmarks for the RESP codec, the store and tags, and `internal/command` has `BenchmarkRPUSHOnLargeList`, which checks that a push stays constant-time on a 200,000-element list:

```bash
go test ./benchmarks/ -bench . -benchmem
go test ./internal/command/ -run '^$' -bench RPUSHOnLargeList -benchmem
```
