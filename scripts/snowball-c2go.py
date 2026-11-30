#!/usr/bin/env python3
"""Translates a Snowball 2.1.0 generated UTF-8 C stemmer into Go code for
the internal/snowball package.

    python3 scripts/snowball-c2go.py stem_UTF_8_<lang>.c <lang> > internal/snowball/<lang>.go
    gofmt -w internal/snowball/<lang>.go

The C files are RediSearch's deps/snowball/src_c/stem_UTF_8_*.c (RediSearch
v8.2.13, Snowball 2.1.0). The generated C is regular: expressions are
parsed and printed fully parenthesized (C and Go rank & and >> apart) with
ints and bools told apart; statements map one to one, gotos and labels
included; among tables that name a routine get it in init() (Go refuses the
initialization cycle otherwise)."""
import re
import sys

src = open(sys.argv[1]).read()
lang = sys.argv[2]
P = lang + "_"

# --- tokenizer -------------------------------------------------------------
TOK = re.compile(r"""
    (?P<ws>\s+|/\*.*?\*/|//[^\n]*)
  | (?P<num>0[xX][0-9a-fA-F]+|\d+)
  | (?P<chr>'(?:\\.|[^'\\])')
  | (?P<id>[A-Za-z_]\w*)
  | (?P<op>->|\+\+|--|<<|>>|<=|>=|==|!=|&&|\|\||\+=|-=|[{}()\[\];,=<>+\-*/%!&|^~?:.])
""", re.S | re.X)


def tokenize(s):
    out, pos = [], 0
    while pos < len(s):
        m = TOK.match(s, pos)
        if not m:
            raise SyntaxError("bad char at %r" % s[pos:pos + 40])
        pos = m.end()
        if m.lastgroup == "ws":
            continue
        out.append(m.group(m.lastgroup))
    return out


# --- top level -------------------------------------------------------------
src = re.sub(r"#ifdef __cplusplus.*?#endif", "", src, flags=re.S)
src = re.sub(r"^#.*$", "", src, flags=re.M)

symbols = {}   # name -> Go literal
ambs = []      # (name, entries)
groups = {}
funcs = []     # (cname, body tokens)
s_size = i_size = 0

m = re.search(r"SN_create_env\((\d+),\s*(\d+)\)", src)
s_size, i_size = int(m.group(1)), int(m.group(2))

for m in re.finditer(r"static const symbol (\w+)\[\d*\] = \{([^}]*)\};", src):
    symbols[m.group(1)] = m.group(2).strip()
for m in re.finditer(r"static const unsigned char (\w+)\[\] = \{([^}]*)\};", src):
    groups[m.group(1)] = m.group(2).strip()
for m in re.finditer(r"static const struct among (\w+)\[\d+\] =\s*\{(.*?)\n\};", src, re.S):
    entries = re.findall(r"\{\s*(-?\d+),\s*(\w+),\s*(-?\d+),\s*(-?\d+),\s*(\w+)\s*\}", m.group(2))
    ambs.append((m.group(1), entries))

# functions: find "static int r_x(struct SN_env * z) {" and "extern int lang_UTF_8_stem(...) {"
fre = re.compile(r"(?:static|extern) int (\w+)\(struct SN_env \* z\) \{")
for m in fre.finditer(src):
    name = m.group(1)
    # find matching brace
    depth, i = 1, m.end()
    while depth:
        if src[i] == "{":
            depth += 1
        elif src[i] == "}":
            depth -= 1
        i += 1
    body = src[m.end():i - 1]
    funcs.append((name, tokenize(body)))

GLOBALS = set(symbols) | set(groups) | {a for a, _ in ambs} | {f for f, _ in funcs}


def gname(n):
    if n.endswith("_UTF_8_stem"):
        return P + "stem"
    return P + n


# --- expressions ------------------------------------------------------------
class Parser:
    def __init__(self, toks):
        self.t, self.i = toks, 0

    def peek(self, k=0):
        return self.t[self.i + k] if self.i + k < len(self.t) else None

    def next(self):
        tok = self.t[self.i]
        self.i += 1
        return tok

    def expect(self, tok):
        got = self.next()
        if got != tok:
            raise SyntaxError("expected %r got %r near %r" % (tok, got, self.t[self.i - 5:self.i + 5]))

    # returns (go, isbool)
    BIN = [["||"], ["&&"], ["|"], ["^"], ["&"], ["==", "!="], ["<", ">", "<=", ">="], ["<<", ">>"], ["+", "-"], ["*", "/", "%"]]

    def expr(self, level=0):
        if level == len(self.BIN):
            return self.unary()
        left = self.expr(level + 1)
        while self.peek() in self.BIN[level]:
            op = self.next()
            right = self.expr(level + 1)
            if op in ("&&", "||"):
                left = ("(%s %s %s)" % (asbool(left), op, asbool(right)), True)
            elif op in ("==", "!=", "<", ">", "<=", ">="):
                if "nil" in (left[0], right[0]) or left[0] == "0" and right[0].startswith("z.S") or right[0] == "0" and left[0].startswith("z.S"):
                    l2 = "nil" if left[0] == "0" else left[0]
                    r2 = "nil" if right[0] == "0" else right[0]
                    left = ("(%s %s %s)" % (l2, op, r2), True)
                else:
                    left = ("(%s %s %s)" % (asint(left), op, asint(right)), True)
            else:
                left = ("(%s %s %s)" % (asint(left), op, asint(right)), False)
        return left

    def unary(self):
        tok = self.peek()
        if tok == "!":
            self.next()
            e = self.unary()
            if e[1]:
                return ("!%s" % e[0], True)
            return ("(%s == 0)" % e[0], True)
        if tok == "-":
            self.next()
            e = self.unary()
            return ("(-%s)" % e[0], False)
        if tok == "(" and self.peek(1) == "void":
            self.next(); self.next(); self.expect(")")
            e = self.unary()
            return ("_ = %s" % e[0], False)
        return self.postfix()

    def postfix(self):
        e = self.primary()
        while True:
            tok = self.peek()
            if tok == "->":
                self.next()
                f = self.next()
                e = ("%s.%s" % (e[0], f), False)
            elif tok == "[":
                self.next()
                idx = self.expr()
                self.expect("]")
                e = ("%s[%s]" % (e[0], asint(idx)), False)
            elif tok == "(":
                self.next()
                args = []
                while self.peek() != ")":
                    args.append(asint(self.expr()))
                    if self.peek() == ",":
                        self.next()
                self.expect(")")
                e = ("%s(%s)" % (e[0], ", ".join(args)), False)
            else:
                return e

    def primary(self):
        tok = self.next()
        if tok == "(":
            e = self.expr()
            self.expect(")")
            return ("(%s)" % e[0], e[1])
        if tok in GLOBALS:
            return (gname(tok), False)
        if tok.startswith("'"):
            return (tok, False)
        if tok == "z":
            return ("z", False)
        return (tok, False)


def asbool(e):
    return e[0] if e[1] else "(%s != 0)" % e[0]


def asint(e):
    if e[1]:
        raise SyntaxError("bool used as int: " + e[0])
    return e[0]


# --- statements --------------------------------------------------------------
class Func:
    def __init__(self, name, toks):
        self.name, self.p = name, Parser(toks)
        self.out = []
        self.ind = 1
        self.gotos = set(t for i, t in enumerate(toks) if i > 0 and toks[i - 1] == "goto")
        self.toks = toks

    def emit(self, s):
        self.out.append("\t" * self.ind + s)

    def block_body(self):
        # after '{' until matching '}'
        p = self.p
        while p.peek() != "}":
            self.stmt()
        p.next()

    def used(self, var):
        return sum(1 for t in self.toks if t == var) > 1

    def stmt(self):
        p = self.p
        tok = p.peek()
        if tok == "{":
            p.next()
            self.emit("{")
            self.ind += 1
            self.block_body()
            self.ind -= 1
            self.emit("}")
            return
        if tok == ";":
            p.next()
            return
        if tok == "int" or tok == "symbol":
            p.next()
            while True:
                var = p.next()
                if p.peek() == "=":
                    p.next()
                    e = p.expr()
                    self.emit("%s := %s" % (var, asint(e)))
                else:
                    self.emit("var %s int" % var)
                if not self.used(var):
                    self.emit("_ = %s" % var)
                if p.peek() == ",":
                    p.next()
                    continue
                break
            p.expect(";")
            return
        if tok == "while":
            p.next(); p.expect("(")
            c = p.expr(); p.expect(")")
            if c[0] == "1":
                self.emit("for {")
            else:
                self.emit("for %s {" % asbool(c))
            self.body_stmt()
            self.emit("}")
            return
        if tok == "do":
            p.next()
            self.emit("for {")
            self.body_stmt()
            p.expect("while"); p.expect("(")
            c = p.expr(); p.expect(")"); p.expect(";")
            self.ind += 1
            self.emit("if !%s {" % asbool(c) if c[0] != "0" else "if true {")
            self.emit("\tbreak")
            self.emit("}")
            self.ind -= 1
            self.emit("}")
            return
        if tok == "if":
            p.next(); p.expect("(")
            c = p.expr(); p.expect(")")
            self.emit("if %s {" % asbool(c))
            self.body_stmt()
            if p.peek() == "else":
                p.next()
                self.emit("} else {")
                self.body_stmt()
            self.emit("}")
            return
        if tok == "switch":
            p.next(); p.expect("(")
            c = p.expr(); p.expect(")"); p.expect("{")
            self.emit("switch %s {" % asint(c))
            while p.peek() != "}":
                if p.peek() == "case":
                    p.next()
                    v = p.expr(); p.expect(":")
                    self.emit("case %s:" % asint(v))
                    self.ind += 1
                    while p.peek() not in ("case", "}"):
                        if p.peek() == "break" and p.peek(1) == ";":
                            p.next(); p.next()
                            if self.out and re.match(r"\s*lab\d+:$", self.out[-1]):
                                # a label needs a statement: the break
                                self.emit("break")
                            continue
                        self.stmt()
                    self.ind -= 1
                else:
                    raise SyntaxError("switch " + str(p.peek()))
            p.next()
            self.emit("}")
            return
        if tok == "goto":
            p.next()
            lab = p.next(); p.expect(";")
            self.emit("goto %s" % lab)
            return
        if tok in ("break", "continue"):
            p.next(); p.expect(";")
            self.emit(tok)
            return
        if tok == "return":
            p.next()
            e = p.expr(); p.expect(";")
            self.emit("return %s" % asint(e))
            return
        if p.peek(1) == ":" and re.match(r"lab\d+$", tok):
            p.next(); p.next()
            if tok in self.gotos:
                self.ind -= 1
                self.emit("%s:" % tok)
                self.ind += 1
            return
        # expression statement
        lhs = p.expr()
        op = p.peek()
        if op in ("=", "+=", "-="):
            p.next()
            rhs = p.expr()
            self.emit("%s %s %s" % (lhs[0], op, asint(rhs)))
        elif op in ("++", "--"):
            p.next()
            self.emit("%s%s" % (lhs[0], op))
        else:
            self.emit(lhs[0])
        p.expect(";")

    def body_stmt(self):
        # the statement after while/if/do: braces in Go are ours
        p = self.p
        self.ind += 1
        if p.peek() == "{":
            p.next()
            self.block_body()
        else:
            self.stmt()
        self.ind -= 1


out = ["// Code generated by scripts/snowball-c2go.py from Snowball 2.1.0's stem_UTF_8_%s.c; DO NOT EDIT." % lang, "",
       "package snowball", ""]
for n, v in symbols.items():
    out.append("var %s = []byte{%s}" % (gname(n), v))
out.append("")
inits = []
for n, entries in ambs:
    out.append("var %s = []among{" % gname(n))
    for k, (size, s, sub, res, fn) in enumerate(entries):
        out.append("\t{%s, %s, %s, %s, nil}," % (size, "nil" if s == "0" else gname(s), sub, res))
        if fn != "0":
            inits.append("\t%s[%d].function = %s" % (gname(n), k, gname(fn)))
    out.append("}")
    out.append("")
for n, v in groups.items():
    out.append("var %s = []byte{%s}" % (gname(n), v))
out.append("")
if inits:
    out.append("func init() {")
    out += inits
    out.append("}")
    out.append("")
for name, toks in funcs:
    f = Func(name, toks)
    while f.p.peek() is not None:
        f.stmt()
    out.append("func %s(z *env) int {" % gname(name))
    out += f.out
    out.append("}")
    out.append("")
out.append("const (")
out.append("\t%sSSize = %d" % (P, s_size))
out.append("\t%sISize = %d" % (P, i_size))
out.append(")")
text = "\n".join(out)
# A null symbol pointer (an empty slice_from_s) is a nil slice.
text = text.replace("slice_from_s(z, 0, 0)", "slice_from_s(z, 0, nil)")
print(text)
