#!/usr/bin/env python3
"""Differential fuzzer for the search commands (RediSearch): random documents
in a random schema, then random queries in dialects 1 and 2, against a
Redis 8 server.

    CACHESTORM_PORT=6420 REDIS_PORT=6416 python3 scripts/diff-fuzz-search.py SEED COUNT

Both servers are flushed (FLUSHALL): search indexes live in database 0.
Each step writes or deletes a document, or runs FT.SEARCH (with or without
scores, sorted or not), FT.EXPLAIN or FT.AGGREGATE on both servers and
compares the replies. The index is created before any document is written,
so Redis indexes every write as it happens rather than in its background
scan. Error replies are compared without the SEARCH_* prefix RediSearch
8.10 added to its error texts (CacheStorm gives 8.12's), so the fuzzer
also runs against Redis 8.2.

Redis keeps a deleted or rewritten document's statistics until its garbage
collector runs, so the fuzzer runs it (_FT.DEBUG GC_FORCEINVOKE) after each
write. Scores are compared within a relative 1e-6: RediSearch 8.10 computes
the IDF in double precision where 8.2, and CacheStorm, use single;
FUZZ_EXACT_SCORES=1 compares them exactly (against Redis 8.2).
FUZZ_DIALECT=1 or 2 keeps to one dialect; FUZZ_NOUPDATE=1 writes each
document once and deletes none.

FUZZ_OPTS=1 adds FT.SEARCH's other options (RETURN, INKEYS, INFIELDS, SLOP,
INORDER, HIGHLIGHT, SUMMARIZE, WITHSORTKEYS, _REQUIRED_FIELDS, LIMIT offsets) and replies with
the documents' fields. FUZZ_STEPS=1 (best with FUZZ_OPTS) adds APPLY, LOAD
and FILTER steps after them, which FT.SEARCH runs as FT.AGGREGATE would.

FUZZ_DUMP=file writes the schema and the commands run, up to the one that
diverged, as JSON, for a reducer to replay.

The garbage collector run after each write shows a Redis bug (8.10 to
8.12 at least, not copied): once it removes a term that begins others
(the last "run" deleted, "runner" and "runs" kept), a prefix at or above
it ("run*", "ru*") finds nothing, though "runn*" does. A query where
Redis alone finds nothing that way diverges for Redis' reason.

FUZZ_SETS=1 compares which documents a query finds, not their scores or
order: RediSearch 8.10 rewrote its iterators, and a word's union with its
stem under an intersection may score both matches where 8.2 (and
CacheStorm) scores one. Use it against Redis 8.10 and later. It does not
run the garbage collector (which does not change what a query finds):
since 8.10 a prefix finds nothing once the collector removed a term the
prefix is (run* after the last "run" went, with "runs" left). And it does
not compare FT.EXPLAIN of a NOT of a NOT, which 8.10 prints as what it
negates. Against Redis
8.2, FUZZ_REDIS82=1 compares scores exactly and leaves out tag values of
several words, which FT.EXPLAIN prints as RediSearch 8.12 does; with
FUZZ_NOUPDATE=1, as 8.2 counts a rewritten document's statistics
differently even after its garbage collector ran.

With rewrites (no FUZZ_NOUPDATE) the title field has no suffix trie: a term
RediSearch adds to a TEXT suffix trie stays there, and CacheStorm, which
reads documents when a query comes, does not see a version of a document
written over before the next query.
"""
import importlib.util
import os
import random
import re
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

WORDS = ["hello", "world", "run", "runs", "running", "runner", "fox", "foxes", "quick", "brown", "lazy", "dog", "dogs",
         "the", "a", "is", "of", "New", "York", "apple", "Apple", "APPLES", "cafe", "café", "naïve", "data", "base",
         "database", "x1", "42", "3.5", "jump", "jumped", "jumping", "over", "under", "red", "redis", "re"]
TAGS = ["a", "b", "c", "A", "red", "Red", "blue", "new york", "New York", "big apple", "x-y", "x y", "café", "42", "tag1", "tag2"]


class Schema:
    def __init__(self):
        self.title_trie = random.random() < 0.3 and bool(os.environ.get("FUZZ_NOUPDATE"))
        self.tag_trie = random.random() < 0.3
        self.body_nostem = random.random() < 0.3
        self.weight = random.choice(["1", "2", "0.5"])

    def create(self):
        args = ["FT.CREATE", "fz", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA",
                "title", "TEXT", "WEIGHT", self.weight] + (["WITHSUFFIXTRIE"] if self.title_trie else []) + \
               ["body", "TEXT"] + (["NOSTEM"] if self.body_nostem else []) + \
               ["tag", "TAG"] + (["WITHSUFFIXTRIE"] if self.tag_trie else []) + \
               ["ctag", "TAG", "CASESENSITIVE", "n", "NUMERIC", "SORTABLE", "s", "TAG", "SORTABLE"]
        return args


SCHEMA = [None]


def text(lo, hi):
    return " ".join(random.choice(WORDS) for _ in range(random.randint(lo, hi)))


def tags():
    return ",".join(random.sample(TAGS, random.randint(1, 3)))


_next = [0]


def doc():
    if os.environ.get("FUZZ_NOUPDATE"):
        _next[0] += 1
        k = "d:%d" % _next[0]
    else:
        k = "d:%d" % random.randint(1, 40)
    fields = []
    if random.random() < 0.9:
        fields += ["title", text(1, 4)]
    if random.random() < 0.7:
        fields += ["body", text(0, 8)]
    if random.random() < 0.7:
        fields += ["tag", tags()]
    if random.random() < 0.5:
        fields += ["ctag", tags()]
    if random.random() < 0.8:
        fields += ["n", random.choice(["1", "2", "3", "10", "-5", "0", "2.5", "100"])]
    if random.random() < 0.5:
        fields += ["s", random.choice(["a", "b", "c", "zz"])]
    if not fields:
        fields = ["title", "hello"]
    return ["HSET", k] + fields


def word():
    w = random.choice(WORDS)
    return w if not re.search(r"[.\-]", w) else w.replace(".", "\\.").replace("-", "\\-")


def tag_value(d):
    t = random.choice(TAGS)
    if os.environ.get("FUZZ_REDIS82"):
        t = random.choice([x for x in TAGS if " " not in x])
    r = random.random()
    if d >= 2 and r < 0.12:
        return "w'%s'" % random.choice(["N?w*", "*pp*", "re?", "*", "?", "a*", "*e", "x?y"])
    if r < 0.25:
        return t.split(" ")[0][:3] + "*"
    if r < 0.3:
        return "*" + t[-2:]
    if r < 0.4:
        return '"%s"' % t
    return t.replace("-", "\\-") if random.random() < 0.5 else t.replace(" ", "\\ ").replace("-", "\\-")


def atom(d, depth):
    r = random.random()
    if r < 0.3:
        return word()
    if r < 0.38:
        return word()[:3] + "*"
    if r < 0.42:
        return "*" + word()[-3:]
    if r < 0.46:
        return "%" + word() + "%"
    if r < 0.52:
        return '"%s"' % text(1, 3)
    if r < 0.6:
        f = random.choice(["tag", "ctag", "s"])
        return "@%s:{%s}" % (f, " | ".join(tag_value(d) for _ in range(random.randint(1, 3))))
    if r < 0.68:
        lo, hi = sorted(random.sample([-10, 0, 1, 2, 3, 10, 50], 2))
        return "@n:[%s%s %s%s]" % (random.choice(["", "("]), lo, random.choice(["", "("]), random.choice([str(hi), "+inf"]))
    if r < 0.72 and d >= 2:
        return "@n%s%s" % (random.choice([">", ">=", "<", "<=", "==", "!="]), random.choice(["1", "2", "3", "0"]))
    if r < 0.8:
        return "@%s:(%s)" % (random.choice(["title", "body", "title|body"]), expr(d, depth + 1))
    if r < 0.85 and d >= 2 and not (os.environ.get("FUZZ_REDIS82") and SCHEMA[0].title_trie):
        # RediSearch 8.2 matched a pattern against its suffix trie wrongly
        # (w'*o?' found "dogs"); 8.12 matches as without the trie.
        return "w'%s'" % random.choice(["h?llo", "*un*", "jump*", "*o?", "re*"])
    if r < 0.9:
        return "(%s)" % expr(d, depth + 1)
    return word()


def expr(d, depth=0):
    if depth > 2:
        return word()
    parts = []
    for _ in range(random.randint(1, 3)):
        a = atom(d, depth)
        r = random.random()
        if r < 0.1:
            a = "-" + a
        elif r < 0.15:
            a = "~" + a
        parts.append(a)
    if random.random() < 0.3:
        return " | ".join(parts)
    return " ".join(parts)


def required_fields():
    # The values RediSearch's shards send a coordinator before each row's
    # fields: a SORTABLE field's from its sorting vector.
    names = random.sample(["n", "s", "title", "body", "tag", "ctag", "x", "y", "lt", "__score", "$"], random.randint(0, 4))
    return ["_REQUIRED_FIELDS", str(len(names))] + names


def query():
    want = os.environ.get("FUZZ_DIALECT")
    d = int(want) if want else random.choice([1, 2])
    q = expr(d)
    if random.random() < 0.05:
        q = "*"
    if os.environ.get("FUZZ_REDIS82") and re.search(r"@[\w|]+:\([^)]*~", q):
        # RediSearch 8.2 lets an optional term in a field-limited group
        # score a match in another field after a skip (8.10 fixed it).
        q = q.replace("~", "")
    r = random.random()
    if r < 0.2:
        return ["FT.EXPLAIN", "fz", q, "DIALECT", str(d)]
    if r < 0.3:
        return ["FT.AGGREGATE", "fz", q, "LOAD", "1", "@n", "SORTBY", "2", "@n", "ASC", "LIMIT", "0", "100", "DIALECT", str(d)]
    args = ["FT.SEARCH", "fz", q]
    if os.environ.get("FUZZ_OPTS") and not os.environ.get("FUZZ_SETS"):
        opts = search_options()
        if os.environ.get("FUZZ_REDIS82") and "~" in q and "INFIELDS" in opts:
            # RediSearch 8.2 lets an optional term under an intersection
            # score a match outside INFIELDS's fields after a skip (8.10
            # fixed it).
            i = opts.index("INFIELDS")
            del opts[i:i + 2 + int(opts[i + 1])]
        args += opts
    else:
        args += ["NOCONTENT", "LIMIT", "0", "100"]
    if random.random() < 0.4:
        args.append("WITHSCORES")
    if random.random() < 0.2:
        args += ["SORTBY", random.choice(["n", "s"]), random.choice(["ASC", "DESC"])]
        if os.environ.get("FUZZ_OPTS") and random.random() < 0.3:
            args.append("WITHSORTKEYS")
    elif os.environ.get("FUZZ_OPTS") and random.random() < 0.05:
        args.append("WITHSORTKEYS")
    if os.environ.get("FUZZ_OPTS") and random.random() < 0.2:
        args += required_fields()
    if os.environ.get("FUZZ_STEPS") and random.random() < 0.7:
        args += search_steps("HIGHLIGHT" in args or "SUMMARIZE" in args)
    elif random.random() < 0.2:
        args += ["VERBATIM"]
    args += ["DIALECT", str(d)]
    if os.environ.get("FUZZ_ARGERR") and random.random() < 0.4:
        args = mutate_args(args)
    return args


# FUZZ_ARGERR: words and values a malformed FT.SEARCH may hold, to compare
# how RediSearch's argument parser reads (and refuses) them.
ARG_WORDS = ["NOCONTENT", "VERBATIM", "WITHSCORES", "EXPLAINSCORE", "ADDSCORES", "SLOP", "TIMEOUT",
             "LANGUAGE", "EXPANDER", "SCORER", "PAYLOAD", "INKEYS", "INFIELDS", "RETURN", "SORTBY",
             "LIMIT", "PARAMS", "DIALECT", "FILTER", "GEOFILTER", "HIGHLIGHT", "SUMMARIZE",
             "GROUPBY", "FORMAT", "WITHCURSOR", "WITHCOUNT", "MAX", "AS", "FOO"]
ARG_VALUES = ["x", "-1", "0", "1", "2", "1.5", "2.0", "0x10", "nan", "inf", "-inf", "", " 1", "+2",
              "99999999999", "(1", "@n", "n", "s", "*", "german", "BM25", "TFIDF", "km"]


def mutate_args(args):
    head, rest = args[:3], args[3:]
    for _ in range(random.randint(1, 2)):
        r = random.random()
        i = random.randint(0, len(rest))
        if r < 0.3 and rest:
            del rest[min(i, len(rest) - 1)]
        elif r < 0.6 and rest:
            rest[min(i, len(rest) - 1)] = random.choice(ARG_VALUES)
        elif r < 0.8:
            rest.insert(i, random.choice(ARG_WORDS))
        else:
            rest.insert(i, random.choice(ARG_VALUES))
    return head + rest


def search_steps(highlight=False):
    """FUZZ_STEPS: APPLY, LOAD and FILTER steps after FT.SEARCH's options,
    which only SORTBY, LIMIT and the other common arguments may follow.

    RediSearch (8.12 at least, not copied) highlights a value an APPLY
    wrote over a TEXT field at the offsets of the field's own terms, which
    marks bytes of the new text at random: with HIGHLIGHT or SUMMARIZE no
    APPLY writes over one."""
    out, names = [], ["n", "s"]
    for _ in range(random.randint(1, 3)):
        r = random.random()
        if r < 0.5:
            name = random.choice(["x", "y", "n"] + ([] if highlight else ["body"]))
            src = random.choice(names + ["title", "nosuch"])
            e = random.choice(["@%s * 2", "upper(@%s)", "@%s + 1", "exists(@%s)", "strlen(@%s)", "@%s",
                               "@%s+1", "sqrt(@%s)", "lower(@%s) == 'a'"]) % src
            out += ["APPLY", e]
            if random.random() < 0.9:
                out += ["AS", name]
                names.append(name)
        elif r < 0.75:
            if random.random() < 0.15:
                out += ["LOAD", "*"]
                names += ["title", "body", "tag", "ctag"]
            else:
                fields = random.sample(["@title", "@body", "@tag", "@ctag", "@n", "@nosuch"], random.randint(1, 2))
                if random.random() < 0.3:
                    fields += ["AS", random.choice(["x", "lt"])]
                out += ["LOAD", str(len(fields))] + fields
                names += [f[1:] for f in fields if f.startswith("@")] + [fields[-1]]
        else:
            out += ["FILTER", random.choice(["@n > 2", "exists(@%s)" % random.choice(names), "@%s != 'a'" % random.choice(names)])]
    if random.random() < 0.4:
        out += ["SORTBY", random.choice(names), random.choice(["ASC", "DESC"])]
    if random.random() < 0.4:
        out += ["LIMIT", random.choice(["0", "1"]), random.choice(["3", "100", "0"])]
    return out


def search_options():
    """FUZZ_OPTS: FT.SEARCH's other options, documents' fields replied."""
    out = []
    r = random.random()
    if r < 0.3:
        out.append("NOCONTENT")
    elif r < 0.6:
        fields = random.sample(["title", "body", "tag", "n", "s", "nosuch"], random.randint(1, 3))
        words = []
        for f in fields:
            words.append(f)
            if random.random() < 0.2:
                words += ["AS", random.choice(["x", "y", f])]
        out += ["RETURN", str(len(words))] + words
    if random.random() < 0.15:
        keys = ["d:%d" % random.randint(1, 40) for _ in range(random.randint(1, 4))]
        out += ["INKEYS", str(len(keys))] + keys
    if random.random() < 0.15:
        fields = random.sample(["title", "body", "tag"], random.randint(1, 2))
        out += ["INFIELDS", str(len(fields))] + fields
    if random.random() < 0.1:
        out += ["SLOP", random.choice(["0", "1", "3"])]
        if random.random() < 0.5:
            out.append("INORDER")
    if "NOCONTENT" not in out and random.random() < 0.2:
        h = ["HIGHLIGHT"]
        if random.random() < 0.5:
            h += ["FIELDS", "1", random.choice(["title", "body"])]
        if random.random() < 0.4:
            h += ["TAGS", "<b>", "</b>"]
        out += h
    if "NOCONTENT" not in out and random.random() < 0.15:
        sm = ["SUMMARIZE"]
        if random.random() < 0.5:
            sm += ["FIELDS", "1", random.choice(["title", "body"])]
        if random.random() < 0.5:
            sm += ["FRAGS", random.choice(["1", "2"]), "LEN", random.choice(["2", "4"])]
        if random.random() < 0.3:
            sm += ["SEPARATOR", "|"]
        out += sm
    out += ["LIMIT", random.choice(["0", "0", "1", "3"]), random.choice(["100", "2", "0", "5"])]
    return out


DOUBLE_NOT = re.compile(rb"NOT\{\n\s*(@[^:\n]*:)?NOT\{")
SCORE = re.compile(rb"^-?[0-9]+\.[0-9]+(e[-+]?[0-9]+)?$")


class Score(float):
    """A score that equals another within a relative 1e-6 (1e-12 against
    Redis 8.2, whose scores CacheStorm computes but for the last bit of a
    few)."""

    def __eq__(self, other):
        tol = 1e-12 if os.environ.get("FUZZ_REDIS82") else 1e-6
        return isinstance(other, float) and abs(self - other) <= tol * max(abs(self), abs(other))

    def __ne__(self, other):
        return not self == other

    __hash__ = float.__hash__


def as_set(cmd, v):
    """A search reply as the set of documents (or rows) it holds."""
    if not os.environ.get("FUZZ_SETS") or not isinstance(v, list) or not v or not isinstance(v[0], int):
        return v
    if cmd[0] == "FT.SEARCH":
        step = 2 if "WITHSCORES" in cmd else 1
        return [v[0], sorted(v[1::step])]
    if cmd[0] == "FT.AGGREGATE":
        return [v[0], sorted(repr(r) for r in v[1:])]
    return v


def norm(v):
    if isinstance(v, tuple) and v[0] == "-":
        return ("-", re.sub(r"^SEARCH_[A-Z_]+ ", "", v[1]))
    if isinstance(v, list):
        return [norm(x) for x in v]
    if isinstance(v, bytes) and not os.environ.get("FUZZ_EXACT_SCORES") and SCORE.match(v):
        return Score(float(v))
    return v


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6416")))
    schema = Schema()
    SCHEMA[0] = schema
    for c in (a, b):
        c.cmd("FLUSHALL")
        c.cmd("FT.DROPINDEX", "fz")
        r = c.cmd(*schema.create())
        if r != ("+", "OK"):
            print("FT.CREATE failed:", r)
            return 2
    history = []
    for _ in range(random.randint(20, 50)):
        cmd = doc()
        history.append(cmd)
        for c in (a, b):
            c.cmd(*cmd)
    if not os.environ.get("FUZZ_SETS"):
        b.cmd("_FT.DEBUG", "GC_FORCEINVOKE", "fz")
    for i in range(count):
        r = random.random()
        if r < 0.1:
            cmd = doc()
        elif r < 0.13 and not os.environ.get("FUZZ_NOUPDATE"):
            cmd = ["DEL", "d:%d" % random.randint(1, 40)]
        else:
            cmd = query()
        ra, rb = as_set(cmd, norm(a.cmd(*cmd))), as_set(cmd, norm(b.cmd(*cmd)))
        if cmd[0] in ("HSET", "DEL") and not os.environ.get("FUZZ_SETS"):
            b.cmd("_FT.DEBUG", "GC_FORCEINVOKE", "fz")
        history.append(cmd)
        if os.environ.get("FUZZ_SETS") and cmd[0] == "FT.EXPLAIN" and isinstance(ra, bytes) and DOUBLE_NOT.search(ra):
            continue
        if ra != rb:
            print("seed", seed, "step", i, "DIVERGE:", cmd)
            print("  cachestorm:", ra)
            print("  redis     :", rb)
            for h in history[-int(os.environ.get("FUZZ_HISTORY", "5")):-1]:
                print("    prev:", h)
            if os.environ.get("FUZZ_DUMP"):
                import json
                with open(os.environ["FUZZ_DUMP"], "w") as f:
                    json.dump({"create": schema.create(), "history": history}, f)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
