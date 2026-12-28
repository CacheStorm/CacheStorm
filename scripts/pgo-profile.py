#!/usr/bin/env python3
"""Collect the profile the Go compiler optimizes the server with.

    scripts/pgo-profile.py [SECONDS]

Builds the server, starts it on two free ports, runs a mix of common commands against it
(short and long pipelines, hot and spread keys, JSON and search) and writes
cmd/cachestorm/default.pgo, which `go build ./cmd/cachestorm` uses by itself.
Run it again after large changes to the command path; an old profile is never
wrong, only less useful.
"""
import multiprocessing as mp
import os
import random
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, "cmd", "cachestorm", "default.pgo")
WORDS = ["w%d" % i for i in range(400)]


def enc(*args):
    parts = [str(a).encode() for a in args]
    return b"*%d\r\n" % len(parts) + b"".join(b"$%d\r\n%s\r\n" % (len(p), p) for p in parts)


def core(rng, keys):
    k, m, v = rng.randrange(keys), rng.randrange(200), "x" * rng.choice([3, 16, 64, 200])
    return enc(*rng.choice([
        ("GET", f"s:{k}"), ("GET", f"s:{k}"), ("GET", f"s:{k}"), ("SET", f"s:{k}", v), ("SET", f"s:{k}", v),
        ("SET", f"s:{k}", v, "EX", 100), ("INCR", f"n:{k}"), ("INCRBY", f"n:{k}", 7), ("EXISTS", f"s:{k}"),
        ("DEL", f"d:{k}"), ("EXPIRE", f"s:{k}", 100), ("TTL", f"s:{k}"), ("MGET", f"s:{k}", f"s:{m}", f"n:{k}"),
        ("HSET", f"h:{k}", f"f{m}", v), ("HGET", f"h:{k}", f"f{m}"), ("HGETALL", f"h:{k % 50}x"), ("HINCRBY", f"hn:{k}", f"f{m}", 1),
        ("LPUSH", f"l:{k}", v), ("RPUSH", f"l:{k}", v), ("LPOP", f"l:{k}"), ("RPOP", f"l:{k}"), ("LRANGE", f"l:{k}", 0, 9),
        ("SADD", f"t:{k}", m), ("SADD", f"t:{k}", f"m{m}"), ("SISMEMBER", f"t:{k}", m), ("SREM", f"t:{k}", m),
        ("ZADD", f"z:{k}", m, f"m{m}"), ("ZINCRBY", f"z:{k}", 1, f"m{m}"), ("ZRANGE", f"z:{k}", 0, 9), ("ZSCORE", f"z:{k}", f"m{m}"),
        ("SET", f"g:{k}", v, "TAGS", f"tag{m}"), ("PING",),
    ]))


def documents(rng, _):
    d, w = rng.randrange(3000), lambda: rng.choice(WORDS)
    return enc(*rng.choice([
        ("HSET", f"doc:{d}", "t", " ".join(w() for _ in range(30)), "n", d, "g", d % 9),
        ("FT.SEARCH", "ix", w()), ("FT.SEARCH", "ix", f"{w()} | {w()}"), ("FT.SEARCH", "ix", f"@n:[{d} {d + 100}]", "SORTBY", "n"),
        ("FT.AGGREGATE", "ix", "*", "GROUPBY", 1, "@g", "REDUCE", "AVG", 1, "@n"),
        ("JSON.SET", f"j:{d}", "$", '{"a":%d,"b":["x","y",{"c":1.5}],"d":"text"}' % d), ("JSON.GET", f"j:{d}", "$.b[2].c"),
        ("JSON.NUMINCRBY", f"j:{d}", "$.a", 1),
    ]))


def client(port, seed, make, keys, pipeline, until):
    rng = random.Random(seed)
    sock = socket.create_connection(("127.0.0.1", port))
    mark = enc("ECHO", "end-of-batch")
    want = b"$12\r\nend-of-batch\r\n"
    batches = [b"".join(make(rng, keys) for _ in range(pipeline)) + mark for _ in range(600)]
    while time.time() < until:
        for b in batches:
            sock.sendall(b)
            tail = b""
            while not tail.endswith(want):
                got = sock.recv(1 << 20)
                if not got:
                    sys.exit("the server closed the connection")
                tail = (tail + got)[-len(want):]


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def main():
    seconds = int(sys.argv[1]) if len(sys.argv) > 1 else 30
    port, http = free_port(), free_port()
    with tempfile.TemporaryDirectory() as tmp:
        # Built and run in the temporary directory, with -trimpath: the
        # profile names the files, and it is published with the sources.
        binary = os.path.join(tmp, "cachestorm")
        subprocess.run(["go", "build", "-trimpath", "-pgo=off", "-o", binary, "./cmd/cachestorm"], cwd=ROOT, check=True)
        config = os.path.join(tmp, "c.yaml")
        with open(config, "w") as f:
            f.write(f"server:\n  bind: 127.0.0.1\n  port: {port}\nhttp:\n  enabled: true\n  port: {http}\n")
        server = subprocess.Popen([binary, "-config", config], cwd=tmp, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                try:
                    setup = socket.create_connection(("127.0.0.1", port))
                    break
                except OSError:
                    time.sleep(0.1)
            setup.sendall(enc("FT.CREATE", "ix", "PREFIX", 1, "doc:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE", "g", "TAG"))
            if not setup.recv(100).startswith(b"+OK"):
                sys.exit("FT.CREATE failed")
            until = time.time() + seconds + 4
            ctx = mp.get_context("fork")
            mix = [(core, 5000, 1), (core, 5000, 16), (core, 50000, 64), (core, 1, 16), (documents, 0, 4)]
            clients = [ctx.Process(target=client, args=(port, i, *m, until)) for i, m in enumerate(mix)]
            for c in clients:
                c.start()
            time.sleep(2)
            with urllib.request.urlopen(f"http://127.0.0.1:{http}/debug/pprof/profile?seconds={seconds}", timeout=seconds + 30) as r:
                profile = r.read()
            for c in clients:
                c.join()
                if c.exitcode:
                    sys.exit("a client failed")
        finally:
            server.terminate()
            server.wait()
    with open(OUT, "wb") as f:
        f.write(profile)
    print(f"{OUT}: {len(profile)} bytes")


if __name__ == "__main__":
    main()
