"""Differential fuzzer for the time series commands: runs the same random
TS.* sequence against CacheStorm and Redis (8.10 or later, whose RedisTimeSeries
takes NaN samples, the countnan/countall aggregators and comma-separated
aggregator lists) and stops at the first reply that differs. After every
command each series' samples and rules are compared too.

    CACHESTORM_PORT=6420 REDIS_PORT=6413 python3 scripts/diff-fuzz-ts.py SEED COUNT

FUZZ_TS_FORWARD=1 sends no reverse query, no EMPTY and no twa, whose bucket
iteration RedisTimeSeries 8.10 rewrote (and 8.12 again): CacheStorm
follows 8.12, so use it against Redis 8.2 or 8.10.

Known RedisTimeSeries 8.12 bugs, not copied: a TS.MADD whose compaction
write fails the destination's retention replies an array with one element
more than it announces (the error, then the timestamp), which leaves the
connection out of step; a TS.ADD into a source whose compaction's newest
bucket TS.DEL emptied can reply twice (seed 22); and see
redis_reverse_latest_bug. Redis reads uninitialized memory for the first
timestamp of an uncompressed chunk TS.DEL empties (seed 11).

Aggregations differ from Redis on purpose where its replies depend on the
direction or on the bucket read before (twa and last next to NaN samples,
which FUZZ_TS_NONAN=1 leaves out), and where it leaves the empty buckets out
because ALIGN is past the range's start.

FUZZ_TS_MEM=1 compares TS.INFO's firstTimestamp too, and chunkCount, which
can be lower than Redis' after late samples: a chunk they split takes new
samples until it is full again.

Timestamps stay below 400 and EMPTY queries get numeric bounds: Redis fills
an open-ended EMPTY range bucket by bucket up to the largest timestamp and
runs out of memory. Both servers are flushed first (only database FUZZ_DB
when it is set).
"""
import importlib.util
import os
import random
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

# FUZZ_PREFIX=p names the series p+"t1"... and deletes only them instead of
# flushing, for a Redis shared with other work. (Use database 0: Redis
# recomputes a closed compaction bucket against database 0's keys whatever
# the database, and drops the rule when it does not find the destination.)
KEYS = [os.environ.get("FUZZ_PREFIX", "") + k for k in ["t1", "t2", "t3"]]
POLICIES = ["BLOCK", "FIRST", "LAST", "MIN", "MAX", "SUM"]
AGGS = ["avg", "sum", "min", "max", "range", "count", "first", "last", "std.p", "std.s", "var.p", "var.s", "twa", "countnan", "countall"]
VALUES = ["1", "2", "-3", "0", "1.5", "nan", "NaN", "-nan", "+nan", "10", "100", "0.25", "-0.5", "1e3", "x", "inf"]

# FUZZ_TS82=1 leaves out what Redis 8.2 lacks (NaN samples, countnan and
# countall, aggregator lists), to compare with Redis 8.2.
if os.environ.get("FUZZ_TS82"):
    AGGS = AGGS[:-2]
    VALUES = [v for v in VALUES if "nan" not in v.lower()]

if os.environ.get("FUZZ_TS_NONAN"):
    VALUES = [v for v in VALUES if "nan" not in v.lower()]

clock = [0]


def k():
    return random.choice(KEYS)


def ts():
    r = random.random()
    if r < 0.6:
        clock[0] += random.randint(0, 9)
        return str(min(clock[0], 399))
    return str(random.randint(0, min(clock[0] + 5, 399)))


def val():
    return random.choice(VALUES) if random.random() < 0.8 else str(round(random.uniform(-50, 50), 3))


def aggs():
    if random.random() < 0.7 or os.environ.get("FUZZ_TS82"):
        return random.choice(AGGS)
    return ",".join(random.choice(AGGS) for _ in range(random.randint(1, 4)))


def bucket():
    return random.choice(["1", "5", "10", "25", "50"])


# FUZZ_TS_FORWARD=1 leaves out reverse queries and EMPTY, whose bucket
# iteration RedisTimeSeries 8.10 and 8.12 rewrote (CacheStorm follows 8.12).
FORWARD = bool(os.environ.get("FUZZ_TS_FORWARD"))
MEM = bool(os.environ.get("FUZZ_TS_MEM"))
if FORWARD and not os.environ.get("FUZZ_TS82"):
    # 8.10 also rewrote how twa finds its neighbouring samples.
    AGGS = [a for a in AGGS if a != "twa"]


def range_cmd():
    cmd = [random.choice(["TS.RANGE"] if FORWARD else ["TS.RANGE", "TS.REVRANGE"]), k()]
    empty = False
    tail = []
    if random.random() < 0.7:
        tail += ["AGGREGATION", aggs(), bucket()]
        if random.random() < 0.3:
            tail += ["BUCKETTIMESTAMP", random.choice(["-", "+", "~"])]
        if random.random() < 0.35 and not FORWARD:
            tail.append("EMPTY")
            empty = True
        if random.random() < 0.2:
            tail = ["ALIGN", random.choice(["0", "3", "-", "+"])] + tail
    if random.random() < 0.15:
        tail = ["FILTER_BY_VALUE", random.choice(["-10", "0", "1"]), random.choice(["5", "100"])] + tail
    if random.random() < 0.15:
        tail = ["COUNT", random.choice(["1", "2", "5"])] + tail
    if random.random() < 0.1:
        tail = ["LATEST"] + tail
    lo = random.choice(["-", "0", str(random.randint(0, 200))])
    hi = random.choice(["+", "400", str(random.randint(100, 400))])
    if empty:
        lo = "0" if lo == "-" else lo
        hi = "400" if hi == "+" else hi
    return cmd + [lo, hi] + tail


def nrange_cmd():
    keys = [k() for _ in range(random.randint(1, 3))]
    cmd = [random.choice(["TS.NRANGE"] if FORWARD else ["TS.NRANGE", "TS.NREVRANGE"]), str(len(keys))] + keys
    lo = random.choice(["-", "0", str(random.randint(0, 200))])
    hi = random.choice(["+", "400", str(random.randint(100, 400))])
    tail = []
    if random.random() < 0.6:
        specs = [aggs() for _ in keys] if len(keys) > 1 else [aggs()]
        if random.random() < 0.05:
            specs = specs[:-1]
        tail = ["AGGREGATION"] + specs + [bucket()]
    if random.random() < 0.2:
        tail = ["COUNT", random.choice(["1", "3"])] + tail
    if random.random() < 0.15:
        tail = ["FILTER_BY_VALUE", "-10", "100"] + tail
    return cmd + [lo, hi] + tail


GENS = [
    lambda: ["TS.ADD", k(), ts(), val()] + random.choice([[], [], ["ON_DUPLICATE", random.choice(POLICIES)]]),
    lambda: ["TS.ADD", k(), ts(), val()],
    lambda: ["TS.MADD", k(), ts(), val(), k(), ts(), val()],
    # RETENTION is left out with FUZZ_TS_FORWARD (Redis 8.2 and 8.10
    # runs); small chunks make Redis drop chunks past it.
    lambda: ["TS.CREATE", k()] + random.choice([[], ["DUPLICATE_POLICY", random.choice(POLICIES)], ["IGNORE", "5", "1"]] + ([] if FORWARD else [["RETENTION", "100"]]))
    + random.choice([[], [], ["CHUNK_SIZE", "48"], ["CHUNK_SIZE", "64", "ENCODING", "UNCOMPRESSED"]]) + ["LABELS", "g", random.choice(["a", "b"])],
    # Redis 8.2 creates the series before it reads an invalid increment.
    lambda: [random.choice(["TS.INCRBY", "TS.DECRBY"]), k(), random.choice(["1", "2.5"] if os.environ.get("FUZZ_TS82") else ["1", "2.5", "nan", "x"]), "TIMESTAMP", ts()],
    lambda: ["TS.DEL", k(), str(random.randint(0, 300)), str(random.randint(0, 400))],
    lambda: ["TS.CREATERULE", k(), k(), "AGGREGATION", aggs(), bucket()] + random.choice([[], ["0"], ["3"]]),
    lambda: ["TS.DELETERULE", k(), k()],
    range_cmd, range_cmd, range_cmd,
    *([] if os.environ.get("FUZZ_TS82") else [nrange_cmd, nrange_cmd]),
    lambda: ["TS.GET", k()] + random.choice([[], ["LATEST"]]),
    *([] if os.environ.get("FUZZ_TS82") else [lambda: ["TS.READ", k(), random.choice(["-", "+", "$", ts()])] + random.choice([[], ["MAX_COUNT", random.choice(["1", "3"])]])]),
    lambda: [random.choice(["TS.MRANGE"] if FORWARD else ["TS.MRANGE", "TS.MREVRANGE"]), "0", "400"] + random.choice([[], ["AGGREGATION", aggs(), bucket()]]) + ["FILTER", "g=(a,b)"] + random.choice([[], ["GROUPBY", "g", "REDUCE", random.choice(["sum", "max", "count", "avg"])]]),
    lambda: ["DEL", k()],
]


BLOCK_ERR = "ERR TSDB: Error at upsert, update is not supported when DUPLICATE_POLICY is set to BLOCK mode"


def norm(cmd, r):
    if isinstance(r, tuple) and r[0] == "-":
        # CacheStorm keeps Redis 8.2's text for a BLOCK refusal; 8.10
        # added the NaN case to it.
        return ("-", BLOCK_ERR if r[1].startswith(BLOCK_ERR) else r[1])
    if isinstance(r, list):
        return [norm(cmd, x) for x in r]
    return r


def redis_garbage(r):
    """RedisTimeSeries reads an uninitialized value for LATEST over a
    compaction whose open bucket holds nothing it aggregates (a subnormal
    such as 5.28E-310); such a read is not compared."""
    if isinstance(r, list):
        return any(redis_garbage(x) for x in r)
    if isinstance(r, tuple) and len(r) == 2 and r[0] == "+":
        try:
            f = float(r[1])
        except ValueError:
            return False
        return f != 0 and abs(f) < 1e-300
    return False


class RedisUnsorted(Exception):
    pass


def state(conn):
    out = []
    for key in KEYS:
        if conn.cmd("EXISTS", key) != 1:
            out.append(None)
            continue
        info = conn.cmd("TS.INFO", key)
        if not isinstance(info, list):
            out.append(info)
            continue
        info = dict(zip(info[0::2], info[1::2]))
        # A compaction's destination written out of order keeps its samples
        # unsorted in RedisTimeSeries (a bug CacheStorm does not copy); the
        # seed stops there, as every later read of it differs.
        samples = conn.cmd("TS.RANGE", key, "-", "+")
        if isinstance(samples, list):
            ordered = sorted(samples, key=lambda x: x[0])
            if ordered != samples:
                raise RedisUnsorted(key)
            samples = ordered
        row = (samples, info.get(("+", "totalSamples")), info.get(("+", "rules")), info.get(("+", "sourceKey")))
        if MEM:
            row += tuple(info.get(("+", f)) for f in ("firstTimestamp", "chunkCount"))
        out.append(row)
    return out


def redis_reverse_latest_bug(cmd, reply):
    """RedisTimeSeries 8.12 answers a reverse aggregated query with LATEST
    on a compaction whose open bucket is empty with nothing: the empty
    chunk LATEST makes comes first and ends the aggregation (with EMPTY,
    or forward, it does not). CacheStorm does not copy it."""
    return cmd[0] == "TS.REVRANGE" and "AGGREGATION" in cmd and "EMPTY" not in cmd and reply == []


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6413")))
    # FUZZ_DB=n uses database n and flushes only it, for a Redis shared
    # with other work.
    db = os.environ.get("FUZZ_DB")
    for c in (a, b):
        if os.environ.get("FUZZ_PREFIX"):
            c.cmd("DEL", *KEYS)
        elif db:
            c.cmd("SELECT", db)
            c.cmd("FLUSHDB")
        else:
            c.cmd("FLUSHALL")
    # FUZZ_NOTIFY compares keyspace events too (ts.add, ts.add:dest, ...):
    # each subscriber is drained after each command. Compaction events
    # name rule destinations, so FUZZ_PREFIX runs see them only for keys of
    # this run.
    subs = None
    if os.environ.get("FUZZ_NOTIFY"):
        subs = []
        for c, port in ((a, os.environ.get("CACHESTORM_PORT", "6420")), (b, os.environ.get("REDIS_PORT", "6413"))):
            c.cmd("CONFIG", "SET", "notify-keyspace-events", "KEA")
            sc = df.Conn(int(port))
            sc.cmd("PSUBSCRIBE", "__keyevent@%s__:*" % (db or "0"))
            subs.append(sc)
    history = []
    for i in range(count):
        cmd = random.choice(GENS)()
        ra, rb = a.cmd(*cmd), b.cmd(*cmd)
        history.append(cmd)
        ea, eb = [df.drain(sc) for sc in subs] if subs else ([], [])
        if "LATEST" in cmd and (redis_garbage(rb) or redis_reverse_latest_bug(cmd, rb)):
            continue
        na, nb = norm(cmd, ra), norm(cmd, rb)
        what = "reply"
        if na == nb:
            try:
                na, nb = state(a), state(b)
            except RedisUnsorted as e:
                print("seed", seed, "step", i, "stopped: Redis left %s unsorted after" % e, " ".join(cmd))
                return 0
            what = "state"
        if na == nb and ea != eb:
            na, nb, what = ea, eb, "events"
        if na != nb:
            print("seed", seed, "step", i, "DIVERGE (%s):" % what, " ".join(cmd))
            print("  cachestorm:", ra if what == "reply" else na)
            print("  redis     :", rb if what == "reply" else nb)
            for h in history[-int(os.environ.get("FUZZ_HISTORY", "12")):-1]:
                print("    prev:", " ".join(h))
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
