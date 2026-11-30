#!/usr/bin/env python3
"""Differential fuzzer for FT.AGGREGATE pipelines: random documents in a
fixed schema, then random LOAD / APPLY / FILTER / GROUPBY+REDUCE / SORTBY /
LIMIT pipelines, against a Redis 8 server.

    CACHESTORM_PORT=6420 REDIS_PORT=6412 python3 scripts/diff-fuzz-aggregate.py SEED COUNT

Both servers are flushed (FLUSHALL): search indexes live in database 0.
Replies are compared exactly, rows in order (RediSearch's group order is
its hash table's, which CacheStorm reproduces), except that error texts lose
the SEARCH_* prefix RediSearch 8.10 added, and the property a "Could not find
the value" error names is not compared (RediSearch names a property a later
step wrote over "(null)"). FUZZ_ROWSETS=1 compares the rows
of a reply as a multiset instead. FUZZ_DUMP=file writes the commands run, up
to the one that diverged, as JSON. FUZZ_ERRORS=0 leaves out pipelines that
refer to fields that are not loaded.
"""
import importlib.util
import json
import os
import random
import re
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

WORDS = ["hello", "world", "run", "runs", "fox", "quick", "brown", "lazy", "dog", "Apple", "café", "data", "x1", "42",
         "3.5", "-7", "", "a b", "redis", "Zebra"]
TAGS = ["a", "b", "c", "A", "red", "blue", "new york", "x-y", "café", "42"]
NUMS = ["1", "2", "3", "10", "-5", "0", "2.5", "100", "1e3", "0.1", "-0.5", "7"]
# No time before 1970: RediSearch 8.2's date functions return a null that
# a SORTBY cannot compare with a number (8.10 fixed it), as CacheStorm does.
TIMES = ["0", "86399", "86400", "1700000000", "1700003600", "951782400", "1709251199", "4102444800"]

CREATE = ["FT.CREATE", "ag", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA",
          "title", "TEXT", "SORTABLE", "body", "TEXT", "tag", "TAG", "SORTABLE", "n", "NUMERIC", "SORTABLE",
          "m", "NUMERIC", "t", "NUMERIC", "s", "TAG", "SORTABLE", "u", "TEXT", "NOINDEX", "SORTABLE", "UNF"]
# Fields a document may hold; the sortable ones are in the pipeline without LOAD.
SORTABLE = ["title", "tag", "n", "s", "u"]
ALL = ["title", "body", "tag", "n", "m", "t", "s", "u"]


def doc():
    k = "a:%d" % random.randint(1, 30)
    f = []
    if random.random() < 0.8:
        f += ["title", " ".join(random.choice(WORDS) for _ in range(random.randint(1, 3)))]
    if random.random() < 0.5:
        f += ["body", " ".join(random.choice(WORDS) for _ in range(random.randint(0, 4)))]
    if random.random() < 0.7:
        f += ["tag", ",".join(random.sample(TAGS, random.randint(1, 2)))]
    if random.random() < 0.8:
        f += ["n", random.choice(NUMS)]
    if random.random() < 0.6:
        f += ["m", random.choice(NUMS + ["x"])]
    if random.random() < 0.6:
        f += ["t", random.choice(TIMES)]
    if random.random() < 0.7:
        f += ["s", random.choice(["a", "b", "c", "zz", "B"])]
    if random.random() < 0.5:
        f += ["u", random.choice(WORDS)]
    if not f:
        f = ["n", "1"]
    return ["HSET", k] + f


class Gen:
    def __init__(self):
        self.fields = list(SORTABLE)
        self.copies = set()
        self.errors = os.environ.get("FUZZ_ERRORS", "1") != "0"

    def field(self, kind=None):
        pool = self.fields
        if self.errors and random.random() < 0.03:
            pool = ALL + ["nosuch"]
        return "@" + random.choice(pool)

    def num(self, depth=0):
        r = random.random()
        if depth > 2 or r < 0.25:
            return random.choice(["1", "2", "0", "-3", "2.5", "10", "0.5", "1e2"])
        if r < 0.5:
            return self.field()
        if r < 0.7:
            op = random.choice(["+", "-", "*", "/", "%", "^"])
            return "(%s %s %s)" % (self.num(depth + 1), op, self.num(depth + 1))
        if r < 0.8:
            return "%s(%s)" % (random.choice(["floor", "ceil", "abs", "sqrt", "log", "log2", "exp"]), self.num(depth + 1))
        if r < 0.85:
            return "strlen(%s)" % self.str(depth + 1)
        if r < 0.88:
            return "to_number(%s)" % self.str(depth + 1)
        if r < 0.92:
            return "%s(%s)" % (random.choice(["hour", "minute", "day", "month", "monthofyear", "year", "dayofmonth",
                                               "dayofweek", "dayofyear"]), self.time())
        if r < 0.95:
            return "case(%s, %s, %s)" % (self.cond(depth + 1), self.num(depth + 1), self.num(depth + 1))
        return self.cond(depth + 1)

    def time(self):
        # A date function of a number that is not a time (NaN, infinite)
        # returns garbage in RediSearch.
        if "t" in self.fields and random.random() < 0.6:
            return "@t"
        return random.choice(TIMES[:-1])

    def str(self, depth=0):
        r = random.random()
        if depth > 2 or r < 0.2:
            return random.choice(['"x"', '"Hello"', '""', "'a'", '"%s"'])
        if r < 0.5:
            return self.field()
        if r < 0.6:
            return "%s(%s)" % (random.choice(["upper", "lower"]), self.str(depth + 1))
        if r < 0.7:
            return "substr(%s, %s, %s)" % (self.str(depth + 1), random.choice(["0", "1", "-1", "2"]),
                                           random.choice(["1", "2", "-1", "0", "5"]))
        if r < 0.8:
            return "format(%s)" % ", ".join([random.choice(['"%s-%s"', '"%s"', '"<%s>"', '"%%"'])] +
                                            [random.choice([self.str(depth + 1), self.num(depth + 1)])
                                             for _ in range(random.randint(1, 2))])
        if r < 0.85:
            return "to_str(%s)" % self.num(depth + 1)
        if r < 0.92:
            return "timefmt(%s%s)" % (self.time(), random.choice(["", ', "%Y-%m-%d"', ', "%H:%M:%S %a"']))
        return "case(%s, %s, %s)" % (self.cond(depth + 1), self.str(depth + 1), self.str(depth + 1))

    def cond(self, depth=0):
        r = random.random()
        if depth > 2 or r < 0.35:
            a, b = (self.num(depth + 1), self.num(depth + 1)) if random.random() < 0.6 else (self.str(depth + 1), self.str(depth + 1))
            return "%s %s %s" % (a, random.choice(["==", "!=", "<", ">", "<=", ">="]), b)
        if r < 0.5:
            return "%s(%s, %s)" % (random.choice(["startswith", "contains"]), self.str(depth + 1), self.str(depth + 1))
        if r < 0.6:
            return "exists(%s)" % self.field()
        if r < 0.75:
            return "!(%s)" % self.cond(depth + 1)
        return "(%s) %s (%s)" % (self.cond(depth + 1), random.choice(["&&", "||"]), self.cond(depth + 1))

    def expr(self):
        return random.choice([self.num, self.str, self.cond])()

    def alias(self, used):
        name = random.choice(["x", "y", "z", "n", "s", "v1", "v2"])
        used.add(name)
        return name

    def reducer(self):
        r = random.random()
        f = self.field()
        if r < 0.2:
            return ["COUNT", "0"]
        if r < 0.3:
            return ["COUNT_DISTINCT", "1", f]
        if r < 0.35:
            return ["COUNT_DISTINCTISH", "1", f]
        if r < 0.65:
            return [random.choice(["SUM", "AVG", "MIN", "MAX", "STDDEV"]), "1", f]
        if r < 0.75:
            return ["QUANTILE", "2", f, random.choice(["0", "0.5", "0.9", "1", "0.25"])]
        if r < 0.85:
            # RediSearch 8.2's TOLIST loses values an APPLY copied (and
            # reorders the other lists of the step); 8.10 fixed it.
            if self.copies:
                return ["COUNT_DISTINCT", "1", f]
            return ["TOLIST", "1", f]
        if random.random() < 0.5:
            return ["FIRST_VALUE", "1", f]
        by = self.field()
        if by[1:] in self.copies:
            # RediSearch 8.2 compares values an APPLY copied as equal.
            return ["FIRST_VALUE", "1", f]
        return ["FIRST_VALUE", "4", f, "BY", by, random.choice(["ASC", "DESC"])]

    def pipeline(self):
        args = []
        if random.random() < 0.5:
            if random.random() < 0.2:
                args += ["LOAD", "*"]
                self.fields = list(ALL)
            else:
                load = random.sample(ALL, random.randint(1, 3))
                args += ["LOAD", str(len(load))] + ["@" + x for x in load]
                self.fields = sorted(set(self.fields) | set(load))
        for _ in range(random.randint(1, 4)):
            r = random.random()
            if r < 0.35:
                used = set()
                name = self.alias(used)
                e = self.expr()
                args += ["APPLY", e, "AS", name]
                if name not in self.fields:
                    self.fields.append(name)
                # RediSearch 8.2 sorts by an APPLY that copies a property
                # (or picks one with case) as if its values were all equal,
                # a bug 8.10 fixed and CacheStorm does not copy.
                if e.startswith("@") or e.startswith("case("):
                    self.copies.add(name)
                else:
                    self.copies.discard(name)
            elif r < 0.5:
                args += ["FILTER", self.cond()]
            elif r < 0.8:
                keys = [self.field() for _ in range(random.randint(0, 2))]
                args += ["GROUPBY", str(len(keys))] + keys
                out = [k[1:] for k in keys]
                for _ in range(random.randint(1, 3)):
                    red = self.reducer()
                    args += ["REDUCE"] + red
                    if random.random() < 0.8:
                        name = random.choice(["r1", "r2", "r3", "cnt"])
                        args += ["AS", name]
                        out.append(name)
                self.fields = sorted(set(out)) or ["n"]
            elif r < 0.95:
                keys = [self.field() for _ in range(random.randint(1, 2))]
                keys = [k for k in keys if k[1:] not in self.copies]
                if not keys:
                    continue
                by = []
                for k in keys:
                    by.append(k)
                    if random.random() < 0.7:
                        by.append(random.choice(["ASC", "DESC"]))
                args += ["SORTBY", str(len(by))] + by
                if random.random() < 0.3:
                    args += ["MAX", random.choice(["1", "3", "10"])]
            else:
                args += ["LIMIT", random.choice(["0", "1", "2"]), random.choice(["1", "3", "100"])]
        return args


def query():
    r = random.random()
    if r < 0.6:
        q = "*"
    elif r < 0.75:
        q = random.choice(["hello", "run*", "fox|dog", "-lazy", "@title:(quick|brown)", "@body:redis"])
    elif r < 0.9:
        q = "@tag:{%s}" % random.choice(["a", "b|red", "new\\ york", "x\\-y"])
    else:
        q = "@n:[%s %s]" % (random.choice(["-inf", "0", "(1", "2"]), random.choice(["inf", "10", "(100", "3"]))
    g = Gen()
    args = ["FT.AGGREGATE", "ag", q] + g.pipeline()
    if random.random() < 0.15:
        args = args[:3] + ["VERBATIM"] + args[3:]
    return args + ["DIALECT", random.choice(["1", "2"])]


MISSING = re.compile(r"(consider using EXISTS if applicable for) \S+$")


def norm(v):
    if isinstance(v, tuple) and v[0] == "-":
        # An expression that reads a property a later APPLY or LOAD writes
        # over names it "(null)" in RediSearch's error (the old lookup key
        # lost its name): a Redis bug CacheStorm does not copy.
        return ("-", MISSING.sub(r"\1 <name>", re.sub(r"^SEARCH_[A-Z_]+ ", "", v[1])))
    if isinstance(v, list):
        return [norm(x) for x in v]
    return v


def rowsets(cmd, v):
    if not os.environ.get("FUZZ_ROWSETS") or cmd[0] != "FT.AGGREGATE" or not isinstance(v, list) or not v:
        return v
    return [v[0], sorted(repr(r) for r in v[1:])]


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6412")))
    for c in (a, b):
        c.cmd("FLUSHALL")
        c.cmd("FT.DROPINDEX", "ag")
        r = c.cmd(*CREATE)
        if r != ("+", "OK"):
            print("FT.CREATE failed:", r)
            return 2
    history = []
    for _ in range(random.randint(10, 30)):
        cmd = doc()
        history.append(cmd)
        for c in (a, b):
            c.cmd(*cmd)
    for i in range(count):
        r = random.random()
        if r < 0.08:
            cmd = doc()
        elif r < 0.1:
            cmd = ["DEL", "a:%d" % random.randint(1, 30)]
        else:
            cmd = query()
        ra, rb = rowsets(cmd, norm(a.cmd(*cmd))), rowsets(cmd, norm(b.cmd(*cmd)))
        history.append(cmd)
        if ra != rb:
            print("seed", seed, "step", i, "DIVERGE:", cmd)
            print("  cachestorm:", ra)
            print("  redis     :", rb)
            if os.environ.get("FUZZ_DUMP"):
                with open(os.environ["FUZZ_DUMP"], "w") as f:
                    json.dump({"create": CREATE, "history": history}, f)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
