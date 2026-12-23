package lua

// The pattern matching of Lua 5.1's lstrlib.c (MIT, see
// THIRD_PARTY_NOTICES.md): match() and its helpers, str_find_aux, gmatch,
// gsub and their capture handling. CacheStorm adds a limit of maxCCalls
// nested calls, which fails with "pattern too complex" as Lua 5.2 does, and
// a look every matchCheckInterval calls of match() at whether the script is
// to stop, so that a long match can still be killed. Patterns and
// subjects are read as C strings: past the end, and at an embedded NUL in
// a pattern, the next byte is '\0'.

import "bytes"

const (
	capUnfinished      = -1
	capPosition        = -2
	luaMaxCaptures     = 32
	maxCCalls          = 200
	matchCheckInterval = 100000
	lEsc               = '%'
	luaSpecials        = "^$*+?.([%-"
)

type matchCapture struct {
	init int
	len  int
}

type matchState struct {
	L          *LState
	src        string
	pat        string
	matchdepth int
	matchcount int
	level      int
	capture    [luaMaxCaptures]matchCapture
}

func newMatchState(L *LState, src, pat string) *matchState {
	return &matchState{L: L, src: src, pat: pat, matchdepth: maxCCalls, matchcount: matchCheckInterval}
}

// p is the pattern byte at i, '\0' past its end (or at an embedded NUL).
func (ms *matchState) p(i int) byte {
	if i < len(ms.pat) {
		return ms.pat[i]
	}
	return 0
}

// s is the subject byte at i, '\0' at its end.
func (ms *matchState) s(i int) byte {
	if i < len(ms.src) {
		return ms.src[i]
	}
	return 0
}

// cPattern cuts a pattern at its first NUL, where C stops reading it.
func cPattern(p string) string {
	if i := bytes.IndexByte([]byte(p), 0); i >= 0 {
		return p[:i]
	}
	return p
}

func (ms *matchState) checkCapture(l int) int {
	l -= '1'
	if l < 0 || l >= ms.level || ms.capture[l].len == capUnfinished {
		ms.L.RaiseError("invalid capture index")
	}
	return l
}

func (ms *matchState) captureToClose() int {
	level := ms.level
	for level--; level >= 0; level-- {
		if ms.capture[level].len == capUnfinished {
			return level
		}
	}
	ms.L.RaiseError("invalid pattern capture")
	return 0
}

func (ms *matchState) classEnd(p int) int {
	c := ms.p(p)
	p++
	switch c {
	case lEsc:
		if ms.p(p) == 0 {
			ms.L.RaiseError("%s", "malformed pattern (ends with '%')")
		}
		return p + 1
	case '[':
		if ms.p(p) == '^' {
			p++
		}
		for { // look for a ']'
			if ms.p(p) == 0 {
				ms.L.RaiseError("malformed pattern (missing ']')")
			}
			c := ms.p(p)
			p++
			if c == lEsc && ms.p(p) != 0 {
				p++ // skip escapes (e.g. '%]')
			}
			if ms.p(p) == ']' {
				break
			}
		}
		return p + 1
	}
	return p
}

// The C locale's <ctype.h> classes.
func cIsAlpha(c int) bool  { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func cIsDigit(c int) bool  { return c >= '0' && c <= '9' }
func cIsLower(c int) bool  { return c >= 'a' && c <= 'z' }
func cIsUpper(c int) bool  { return c >= 'A' && c <= 'Z' }
func cIsSpace(c int) bool  { return c == ' ' || c >= '\t' && c <= '\r' }
func cIsCntrl(c int) bool  { return c < 32 || c == 127 }
func cIsAlnum(c int) bool  { return cIsAlpha(c) || cIsDigit(c) }
func cIsPunct(c int) bool  { return c > 32 && c < 127 && !cIsAlnum(c) }
func cIsXDigit(c int) bool { return cIsDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
func cToLower(c int) int {
	if cIsUpper(c) {
		return c + 'a' - 'A'
	}
	return c
}

func matchClass(c, cl int) bool {
	var res bool
	switch cToLower(cl) {
	case 'a':
		res = cIsAlpha(c)
	case 'c':
		res = cIsCntrl(c)
	case 'd':
		res = cIsDigit(c)
	case 'l':
		res = cIsLower(c)
	case 'p':
		res = cIsPunct(c)
	case 's':
		res = cIsSpace(c)
	case 'u':
		res = cIsUpper(c)
	case 'w':
		res = cIsAlnum(c)
	case 'x':
		res = cIsXDigit(c)
	case 'z':
		res = c == 0
	default:
		return cl == c
	}
	if cIsLower(cl) {
		return res
	}
	return !res
}

// matchBracketClass tests c against the class [...] from p (its '[') to ec
// (its ']').
func (ms *matchState) matchBracketClass(c, p, ec int) bool {
	sig := true
	if ms.p(p+1) == '^' {
		sig = false
		p++ // skip the '^'
	}
	for p++; p < ec; p++ {
		if ms.p(p) == lEsc {
			p++
			if matchClass(c, int(ms.p(p))) {
				return sig
			}
		} else if ms.p(p+1) == '-' && p+2 < ec {
			p += 2
			if int(ms.p(p-2)) <= c && c <= int(ms.p(p)) {
				return sig
			}
		} else if int(ms.p(p)) == c {
			return sig
		}
	}
	return !sig
}

func (ms *matchState) singleMatch(c, p, ep int) bool {
	switch ms.p(p) {
	case '.':
		return true // matches any char
	case lEsc:
		return matchClass(c, int(ms.p(p+1)))
	case '[':
		return ms.matchBracketClass(c, p, ep-1)
	}
	return int(ms.p(p)) == c
}

func (ms *matchState) matchBalance(s, p int) int {
	if ms.p(p) == 0 || ms.p(p+1) == 0 {
		ms.L.RaiseError("unbalanced pattern")
	}
	if ms.s(s) != ms.p(p) {
		return -1
	}
	b, e := ms.p(p), ms.p(p+1)
	cont := 1
	for s++; s < len(ms.src); s++ {
		if ms.src[s] == e {
			if cont--; cont == 0 {
				return s + 1
			}
		} else if ms.src[s] == b {
			cont++
		}
	}
	return -1 // string ends out of balance
}

func (ms *matchState) maxExpand(s, p, ep int) int {
	i := 0 // counts maximum expand for item
	for s+i < len(ms.src) && ms.singleMatch(int(ms.src[s+i]), p, ep) {
		i++
	}
	// keeps trying to match with the maximum repetitions
	for ; i >= 0; i-- {
		if res := ms.match(s+i, ep+1); res >= 0 {
			return res
		}
	}
	return -1
}

func (ms *matchState) minExpand(s, p, ep int) int {
	for {
		if res := ms.match(s, ep+1); res >= 0 {
			return res
		} else if s < len(ms.src) && ms.singleMatch(int(ms.src[s]), p, ep) {
			s++ // try with one more repetition
		} else {
			return -1
		}
	}
}

func (ms *matchState) startCapture(s, p, what int) int {
	level := ms.level
	if level >= luaMaxCaptures {
		ms.L.RaiseError("too many captures")
	}
	ms.capture[level] = matchCapture{init: s, len: what}
	ms.level = level + 1
	res := ms.match(s, p)
	if res < 0 { // match failed?
		ms.level-- // undo capture
	}
	return res
}

func (ms *matchState) endCapture(s, p int) int {
	l := ms.captureToClose()
	ms.capture[l].len = s - ms.capture[l].init // close capture
	res := ms.match(s, p)
	if res < 0 { // match failed?
		ms.capture[l].len = capUnfinished // undo capture
	}
	return res
}

func (ms *matchState) matchCapture(s, l int) int {
	l = ms.checkCapture(l)
	n := ms.capture[l].len
	// A position capture's length is (size_t)-2 in C, which never fits.
	if n >= 0 && len(ms.src)-s >= n && ms.src[ms.capture[l].init:ms.capture[l].init+n] == ms.src[s:s+n] {
		return s + n
	}
	return -1
}

// matchHook stops a script being killed, as it would stop between two
// instructions.
func (ms *matchState) matchHook() {
	if ctx := ms.L.ctx; ctx != nil {
		select {
		case <-ctx.Done():
			ms.L.RaiseError("%s", ctx.Err().Error())
		default:
		}
	}
}

// match returns where the match of the pattern from p, starting at s, ends,
// or -1.
func (ms *matchState) match(s, p int) int {
	if ms.matchcount == 0 {
		ms.matchcount = matchCheckInterval
		ms.matchHook()
	}
	ms.matchcount--
	if ms.matchdepth == 0 {
		ms.L.RaiseError("pattern too complex")
	}
	ms.matchdepth--
	defer func() { ms.matchdepth++ }()
	for {
		switch ms.p(p) {
		case '(': // start capture
			if ms.p(p+1) == ')' { // position capture?
				return ms.startCapture(s, p+2, capPosition)
			}
			return ms.startCapture(s, p+1, capUnfinished)
		case ')': // end capture
			return ms.endCapture(s, p+1)
		case lEsc:
			switch ms.p(p + 1) {
			case 'b': // balanced string?
				if s = ms.matchBalance(s, p+2); s < 0 {
					return -1
				}
				p += 4
				continue
			case 'f': // frontier?
				p += 2
				if ms.p(p) != '[' {
					ms.L.RaiseError("%s", "missing '[' after '%f' in pattern")
				}
				ep := ms.classEnd(p) // points to what is next
				previous := byte(0)
				if s != 0 {
					previous = ms.src[s-1]
				}
				if ms.matchBracketClass(int(previous), p, ep-1) || !ms.matchBracketClass(int(ms.s(s)), p, ep-1) {
					return -1
				}
				p = ep
				continue
			default:
				if c := ms.p(p + 1); cIsDigit(int(c)) { // capture results (%0-%9)?
					if s = ms.matchCapture(s, int(c)); s < 0 {
						return -1
					}
					p += 2
					continue
				}
			}
		case 0: // end of pattern, match succeeded
			return s
		case '$':
			if ms.p(p+1) == 0 { // is the '$' the last char in pattern?
				if s == len(ms.src) {
					return s
				}
				return -1
			}
		}
		// default: a pattern class plus an optional suffix
		ep := ms.classEnd(p)                                            // points to optional suffix
		if s >= len(ms.src) || !ms.singleMatch(int(ms.src[s]), p, ep) { // does not match at least once?
			if c := ms.p(ep); c == '*' || c == '?' || c == '-' { // accept empty?
				p = ep + 1
				continue
			}
			return -1 // '+' or no suffix
		}
		switch ms.p(ep) { // matched once; handle optional suffix
		case '?':
			if res := ms.match(s+1, ep+1); res >= 0 {
				return res
			}
			p = ep + 1
			continue
		case '+': // 1 or more repetitions
			return ms.maxExpand(s+1, p, ep) // 1 match already done
		case '*': // 0 or more repetitions
			return ms.maxExpand(s, p, ep)
		case '-': // 0 or more repetitions (minimum)
			return ms.minExpand(s, p, ep)
		default: // no suffix
			s++
			p = ep
		}
	}
}

// oneCapture is push_onecapture's value: capture i of the match from s to e.
func (ms *matchState) oneCapture(i, s, e int) LValue {
	if i >= ms.level {
		if i != 0 { // ms.level == 0 too
			ms.L.RaiseError("invalid capture index")
		}
		return LString(ms.src[s:e]) // the whole match
	}
	l := ms.capture[i].len
	if l == capUnfinished {
		ms.L.RaiseError("unfinished capture")
	}
	if l == capPosition {
		return LNumber(ms.capture[i].init + 1)
	}
	return LString(ms.src[ms.capture[i].init : ms.capture[i].init+l])
}

// pushCaptures is push_captures; s < 0 stands for NULL (str_find's call).
func (ms *matchState) pushCaptures(s, e int) int {
	n := ms.level
	if n == 0 && s >= 0 {
		n = 1
	}
	for i := 0; i < n; i++ {
		ms.L.Push(ms.oneCapture(i, s, e))
	}
	return n
}

// posRelat is posrelat: a negative position counts back from the end.
func posRelat(pos, n int) int {
	if pos < 0 {
		pos += n + 1
	}
	return max(pos, 0)
}

// strFindAux is str_find_aux: string.find (find) and string.match.
func strFindAux(L *LState, find bool) int {
	s := L.CheckString(1)
	p := L.CheckString(2)
	init := posRelat(L.OptInt(3, 1), len(s)) - 1
	if init < 0 {
		init = 0
	} else if init > len(s) {
		init = len(s)
	}
	if find && (LVAsBool(L.Get(4)) || !bytes.ContainsAny([]byte(cPattern(p)), luaSpecials)) {
		// a plain search
		if i := bytes.Index([]byte(s[init:]), []byte(p)); i >= 0 {
			L.Push(LNumber(init + i + 1))
			L.Push(LNumber(init + i + len(p)))
			return 2
		}
		L.Push(LNil)
		return 1
	}
	pat := cPattern(p)
	anchor := len(pat) > 0 && pat[0] == '^'
	pi := 0
	if anchor {
		pi = 1
	}
	ms := newMatchState(L, s, pat)
	for s1 := init; ; s1++ {
		ms.level = 0
		if res := ms.match(s1, pi); res >= 0 {
			if find {
				L.Push(LNumber(s1 + 1)) // start
				L.Push(LNumber(res))    // end
				return ms.pushCaptures(-1, 0) + 2
			}
			return ms.pushCaptures(s1, res)
		}
		if s1 >= len(s) || anchor {
			break
		}
	}
	L.Push(LNil) // not found
	return 1
}

func strFind(L *LState) int  { return strFindAux(L, true) }
func strMatch(L *LState) int { return strFindAux(L, false) }

// strGmatch is gmatch: an iterator over the matches, each found when the
// iterator is called.
func strGmatch(L *LState) int {
	s := L.CheckString(1)
	p := cPattern(L.CheckString(2))
	start := 0
	L.Push(L.NewFunction(func(L *LState) int {
		ms := newMatchState(L, s, p)
		for src := start; src <= len(s); src++ {
			ms.level = 0
			if e := ms.match(src, 0); e >= 0 {
				start = e
				if e == src { // empty match? go at least one position
					start++
				}
				return ms.pushCaptures(src, e)
			}
		}
		return 0 // not found
	}))
	return 1
}

// gsubAddS is add_s: the replacement string with %0-%9 replaced.
func (ms *matchState) gsubAddS(b *bytes.Buffer, news string, s, e int) {
	at := func(i int) byte {
		if i < len(news) {
			return news[i]
		}
		return 0
	}
	for i := 0; i < len(news); i++ {
		if news[i] != lEsc {
			b.WriteByte(news[i])
			continue
		}
		i++ // skip ESC
		c := at(i)
		switch {
		case !cIsDigit(int(c)):
			b.WriteByte(c)
		case c == '0':
			b.WriteString(ms.src[s:e])
		default:
			b.WriteString(LVAsString(ms.oneCapture(int(c-'1'), s, e)))
		}
	}
}

// gsubAddValue is add_value.
func (ms *matchState) gsubAddValue(b *bytes.Buffer, repl LValue, s, e int) {
	L := ms.L
	var v LValue
	switch r := repl.(type) {
	case LNumber, LString:
		ms.gsubAddS(b, LVAsString(r), s, e)
		return
	case *LFunction:
		L.Push(r)
		n := ms.pushCaptures(s, e)
		L.Call(n, 1)
		v = L.reg.Pop()
	case *LTable:
		v = L.GetTable(r, ms.oneCapture(0, s, e))
	}
	switch v.(type) {
	case LString, LNumber:
		b.WriteString(LVAsString(v))
	default:
		if LVIsFalse(v) { // nil or false? keep the original text
			b.WriteString(ms.src[s:e])
			return
		}
		L.RaiseError("invalid replacement value (a %s)", v.Type().String())
	}
}

// strGsub is str_gsub.
func strGsub(L *LState) int {
	src := L.CheckString(1)
	p := L.CheckString(2)
	repl := L.Get(3)
	// As in C, the count is read before the replacement is checked.
	maxS := L.OptInt(4, len(src)+1)
	switch repl.Type() {
	case LTNumber, LTString, LTFunction, LTTable:
	default:
		L.ArgError(3, "string/function/table expected")
	}
	pat := cPattern(p)
	anchor := len(pat) > 0 && pat[0] == '^'
	pi := 0
	if anchor {
		pi = 1
	}
	ms := newMatchState(L, src, pat)
	var b bytes.Buffer
	n, s := 0, 0
	for n < maxS {
		ms.level = 0
		e := ms.match(s, pi)
		if e >= 0 {
			n++
			ms.gsubAddValue(&b, repl, s, e)
		}
		if e >= 0 && e > s { // non empty match? skip it
			s = e
		} else if s < len(src) {
			b.WriteByte(src[s])
			s++
		} else {
			break
		}
		if anchor {
			break
		}
	}
	b.WriteString(src[s:])
	L.Push(LString(b.String()))
	L.Push(LNumber(n))
	return 2
}
