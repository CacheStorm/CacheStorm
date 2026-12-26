package store

import "strings"

// MatchPattern reports whether all of s matches a glob pattern, as KEYS, SCAN
// and PSUBSCRIBE take them. In a pattern
//
//   - stands for any bytes, also none, and ? for one byte;
//     [abc] stands for one of the bytes in it, [a-z] for one of a range, and
//     [^abc] for one that is not in it;
//     \ takes the meaning from the byte behind it, also inside brackets.
//
// Brackets left open end with the pattern. An empty s matches no pattern but
// the empty one, not even *, as in Redis: a command that takes * for
// everything has to say so itself.
func MatchPattern(s, pattern string) bool {
	if s == "" {
		return pattern == ""
	}
	at, p := 0, 0
	// The last * seen: the pattern behind it, and where in s that was tried.
	// It is enough to go back to that one: what stands before it has matched
	// as early as it could.
	star, tried := -1, 0
	for at < len(s) {
		if p < len(pattern) {
			c := pattern[p]
			if c == s[at] && c != '*' && c != '[' && c != '\\' {
				at, p = at+1, p+1
				continue
			}
			if c == '*' {
				if p++; p == len(pattern) {
					return true
				}
				star, tried = p, at
				continue
			}
			if size, ok := globByte(pattern[p:], s[at]); ok {
				at, p = at+1, p+size
				continue
			}
		}
		if star < 0 {
			return false
		}
		tried++
		if c := pattern[star]; strings.IndexByte(`*?[\`, c) < 0 {
			skip := strings.IndexByte(s[tried:], c)
			if skip < 0 {
				return false
			}
			tried += skip
		}
		at, p = tried, star
	}
	return strings.Trim(pattern[p:], "*") == ""
}

// globByte matches c against the first element of pattern, which is not a *,
// and returns how long that element is.
func globByte(pattern string, c byte) (int, bool) {
	switch pattern[0] {
	case '?':
		return 1, true
	case '[':
		return globClass(pattern, c)
	case '\\':
		if len(pattern) > 1 {
			return 2, pattern[1] == c
		}
	}
	return 1, pattern[0] == c
}

// globClass is globByte for brackets.
func globClass(pattern string, c byte) (int, bool) {
	p := 1
	not := p < len(pattern) && pattern[p] == '^'
	if not {
		p++
	}
	found := false
	for p < len(pattern) && pattern[p] != ']' {
		low, high := pattern[p], pattern[p]
		switch rest := len(pattern) - p; {
		case low == '\\' && rest >= 2:
			low, high = pattern[p+1], pattern[p+1]
			p += 2
		case rest >= 3 && pattern[p+1] == '-':
			high = pattern[p+2]
			p += 3
		default:
			p++
		}
		if min(low, high) <= c && c <= max(low, high) {
			found = true
		}
	}
	return min(p+1, len(pattern)), found != not
}
