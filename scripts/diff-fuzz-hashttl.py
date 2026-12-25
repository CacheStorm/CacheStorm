#!/usr/bin/env python3
"""Differential fuzz of hash field expiry against Redis 8.12.

Usage: CACHESTORM_PORT=.. REDIS_PORT=.. diff-fuzz-hashttl.py [SEED] [STEPS]

Random HEXPIRE, HTTL, HPERSIST, HGETEX and HSETEX commands mixed with the
other hash commands run on both servers, which are flushed first. After each
one the replies, the hash, its expiries and its encoding are compared, and
the keyspace events of the whole run at the end. Times are absolute and far,
past, or 25 ms ahead and then waited out, so nothing depends on the clocks.
Active expiry runs only then: CacheStorm treats an expired field as gone,
while Redis counts it in HLEN, HDEL and HEXPIRE until something removes it.
Redis needs --enable-debug-command yes.
"""
import importlib.util
import os
import random
import re
import socket
import sys
import time

spec = importlib.util.spec_from_file_location("df", os.path.join(os.path.dirname(os.path.abspath(__file__)), "diff-fuzz.py"))
df = importlib.util.module_from_spec(spec)
spec.loader.exec_module(df)

FAR = 4000000000000
KEYS = ["h1", "h2", "h3"]


class Gen:
    def __init__(self, seed):
        self.r = random.Random(seed)
        self.fields = [f"f{i}" for i in range(self.r.choice([4, 12, 200]))]
        self.short = False

    def time(self):
        """(absolute?, milliseconds or seconds as wanted by PXAT)"""
        x = self.r.random()
        if x < 0.12:
            return self.r.choice([0, 1, 1000])
        if x < 0.22:
            self.short = True
            return int(time.time() * 1000) + 25
        return FAR + 1000 * self.r.randrange(6)

    def names(self):
        n = self.r.choice([1, 1, 2, 3, 40]) if len(self.fields) > 40 else self.r.choice([1, 1, 2, 3])
        return [self.r.choice(self.fields) for _ in range(n)]

    def around(self, block, options):
        """The block and the options in any order."""
        groups = [block] + [o for o in options if o]
        if self.r.random() < 0.3:
            self.r.shuffle(groups)
        else:
            groups = groups[1:] + groups[:1]
        return [t for g in groups for t in g]

    def command(self):
        r, k, f = self.r, self.r.choice(KEYS), self.names()
        block = ["FIELDS", len(f), *f]
        pairs = [t for x in f for t in (x, r.choice(["1", "2", "v", "w" * 70 if r.random() < 0.02 else "x"]))]
        op = r.randrange(16)
        if op < 4:
            cond = r.choice([None, None, ["NX"], ["XX"], ["GT"], ["LT"]])
            at = self.time()
            if at % 1000 == 0 and r.random() < 0.3:
                return ["HEXPIREAT", k, at // 1000, *self.around(block, [cond])]
            return ["HPEXPIREAT", k, at, *self.around(block, [cond])]
        if op < 7:
            opt = r.choice([None, ["KEEPTTL"], ["PXAT", self.time()], ["PXAT", self.time()]])
            return ["HSETEX", k, *self.around(["FIELDS", len(f), *pairs], [r.choice([None, None, ["FNX"], ["FXX"]]), opt])]
        if op < 9:
            return ["HGETEX", k, *self.around(block, [r.choice([None, ["PERSIST"], ["PXAT", self.time()]])])]
        return r.choice([
            ["HPERSIST", k, *block], ["HPERSIST", k, *block], ["HPEXPIRETIME", k, *block], ["HEXPIRETIME", k, *block],
            ["HSET", k, *pairs], ["HSET", k, *pairs], ["HDEL", k, *f], ["HGETDEL", k, *block], ["HSETNX", k, *pairs[:2]],
            ["HINCRBY", k, "n", 1], ["HMGET", k, *f], ["HGET", k, f[0]], ["HEXISTS", k, f[0]], ["HSTRLEN", k, f[0]],
            ["HLEN", k], ["COPY", k, r.choice(KEYS)], ["RENAME", k, r.choice(KEYS)], ["DEL", k],
        ])


def state(c, fields):
    out = []
    for k in KEYS:
        enc = c.cmd("OBJECT", "ENCODING", k)
        all_ = c.cmd("HGETALL", k)
        if enc == b"hashtable":
            all_ = sorted(zip(all_[::2], all_[1::2]))
        out.append((enc, all_, c.cmd("HPEXPIRETIME", k, "FIELDS", len(fields), *fields)))
    return out


def reap(c):
    """Lets active expiry remove the expired fields."""
    c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "1")
    end = time.time() + 5
    while any(c.cmd("HLEN", k) != len(c.cmd("HKEYS", k)) for k in KEYS) and time.time() < end:
        time.sleep(0.005)
    c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "0")


def events(c):
    """The events received so far. The fields of one hexpired event are sorted:
    those that expire at the same time come in no order that matters."""
    c.s.settimeout(0.3)
    data = b""
    try:
        while chunk := c.s.recv(1 << 16):
            data += chunk
    except socket.timeout:
        pass
    return re.sub(rb"(hexpired\r\n\$\d+\r\n(?:\d+:h\d\|)?)(\d+:f[^\r]*)", lambda m: m[1] + b",".join(sorted(m[2].split(b","))), data)


def main():
    seed = int(sys.argv[1]) if len(sys.argv) > 1 else 1
    steps = int(sys.argv[2]) if len(sys.argv) > 2 else 500
    ports = [int(os.environ["CACHESTORM_PORT"]), int(os.environ["REDIS_PORT"])]
    conns, subs, g, history = [df.Conn(p) for p in ports], [], Gen(seed), []
    for p, c in zip(ports, conns):
        c.cmd("FLUSHALL")
        c.cmd("DEBUG", "SET-ACTIVE-EXPIRE", "0")
        c.cmd("CONFIG", "SET", "notify-keyspace-events", "KEAT")
        sub = df.Conn(p)
        sub.cmd("PSUBSCRIBE", "__*__:*")
        subs.append(sub)
    for i in range(steps):
        g.short = False
        args = [str(a) for a in g.command()]
        history.append(" ".join(args)[:200])
        got = [c.cmd(*args) for c in conns]
        if g.short:
            time.sleep(0.03)
            for c in conns:
                reap(c)
        after = [state(c, g.fields + ["n"]) for c in conns]
        if got[0] != got[1] or after[0] != after[1]:
            print(f"DIFF seed {seed} step {i}: {history[-1]}\n  replies {got[0]!r:.300}\n          {got[1]!r:.300}")
            for k, a, b in zip(KEYS, *after):
                if a != b:
                    print(f"  {k}: {a!r:.900}\n      {b!r:.900}")
            print("  before:", *history[-9:-1], sep="\n    ")
            sys.exit(1)
    heard = [events(s) for s in subs]
    if heard[0] != heard[1]:
        at = next((i for i, (a, b) in enumerate(zip(*heard)) if a != b), min(map(len, heard)))
        print(f"DIFF seed {seed} events at byte {at}\n  {heard[0][max(0, at - 300):at + 120]!r}\n  {heard[1][max(0, at - 300):at + 120]!r}")
        sys.exit(1)
    print(f"seed {seed}: ok {steps} steps")


main()
