"""Differential fuzzer for set member expiration (Redis 8.12): runs the same
random sequence of set commands with member TTLs against CacheStorm and Redis
8.12 and stops at the first reply or state that differs.

    CACHESTORM_PORT=6424 REDIS_PORT=6417 python3 scripts/diff-fuzz-setttl.py SEED COUNT

Both servers are flushed first. Every few steps, and at the end, the state of
every key is compared: type, SCARD, encoding, members (in order unless the
set is a hash table), each member's SPEXPIRETIME and DEBUG DIGEST-VALUE.
FUZZ_NOTIFY=1 compares the keyspace and subkey notifications too, and
FUZZ_RESP3=1 speaks RESP3 to both.

Time is what makes two servers diverge, so the generator keeps it out of
the way:
- Times that decide anything are absolute (SPEXPIREAT, PXAT ...), computed
  here. A relative time (SPEXPIRE, EX ...) is 0 (delete) or an hour or more,
  different for every command, and never used with GT or LT.
- No command is sent within a few milliseconds of a short expiry it set,
  where one server would still see the member and the other not.
- Active expiry is off on both, so only the commands remove expired members,
  the same way on both. Now and then it is turned on for a while and turned
  off again at a moment no member expired shortly before, so both servers
  removed the same members.
"""
import importlib.util
import os
import random
import sys
import time

_spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(df)

KEYS = ["s1", "s2", "s3", "s4"]
MEMBERS = ["a", "b", "c", "d", "e", "1", "2", "3", "10", "-7", "x" * 70]
NOTIFY = bool(os.environ.get("FUZZ_NOTIFY"))
RESP3 = bool(os.environ.get("FUZZ_RESP3"))
FAR = 1800 * 1000
EVERY = int(os.environ.get("FUZZ_STATE_EVERY", "25"))  # a time farther than this from now came from a relative command


def now_ms():
    return int(time.time() * 1000)


class Gen:
    def __init__(self, rnd):
        self.r = rnd
        self.danger = []  # absolute short expiries set so far
        self.recent = []  # absolute times to reuse, for ties
        self.far = now_ms() + 10_000_000
        self.rel = set()

    def key(self):
        return self.r.choice(KEYS)

    def members(self, lo=1, hi=4):
        return [self.r.choice(MEMBERS) for _ in range(self.r.randint(lo, hi))]

    def abs_ms(self):
        r = self.r.random()
        if r < 0.25 and self.recent:
            return self.r.choice(self.recent)
        if r < 0.6:
            t = now_ms() + self.r.choice([20, 50, 80, 120, 200, 300, 500])
            self.danger.append(t)
        elif r < 0.85:
            t = self.far + self.r.randint(0, 5) * 1000
        else:
            t = self.r.choice([1, now_ms() - 5000, now_ms() - 1])
        self.recent = (self.recent + [t])[-6:]
        return t

    def abs_s(self):
        r = self.r.random()
        if r < 0.4:
            s = now_ms() // 1000 + self.r.randint(1, 2)
            self.danger.append(s * 1000)
        elif r < 0.8:
            s = self.far // 1000 + self.r.randint(0, 5)
        else:
            s = self.r.choice([1, now_ms() // 1000 - 10])
        return s

    def rel_val(self, unit_ms):
        """0, or an hour or more, different for every command."""
        if self.r.random() < 0.2:
            return 0
        while True:
            v = self.r.randint(3600, 4600)
            if v not in self.rel:
                self.rel.add(v)
                return v * 1000 // unit_ms

    def expiry_opt(self):
        """A SADDEX expiry option: (tokens, relative?)."""
        k = self.r.choice(["EX", "PX", "EXAT", "PXAT", "PXAT", "PXAT", "KEEPTTL", None, None])
        if k is None:
            return []
        if k == "KEEPTTL":
            return ["KEEPTTL"]
        if k == "EX":
            return ["EX", str(self.rel_val(1000))]
        if k == "PX":
            return ["PX", str(self.rel_val(1))]
        if k == "EXAT":
            return ["EXAT", str(self.abs_s())]
        return ["PXAT", str(self.abs_ms())]

    def gen(self):
        r = self.r
        k = self.key()
        op = r.choices(
            ["sadd", "srem", "saddex", "sexpire", "sttl", "spersist", "smembers", "scard", "sismember",
             "smismember", "sscan", "setop", "setcard", "store", "smove", "spop", "srandmember", "sort",
             "enc", "digest", "del", "bigsadd", "wait", "multi"],
            [10, 4, 12, 14, 6, 4, 4, 3, 4, 3, 2, 3, 2, 4, 4, 3, 3, 1, 2, 1, 1, 1, 2, 2])[0]
        if op == "sadd":
            return ["SADD", k] + self.members()
        if op == "bigsadd":
            return ["SADD", k] + ["n%d" % i for i in range(r.choice([5, 130]))]
        if op == "srem":
            return ["SREM", k] + self.members()
        if op == "saddex":
            ms = self.members()
            groups = [[r.choice(["MNX", "MXX"])]] if r.random() < 0.3 else []
            if exp := self.expiry_opt():
                groups.append(exp)
            groups.append(["MEMBERS", str(len(ms))] + ms)
            r.shuffle(groups)
            return ["SADDEX", k] + [t for grp in groups for t in grp]
        if op == "sexpire":
            ms = self.members()
            form = r.choice(["SPEXPIREAT", "SPEXPIREAT", "SEXPIREAT", "SPEXPIRE", "SEXPIRE"])
            if form == "SPEXPIREAT":
                t = self.abs_ms()
            elif form == "SEXPIREAT":
                t = self.abs_s()
            else:
                t = self.rel_val(1 if form == "SPEXPIRE" else 1000)
            conds = ["NX", "XX"] + (["GT", "LT"] if form.endswith("AT") else [])
            cond = [r.choice(conds)] if r.random() < 0.4 else []
            block = ["MEMBERS", str(len(ms))] + ms
            if r.random() < 0.5:
                return [form, k, str(t)] + cond + block
            return [form, k, str(t)] + block + cond
        if op == "sttl":
            ms = self.members()
            return [r.choice(["STTL", "SPTTL", "SEXPIRETIME", "SPEXPIRETIME"]), k, "MEMBERS", str(len(ms))] + ms
        if op == "spersist":
            ms = self.members()
            return ["SPERSIST", k, "MEMBERS", str(len(ms))] + ms
        if op == "smembers":
            return ["SMEMBERS", k]
        if op == "scard":
            return [r.choice(["SCARD", "EXISTS", "TYPE"]), k]
        if op == "sismember":
            return ["SISMEMBER", k, r.choice(MEMBERS)]
        if op == "smismember":
            return ["SMISMEMBER", k] + self.members()
        if op == "sscan":
            return ["SSCAN", k, "0"] + (["MATCH", r.choice(["*", "a*", "n*", "?"])] if r.random() < 0.3 else [])
        if op == "setop":
            return [r.choice(["SINTER", "SUNION", "SDIFF"])] + [self.key() for _ in range(r.randint(1, 3))]
        if op == "setcard":
            ks = [self.key() for _ in range(r.randint(1, 3))]
            out = [r.choice(["SINTERCARD", "SUNIONCARD", "SDIFFCARD"]), str(len(ks))] + ks
            if r.random() < 0.3:
                out += ["LIMIT", str(r.randint(0, 3))]
            return out
        if op == "store":
            return [r.choice(["SINTERSTORE", "SUNIONSTORE", "SDIFFSTORE"]), self.key()] + [self.key() for _ in range(r.randint(1, 3))]
        if op == "smove":
            return ["SMOVE", k, self.key(), r.choice(MEMBERS)]
        if op == "spop":
            return ["SPOP*", k]
        if op == "srandmember":
            return ["SRANDMEMBER*", k]
        if op == "sort":
            return ["SORT", k, "ALPHA"]
        if op == "enc":
            return ["OBJECT", "ENCODING", k]
        if op == "digest":
            return ["DEBUG", "DIGEST-VALUE", k]
        if op == "del":
            return ["DEL", k]
        if op == "wait":
            return ["!wait", str(r.choice([0.03, 0.1, 0.25]))]
        return ["!multi"]

    def settle(self, ahead=5):
        """Waits while a short expiry is within a few ms of now, or of the
        next ahead ms."""
        while True:
            n = now_ms()
            self.danger = [t for t in self.danger if t > n - 1000]
            near = [t for t in self.danger if t - ahead <= n <= t + 5]
            if not near:
                return
            time.sleep((max(near) + 6 - n) / 1000)


def unordered(reply):
    if isinstance(reply, list):
        return sorted(reply, key=repr)
    if isinstance(reply, tuple) and reply and reply[0] == "set":
        return ("set", sorted(reply[1], key=repr))
    return reply


def items(reply):
    if isinstance(reply, tuple) and reply and reply[0] == "set":
        return reply[1]
    return reply


def close_ttls(a, b, tol, unit=0):
    """Integer lists equal within tol. With unit (1 for milliseconds, 1000
    for seconds) the values are absolute times, and only those that came from
    a relative command, an hour or more away, may differ."""
    if not (isinstance(a, list) and isinstance(b, list) and len(a) == len(b)):
        return a == b
    for x, y in zip(a, b):
        if x == y:
            continue
        if not (isinstance(x, int) and isinstance(y, int)) or abs(x - y) > tol:
            return False
        if unit and min(x, y) * unit < now_ms() + FAR:
            return False
    return True


def subkey_list(payload):
    """Parses <len>:<subkey>[,<len>:<subkey>...]."""
    out, i = [], 0
    while i < len(payload):
        j = payload.index(b":", i)
        n = int(payload[i:j])
        out.append(payload[j + 1:j + 1 + n])
        i = j + 2 + n
    return out


def split_notification(channel, payload):
    """Returns (head, subkeys) of a subkey channel message, subkeys None for
    the others."""
    if channel.startswith(b"__subkeyspace@") and not channel.startswith(b"__subkeyspaceitem@") and not channel.startswith(b"__subkeyspaceevent@"):
        ev, rest = payload.split(b"|", 1)
        return (channel, ev), subkey_list(rest)
    if channel.startswith(b"__subkeyevent@"):
        j = payload.index(b":")
        n = int(payload[:j])
        return (channel, payload[:j + 1 + n]), subkey_list(payload[j + 2 + n:])
    if channel.startswith(b"__subkeyspaceevent@"):
        return (channel,), subkey_list(payload)
    return (channel, payload), None


def notifications_unordered(msgs):
    """The messages in any order, each subkey list in any order: for a set
    whose order came from a hash table."""
    out = []
    for ch, pl in msgs:
        head, subs = split_notification(ch, pl)
        out.append((head, tuple(sorted(subs)) if subs is not None else None))
    return sorted(out, key=repr)


def notifications_flat(msgs):
    """What was announced, however it was batched: active expiry may remove
    the members of a set in one go or in several."""
    out = set()
    for ch, pl in msgs:
        head, subs = split_notification(ch, pl)
        if subs is None:
            out.add(head)
        else:
            out.update((head, sk) for sk in subs)
    return sorted(out, key=repr)


# Keys whose member order came from iterating a hash table: Redis walks its
# dict, CacheStorm a Go map, so the order of such a set is compared sorted.
TAINTED = set()


def state(c, keys):
    out = {}
    for k in keys:
        t = c.cmd("TYPE", k)
        if t != ("+", "set"):
            out[k] = (t,)
            TAINTED.discard(k)
            continue
        enc = c.cmd("OBJECT", "ENCODING", k)
        mem = items(c.cmd("SMEMBERS", k))
        if enc == b"hashtable" or k in TAINTED:
            mem = sorted(mem)
        ttl = c.cmd("SPEXPIRETIME", k, "MEMBERS", str(len(mem)), *mem) if mem else []
        out[k] = (c.cmd("SCARD", k), enc, mem, ttl, c.cmd("DEBUG", "DIGEST-VALUE", k))
    return out


def same_state(sa, sb):
    for k in sa:
        a, b = sa[k], sb.get(k)
        if a == b:
            continue
        if len(a) == 5 and b and len(b) == 5 and a[:3] == b[:3] and a[4] == b[4] and close_ttls(a[3], b[3], 20, 1):
            continue
        return k
    return None


def main():
    seed = int(sys.argv[1])
    count = int(sys.argv[2]) if len(sys.argv) > 2 else 500
    rnd = random.Random(seed)
    g = Gen(rnd)
    a = df.Conn(int(os.environ.get("CACHESTORM_PORT", "6424")))
    b = df.Conn(int(os.environ.get("REDIS_PORT", "6417")))
    for c in (a, b):
        if RESP3:
            c.cmd("HELLO", "3")
        c.cmd("FLUSHALL")
        c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "0")
        c.cmd("CONFIG", "SET", "notify-keyspace-events", "KEASTIV" if NOTIFY else "")
    subs = None
    if NOTIFY:
        subs = []
        for port in (os.environ.get("CACHESTORM_PORT", "6424"), os.environ.get("REDIS_PORT", "6417")):
            sc = df.Conn(int(port))
            sc.cmd("PSUBSCRIBE", "__key*__:*")
            sc.cmd("PSUBSCRIBE", "__sub*__:*")
            subs.append(sc)
    history = []

    def fail(why, *detail):
        print("seed", seed, "DIFF at step", len(history), ":", why)
        for line in history[-int(os.environ.get("FUZZ_HISTORY", "25")):]:
            print("   ", line)
        for d in detail:
            print("  ", d)
        sys.exit(1)

    def run(cmd):
        g.settle()
        ra, rb = a.cmd(*cmd), b.cmd(*cmd)
        history.append(" ".join(cmd) + "  ->  " + repr(ra)[:200])
        return ra, rb

    def compare(cmd, ra, rb, queued=False):
        name = cmd[0].upper()
        if name in ("SUNION", "SDIFF", "SINTER"):
            ok = unordered(ra) == unordered(rb)
        elif name == "SSCAN":
            ok = unordered(ra[1]) == unordered(rb[1]) if isinstance(ra, list) and isinstance(rb, list) else ra == rb
        elif name == "SPTTL":
            ok = close_ttls(ra, rb, 10)
        elif name == "STTL":
            ok = close_ttls(ra, rb, 1)
        elif name == "SPEXPIRETIME":
            ok = close_ttls(ra, rb, 20, 1)
        elif name == "SEXPIRETIME":
            ok = close_ttls(ra, rb, 1, 1000)
        elif name == "SMEMBERS":
            # Queued, the set may have changed encoding since.
            ok = ra == rb or (unordered(ra) == unordered(rb) and (queued or cmd[1] in TAINTED or a.cmd("OBJECT", "ENCODING", cmd[1]) == b"hashtable"))
        else:
            ok = ra == rb
        if not ok:
            fail("reply", "cs: %r" % (ra,), "rd: %r" % (rb,))

    def check_notify(mode=None):
        if subs is None:
            return
        na, nb = df.drain(subs[0]), df.drain(subs[1])
        if mode == "active":
            na, nb = notifications_flat(na), notifications_flat(nb)
        elif mode == "unordered":
            na, nb = notifications_unordered(na), notifications_unordered(nb)
        if na != nb:
            fail("notifications", "cs: %r" % (na,), "rd: %r" % (nb,))

    def active_phase():
        for c in (a, b):
            c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "1")
        time.sleep(0.35)
        while True:
            n = now_ms()
            if not [t for t in g.danger if n - 300 <= t <= n + 5]:
                break
            time.sleep(0.02)
        for c in (a, b):
            c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "0")
        history.append("(active expiry for a while)")
        check_notify("active")

    keys = KEYS
    for step in range(count):
        cmd = g.gen()
        # Lazy expiry removes the members of a set whose order came from a
        # hash table in that order.
        nmode = "unordered" if TAINTED else None
        if cmd[0] == "!wait":
            time.sleep(float(cmd[1]))
            history.append("(wait %s)" % cmd[1])
            if rnd.random() < 0.3:
                active_phase()
            continue
        if cmd[0] == "!multi":
            g.settle()
            sub = [g.gen() for _ in range(rnd.randint(1, 3))]
            sub = [c for c in sub if not c[0].startswith("!") and not c[0].endswith("*") and c[0] != "SSCAN"]
            for c in sub:
                if c[0].endswith("STORE"):
                    if any(a.cmd("OBJECT", "ENCODING", src) == b"hashtable" or src in TAINTED for src in c[2:]):
                        TAINTED.add(c[1])
                    else:
                        TAINTED.discard(c[1])
            nmode = "unordered" if TAINTED else None
            for c in (a, b):
                c.cmd("MULTI")
                for s in sub:
                    c.cmd(*s)
            ra, rb = run(["EXEC"])
            history[-1] = "MULTI; " + "; ".join(" ".join(s) for s in sub) + "; EXEC -> " + repr(ra)[:200]
            if not isinstance(ra, list) or not isinstance(rb, list) or len(ra) != len(rb):
                if ra != rb:
                    fail("exec", "cs: %r" % (ra,), "rd: %r" % (rb,))
            else:
                for s, x, y in zip(sub, ra, rb):
                    compare(s, x, y, True)
            check_notify(nmode)
            continue
        if cmd[0] == "SPOP*":
            # Only what is deterministic: all the members, or the count 0.
            card = a.cmd("SCARD", cmd[1])
            n = card + rnd.randint(0, 2) if isinstance(card, int) and rnd.random() < 0.8 else 0
            cmd = ["SPOP", cmd[1], str(n)] if rnd.random() < 0.9 or card != 1 else ["SPOP", cmd[1]]
            ra, rb = run(cmd)
            if unordered(items(ra)) != unordered(items(rb)):
                fail("reply", "cs: %r" % (ra,), "rd: %r" % (rb,))
            check_notify(nmode)
            continue
        if cmd[0] == "SRANDMEMBER*":
            card = a.cmd("SCARD", cmd[1])
            card = card if isinstance(card, int) else 0
            n = rnd.choice([card, card + 1, 0, -card - 1, 1])
            ra, rb = run(["SRANDMEMBER", cmd[1], str(n)])
            if n >= card or n == 0:
                ok = unordered(ra) == unordered(rb)
            else:
                ok = isinstance(ra, list) and isinstance(rb, list) and len(ra) == len(rb)
            if not ok:
                fail("reply", "cs: %r" % (ra,), "rd: %r" % (rb,))
            check_notify(nmode)
            continue
        if cmd[0] == "SSCAN":
            # A whole iteration: the cursors of a hash table differ.
            ra, rb = run(cmd)
            if isinstance(ra, list) and isinstance(rb, list) and (ra[0] != b"0" or rb[0] != b"0"):
                got = []
                for c, first in ((a, ra), (b, rb)):
                    seen, cur = list(first[1]), first[0]
                    while cur != b"0":
                        rep = c.cmd("SSCAN", cmd[1], cur, *cmd[3:])
                        seen += rep[1]
                        cur = rep[0]
                    got.append(sorted(set(seen)))
                ok = got[0] == got[1]
            elif cmd[1] in TAINTED or a.cmd("OBJECT", "ENCODING", cmd[1]) == b"hashtable":
                ok = unordered(ra[1]) == unordered(rb[1]) if isinstance(ra, list) and isinstance(rb, list) else ra == rb
            else:
                ok = ra == rb
            if not ok:
                fail("reply", "cs: %r" % (ra,), "rd: %r" % (rb,))
            check_notify(nmode)
            continue
        if cmd[0].endswith("STORE"):
            if any(a.cmd("OBJECT", "ENCODING", src) == b"hashtable" or src in TAINTED for src in cmd[2:]):
                TAINTED.add(cmd[1])
            else:
                TAINTED.discard(cmd[1])
        ra, rb = run(cmd)
        compare(cmd, ra, rb)
        check_notify(nmode)
        if step % EVERY == EVERY - 1:
            g.settle(80)
            sa, sb = state(a, keys), state(b, keys)
            k = same_state(sa, sb)
            if k is not None:
                fail("state of " + k, "cs: %r" % (sa[k],), "rd: %r" % (sb.get(k),))
            check_notify()
    active_phase()
    g.settle(80)
    sa, sb = state(a, keys), state(b, keys)
    k = same_state(sa, sb)
    if k is not None:
        fail("final state of " + k, "cs: %r" % (sa[k],), "rd: %r" % (sb.get(k),))
    for c in (a, b):
        c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "1")
        c.cmd("CONFIG", "SET", "notify-keyspace-events", "")
    print("seed", seed, "ok", count, "steps")


if __name__ == "__main__":
    main()
