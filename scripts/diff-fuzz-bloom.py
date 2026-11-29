#!/usr/bin/env python3
"""Differential fuzzer for the RedisBloom commands: Bloom and cuckoo filters,
count-min sketches, top-k and t-digests, against a Redis 8 server.

    CACHESTORM_PORT=6420 REDIS_PORT=6416 FUZZ_DB=5 python3 scripts/diff-fuzz-bloom.py SEED COUNT

Each step runs one random command on both servers and compares the replies;
every 20 steps the structures' INFO replies are compared too. Top-k uses a
decay of 1, as a lower decay draws random numbers. FUZZ_DB=n uses database n
and flushes only it.
"""
import importlib.util
import os
import random
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

KEYS = {"bf": ["b1", "b2"], "cf": ["c1", "c2"], "cms": ["m1", "m2", "m3"], "topk": ["k1", "k2"], "td": ["t1", "t2"]}
ITEMS = ["a", "b", "c", "d", "e", "f", "g", "x1", "x2", "", "42", "-1"]


def item():
    if random.random() < 0.1:
        return "".join(random.choice("abcxyz012") for _ in range(random.randint(1, 6)))
    return random.choice(ITEMS)


def num():
    return random.choice(["0", "1", "2", "5", "-1", "-3", "100", "1000", "x", "1.5", "9223372036854775807", "-0", "+1", "4294967295"])


def fnum():
    return random.choice(["0", "1", "2.5", "-3", "100", "1e3", "-1e-3", "nan", "inf", "x", "0.5", "7"])


def g_bf():
    k = random.choice(KEYS["bf"])
    c = random.randint(0, 9)
    if c == 0:
        args = ["BF.RESERVE", k, random.choice(["0.01", "0.1", "0.5", "0", "1", "x"]), random.choice(["10", "100", "0", "x", "1000"])]
        if random.random() < 0.4:
            args += random.choice([["EXPANSION", random.choice(["1", "2", "4", "0", "x"])], ["NONSCALING"]])
        return args
    if c in (1, 2):
        return ["BF.ADD", k, item()]
    if c == 3:
        return ["BF.MADD", k] + [item() for _ in range(random.randint(1, 5))]
    if c == 4:
        return ["BF.EXISTS", k, item()]
    if c == 5:
        return ["BF.MEXISTS", k] + [item() for _ in range(random.randint(1, 4))]
    if c == 6:
        args = ["BF.INSERT", k]
        if random.random() < 0.5:
            args += ["CAPACITY", random.choice(["5", "50", "0", "x"])]
        if random.random() < 0.3:
            args += ["ERROR", random.choice(["0.01", "0.2", "2"])]
        if random.random() < 0.2:
            args += ["NOCREATE"]
        return args + ["ITEMS"] + [item() for _ in range(random.randint(1, 4))]
    if c == 7:
        return ["BF.CARD", k]
    if c == 8:
        return ["BF.INFO", k] + random.choice([[], ["CAPACITY"], ["SIZE"], ["FILTERS"], ["ITEMS"], ["EXPANSION"], ["BAD"]])
    return ["DEL", k]


def g_cf():
    k = random.choice(KEYS["cf"])
    c = random.randint(0, 10)
    if c == 0:
        args = ["CF.RESERVE", k, random.choice(["4", "8", "64", "0", "x", "1000"])]
        for opt, vals in (("BUCKETSIZE", ["1", "2", "4", "0"]), ("MAXITERATIONS", ["1", "20", "0"]), ("EXPANSION", ["0", "1", "2"])):
            if random.random() < 0.3:
                args += [opt, random.choice(vals)]
        return args
    if c in (1, 2):
        return [random.choice(["CF.ADD", "CF.ADDNX"]), k, item()]
    if c == 3:
        return [random.choice(["CF.INSERT", "CF.INSERTNX"]), k] + (["CAPACITY", random.choice(["4", "16"])] if random.random() < 0.4 else []) + (["NOCREATE"] if random.random() < 0.2 else []) + ["ITEMS"] + [item() for _ in range(random.randint(1, 4))]
    if c == 4:
        return ["CF.EXISTS", k, item()]
    if c == 5:
        return ["CF.MEXISTS", k] + [item() for _ in range(random.randint(1, 4))]
    if c == 6:
        return ["CF.COUNT", k, item()]
    if c == 7:
        return ["CF.DEL", k, item()]
    if c == 8:
        return ["CF.INFO", k]
    if c == 9:
        return ["CF.COMPACT", k]
    return ["DEL", k]


def g_cms():
    k = random.choice(KEYS["cms"])
    c = random.randint(0, 8)
    if c == 0:
        args = ["CMS.INITBYDIM", k, random.choice(["5", "10", "50", "0", "x"]), random.choice(["2", "3", "5", "0"])]
        if random.random() < 0.5:
            args += ["CELL_SIZE", random.choice(["1", "2", "4", "8", "3"])]
        return args
    if c == 1:
        args = ["CMS.INITBYPROB", k, random.choice(["0.1", "0.01", "0", "1"]), random.choice(["0.1", "0.01", "0.5"])]
        if random.random() < 0.5:
            args += ["CELL_SIZE", random.choice(["1", "2", "4", "8"])]
        return args
    if c in (2, 3):
        args = ["CMS.INCRBY", k]
        for _ in range(random.randint(1, 4)):
            args += [item(), num()]
        return args
    if c == 4:
        return ["CMS.QUERY", k] + [item() for _ in range(random.randint(1, 4))]
    if c == 5:
        n = random.randint(1, 3)
        srcs = [random.choice(KEYS["cms"]) for _ in range(n)]
        args = ["CMS.MERGE", k, str(n)] + srcs
        if random.random() < 0.5:
            args += ["WEIGHTS"] + [random.choice(["1", "2", "-1", "0", "3"]) for _ in range(n)]
        return args
    if c == 6:
        return ["CMS.INFO", k]
    return ["DEL", k]


def g_topk():
    k = random.choice(KEYS["topk"])
    c = random.randint(0, 8)
    if c == 0:
        return ["TOPK.RESERVE", k, random.choice(["2", "3", "5", "0"]), random.choice(["4", "8"]), random.choice(["3", "5"]), "1"]
    if c in (1, 2):
        return ["TOPK.ADD", k] + [item() for _ in range(random.randint(1, 5))]
    if c == 3:
        args = ["TOPK.INCRBY", k]
        for _ in range(random.randint(1, 3)):
            args += [item(), random.choice(["1", "3", "10", "0", "-1", "x"])]
        return args
    if c == 4:
        return ["TOPK.QUERY", k] + [item() for _ in range(random.randint(1, 4))]
    if c == 5:
        return ["TOPK.COUNT", k] + [item() for _ in range(random.randint(1, 4))]
    if c == 6:
        return ["TOPK.LIST", k] + (["WITHCOUNT"] if random.random() < 0.6 else [])
    if c == 7:
        return ["TOPK.INFO", k]
    return ["DEL", k]


def g_td():
    k = random.choice(KEYS["td"])
    c = random.randint(0, 12)
    if c == 0:
        return ["TDIGEST.CREATE", k] + (["COMPRESSION", random.choice(["10", "100", "0", "x"])] if random.random() < 0.5 else [])
    if c in (1, 2, 3):
        return ["TDIGEST.ADD", k] + [fnum() for _ in range(random.randint(1, 6))]
    if c == 4:
        return ["TDIGEST.QUANTILE", k] + [random.choice(["0", "0.1", "0.5", "0.99", "1", "2", "x"]) for _ in range(random.randint(1, 3))]
    if c == 5:
        return ["TDIGEST.CDF", k] + [fnum() for _ in range(random.randint(1, 3))]
    if c == 6:
        return [random.choice(["TDIGEST.MIN", "TDIGEST.MAX", "TDIGEST.INFO", "TDIGEST.RESET"]), k]
    if c == 7:
        return [random.choice(["TDIGEST.RANK", "TDIGEST.REVRANK"]), k] + [fnum() for _ in range(random.randint(1, 3))]
    if c == 8:
        return [random.choice(["TDIGEST.BYRANK", "TDIGEST.BYREVRANK"]), k] + [random.choice(["0", "1", "3", "10", "-1"]) for _ in range(random.randint(1, 3))]
    if c == 9:
        return ["TDIGEST.TRIMMED_MEAN", k, random.choice(["0", "0.1", "0.5"]), random.choice(["0.9", "1", "0.4"])]
    if c == 10:
        n = random.randint(1, 2)
        args = ["TDIGEST.MERGE", k, str(n)] + [random.choice(KEYS["td"]) for _ in range(n)]
        if random.random() < 0.4:
            args += ["COMPRESSION", random.choice(["20", "100"])]
        if random.random() < 0.3:
            args += ["OVERRIDE"]
        return args
    return ["DEL", k]


GENS = [g_bf, g_cf, g_cms, g_topk, g_td]
INFOS = [("BF.INFO", KEYS["bf"]), ("CF.INFO", KEYS["cf"]), ("CMS.INFO", KEYS["cms"]), ("TOPK.INFO", KEYS["topk"]), ("TDIGEST.INFO", KEYS["td"])]


def norm(v):
    """CMS.INFO's cell_size is left out for the default size by CacheStorm
    (clients before Redis 8.12 fail on the key); drop it there."""
    if isinstance(v, list):
        if len(v) == 8 and v[6] == ("+", "cell_size") and v[7] == 4:
            return [norm(x) for x in v[:6]]
        return [norm(x) for x in v]
    return v


def state(conn):
    out = []
    for cmd, keys in INFOS:
        for k in keys:
            out.append(conn.cmd(cmd, k))
    for k in KEYS["topk"]:
        out.append(conn.cmd("TOPK.LIST", k, "WITHCOUNT"))
    return out


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6416")))
    db = os.environ.get("FUZZ_DB")
    for c in (a, b):
        if db:
            c.cmd("SELECT", db)
            c.cmd("FLUSHDB")
        else:
            c.cmd("FLUSHALL")
    history = []
    for i in range(count):
        cmd = random.choice(GENS)()
        ra, rb = a.cmd(*cmd), b.cmd(*cmd)
        history.append(cmd)
        what = "reply"
        na, nb = norm(ra), norm(rb)
        if na == nb and i % 20 == 19:
            na, nb, what = norm(state(a)), norm(state(b)), "state"
        if na != nb:
            print("seed", seed, "step", i, "DIVERGE (%s):" % what, " ".join(cmd))
            if what == "state":
                na, nb = [x for x, y in zip(na, nb) if x != y], [y for x, y in zip(na, nb) if x != y]
            print("  cachestorm:", na)
            print("  redis     :", nb)
            for h in history[-int(os.environ.get("FUZZ_HISTORY", "10")):-1]:
                print("    prev:", " ".join(h))
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
