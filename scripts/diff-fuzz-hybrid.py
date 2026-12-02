"""Differential fuzzer for FT.HYBRID: builds a small random index (texts,
a number, a tag and 2-dimensional vectors) on CacheStorm and on Redis
8.10 or later (RediSearch 8.10; CacheStorm follows 8.12), runs random
FT.HYBRID commands, valid and not, and stops at the first reply that
differs.

    CACHESTORM_PORT=6422 REDIS_PORT=6413 python3 scripts/diff-fuzz-hybrid.py SEED COUNT

COUNT is the number of corpora; each gets FUZZ_QUERIES (40) queries.
FUZZ_RESP3=1 speaks RESP3. FUZZ_PROFILE=1 sends each query as
FT.PROFILE index HYBRID QUERY ... and compares the profiles too, their
times masked (checked against Redis 8.12, whose FT.PROFILE takes HYBRID). Nothing is flushed: every index and key is
named hyb_f<seed>_<n> and deleted afterwards, so a shared Redis is safe.

execution_time is wall time and is masked. Some orders are not
reproducible and are compared as sets: RediSearch 8.10 hashes GROUPBY
values with a seed drawn at startup (so groups, and TOLIST and
COUNT_DISTINCT orders, change from run to run), and with worker threads
its two subqueries finish in either order, which decides the field order
of LOAD * and, within a hash bucket, the order of NOSORT.

Not generated, as they crash Redis 8.10.3 (SIGSEGV): QUANTILE with one
argument and other reducer argument errors; and huge WINDOWs, whose
merger table Redis allocates up front.
"""
import importlib.util
import os
import random
import struct
import sys
import time

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

RESP3 = bool(os.environ.get("FUZZ_RESP3"))
PROFILE = bool(os.environ.get("FUZZ_PROFILE"))
QUERIES = int(os.environ.get("FUZZ_QUERIES", "40"))
WORDS = ["red", "green", "blue", "apple", "apples", "car", "sky", "pie", "fast", "the", "running", "runs"]
TAGS = ["a", "b", "c", "A b"]
COMPONENTS = [0, 0, 1, 1, -1, 0.5, 2, 3]


# COSINE distances of a zero vector are NaN, which an HNSW graph orders
# arbitrarily: with COSINE the fuzzer draws no zero vectors.
NONZERO = False


def vec(xs):
    return struct.pack("<%df" % len(xs), *xs)


def rvec():
    while True:
        xs = [random.choice(COMPONENTS), random.choice(COMPONENTS)]
        if not NONZERO or any(xs):
            return vec(xs)


def text():
    return " ".join(random.choice(WORDS) for _ in range(random.randint(1, 4)))


def corpus():
    docs = []
    for i in range(random.randint(0, 12)):
        fields = []
        if random.random() < 0.9:
            fields += ["t", text()]
        if random.random() < 0.4:
            fields += ["u", text()]
        if random.random() < 0.85:
            fields += ["n", random.choice(["1", "2", "3", "-1", "2.5", "10", "0"])]
        if random.random() < 0.8:
            fields += ["g", random.choice(TAGS)]
        if random.random() < 0.85:
            fields += ["v", rvec()]
        elif random.random() < 0.3:
            fields += ["v", b"bad"]
        if not fields:
            fields = ["t", "red"]
        docs.append(fields)
    return docs


def query_text():
    return random.choice([
        "apple", "red", "*", "red|blue", "apple car", "-red", "@t:apple", "@u:red", "nosuchword",
        "@n:[1 3]", "@g:{a}", "@g:{b|c}", "run*", "%aple%", "(red|green) apple", "@t:$w", "@n:[$lo +inf]",
        "@t:(", "app*", "the", "@zz:x", "*=>[KNN 2 @v $q]", "apple=>{$weight:2}", '"red apple"',
    ])


def filter_text():
    return random.choice(["*", "@n:[1 3]", "@g:{a}", "@t:red", "-@t:red", "@n>=2", "@n:[$lo +inf]",
                          "@t:(", "@t:red=>{$weight:2}", "@g:{b|c} @n:[0 5]", "blue|sky", "nosuch"])


def prop():
    return random.choice(["@n", "@t", "@g", "@__key", "@__score", "@u", "@x", "@s", "@d", "@zz", "@v"])


def expr():
    return random.choice([
        "@n*2", "@__score*100", "upper(@__key)", "@n>1", "@__score>0.02", "@t", "lower(@g)", "exists(@n)",
        "@x+1", "@__key+1", "1+", "strlen(@__key)", "@s", "@d*2", "@zz", "nosuchfn(1)", "@n-1", "'a'",
        "floor(@__score*1000)", "@g=='a'", "case(exists(@t),1,0)",
    ])


def options():
    out = []
    pool = ["LOAD", "LOAD", "APPLY", "APPLY", "FILTER", "SORTBY", "LIMIT", "NOSORT", "GROUPBY", "COMBINE",
            "TIMEOUT", "FORMAT", "DIALECT", "PARAMSX", "BAD"]
    for _ in range(random.choice([0, 1, 1, 2, 2, 3, 4])):
        o = random.choice(pool)
        if o == "LOAD":
            if random.random() < 0.15:
                out += ["LOAD", "*"]
            else:
                fs = random.sample(["@t", "@n", "@g", "@__key", "@__score", "@u", "@v", "@zz", "@__v_score", "t"], random.randint(1, 3))
                if random.random() < 0.2:
                    fs += ["AS", random.choice(["x", "n", "AS", "__key"])]
                out += ["LOAD", str(len(fs) + random.choice([0, 0, 0, 0, 1, -1]))] + fs
        elif o == "APPLY":
            out += ["APPLY", expr()] + random.choice([["AS", random.choice(["x", "y", "n", "__score", "__key", "t"])], ["AS", "x"], []])
        elif o == "FILTER":
            out += ["FILTER", expr()]
        elif o == "SORTBY":
            ks = []
            for _ in range(random.randint(1, 2)):
                ks.append(prop())
                if random.random() < 0.5:
                    ks.append(random.choice(["ASC", "DESC"]))
            out += ["SORTBY", str(len(ks) + random.choice([0, 0, 0, 1]))] + ks
        elif o == "LIMIT":
            out += ["LIMIT", random.choice(["0", "1", "2", "-1", "x"]), random.choice(["1", "2", "3", "10", "0", "x"])]
        elif o == "NOSORT":
            out += ["NOSORT"]
        elif o == "GROUPBY":
            ps = random.sample(["@g", "@n", "@__key", "@t", "@x", "@zz"], random.randint(1, 2))
            out += ["GROUPBY", str(len(ps))] + ps
            for _ in range(random.randint(0, 2)):
                red = random.choice([["COUNT", "0"], ["SUM", "1", prop()], ["MAX", "1", "@__score"], ["MIN", "1", prop()],
                                     ["AVG", "1", "@n"], ["COUNT_DISTINCT", "1", "@__key"], ["TOLIST", "1", "@g"],
                                     ["FIRST_VALUE", "3", "@__key", "BY", "@n"], ["NOPE", "0"], ["STDDEV", "1", "@n"]])
                out += ["REDUCE"] + red + random.choice([[], ["AS", random.choice(["c", "s", "g"])]])
        elif o == "COMBINE":
            if random.random() < 0.5:
                args = []
                if random.random() < 0.5:
                    args += ["CONSTANT", random.choice(["60", "1", "0", "2.5", "-1", "x"])]
                if random.random() < 0.5:
                    args += ["WINDOW", random.choice(["1", "2", "3", "20", "0", "x", "50"])]
                if random.random() < 0.2:
                    args += ["YIELD_SCORE_AS", random.choice(["cs", "__key", "t"])]
                out += ["COMBINE", "RRF", str(len(args) + random.choice([0, 0, 0, 0, 1]))] + args
            else:
                args = []
                r = random.random()
                if r < 0.6:
                    args += ["ALPHA", random.choice(["0.5", "1", "0", "-1", "x"]), "BETA", random.choice(["0.5", "1", "0", "2"])]
                elif r < 0.7:
                    args += ["ALPHA", "1"]
                if random.random() < 0.4:
                    args += ["WINDOW", random.choice(["1", "2", "5", "20"])]
                out += ["COMBINE", "LINEAR", str(len(args))] + args
            if random.random() < 0.2:
                out += ["YIELD_SCORE_AS", random.choice(["cs", "__score", "n"])]
        elif o == "TIMEOUT":
            out += ["TIMEOUT", random.choice(["0", "100", "x", "-1"])]
        elif o == "FORMAT":
            out += ["FORMAT", random.choice(["STRING", "EXPAND", "x"])]
        elif o == "DIALECT":
            out += ["DIALECT", random.choice(["2", "5", "x"])]
        elif o == "PARAMSX":
            out += ["PARAMS", "2", "q", rvec()]
        else:
            out += [random.choice(["WITHSCORES", "FOO", "KNN", "YIELD_SCORE_AS"])]
    return out


def hybrid(idx):
    cmd = ["FT.HYBRID", idx]
    if random.random() < 0.3:
        cmd.append(random.choice(["2", "2", "1", "x", "2.0"]))
    cmd += ["SEARCH", query_text()]
    if random.random() < 0.3:
        cmd += ["SCORER", random.choice(["BM25STD", "TFIDF", "BM25", "DISMAX", "BM25STD.NORM", "NOPE", "DOCSCORE"])]
    if random.random() < 0.3:
        cmd += ["YIELD_SCORE_AS", random.choice(["s", "ts", "__key", "t"])]
    cmd += ["VSIM", random.choice(["@v", "@v", "@v", "@t", "@nosuch", "v"]), random.choice(["$q", "$q", "$q", "$r", "q"])]
    r = random.random()
    if r < 0.4:
        args = []
        if random.random() < 0.9:
            args += ["K", random.choice(["1", "2", "3", "5", "10", "0", "x"])]
        if random.random() < 0.1:
            args += ["EF_RUNTIME", "5"]
        if random.random() < 0.1:
            args += ["SHARD_K_RATIO", random.choice(["0.5", "2"])]
        cmd += ["KNN", str(len(args) + random.choice([0, 0, 0, 0, 2]))] + args
    elif r < 0.65:
        args = ["RADIUS", random.choice(["0", "1", "2", "5", "100", "-1"])]
        if random.random() < 0.1:
            args += ["EPSILON", "0.1"]
        cmd += ["RANGE", str(len(args))] + args
    if random.random() < 0.4:
        f = filter_text()
        x = random.random()
        if x < 0.3:
            cmd += ["FILTER", f]
        else:
            extra = []
            if random.random() < 0.3:
                extra += ["POLICY", random.choice(["ADHOC", "BATCHES", "NOPE"])]
            if random.random() < 0.15:
                extra += ["BATCH_SIZE", random.choice(["1", "2", "0"])]
            cmd += ["FILTER", str(1 + len(extra))] + [f] + extra
    if random.random() < 0.3:
        cmd += ["YIELD_SCORE_AS", random.choice(["d", "x", "__v_score", "n", "s"])]
    cmd += options()
    if random.random() < 0.9:
        params = ["q", rvec()]
        if random.random() < 0.2:
            params += ["w", random.choice(["apple", "red"])]
        if random.random() < 0.2:
            params += ["lo", random.choice(["1", "2"])]
        if random.random() < 0.05:
            params[1] = b"abc"
        cmd += ["PARAMS", str(len(params))] + params
    return cmd


def wait_indexed(c, idx):
    for _ in range(200):
        info = c.cmd("FT.INFO", idx)
        if isinstance(info, tuple) and info[0] == "map":
            info = [x for kv in info[1] for x in kv]
        if not isinstance(info, list):
            return
        keys = [x[1] if isinstance(x, tuple) else (x.decode() if isinstance(x, bytes) else x) for x in info]
        if "indexing" in keys and int(info[keys.index("indexing") + 1]) == 0:
            return
        time.sleep(0.01)


def unordered(cmd):
    up = [a.upper() if isinstance(a, str) else "" for a in cmd]
    return "GROUPBY" in up or "NOSORT" in up or "LOAD" in up and "*" in cmd


def counted(cmd):
    """A GROUPBY's groups come in a random order (see above), so a LIMIT
    after it picks random ones; and the vector library's batches break
    distance ties in an order of their own (POLICY BATCHES, BATCH_SIZE).
    Then only the number of rows is compared."""
    up = [a.upper() if isinstance(a, str) else "" for a in cmd]
    batches = ("BATCHES" in up or "BATCH_SIZE" in up) and "RANGE" not in up
    return ("GROUPBY" in up and "LIMIT" in up) or batches


def split_profile(r):
    """An FT.PROFILE's reply as the FT.HYBRID one and its profile, whose
    times are masked: the profile follows the fields in RESP2 and is the
    "Profile" field in RESP3."""
    def timekey(k):
        return isinstance(k, tuple) and k[0] == "+" and "time" in k[1].lower()

    def mask(x):
        if isinstance(x, tuple) and x and x[0] == "map":
            return ("map", [(k, "<t>" if timekey(k) else mask(v)) for k, v in x[1]])
        if isinstance(x, list):
            return ["<t>" if i > 0 and timekey(x[i - 1]) else mask(y) for i, y in enumerate(x)]
        return x
    if isinstance(r, list) and len(r) == 9 and r[0] == ("+", "total_results"):
        return r[:8], mask(r[8])
    if isinstance(r, tuple) and r and r[0] == "map" and r[1] and r[1][-1][0] == ("+", "Profile"):
        return ("map", r[1][:-1]), mask(r[1][-1][1])
    return r, None


def first_diff(a, b, path=()):
    """Where two replies first differ, and their values there."""
    if type(a) is not type(b) or not isinstance(a, (list, tuple)) or len(a) != len(b):
        if isinstance(a, (list, tuple)) and isinstance(b, (list, tuple)) and type(a) is type(b):
            for i, (x, y) in enumerate(zip(a, b)):
                if x != y:
                    return first_diff(x, y, path + (i,))
        return path, a, b
    for i, (x, y) in enumerate(zip(a, b)):
        if x != y:
            return first_diff(x, y, path + (i,))
    return path, a, b


def nrows(r):
    if isinstance(r, list) and len(r) == 8:
        return len(r[3])
    if isinstance(r, tuple) and r and r[0] == "map":
        for k, v in r[1]:
            if k == ("+", "results"):
                return len(v)
    return -1


def canon(r, loose, count=False):
    """Masks execution_time; with loose, compares rows (and lists in them)
    as sets and each row's fields as a set."""
    def row(x):
        if isinstance(x, tuple) and x and x[0] == "map":
            return ("map", sorted(repr((k, row(v))) for k, v in x[1]))
        if isinstance(x, list):
            items = [row(y) for y in x]
            return sorted(repr(y) for y in items) if loose else items
        return x
    if isinstance(r, list) and len(r) == 8 and r[0] == ("+", "total_results"):
        r = list(r)
        r[7] = "<t>"
        if count:
            r[3] = len(r[3])
        elif loose:
            r[3] = sorted(repr(row(x)) for x in r[3])
        return r
    if isinstance(r, tuple) and r and r[0] == "map" and r[1] and r[1][0][0] == ("+", "total_results"):
        kv = []
        for k, v in r[1]:
            if k == ("+", "execution_time"):
                v = "<t>"
            elif k == ("+", "results") and count:
                v = len(v)
            elif k == ("+", "results") and loose:
                v = sorted(repr(row(x)) for x in v)
            kv.append((k, v))
        return ("map", kv)
    return r


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    cs = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6422")))
    rd = df.Conn(int(os.environ.get("REDIS_PORT", "6413")))
    if RESP3:
        for c in (cs, rd):
            c.cmd("HELLO", "3")
    queries = 0
    for n in range(count):
        idx = "hyb_f%d_%d" % (seed, n)
        prefix = idx + ":"
        global NONZERO
        metric = random.choice(["L2", "L2", "IP", "COSINE"])
        NONZERO = metric == "COSINE"
        # FLAT only: an HNSW graph is searched approximately by Redis
        # (CacheStorm searches it exactly), so its nearest and ties differ.
        algo = "FLAT"
        # SKIPINITIALSCAN: RediSearch indexes a key written while its
        # initial scan runs twice, which skews its statistics.
        schema = ["FT.CREATE", idx, "PREFIX", "1", prefix, "SKIPINITIALSCAN", "SCHEMA", "t", "TEXT", "u", "TEXT",
                  "n", "NUMERIC"] + random.choice([["SORTABLE"], []]) + ["g", "TAG"] + random.choice([["SORTABLE"], []]) + \
                 ["v", "VECTOR", algo, "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", metric]
        docs = corpus()
        for c in (cs, rd):
            c.cmd("FT.DROPINDEX", idx)
            c.cmd(*schema)
            wait_indexed(c, idx)
            for i, fields in enumerate(docs):
                c.cmd("HSET", "%s%d" % (prefix, i), *fields)
        try:
            for _ in range(QUERIES):
                cmd = hybrid(idx)
                if PROFILE:
                    cmd = ["FT.PROFILE", idx, "HYBRID", "QUERY"] + cmd[2:]
                ra = cs.cmd(*cmd)
                try:
                    rb = rd.cmd(*cmd)
                except (RuntimeError, OSError):
                    print("seed", seed, "REDIS DIED:", cmd)
                    return 2
                (ra, pa), (rb, pb) = split_profile(ra), split_profile(rb)
                queries += 1
                loose = unordered(cmd)
                # The implicit sort after a GROUPBY keeps 10 of its randomly
                # ordered groups: which 10 is random too.
                count = counted(cmd) or ("GROUPBY" in cmd and nrows(ra) == nrows(rb) == 10)
                if canon(ra, loose, count) != canon(rb, loose, count) or pa != pb:
                    print("seed", seed, "corpus", n, "DIVERGE:", cmd)
                    print("  schema:", schema)
                    for i, fields in enumerate(docs):
                        print("  doc %d:" % i, fields)
                    print("  cachestorm:", ra)
                    print("  redis     :", rb)
                    if pa != pb:
                        print("  cachestorm profile:", pa)
                        print("  redis profile     :", pb)
                        print("  first difference  :", first_diff(pa, pb))
                    return 1
        finally:
            for c in (cs, rd):
                for i in range(len(docs)):
                    c.cmd("DEL", "%s%d" % (prefix, i))
                c.cmd("FT.DROPINDEX", idx)
    print("seed", seed, "ok,", queries, "queries")
    return 0


if __name__ == "__main__":
    sys.exit(main())
