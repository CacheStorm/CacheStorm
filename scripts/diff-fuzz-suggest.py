"""Differential fuzzer for the auto-complete commands (FT.SUGADD, FT.SUGGET,
FT.SUGDEL, FT.SUGLEN): runs the same random sequence against CacheStorm and
Redis and stops at the first reply that differs.

    CACHESTORM_PORT=6420 REDIS_PORT=6412 python3 scripts/diff-fuzz-suggest.py SEED COUNT

Both servers are flushed first. The strings mix ASCII, accented and CJK
words, words that fold to other lengths (İ, ß) and strings at the trie's
length limits; scores include hex, denormals, infinities, NaN and numbers
Redis refuses.

TRIM is not sent: when it trims, Redis 8.2's Trie_Search frees result
entries past the vector's new end through uninitialized pointers, which
corrupts its heap, and Redis crashes a few commands later. A MAX above a
few thousand is not sent either: Redis allocates a heap of that size and
dies of it.

FT.SUGGET differs in ways CacheStorm keeps on purpose, which matches()
allows for: equal scores come in alphabetical order (Redis' order is its
heap's), FUZZY finds every string within an edit of the prefix (Redis misses
some), and scores below -2^31 or hidden behind a better one with a MAX are
given (Redis drops them). So Redis' suggestions must be among CacheStorm's,
with the same scores and payloads, and CacheStorm's scores never worse. A
string deleted and added again gets its old payload back in Redis, not in
CacheStorm. Replies with a NaN score, which has no order, are not compared.
"""
import importlib.util
import os
import random
import sys

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

WORDS = ["h" * 199, "h" * 200, "hellothere", "helloworld", "hellx", "hallo", "hella", "helo", "hlelo", "heplo",
         "hel", "HELLO", "Help", "hello", "help", "helium", "hell", "he", "world", "wor", "word", "wörld",
         "Hello World", "hel lo", "café", "cafe", "CAFÉ", "a", "ab", "abc", "abcd", "x-y", "x y", "", "ü",
         "İstanbul", "istanbul", "ß", "straße", "日本", "日本語", "héllo", "hÉllo"]
PREFIXES = WORDS[2:] + ["h", "w", "c", "ca", "x", "i", "İ", "s", "st", "日"]
SCORES = ["0x10", "1e-400", "4e-320", " 1", "1 ", "1", "0", "2.5", "-1", "1e3", "abc", "", "inf", "-inf",
          "0.0001", "+3", "1e400", "nan"]
MAXES = ["1", "2", "5", "0", "-1", "x", "100", "3", "10", "+2", "2.0", "2.5", "0x3", "1e1", "0.5", " 2", "inf",
         "1e30", "4294967296"]
MISC = [["SET", "s2", "str"], ["DEL", "s2"], ["FT.SUGADD", "s1"], ["FT.SUGGET", "s1"],
        ["FT.SUGDEL", "s1", "a", "b"], ["FT.SUGLEN", "s1", "x"]]


def command(r):
    k = r.choice(["s1", "s2"])
    x = r.random()
    if x < 0.45:
        a = ["FT.SUGADD", k, r.choice(WORDS), r.choice(SCORES)]
        if r.random() < 0.3:
            a.append("INCR")
        if r.random() < 0.3:
            a += ["PAYLOAD", r.choice(["p", "", "pp"])]
        if r.random() < 0.05:
            a.append(r.choice(["BOGUS", "INCR", "PAYLOAD"]))
        return a
    if x < 0.55:
        return ["FT.SUGDEL", k, r.choice(WORDS)]
    if x < 0.6:
        return ["FT.SUGLEN", k]
    if x < 0.62:
        return list(r.choice(MISC))
    prefix = r.choice(PREFIXES)
    opts = ["WITHSCORES"]
    if prefix and r.random() < 0.4:
        opts.append("FUZZY")
    if r.random() < 0.4:
        opts.append("WITHPAYLOADS")
    if r.random() < 0.4:
        opts += ["MAX", r.choice(MAXES)]
    if r.random() < 0.15:
        opts.append(r.choice(["OPTIMIZE", "BOGUS"]))
    if r.random() < 0.2:
        r.shuffle(opts)
    return ["FT.SUGGET", k, prefix] + opts


def matches(cmd, a, b):
    if a == b:
        return True
    if cmd[0] != "FT.SUGGET" or not isinstance(a, list) or not isinstance(b, list) or len(a) < len(b):
        return False
    width = 3 if "WITHPAYLOADS" in cmd else 2
    a, b = ([x[i:i + width] for i in range(0, len(x), width)] for x in (a, b))
    scores = [[float(row[1]) for row in x] for x in (a, b)]
    if any(x != x for x in scores[0] + scores[1]):
        return True
    if any(x < y for x, y in zip(*scores)):
        return False
    ours = {row[0]: row for row in a}
    most = cmd[cmd.index("MAX") + 1] if "MAX" in cmd else "5"
    full = len(a) < (float.fromhex(most) if "x" in most else int(float(most)))
    return all(ours[row[0]] in (row, row[:2] + [None]) if row[0] in ours else not full and float(row[1]) <= scores[0][-1] for row in b)


def main():
    seed, count = int(sys.argv[1]), int(sys.argv[2])
    r = random.Random(seed)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6420")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6412")))
    for c in (a, b):
        c.cmd("FLUSHALL")
    history = []
    for i in range(count):
        cmd = command(r)
        history.append(cmd)
        ra, rb = a.cmd(*cmd), b.cmd(*cmd)
        if not matches(cmd, ra, rb):
            print("seed", seed, "step", i, "DIVERGE:", cmd)
            print("  cachestorm:", ra)
            print("  redis     :", rb)
            for h in history[-6:-1]:
                print("    prev:", h)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
