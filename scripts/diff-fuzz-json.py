"""Differential fuzzer for the JSON commands: runs the same random JSON.*
sequence against CacheStorm and Redis (8.2 or 8.10, with RedisJSON) and
stops at the first reply that differs. After every command each document
is compared too.

    CACHESTORM_PORT=6420 REDIS_PORT=6413 python3 scripts/diff-fuzz-json.py SEED COUNT

FUZZ_RESP3=1 speaks RESP3 to both (JSON.GET and JSON.ARRPOP then also send
FORMAT EXPAND and EXPAND1). Both servers are flushed first (FLUSHALL, or
with FUZZ_DB=n, SELECT n and FLUSHDB).

FUZZ_JSON_AUTOCREATE=1 (against Redis 8.12) sets json-auto-create-deep-paths
on both servers (=0 sets it off) and adds paths with missing object levels
to create (=0 too, to compare the setting off on those paths); unset, the
setting is left as it is.

JSON.GET with several paths answers with an object whose key order is a
hash map's in RedisJSON, so those replies are compared as parsed JSON.
"""
import importlib.util
import json
import os
import random
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

KEYS = ["j1", "j2", "j3"]
RESP3 = bool(os.environ.get("FUZZ_RESP3"))

# Floats here need a double: RedisJSON 8.10 keeps an array of floats that
# all fit a half or single float as that type and rounds arithmetic on it
# (a precision loss CacheStorm does not copy), so 3.5, 1e3 or -0.0 would
# make it diverge on purpose.
SCALARS = ["1", "-2", "0", "3.7", "1e300", "2.5e-3", "120.00000000465661", "9007199254740993.0",
           "18446744073709551615", '"x"', '""', '"a\\"b"', '"\\u00e9"', "true", "false", "null"]
PATHS = ["$", "$.a", "$.b", "$..a", "$.a[0]", "$.a[*]", "$[*]", "$..*", "$.c.d", "$.a[-1]", "$.a[1:3]",
         ".", ".a", "a", ".c.d", "a[0]", "$.missing", "$['a','b']", "$..[0]", "$.a[?(@>1)]",
         # RedisJSON 8.10's JSONPath: spacing, negation, word operators,
         # and computed expressions, which only reads answer.
         "$.a[ 0 ]", "$[?@ > 1]", "$..[?(!@.a)]", '$[?@ in [1,"x"]]', "$.a.length()", "a + 1"]
FIELDS = ["a", "b", "c", "d"]

AUTOCREATE = os.environ.get("FUZZ_JSON_AUTOCREATE")
if AUTOCREATE is not None:
    # Paths whose trailing object keys may be missing: plain chains, under
    # wildcards, filters, unions and descents, and legacy ones.
    PATHS += ["$.c.d.e", "$.a.b.c", "$.*.e", "$.*.e.f", "$..a.b", "$..b", "$.a[*].e", "$.a[0].e.f",
              "$[*].e", "$..*.e", "$['a','b'].c.d", "$['b','b'].c", "$.a[?(@.a)].e", "$..[?(@.b)].c.d",
              "a.b.c", ".c.d.e", "..a.b", "$.a[0:2].c", "$[\"x y\"].z", "$..a.a.b"]


def value(depth=0):
    r = random.random()
    if depth > 2 or r < 0.45:
        return random.choice(SCALARS)
    if r < 0.75:
        return "[" + ",".join(value(depth + 1) for _ in range(random.randint(0, 4))) + "]"
    keys = random.sample(FIELDS, random.randint(0, 3))
    return "{" + ",".join('"%s":%s' % (k, value(depth + 1)) for k in keys) + "}"


def k():
    return random.choice(KEYS)


def p():
    return random.choice(PATHS)


def get_cmd():
    cmd = ["JSON.GET", k()]
    if random.random() < 0.2:
        cmd += random.choice([["INDENT", "\t"], ["NEWLINE", "\n"], ["SPACE", " "]])
    cmd += [p() for _ in range(random.choice([0, 1, 1, 1, 2, 3]))]
    if RESP3 and random.random() < 0.4:
        cmd += ["FORMAT", random.choice(["EXPAND", "EXPAND1", "STRING"])]
    return cmd


def arrpop_cmd():
    cmd = ["JSON.ARRPOP", k()]
    if RESP3 and random.random() < 0.3:
        cmd += ["FORMAT", random.choice(["EXPAND", "EXPAND1", "STRINGS"])]
    if random.random() < 0.8:
        cmd.append(p())
        if random.random() < 0.6:
            cmd.append(random.choice(["0", "-1", "1", "5", "x"]))
    return cmd


GENS = [
    lambda: ["JSON.SET", k(), "$", value()],
    lambda: ["JSON.SET", k(), p(), value()] + random.choice([[], [], ["NX"], ["XX"], ["FORMAT", "JSON"], ["FORMAT", "STRING"], ["XX", "FORMAT", "JSON"]]),
    lambda: ["JSON.MERGE", k(), p(), value()] + random.choice([[], [], ["FORMAT", "JSON"]]),
    get_cmd, get_cmd,
    lambda: ["JSON.MGET"] + random.sample(KEYS, 2) + [p()],
    # Distinct keys: RedisJSON 8.10.3 panics (and takes Redis down) on
    # JSON.MSET j $ [[1,[3.5]]] j $..[0] '"x"', two writes to one key.
    lambda: (lambda a, b: ["JSON.MSET", a, p(), value(), b, p(), value()])(*random.sample(KEYS, 2)),
    lambda: [random.choice(["JSON.DEL", "JSON.FORGET"]), k()] + random.choice([[], [p()]]),
    lambda: [random.choice(["JSON.NUMINCRBY", "JSON.NUMMULTBY", "JSON.NUMPOWBY"]), k(), p(),
             random.choice(["1", "-2", "0.5", "1e2", "x", '"s"', "0", "2", "9223372036854775807", "18446744073709551615", "1e308"])],
    lambda: ["JSON.STRAPPEND", k()] + random.choice([[], [p()]]) + [random.choice(['"z"', '""', "1", "x"])],
    lambda: [random.choice(["JSON.STRLEN", "JSON.ARRLEN", "JSON.OBJLEN", "JSON.OBJKEYS", "JSON.TYPE", "JSON.RESP"]), k()] + random.choice([[], [p()]]),
    lambda: ["JSON.ARRAPPEND", k(), p()] + [value(2) for _ in range(random.randint(1, 2))],
    lambda: ["JSON.ARRINSERT", k(), p(), random.choice(["0", "-1", "1", "9", "x"]), value(2)],
    lambda: ["JSON.ARRINDEX", k(), p(), random.choice(SCALARS)] + random.choice([[], ["0"], ["1", "-1"], ["-2", "0"]]),
    lambda: ["JSON.ARRTRIM", k(), p(), random.choice(["0", "1", "-1", "-3"]), random.choice(["0", "2", "-1", "9"])],
    arrpop_cmd,
    lambda: [random.choice(["JSON.TOGGLE", "JSON.CLEAR"]), k()] + random.choice([[p()], [p()], []]),
]


def get_paths(cmd):
    """The paths of a JSON.GET: its arguments but the options."""
    out, skip = [], False
    for a in cmd[2:]:
        if skip:
            skip = False
        elif a in ("INDENT", "NEWLINE", "SPACE", "FORMAT"):
            skip = True
        else:
            out.append(a)
    return out


def canon(cmd, r):
    """Parses JSON text replies, so key order in multi-path JSON.GET and
    number spelling do not count; everything else compares as is."""
    if isinstance(r, bytes) and cmd[0] == "JSON.GET" and len(get_paths(cmd)) > 1:
        try:
            return ("json", json.loads(r))
        except ValueError:
            return r
    if isinstance(r, list):
        return [canon(cmd, x) for x in r]
    if isinstance(r, tuple) and r and r[0] == "map":
        return ("map", sorted((repr(canon(cmd, a)), repr(canon(cmd, b))) for a, b in r[1]))
    return r


# Replies of RedisJSON 8.10 bugs CacheStorm does not copy. When Redis gives
# one, the fuzzer copies Redis's documents to CacheStorm and goes on.
REDIS_BUGS = [
    # JSON.CLEAR of a number inside an all-float array (8.10's typed arrays).
    "ERR bad object type",
]


def half_float_close(ra, rb):
    """RedisJSON 8.10 stores an array of floats that all fit a half or
    single float as that type, so arithmetic there rounds to it (2.5 + 0.1
    is 2.599609375). CacheStorm keeps doubles: replies within that rounding
    are taken as equal."""
    try:
        a, b = json.loads(ra), json.loads(rb)
    except (TypeError, ValueError):
        return False
    a, b = (a if isinstance(a, list) else [a]), (b if isinstance(b, list) else [b])
    if len(a) != len(b):
        return False
    for x, y in zip(a, b):
        if x == y:
            continue
        if not (isinstance(x, (int, float)) and isinstance(y, (int, float))) or abs(x - y) > 1e-2 * max(abs(x), abs(y)):
            return False
    return True


def float_array(v):
    """Whether v holds a non-empty array of numbers, which RedisJSON 8.10
    may store as a typed numeric array."""
    if isinstance(v, list):
        nums = all(isinstance(x, (int, float)) and not isinstance(x, bool) for x in v)
        if v and nums:
            return True
        return any(float_array(x) for x in v)
    if isinstance(v, dict):
        return any(float_array(x) for x in v.values())
    return False


def crashes_redis(conn, cmd):
    """RedisJSON 8.10.3 crashes writing an array, an object or a string
    into a typed numeric array (JSON.SET m $ [1.5], then JSON.SET m $[*]
    [] or '"x"'): writes of anything but numbers are skipped while a
    document holds an array of numbers."""
    if cmd[0] == "JSON.NUMPOWBY" or cmd[0] in ("JSON.NUMINCRBY", "JSON.NUMMULTBY") and cmd[3] == "1e308":
        # Redis 8.12 crashes too on a result a typed array cannot hold:
        # JSON.SET x $ '{"d":[-2]}', then JSON.NUMPOWBY x $.d[0] 1e308
        # (or 0.5).
        for key in KEYS:
            doc = conn.cmd("JSON.GET", key)
            if isinstance(doc, bytes) and float_array(json.loads(doc)):
                return True
        return False
    if cmd[0] not in ("JSON.SET", "JSON.MSET", "JSON.MERGE", "JSON.ARRAPPEND", "JSON.ARRINSERT"):
        return False
    def number(a):
        try:
            return isinstance(json.loads(a), (int, float)) and a[:1] not in ("t", "f")
        except ValueError:
            return False
    if all(number(a) for a in cmd[3:] if a not in ("NX", "XX", "FORMAT", "JSON", "STRING")):
        return False
    for key in KEYS:
        doc = conn.cmd("JSON.GET", key)
        if not isinstance(doc, bytes):
            continue
        doc = json.loads(doc)
        if float_array(doc):
            return True
        # An array of numbers emptied by ARRPOP or ARRTRIM stays typed (Redis
        # 8.12 too), which only its size tells apart from an empty one.
        for path in empty_arrays(doc, "$"):
            size = conn.cmd("JSON.DEBUG", "MEMORY", key, path)
            if isinstance(size, list) and size and isinstance(size[0], int) and size[0] > 8:
                return True
    return False


def empty_arrays(v, path):
    """The paths of the empty arrays in v, in bracket notation."""
    if isinstance(v, list):
        if not v:
            yield path
        for i, x in enumerate(v):
            yield from empty_arrays(x, "%s[%d]" % (path, i))
    elif isinstance(v, dict):
        for k, x in v.items():
            yield from empty_arrays(x, "%s[%s]" % (path, json.dumps(k)))


def state(conn):
    return [conn.cmd("JSON.GET", key) for key in KEYS]


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    random.seed(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6413")))
    for c in (a, b):
        # FUZZ_DB keeps to one database of a shared server: SELECT it and
        # FLUSHDB only it.
        if os.environ.get("FUZZ_DB"):
            c.cmd("SELECT", os.environ["FUZZ_DB"])
            c.cmd("FLUSHDB")
        else:
            c.cmd("FLUSHALL")
        if RESP3:
            c.cmd("HELLO", "3")
        if AUTOCREATE is not None:
            c.cmd("CONFIG", "SET", "json-auto-create-deep-paths", "yes" if AUTOCREATE == "1" else "no")
    # FUZZ_NOTIFY compares keyspace events too (RedisJSON's json.* events
    # and the generic ones): each subscriber is drained after each command.
    subs = None
    if os.environ.get("FUZZ_NOTIFY"):
        subs = []
        db = os.environ.get("FUZZ_DB", "0")
        for c, port in ((a, os.environ.get("CACHESTORM_PORT", "6420")), (b, os.environ.get("REDIS_PORT", "6413"))):
            c.cmd("CONFIG", "SET", "notify-keyspace-events", "KEA")
            sc = df.Conn(int(port))
            sc.cmd("PSUBSCRIBE", "__keyevent@%s__:*" % db)
            subs.append(sc)

    def events():
        return [df.drain(sc) for sc in subs] if subs else [[], []]

    history = []
    for i in range(count):
        cmd = random.choice(GENS)()
        if crashes_redis(b, cmd):
            continue
        events()
        before = {key: b.cmd("JSON.GET", key) for key in KEYS if key in cmd}
        ra = a.cmd(*cmd)
        try:
            rb = b.cmd(*cmd)
        except (RuntimeError, OSError):
            print("seed", seed, "step", i, "REDIS DIED:", " ".join(cmd))
            for key, doc in before.items():
                print("  %s before:" % key, doc)
            return 2
        history.append(cmd)
        ea, eb = events()
        # Redis 8.12's JSON.CLEAR counts a value a union names twice
        # ($['b','b']) twice; CacheStorm counts it once.
        if cmd[0] == "JSON.CLEAR" and "['b','b']" in " ".join(cmd) and ra != rb:
            continue
        # RedisJSON keeps an array untyped once it held a non-number, even
        # after that element is gone (until it empties, or a restart
        # rebuilds it): integer arithmetic there overflows at the i64 limit
        # where CacheStorm, going by the content, lets an all-integer array
        # grow into a u64.
        numop = cmd[0] in ("JSON.NUMINCRBY", "JSON.NUMMULTBY", "JSON.NUMPOWBY")
        overflow = ("-", "ERR numeric overflow")
        sticky = numop and ((overflow in (ra, rb) and ra != rb) or (ra != rb and half_float_close(ra, rb)))
        # Redis 8.12 (and CacheStorm) check every ARRINSERT index before
        # inserting anywhere; 8.10 and 8.2 insert until the bad one.
        atomic_insert = cmd[0] == "JSON.ARRINSERT" and ra == rb == ("-", "ERR index out of bounds")
        if sticky or atomic_insert or (isinstance(rb, tuple) and rb[0] == "-" and rb[1] in REDIS_BUGS and ra != rb):
            for key in KEYS:
                doc = b.cmd("JSON.GET", key)
                a.cmd("DEL", key)
                if doc is not None:
                    a.cmd("JSON.SET", key, "$", doc)
            continue
        # CacheStorm keeps Redis 8.2's text for a float result that is not
        # finite; 8.10 says "ERR result is not a number", or "ERR numeric
        # overflow" inside an array of floats.
        if ra == ("-", "result is not a number") and rb in (("-", "ERR result is not a number"), ("-", "ERR numeric overflow")):
            rb = ra
        # Redis 8.12 capitalizes RedisJSON's "Err wrong static path";
        # CacheStorm keeps 8.2's text.
        if ra == ("-", "Err wrong static path") and rb == ("-", "ERR wrong static path"):
            rb = ra
        na, nb = canon(cmd, ra), canon(cmd, rb)
        what = "reply"
        if na == nb:
            na, nb = state(a), state(b)
            what = "state"
        if na == nb and ea != eb:
            na, nb, what = ea, eb, "events"
        if na != nb:
            print("seed", seed, "step", i, "DIVERGE (%s):" % what, " ".join(cmd))
            print("  cachestorm:", ra if what == "reply" else na)
            print("  redis     :", rb if what == "reply" else nb)
            for key, doc in before.items():
                print("  %s before:" % key, doc)
            for h in history[-int(os.environ.get("FUZZ_HISTORY", "8")):-1]:
                print("    prev:", " ".join(h))
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
