package search

import "strings"

// tokenKind is a punctuation byte's own value or one of these.
type tokenKind int

const (
	// tokEnd is the end of the query, tokNone what follows an error.
	tokEnd  tokenKind = 0
	tokNone tokenKind = 256 + iota
	tokWord
	tokStopword
	// tokAs and tokIsMissing are dialect 2's words AS and ismissing.
	tokAs
	tokIsMissing
	tokNumber
	// tokQuoted is a quoted string and tokPattern a w'...', in dialect 2.
	tokQuoted
	tokPattern
	// tokPrefix is hel*, tokSuffix *llo and tokInfix *ell*.
	tokPrefix
	tokSuffix
	tokInfix
	// tokField is @name, tokParam $name.
	tokField
	tokParam
	tokArrow
	// tokCompare is the operator of @field>1, which comes after its field.
	tokCompare
)

// queryToken is a token of a query. near is the text a syntax error at it
// quotes: punctuation leaves that of the word before.
type queryToken struct {
	kind tokenKind
	text string
	near string
	pos  int
	// param is set when an affix or a pattern names a parameter.
	param bool
	// whole tells a number without a sign, a point or an exponent.
	whole bool
}

// queryLexer reads a query's tokens, those of dialect 1 or, when v2 is set, of
// dialect 2 and later. A copy of it reads ahead.
type queryLexer struct {
	q    string
	at   int
	last queryToken
	// near is the last text read that is no part of a comparison, which
	// punctuation and the query's end quote.
	near      string
	compare   queryToken
	stopwords map[string]bool
	v2        bool
	// compared is set while the number after a comparison is to be read.
	compared bool
}

func isSpace(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' }

// isPunct reports whether c is a printable ASCII character that is no letter,
// digit or space.
func isPunct(c byte) bool { return c > ' ' && c < 0x7f && !isDigit(c) && !isLetter(c) }

// normalize is a word as the index holds it: without escapes, in lower case.
func normalize(s string) string { return strings.ToLower(unescape(s)) }

// byteAt is the byte at i, 0 past the end.
func (l *queryLexer) byteAt(i int) byte {
	if i < len(l.q) {
		return l.q[i]
	}
	return 0
}

// word is the end of the word at i, i without one. A word has letters,
// digits, underscores, bytes past ASCII, and escaped punctuation and spaces.
func (l *queryLexer) word(i int) int {
	for i < len(l.q) {
		switch c := l.q[i]; {
		case c == '\\' && i+1 < len(l.q) && isPunctOrSpace(l.q[i+1]):
			i += 2
		case c == '_' || c >= 0x80 || isDigit(c) || isLetter(c):
			i++
		default:
			return i
		}
	}
	return i
}

func (l *queryLexer) digits(i int) int {
	for isDigit(l.byteAt(i)) {
		i++
	}
	return i
}

// number is the end of the number at i, i without one. Dialect 2 takes more
// forms: a plus sign, and no digits before or after the point.
func (l *queryLexer) number(i int) int {
	start := i
	if c := l.byteAt(i); c == '-' || c == '+' && l.v2 {
		i++
	}
	if l.v2 && i+3 <= len(l.q) && strings.EqualFold(l.q[i:i+3], "inf") || strings.HasPrefix(l.q[i:], "inf") {
		return i + 3
	}
	if strings.HasPrefix(l.q[start:], "+inf") {
		return start + 4
	}
	whole := l.digits(i)
	end := whole
	if l.byteAt(whole) == '.' {
		fraction := l.digits(whole + 1)
		if fraction > whole+1 || l.v2 && whole > i {
			end = fraction
		}
	}
	if end == i || !l.v2 && whole == i {
		return start
	}
	if l.byteAt(end)|0x20 == 'e' {
		sign := end + 1
		if c := l.byteAt(sign); c == '-' || c == '+' && l.v2 {
			sign++
		}
		if exponent := l.digits(sign); exponent > sign {
			end = exponent
		}
	}
	return end
}

// quoted is the end of the quoted string at i, i without one or when it is not
// closed. A quote after a backslash closes it only if no other does.
func (l *queryLexer) quoted(i int) int {
	quote := l.byteAt(i)
	if !l.v2 || quote != '"' && quote != '\'' {
		return i
	}
	end := i
	for j := i + 1; j < len(l.q); j++ {
		if l.q[j] == quote {
			end = j + 1
			if l.q[j-1] != '\\' {
				break
			}
		}
	}
	return end
}

// patternEnd is quoted for a w'...', where a quote after a backslash never
// closes it.
func (l *queryLexer) patternEnd(i int) int {
	for j := i + 1; l.quoted(i) > i && j < len(l.q); j++ {
		switch l.q[j] {
		case '\\':
			j++
		case l.q[i]:
			return j + 1
		}
	}
	return i
}

// affixed reads what a * can stand next to: a word or a number, and in dialect
// 2 a quoted string or a parameter.
func (l *queryLexer) affixed(i int) (end int, text string, param bool) {
	if l.v2 {
		if l.byteAt(i) == '$' {
			if end = l.word(i + 1); end > i+1 {
				return end, l.q[i+1 : end], true
			}
			return i, "", false
		}
		if end = l.quoted(i); end > i {
			if end == i+2 {
				return i, "", false
			}
			return end, l.q[i+1 : end-1], false
		}
	}
	end = l.word(i)
	if number := l.number(i); number > end && l.q[number-1]|0x20 != 'f' {
		end = number
	}
	return end, l.q[i:end], false
}

// comparison reads what follows a field's name at i when a number is compared
// with it: the operator and where its number starts.
func (l *queryLexer) comparison(i int) (op string, number int, ok bool) {
	for isSpace(l.byteAt(i)) {
		i++
	}
	for _, op = range []string{"==", "!=", ">=", "<=", ">", "<"} {
		if !strings.HasPrefix(l.q[i:], op) {
			continue
		}
		i += len(op)
		for isSpace(l.byteAt(i)) {
			i++
		}
		if l.number(i) > i {
			return op, i, true
		}
		sign := i
		if c := l.byteAt(i); c == '-' || c == '+' {
			sign++
		}
		return op, i, l.byteAt(sign) == '$' && l.word(sign+1) > sign+1
	}
	return "", 0, false
}

// next returns the next token. Characters that mean nothing are skipped.
func (l *queryLexer) next() queryToken {
	if l.compare.kind == tokCompare {
		l.last, l.compare, l.compared = l.compare, queryToken{}, true
		return l.last
	}
	for l.at < len(l.q) {
		comparing := l.compared
		if t, end := l.read(l.at); end > l.at {
			l.at, l.last = end, t
			if l.compare.kind != tokCompare && !comparing {
				l.near = t.near
			}
			return t
		}
		l.at++
	}
	end := l.last
	end.kind, end.near = tokEnd, l.near
	return end
}

// read reads the token at i, and returns its end, i without one.
func (l *queryLexer) read(i int) (queryToken, int) {
	c := l.q[i]
	word := func(kind tokenKind, text string, end int) (queryToken, int) {
		return queryToken{kind: kind, text: text, near: text, pos: i}, end
	}
	if l.compared {
		if end := l.number(i); end > i {
			l.compared = false
			return word(tokNumber, l.q[i:end], end)
		}
		if c == '$' {
			l.compared = false
			end := l.word(i + 1)
			return word(tokParam, l.q[i+1:end], end)
		}
	}
	if c == '*' {
		if end, text, param := l.affixed(i + 1); end > i+1 {
			kind := tokSuffix
			if l.byteAt(end) == '*' {
				kind = tokInfix
				end++
			}
			t, _ := word(kind, text, end)
			t.param = param
			return t, end
		}
	}
	if end, text, param := l.affixed(i); end > i && l.byteAt(end) == '*' {
		t, _ := word(tokPrefix, text, end+1)
		t.param = param
		return t, end + 1
	}
	if c == 'w' && l.v2 {
		if end := l.patternEnd(i + 1); end > i+3 {
			text := l.q[i+2 : end-1]
			t, _ := word(tokPattern, text, end)
			t.pos = i + 2
			if text[0] == '$' {
				t.text, t.near, t.param = text[1:], text[1:], true
			}
			return t, end
		}
	}
	if end := l.quoted(i); end > i {
		return word(tokQuoted, l.q[i+1:end-1], end)
	}
	if number, end := l.number(i), l.word(i); number > i && number >= end {
		t, _ := word(tokNumber, l.q[i:number], number)
		t.whole = l.digits(i) == number
		return t, number
	} else if end > i {
		return word(l.wordKind(l.q[i:end]), l.q[i:end], end)
	}
	switch c {
	case '@', '$':
		end := l.word(i + 1)
		if end == i+1 {
			return queryToken{}, i
		}
		if c == '$' {
			return word(tokParam, l.q[i+1:end], end)
		}
		name := l.q[i+1 : end]
		if l.v2 {
			if op, number, ok := l.comparison(end); ok {
				l.compare = queryToken{kind: tokCompare, text: op, near: op, pos: i}
				end = number
			}
		}
		return word(tokField, name, end)
	case '=':
		if l.byteAt(i+1) != '>' {
			return queryToken{}, i
		}
		t, _ := word(tokArrow, "", i+2)
		t.near = l.q[i+1 : min(i+3, len(l.q))]
		return t, i + 2
	case '"', '|', '(', ')', '{', '}', ':', ';', '-', '~', '*', '%', '[', ']':
		near := l.near
		if c == '"' && l.v2 {
			near = `"`
		}
		return queryToken{kind: tokenKind(c), near: near, pos: i}, i + 1
	}
	return queryToken{}, i
}

func (l *queryLexer) wordKind(w string) tokenKind {
	switch {
	case l.v2 && strings.EqualFold(w, "ismissing"):
		return tokIsMissing
	case l.v2 && strings.EqualFold(w, "as"):
		return tokAs
	case l.stopwords[strings.ToLower(w)]:
		return tokStopword
	}
	return tokWord
}
