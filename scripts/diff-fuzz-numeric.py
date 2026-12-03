#!/usr/bin/env python3
"""Differential fuzzer for NUMERIC (and GEO) fields' range trees: random values written
to and deleted from a hash index, then FT.PROFILE of random numeric ranges,
against Redis 8.12 (RediSearch 8.12.1).

    CACHESTORM_PORT=6420 REDIS_PORT=6417 python3 scripts/diff-fuzz-numeric.py SEED COUNT

RediSearch splits a NUMERIC field's values into a tree of ranges as they
gain distinct values, and a query reads one iterator per range it reaches,
so the profile's iterators (their ranges, reads and estimates) and
FT.INFO's records and blocks (of a second index holding the NUMERIC field
alone) show the tree; a third index holds a TEXT and a TAG field, whose
terms' and values' blocks FT.INFO counts too. Redis keeps a deleted
document's values until its garbage collector runs, which the fuzzer runs
after each write (_FT.DEBUG GC_FORCEINVOKE); CacheStorm collects at once.
Each write is followed by a query on both servers, as CacheStorm indexes
the writes when it next queries. Times are left out of the comparison.

FUZZ_DUMP=file writes the commands run, up to the one that diverged, as
JSON. FUZZ_KEYS=n writes n keys (120). FUZZ_PARENTS=n keeps ranges on
internal nodes up to n levels (_NUMERIC_RANGES_PARENTS, 0 to 2; the
fuzzer sets it on both servers). Both servers are flushed first.
"""
import importlib.util
import json
import os
import random
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

KEYS = int(os.environ.get("FUZZ_KEYS", "120"))
# FUZZ_GEO=1 writes and queries a GEO field instead, whose points the tree
# holds as geohashes.
GEO = bool(os.environ.get("FUZZ_GEO"))


def value(mode):
    r = random.random()
    if mode == "seq":
        value.counter += random.choice([1, 1, 1, 2, 0])
        return str(value.counter)
    if mode == "few":
        return str(random.randint(0, 6))
    if mode == "float":
        return repr(round(random.uniform(-50, 50), random.choice([0, 1, 3])))
    if r < 0.05:
        return random.choice(["inf", "-inf", "0", "-0", "1e300"])
    return str(random.randint(-200, 200))


value.counter = 0


def point():
    # Points around a few centers, some at the edges of the WGS84 box.
    if random.random() < 0.03:
        return "%s,%s" % (random.choice(["180", "-180", "0"]), random.choice(["85.05", "-85.05", "0"]))
    lon, lat = random.choice([(2.35, 48.85), (-74.0, 40.7), (139.7, 35.7), (179.9, 0.1)])
    spread = random.choice([0.01, 0.5, 5])
    return "%.6f,%.6f" % (max(-180, min(180, lon + random.uniform(-spread, spread))), max(-85, min(85, lat + random.uniform(-spread, spread))))


def geo_query():
    lon, lat = point().split(",")
    unit = random.choice(["m", "km", "mi", "ft"])
    radius = {"m": random.randint(1, 50000), "km": random.randint(1, 800), "mi": random.randint(1, 400), "ft": random.randint(10, 100000)}[unit]
    q = "@g:[%s %s %d %s]" % (lon, lat, radius, unit)
    if random.random() < 0.2:
        q += " " + random.choice(["hello", "world", "-hello"])
    return ["FT.PROFILE", "fz", "SEARCH", "QUERY", q, "LIMIT", "0", random.choice(["0", "3"]), "NOCONTENT"]


WORDS = ["hello", "world", "storm", "cache", "running", "jumps"]


def words():
    return " ".join(random.sample(WORDS, random.randint(1, 3)))


def tags():
    return ",".join(random.sample(["a", "b", "c", "d"], random.randint(1, 2)))


def bound(incl=True):
    r = random.random()
    if r < 0.1:
        return random.choice(["-inf", "+inf"])
    b = str(random.randint(-220, 220))
    return ("(" + b) if not incl or random.random() < 0.2 else b


def query():
    lo, hi = bound(), bound()
    q = "@n:[%s %s]" % (lo, hi)
    if random.random() < 0.2:
        q += " " + random.choice(["hello", "world", "-hello"])
    return ["FT.PROFILE", "fz", "SEARCH", "QUERY", q, "LIMIT", "0", random.choice(["0", "3"]), "NOCONTENT"]


def strip(v):
    """The iterators' profile without times."""
    if isinstance(v, list):
        out, i = [], 0
        while i < len(v):
            if v[i] in ("Time", (b"Time"), ("+", "Time")) and i + 1 < len(v):
                i += 2
                continue
            out.append(strip(v[i]))
            i += 1
        return out
    return v


def profile(reply):
    if not isinstance(reply, list) or len(reply) < 2:
        return reply
    flat = json.dumps(reply, default=repr)
    try:
        shard = reply[1][1][0]
        it = shard[shard.index(next(x for x in shard if "Iterators profile" in repr(x))) + 1]
    except (IndexError, TypeError, ValueError, StopIteration):
        return flat
    return [reply[0], strip(it)]


def info(conn):
    out = []
    for index in ("fzn", "fzt"):
        r = conn.cmd("FT.INFO", index)
        if not isinstance(r, list):
            return r
        d = dict(zip([repr(x) for x in r[0::2]], r[1::2]))
        pick = [k for k in d if any(f in k for f in ("num_records", "total_inverted_index_blocks", "num_docs", "num_terms"))]
        out.append(sorted((k, d[k]) for k in pick))
    return out


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6417")))
    parents = os.environ.get("FUZZ_PARENTS", "0")
    for c in (a, b):
        c.cmd("FLUSHALL")
        c.cmd("FT.CONFIG", "SET", "_NUMERIC_RANGES_PARENTS", parents)
        c.cmd("FT.CREATE", "fz", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "n", "NUMERIC", "g", "GEO", "t", "TEXT")
        c.cmd("FT.CREATE", "fzn", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "n", "NUMERIC", "g", "GEO")
        c.cmd("FT.CREATE", "fzt", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "w", "TEXT", "tg", "TAG")
    mode = random.choice(["seq", "few", "float", "any"])
    history = [["#mode", mode]]
    dump = os.environ.get("FUZZ_DUMP")
    for i in range(count):
        r = random.random()
        if r < 0.55:
            field = ["g", point()] if GEO else ["n", value(mode)]
            cmd = ["HSET", "d:%d" % random.randrange(KEYS)] + field + ["t", random.choice(["hello", "world"])]
            if random.random() < 0.7:
                cmd += ["w", words()]
            if random.random() < 0.7:
                cmd += ["tg", tags()]
            if random.random() < 0.03:
                mode = random.choice(["seq", "few", "float", "any"])
        elif r < 0.6:
            cmd = ["DEL", "d:%d" % random.randrange(KEYS)]
        elif r < 0.65:
            # Writes some of the indexes read nothing of, which RediSearch
            # reindexes a document for only in the indexes that read them.
            key = "d:%d" % random.randrange(KEYS)
            cmd = random.choice([["HINCRBY", key, "cnt", "1"], ["HDEL", key, "t"], ["HDEL", key, "w"], ["HSET", key, "t", "hello"]])
        elif r < 0.7:
            cmd = ["FT.INFO", "fz"]
        else:
            cmd = geo_query() if GEO else query()
        history.append(cmd)
        if cmd[0] == "FT.INFO":
            ra, rb = info(a), info(b)
        else:
            ra, rb = a.cmd(*cmd), b.cmd(*cmd)
        if cmd[0] in ("HSET", "DEL", "HDEL", "HINCRBY"):
            for c in (a, b):
                for index in ("fz", "fzn", "fzt"):
                    if c is b:
                        c.cmd("_FT.DEBUG", "GC_FORCEINVOKE", index)
                    c.cmd("FT.SEARCH", index, "*", "LIMIT", "0", "0")
        elif cmd[0] == "FT.PROFILE":
            ra, rb = profile(ra), profile(rb)
        if ra != rb:
            print("seed", seed, "step", i, "DIVERGE:", " ".join(cmd))
            print("  cachestorm:", ra)
            print("  redis     :", rb)
            if dump:
                with open(dump, "w") as f:
                    json.dump(history, f)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
