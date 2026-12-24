#!/usr/bin/env python3
"""Differential fuzzer for FT.AGGREGATE pipelines: random documents in a
fixed schema, then random LOAD / APPLY / FILTER / GROUPBY+REDUCE / SORTBY /
LIMIT pipelines, against a Redis 8 server.

    CACHESTORM_PORT=6420 REDIS_PORT=6412 python3 scripts/diff-fuzz-aggregate.py SEED COUNT

Both servers are flushed (FLUSHALL): search indexes live in database 0.
Replies are compared exactly, rows in order (CacheStorm gives groups and
TOLIST values in the order of their first rows, Redis in one of its own: use
FUZZ_ROWSETS), except that error texts lose
the SEARCH_* prefix RediSearch 8.10 added, and the property a "Could not find
the value" error names is not compared (RediSearch names a property a later
step wrote over "(null)"). FUZZ_ROWSETS=1 compares the rows
of a reply as a multiset instead (needed against Redis 8.12, whose GROUPBY
and TOLIST orders follow a hash keyed per process), a cursor's rows across
all its reads. FUZZ_DUMP=file writes the commands run, up
to the one that diverged, as JSON. FUZZ_ERRORS=0 leaves out pipelines that
refer to fields that are not loaded. FUZZ_RESP3=1 speaks RESP3.
FUZZ_REQUIRED=1 adds _REQUIRED_FIELDS. FUZZ_NOUPDATE=1 writes each document once and deletes none, and then
adds ADDSCORES to some pipelines (scores compared exactly). A
WITHCURSOR aggregation is read to its end with FT.CURSOR READ.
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


_next = [0]


def doc():
    if os.environ.get("FUZZ_NOUPDATE"):
        _next[0] += 1
        k = "a:%d" % _next[0]
    else:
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
    if not f or f[0] == "u":
        # RediSearch 8.2 leaves out a document whose only field is u
        # (NOINDEX SORTABLE): its indexer takes it as indexed already and
        # gives it no id (later versions index it).
        f = ["n", "1"] + f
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
            # to_str of a loaded string reads freed memory after a GROUPBY
            # in RediSearch 8.2 (garbage bytes): only of a computed number.
            n = self.num(depth + 1)
            return "to_str(%s)" % (n if not n.startswith("@") else "(%s * 1)" % n)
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
                words = []
                for x in load:
                    words.append("@" + x)
                    if random.random() < 0.2:
                        # LOAD ... AS: the field under another name.
                        alias = random.choice(["la", "lb", x])
                        words += ["AS", alias]
                        x = alias
                    self.fields = sorted(set(self.fields) | {x})
                args += ["LOAD", str(len(words))] + words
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
    opts = []
    if random.random() < 0.15:
        opts.append("VERBATIM")
    if os.environ.get("FUZZ_NOUPDATE") and random.random() < 0.1:
        # Scores are exact against Redis 8.2 when no document is written
        # twice: RediSearch counts a rewritten or deleted document's
        # statistics until its garbage collector runs, and 8.2 even after.
        opts.append("ADDSCORES")
        g.fields.append("__score")
    args = ["FT.AGGREGATE", "ag", q] + opts + g.pipeline()
    if os.environ.get("FUZZ_REQUIRED") and random.random() < 0.3:
        # The values RediSearch's shards send a coordinator before each
        # row's fields.
        pool = sorted(set(ALL + g.fields + ["nosuch", "__key"]))
        names = random.sample(pool, random.randint(0, 3))
        args += ["_REQUIRED_FIELDS", str(len(names))] + names
    if random.random() < 0.12:
        args += ["WITHCURSOR", "COUNT", random.choice(["1", "2", "5"])]
    args += ["DIALECT", random.choice(["1", "2"])]
    if os.environ.get("FUZZ_ARGERR") and random.random() < 0.4:
        args = mutate_args(args)
    return args


# FUZZ_ARGERR: words and values a malformed FT.AGGREGATE may hold, to
# compare how RediSearch's argument parser reads (and refuses) them.
ARG_WORDS = ["VERBATIM", "WITHSCORES", "ADDSCORES", "SLOP", "TIMEOUT", "LANGUAGE", "EXPANDER", "SCORER",
             "PAYLOAD", "INKEYS", "INFIELDS", "RETURN", "SORTBY", "LIMIT", "PARAMS", "DIALECT", "FILTER",
             "HIGHLIGHT", "SUMMARIZE", "APPLY", "LOAD", "GROUPBY", "REDUCE", "FORMAT", "WITHCURSOR",
             "COUNT", "MAXIDLE", "WITHCOUNT", "MAX", "AS", "FOO"]
ARG_VALUES = ["x", "-1", "0", "1", "2", "1.5", "2.0", "0x10", "nan", "inf", "", " 1", "+2",
              "99999999999", "@n", "@title", "n", "*", "COUNT", "SUM", "ASC", "DESC"]


def mutate_args(args):
    head, rest = args[:3], args[3:]
    words = ARG_WORDS
    if not os.environ.get("FUZZ_NOUPDATE"):
        # Scores differ once a document is written twice (see query()).
        words = [w for w in words if w not in ("WITHSCORES", "ADDSCORES")]
    for _ in range(random.randint(1, 2)):
        r = random.random()
        i = random.randint(0, len(rest))
        if r < 0.3 and rest:
            del rest[min(i, len(rest) - 1)]
        elif r < 0.6 and rest:
            rest[min(i, len(rest) - 1)] = random.choice(ARG_VALUES)
        elif r < 0.8:
            rest.insert(i, random.choice(words))
        else:
            rest.insert(i, random.choice(ARG_VALUES))
    return head + rest


def run(c, cmd):
    """A command's reply; a WITHCURSOR aggregation's replies, read to the
    end, with the cursor id as whether one is left."""
    r = norm(c.cmd(*cmd))
    if "WITHCURSOR" not in cmd:
        return r
    out = []
    for _ in range(100):
        if not isinstance(r, list) or len(r) != 2 or not isinstance(r[1], int):
            out.append(r)
            break
        out.append([r[0], r[1] != 0])
        if r[1] == 0:
            break
        r = norm(c.cmd("FT.CURSOR", "READ", "ag", str(r[1])))
    return out


MISSING = re.compile(r"(consider using EXISTS if applicable for) \S+$")


def norm(v):
    if isinstance(v, tuple) and v[0] == "+" and "EXISTS" in v[1]:
        return ("+", MISSING.sub(r"\1 <name>", v[1]))
    if isinstance(v, tuple) and v[0] in ("map", "set", "push"):
        return (v[0], norm(v[1]))
    if isinstance(v, tuple) and len(v) == 2 and isinstance(v[0], tuple):
        return (norm(v[0]), norm(v[1]))
    if isinstance(v, tuple) and v[0] == "-":
        # An expression that reads a property a later APPLY or LOAD writes
        # over names it "(null)" in RediSearch's error (the old lookup key
        # lost its name): a Redis bug CacheStorm does not copy.
        return ("-", MISSING.sub(r"\1 <name>", re.sub(r"^SEARCH_[A-Z_]+ ", "", v[1])))
    if isinstance(v, list):
        return [norm(x) for x in v]
    return v


def canon_row(r):
    """A row with its lists (TOLIST's, in the order of a hash table RediSearch
    8.12 keys per process) sorted."""
    if not isinstance(r, list):
        return r
    return [sorted(repr(x) for x in v) if isinstance(v, list) else v for v in r]


def shape_err(v):
    """An error with the values it quotes left out: which row fails first
    after a GROUPBY follows the groups' per-process order."""
    if isinstance(v, tuple) and v and v[0] == "-":
        return ("-", re.sub(r"'[^']*'", "''", v[1]))
    return repr(v)


def resp2_shape(v):
    """A RESP3 FT.AGGREGATE reply as RESP2's [total, row, ...], each row its
    fields as a flat list, for rowsets to compare."""
    if not (isinstance(v, tuple) and v and v[0] == "map"):
        return v
    kv = dict((k[1] if isinstance(k, tuple) else k, x) for k, x in v[1])
    if "results" not in kv or "total_results" not in kv:
        return v
    rows = []
    for r in kv["results"]:
        fields = []
        if isinstance(r, tuple) and r[0] == "map":
            for k, x in r[1]:
                if (k[1] if isinstance(k, tuple) else k) == "extra_attributes" and isinstance(x, tuple):
                    for fk, fv in x[1]:
                        fields += [fk, fv]
        rows.append(fields)
    return [kv["total_results"]] + rows


def with_required(v):
    """A RESP2 page with the _REQUIRED_FIELDS values before each row
    joined to its end, so a row and its values compare as one."""
    if not (isinstance(v, list) and v and isinstance(v[0], int)):
        return v
    out, held = [v[0]], []
    for x in v[1:]:
        if isinstance(x, list):
            out.append(x + ["<required>"] + held if held else x)
            held = []
        else:
            held.append(x)
    return out + held


def rowsets(cmd, v):
    if "_REQUIRED_FIELDS" in cmd and isinstance(v, list):
        v = with_required(v) if "WITHCURSOR" not in cmd else \
            [[with_required(c[0])] + c[1:] if isinstance(c, list) and c and isinstance(c[0], list) else c for c in v]
    if os.environ.get("FUZZ_ROWSETS") and "WITHCURSOR" not in cmd:
        v = resp2_shape(v)
    elif os.environ.get("FUZZ_ROWSETS") and isinstance(v, list):
        # Each read of a cursor is [page, cursor]; RESP3's page is a map.
        v = [[resp2_shape(c[0])] + c[1:] if isinstance(c, list) and c and isinstance(c[0], tuple) else c for c in v]
    if os.environ.get("FUZZ_ROWSETS") and cmd[0] == "FT.AGGREGATE" and "GROUPBY" in [str(x).upper() for x in cmd]:
        up = [str(x).upper() for x in cmd]
        after = up[up.index("GROUPBY"):]
        between = up[up.index("GROUPBY"):len(up) - 1 - up[::-1].index("GROUPBY")]
        if "LIMIT" in between and not isinstance(v, tuple):
            # A page between two GROUPBYs keeps groups in their per-process
            # order, so the later groups are any.
            return "<order-dependent>"
        if any(x in after for x in ("SORTBY", "LIMIT")) and any(x in after for x in ("APPLY", "FILTER")):
            # A page or a sorter's heap keeps rows among equal ones in the
            # groups' per-process order (it changes when Redis restarts),
            # and whether an expression fails depends on the rows kept.
            return "<order-dependent>"
        if isinstance(v, tuple):
            if "APPLY" in after or "FILTER" in after:
                # Groups fail an expression in different ways, and which
                # meets it first follows their per-process order.
                return ("-", "<an error>") if v and v[0] == "-" else shape_err(v)
            return shape_err(v)
        if "WITHCURSOR" in cmd and isinstance(v, list) and any(isinstance(c, tuple) for c in v):
            # Which read meets the failing group follows their order, and
            # so does the error when groups fail in different ways.
            if "APPLY" in after or "FILTER" in after:
                return [("-", "<an error>") for c in v if isinstance(c, tuple)]
            return [shape_err(c) for c in v if isinstance(c, tuple)]
    if not os.environ.get("FUZZ_ROWSETS") or cmd[0] != "FT.AGGREGATE" or not isinstance(v, list) or not v:
        return v
    upper = [str(x).upper() for x in cmd]
    after_group = upper[upper.index("GROUPBY") + 1:] if "GROUPBY" in upper else []
    # A read stops the pipeline at its last row: which groups a FILTER
    # after the GROUPBY dropped by then (off its total) follows their
    # order too, unless a SORTBY took them all first.
    last_group = upper[len(upper) - 1 - upper[::-1].index("GROUPBY"):] if "GROUPBY" in upper else []
    any_total = "WITHCURSOR" in cmd and "FILTER" in last_group and "SORTBY" not in last_group

    def shape():
        if "WITHCURSOR" in cmd and any(isinstance(c, tuple) for c in v):
            # Which read meets the failing group is any as well.
            return [[shape_err(c) for c in v if isinstance(c, tuple)]]
        if "WITHCURSOR" in cmd:
            return [[(None if any_total else c[0][0], len(c[0]) - 1, c[1]) if isinstance(c, list) and len(c) == 2 and isinstance(c[0], list) and c[0]
                     else shape_err(c) for c in v]]
        return [v[0], len(v) - 1] if isinstance(v[0], int) else shape_err(v)

    if after_group and ("GROUPBY" in after_group and ("FIRST_VALUE" in after_group or "RANDOM_SAMPLE" in after_group)
                        or "LIMIT" in after_group or "MAX" in after_group or "SORTBY" in after_group):
        # The groups come in their per-process order: which a page (or the
        # 10 rows a SORTBY keeps) holds, or which comes first to a later
        # GROUPBY, is any; only the number of rows compares.
        return shape()
    if "GROUPBY" in upper and ("LIMIT" in upper or "MAX" in upper):
        return shape()
    if "WITHCURSOR" in cmd:
        # The rows of all the reads as one multiset, with each read's total,
        # row count and whether a cursor is left: RediSearch 8.12's groups
        # come in a per-process order, so a read's rows are any of them.
        reads, rows = [], []
        for chunk in v:
            page = chunk[0] if isinstance(chunk, list) and len(chunk) == 2 else None
            if isinstance(page, list) and page and isinstance(page[0], int):
                reads.append((None if any_total else page[0], len(page) - 1, chunk[1]))
                rows += [repr(canon_row(r)) for r in page[1:]]
            else:
                reads.append(repr(chunk))
        return [reads, sorted(rows)]
    return [v[0], sorted(repr(canon_row(r)) for r in v[1:])]


def nan_order(cmd, va, vb):
    """A reducer over the rows of an earlier GROUPBY meets them in their
    per-process order: with a NaN among them, MAX, MIN, QUANTILE and
    TOLIST keep what that order makes of it."""
    up = [str(x).upper() for x in cmd]
    return os.environ.get("FUZZ_ROWSETS") and up.count("GROUPBY") > 1 and \
        (b"nan" in repr(va).encode() or b"nan" in repr(vb).encode())


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6412")))
    if os.environ.get("FUZZ_RESP3"):
        for c in (a, b):
            c.cmd("HELLO", "3")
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
        elif r < 0.1 and not os.environ.get("FUZZ_NOUPDATE"):
            cmd = ["DEL", "a:%d" % random.randint(1, 30)]
        else:
            cmd = query()
        va, vb = run(a, cmd), run(b, cmd)
        ra, rb = rowsets(cmd, va), rowsets(cmd, vb)
        history.append(cmd)
        if ra != rb and nan_order(cmd, va, vb):
            ra = rb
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
