"""Differential fuzzer for JSONPath: random documents and random paths,
valid and not (filters, functions, word operators, arithmetic, method
chains, ~, projections, legacy paths, whitespace, mutations), asked of
CacheStorm and Redis 8.10 (RedisJSON) with JSON.GET (one path, several
paths, FORMAT EXPAND and EXPAND1 on RESP3), JSON.MGET and JSON.RESP. It
stops at the first reply that differs.

    CACHESTORM_PORT=6421 REDIS_PORT=6413 FUZZ_DB=7 python3 scripts/diff-fuzz-jsonpath.py SEED COUNT

Both servers SELECT FUZZ_DB (default 9) and FLUSHDB it; nothing else is
touched. JSON.GET with several paths answers with an object whose key
order is a hash map's in RedisJSON, so those replies compare as parsed
JSON.

A path that does not parse has to be refused by both; the text and the
position of the error are each server's own.

Not generated, as CacheStorm does not copy RedisJSON 8.10 there: == and
!= between two document values (RedisJSON compares a value from a typed
numeric array, which it copies out, unequal to the same number stored
elsewhere: {"a":[1],"b":1} and $[?@ == $.a[0]] selects nothing).
"""
import importlib.util
import json
import os
import random
import re
import subprocess
import sys
import time

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

DB = os.environ.get("FUZZ_DB", "9")
# The first keys are the common ones; the rest need quoting, collide with a
# word operator or a function name, or are not in the unquoted charset.
COMMON = ["a", "b", "c", "x"]
KEYS = COMMON + ["in", "size", "length", "1", "$a", "a b", "é", "a.b", "k'q", 'k"q', "", "true", "_u", "a-b", "~t"]
DOTTABLE = [k for k in KEYS if k and all(ch.isascii() and (ch.isalnum() or ch in "-_`+#%$^/:") for ch in k)]
NUMBERS = ["0", "1", "-2", "3", "7", "120", "3.7", "-0.25", "1e300", "2.5e-3", "9007199254740993", "18446744073709551615",
           "-9223372036854775808", "9223372036854775807", "1.0", "-0.0"]
SCALARS = NUMBERS + ['"x"', '""', '"abc"', '"a.b"', '"Ab9"', '"\\u00e9t\\u00e9"', "true", "false", "null"]
FUNCS = ["length", "count", "value", "ceiling", "floor", "abs", "concat", "sum", "min", "max", "avg", "stddev",
         "keys", "append", "first", "last", "index", "match", "search", "nope"]
CMP = ["==", "!=", "<", "<=", ">", ">=", "=~"]
WORDS = ["in", "nin", "subsetof", "anyof", "noneof", "size", "sizeof", "empty"]


def chance(p):
    return random.random() < p


def doc(depth=0):
    r = random.random()
    if depth > 3 or r < 0.3:
        return random.choice(SCALARS)
    if r < 0.45:
        return "[" + ",".join(random.choice(NUMBERS[:9]) for _ in range(random.randint(0, 5))) + "]"
    if r < 0.65:
        return "[" + ",".join(doc(depth + 1) for _ in range(random.randint(0, 4))) + "]"
    keys = random.sample(COMMON if chance(0.6) else KEYS, random.randint(0, 4))
    return "{" + ",".join("%s:%s" % (json.dumps(k), doc(depth + 1)) for k in keys) + "}"


def sp():
    """Optional whitespace between tokens."""
    return " " if chance(0.15) else ""


def qstr(s):
    if chance(0.5) and "'" not in s and "\\" not in s:
        return "'" + s + "'"
    return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'


def key():
    return random.choice(COMMON) if chance(0.7) else random.choice(KEYS)


def dotkey():
    return random.choice(COMMON) if chance(0.75) else random.choice(DOTTABLE if chance(0.9) else KEYS)


def num():
    return random.choice(["0", "1", "2", "-1", "-2", "3", "5", "-0", "10", "99999999999999999999"])


def bracket(depth):
    r = random.random()
    if r < 0.2:
        return "[" + ",".join(sp() + qstr(key()) + sp() for _ in range(random.choice([1, 1, 2, 3]))) + "]"
    if r < 0.45:
        return "[" + ",".join(sp() + num() + sp() for _ in range(random.choice([1, 1, 1, 2, 3]))) + "]"
    if r < 0.55:
        s = random.choice(["", num()]) + ":" + random.choice(["", num()])
        if chance(0.4):
            s += ":" + random.choice(["", "1", "2", "3"])
        return "[" + s + "]"
    if r < 0.65 or depth > 2:
        return "[*]"
    f = filt(depth + 1)
    return "[?" + (("(" + f + ")") if chance(0.6) else f) + "]"


def segments(depth, n=None):
    out = ""
    if n is None:
        n = random.choice([0, 1, 1, 1, 2, 2, 3]) if depth < 2 else random.choice([0, 1, 1])
    for _ in range(n):
        r = random.random()
        if r < 0.4:
            out += "." + sp() + dotkey()
        elif r < 0.5:
            out += ".*"
        elif r < 0.6:
            out += ".." + random.choice([dotkey(), "*", bracket(depth)])
        else:
            out += ("." if chance(0.1) else "") + bracket(depth)
        out += sp() if chance(0.1) else ""
    return out


def path(rel, depth):
    return ("@" if rel else "$") + (sp() if chance(0.1) else "") + segments(depth)


def literal(depth=0):
    r = random.random()
    if r < 0.5:
        return random.choice(["1", "2", "-1", "0", "1.5", "-0.5", "3", "100", "0.1", "07", "7", "120", "3.7"])
    if r < 0.7:
        return qstr(random.choice(["x", "abc", "a.*", "^a", "b", "", "é", "[", "A", "1", "a.b", "Ab9"]))
    if r < 0.8:
        return random.choice(["true", "false", "null"])
    if depth > 1:
        return "1"
    if r < 0.92:
        return "[" + ",".join(sp() + literal(depth + 1) for _ in range(random.randint(0, 3))) + "]"
    return "{" + ",".join(qstr(random.choice(["a", "b", "x"])) + sp() + ":" + sp() + literal(depth + 1) for _ in range(random.randint(0, 2))) + "}"


def call(name, args):
    return name + sp() + "(" + ",".join(sp() + a + sp() for a in args) + ")"


def term(rel, depth):
    r = random.random()
    if depth > 2 or r < 0.55:
        return path(rel, depth + 1)
    if r < 0.75:
        return literal()
    name = random.choice(FUNCS)
    nargs = 2 if name in ("concat", "index", "append", "match", "search") and chance(0.8) else 1 if chance(0.85) else random.choice([0, 2, 3])
    return call(name, [term(rel, depth + 1) for _ in range(nargs)])


def primary(rel, depth):
    r = random.random()
    if depth < 2 and r < 0.1:
        return "(" + sp() + expr(rel, depth + 1) + sp() + ")"
    t = term(rel, depth)
    if r < 0.35 and t[0] in "@$":
        if chance(0.25):
            return t + sp() + "~"
        for _ in range(random.choice([1, 1, 1, 2])):
            name = random.choice(FUNCS)
            nargs = 1 if name in ("index", "append", "concat", "match", "search") and chance(0.8) else 0 if chance(0.8) else 1
            t += "." + call(name, [expr(rel, depth + 2) for _ in range(nargs)])
    return t


def factor(rel, depth):
    return random.choice(["", "", "", "", "", "-", "+", "- "]) + primary(rel, depth)


def expr(rel, depth=0):
    out = factor(rel, depth)
    for _ in range(random.choice([0, 0, 0, 1, 1, 2]) if depth < 2 else 0):
        out += " " + random.choice("+-*/%") + " " + factor(rel, depth + 1)
    return out


def single(depth):
    left = expr(True, depth + 1)
    r = random.random()
    if r < 0.2:
        return left
    if r < 0.75:
        op = random.choice(CMP)
        # == and != between two document values are not generated (see
        # the module comment): one side is a literal or computed.
        right = expr(True, depth + 1) if op not in ("==", "!=") else random.choice([literal(), literal(), literal(), expr(True, depth + 1) + " + 0"])
        return left + sp() + op + sp() + right
    op = random.choice(WORDS)
    right = random.choice([literal(), "[" + ",".join(literal(1) for _ in range(random.randint(0, 3))) + "]", path(True, depth + 1), path(False, depth + 1)])
    return left + " " + op + " " + right


def filt(depth=0):
    if depth > 2:
        return single(depth)
    out = ""
    for i in range(random.choice([1, 1, 1, 1, 2, 3])):
        if i:
            out += sp() + random.choice(["&&", "||"]) + sp()
        r = random.random()
        if r < 0.15:
            out += "!" + sp() + random.choice(["(" + filt(depth + 1) + ")", single(depth)])
        elif r < 0.25:
            out += "(" + sp() + filt(depth + 1) + sp() + ")"
        else:
            out += single(depth)
    return out


def mutate(s):
    for _ in range(random.randint(1, 2)):
        r = random.random()
        i = random.randint(0, len(s))
        if r < 0.3:
            s = s[:i] + random.choice("$@.[]()?*:,'\"!=<>&|~ +-/%0a_é{}") + s[i:]
        elif r < 0.6 and s:
            s = s[:i] + s[i + 1:]
        elif r < 0.8:
            s = s[:i]
        elif s:
            s = s[:i] + random.choice("$@.[]()?*:,'\"!=<>&|~ ") + s[i + 1:]
    return s


def gen_path():
    r = random.random()
    if r < 0.45:
        p = path(False, 0)
    elif r < 0.8:
        p = expr(False, 0)
        if chance(0.3):
            p = call(random.choice(FUNCS), [p] + ([expr(False, 1)] if chance(0.3) else []))
    else:
        p = random.choice([".", "", "a", "a.b", ".a", "a[0]", "..a", "a + 1", "length(a)"]) if chance(0.3) else path(False, 0)[1:]
        if p.startswith("[") and chance(0.5):
            p = "." + p
    if chance(0.2):
        p = mutate(p)
    return p

def spaced(p):
    """Whether a quoted string of the path starts with a space: RedisJSON
    drops it there, so that such a key cannot be named."""
    return re.search(r"""['"] """, p) is not None


def canon(cmd, r):
    """Multi-path JSON.GET text compares parsed; RESP3 maps (hash ordered
    in RedisJSON) compare sorted."""
    if isinstance(r, bytes) and cmd[0] == "JSON.GET" and len([a for a in cmd[2:] if a not in ("FORMAT", "EXPAND", "EXPAND1")]) > 1:
        try:
            return ("json", json.loads(r))
        except ValueError:
            return r
    if isinstance(r, tuple) and r and r[0] == "-" and b"Error occurred at position" in (r[1] if isinstance(r[1], bytes) else str(r[1]).encode()):
        return ("path error",)
    if isinstance(r, list):
        return [canon(cmd, x) for x in r]
    if isinstance(r, tuple) and r and r[0] == "map":
        return ("map", sorted((repr(canon(cmd, a)), repr(canon(cmd, b))) for a, b in r[1]))
    return r


class Peer:
    def __init__(self, port, resp3):
        self.port, self.resp3 = port, resp3
        self.connect()

    def connect(self):
        self.c = df.Conn(self.port)
        self.c.cmd("SELECT", DB)
        if self.resp3:
            self.c.cmd("HELLO", "3")

    def cmd(self, *args):
        return self.c.cmd(*args)


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    cs_port, rd_port = int(os.environ.get("CACHESTORM_PORT", "6421")), int(os.environ.get("REDIS_PORT", "6413"))
    cs = [Peer(cs_port, False), Peer(cs_port, True)]
    rd = [Peer(rd_port, False), Peer(rd_port, True)]
    for p in (cs[0], rd[0]):
        p.cmd("FLUSHDB")
    d = None
    stats = {}
    for i in range(count):
        if i % 20 == 0:
            d = doc()
            d2 = doc()
            for p in (cs[0], rd[0]):
                p.cmd("JSON.SET", "j1", "$", d)
                p.cmd("JSON.SET", "j2", "$", d2)
                p.cmd("SET", "str", "v")
        pth = gen_path()
        proto = random.randint(0, 1)
        r = random.random()
        if r < 0.4:
            cmd = ["JSON.GET", "j1", pth]
        elif r < 0.52:
            cmd = ["JSON.GET", "j1", pth, gen_path()] + ([gen_path()] if random.random() < 0.3 else [])
        elif r < 0.6:
            cmd = ["JSON.MGET", "j1", "j2", "nokey", pth]
        elif r < 0.72:
            cmd = ["JSON.RESP", "j1", pth]
        elif r < 0.85:
            # The other read commands, on the document, a missing key or a
            # string: they refuse computed expressions.
            cmd = [random.choice(["JSON.TYPE", "JSON.STRLEN", "JSON.ARRLEN", "JSON.OBJLEN", "JSON.OBJKEYS"]),
                   random.choice(["j1", "j1", "nokey", "str"]), pth]
            if random.random() < 0.15:
                cmd = ["JSON.ARRINDEX", cmd[1], pth, random.choice(["1", '"x"', "3", "null"])]
        else:
            proto = 1
            cmd = ["JSON.GET", "j1", pth] + ([gen_path()] if random.random() < 0.3 else []) + ["FORMAT", random.choice(["EXPAND", "EXPAND1"])]
        if any(spaced(a) for a in cmd[2:]):
            continue
        ra = cs[proto].cmd(*cmd)
        try:
            rb = rd[proto].cmd(*cmd)
        except (RuntimeError, OSError):
            print("seed", seed, "step", i, "REDIS DIED:", json.dumps(cmd), "doc", d)
            subprocess.run(["docker", "start", os.environ.get("REDIS_CONTAINER", "csbench-redis810")], check=False)
            time.sleep(2)
            return 2
        if canon(cmd, ra) != canon(cmd, rb):
            print("seed", seed, "step", i, "DIVERGE (resp%d): %s" % (2 + proto, json.dumps(cmd, ensure_ascii=False)))
            print("  doc j1    :", d)
            print("  cachestorm:", ra)
            print("  redis     :", rb)
            return 1
        kind = "error" if isinstance(rb, tuple) and rb[0] == "-" else "empty" if rb in (b"[]", [], None) else "value"
        stats[kind] = stats.get(kind, 0) + 1
        if os.environ.get("FUZZ_VERBOSE"):
            print(kind, json.dumps(cmd, ensure_ascii=False), rb)
    print("seed", seed, "clean:", stats)
    return 0


if __name__ == "__main__":
    sys.exit(main())
