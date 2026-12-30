package search

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// codedErr is an error with the code Redis replies it with.
type codedErr struct{ code, msg string }

func (e *codedErr) Error() string { return e.msg }

// SearchCode is the prefix of the reply.
func (e *codedErr) SearchCode() string { return e.code }

// ReplyText is the text an error is replied with: its code, if it has one, and
// its message.
func ReplyText(err error) string {
	var coded interface{ SearchCode() string }
	if errors.As(err, &coded) {
		return coded.SearchCode() + err.Error()
	}
	return err.Error()
}

// CodedError makes an error that is replied after a code prefix
// ("SEARCH_SYNTAX ", ...).
func CodedError(code, msg string) error { return &codedErr{code, msg} }

// maxQueryDepth is how deep a query's clauses may nest.
const maxQueryDepth = 5000

// binding is what an expression is the operand of, which decides how much of
// what follows it takes in.
type binding int

const (
	// bindAll is a whole query or what is in parentheses.
	bindAll binding = iota
	// bindRest is the rest of a union from a text on.
	bindRest
	bindOr
	// bindText is a member of a union of text from its third on.
	bindText
	bindAnd
	bindField
	bindNot
	bindOptional
)

// queryParser parses a query by recursive descent, one token ahead. The first
// error ends it: no token follows one.
type queryParser struct {
	idx  *Index
	opts QueryOptions
	lex  queryLexer
	tok  queryToken
	v2   bool
	err  error
	// paramErr is the first parameter that is missing or no number. An error
	// in the query itself goes before it.
	paramErr error
	// sounded are the words with a $phonetic attribute.
	sounded []*qnode
	depth   int
	// inText is set in dialect 2 where no field may be named: in a field's
	// expression and in a union of text from its third member on.
	inText bool
	// text is set when the last expression parsed names no field.
	text bool
	// groups is how many parentheses are open. bare is set while they are all
	// the query had so far, and star once it is a * in them.
	groups     int
	bare, star bool
	// compound is set when the query is more than one clause, of which no
	// nearest vectors can be asked.
	compound bool
}

// parseQueryText parses a query in dialect 1, or in dialect 2 and later.
func parseQueryText(idx *Index, q string, opts QueryOptions) (Node, error) {
	v2 := opts.Dialect > 1
	p := &queryParser{idx: idx, opts: opts, v2: v2, bare: true, lex: queryLexer{q: q, v2: v2}}
	if !opts.NoStopwords {
		p.lex.stopwords = idx.Stopwords
	}
	p.next()
	n := p.query()
	if p.err == nil {
		p.err = p.paramErr
	}
	if p.err == nil && slices.ContainsFunc(p.sounded, func(n *qnode) bool { return !idx.phoneticIn(n.mask) }) {
		p.err = CodedError("SEARCH_QUERY_BAD ", "field does not support phonetics")
	}
	if p.err != nil {
		return nil, p.err
	}
	return n, nil
}

func (p *queryParser) query() *qnode {
	switch p.tok.kind {
	case tokEnd:
		return nil
	case '*':
		p.next()
		p.star = true
		if !p.v2 {
			p.expect(tokEnd)
			return newNode(qWildcard)
		}
	}
	var n *qnode
	if p.star {
		n = newNode(qWildcard)
	} else {
		n = p.expression(bindAll)
	}
	if p.tok.kind == tokArrow && p.v2 {
		p.next()
		if p.compound || p.tok.kind != '[' {
			p.unexpected()
			return nil
		}
		n = p.nearestVectors(n)
	}
	p.expect(tokEnd)
	return n
}

func (p *queryParser) next() {
	if p.err == nil {
		p.tok = p.lex.next()
	}
}

func (p *queryParser) fail(err error) {
	if p.err == nil {
		p.err = err
	}
	p.tok = queryToken{kind: tokNone}
}

// unexpected fails the query at its token.
func (p *queryParser) unexpected() {
	p.fail(&ErrSyntax{Offset: p.tok.pos, Near: CString(p.tok.near)})
}

func (p *queryParser) expect(kind tokenKind) {
	if p.tok.kind != kind {
		p.unexpected()
		return
	}
	if kind != tokEnd {
		p.next()
	}
}

// accept takes a token of the kind if it is the next one.
func (p *queryParser) accept(kind tokenKind) bool {
	if p.tok.kind != kind {
		return false
	}
	p.next()
	return true
}

func syntaxAt(msg string, t queryToken) error {
	return CodedError("SEARCH_SYNTAX ", fmt.Sprintf("%s at offset %d near %s", msg, t.pos, unescape(t.text)))
}

// startsClause reports whether a clause starts with the token.
func (p *queryParser) startsClause(kind tokenKind) bool {
	switch kind {
	case tokParam:
		return p.v2
	case '"':
		return !p.v2
	case tokWord, tokStopword, tokAs, tokIsMissing, tokNumber, tokQuoted, tokPattern, tokPrefix, tokSuffix, tokInfix,
		tokField, '%', '(', '-', '~':
		return true
	}
	return false
}

// takes reports whether an expression goes on with the token rather than ends
// before it, as the operand of b. The dialects differ. In the first a NOT, an
// optional or a field takes in nearly all that follows it, and | binds what is
// next to it. In the second only a number, an affix, a fuzzy word, a pattern or
// a parameter stays with what is before it, and | binds loosest.
func (p *queryParser) takes(b binding, kind tokenKind) bool {
	switch {
	case b == bindAll || b == bindRest:
		return true
	case kind == '|':
		return !p.v2 && b != bindOr
	case p.v2:
		switch b {
		case bindOr:
			return true
		case bindText:
			return kind != tokField
		}
		switch kind {
		case tokNumber, tokPrefix, tokSuffix, tokInfix, '%', tokParam, tokPattern:
			return true
		}
		return false
	case b == bindNot:
		return kind != '~' && kind != '-' && kind != '"'
	case b == bindOptional:
		return kind != '~'
	}
	return false
}

// expression parses clauses next to each other and unions of them. In dialect 2
// a union of three texts or more is whole before a field that follows it:
// a|b|c @f:d is (a|b|c) @f:d, while a|b @f:c is a|(b @f:c).
func (p *queryParser) expression(b binding) *qnode {
	if !p.nest() {
		return nil
	}
	defer func() { p.depth-- }()
	return p.operators(b, p.clause(b))
}

// nest goes one level deeper, unless that is too deep.
func (p *queryParser) nest() bool {
	if p.depth++; p.depth > maxQueryDepth {
		p.fail(errors.New("Query is nested too deep")) //nolint:staticcheck // a reply's text
	}
	return p.err == nil
}

// operators parses what follows an expression's first clause.
func (p *queryParser) operators(b binding, left *qnode) *qnode {
	text, members := p.text, 1
	for !p.star {
		kind := p.tok.kind
		if kind != '|' && !p.startsClause(kind) || !p.takes(b, kind) {
			break
		}
		if p.groups == 0 {
			p.compound = true
		}
		var right *qnode
		switch {
		case kind != '|':
			right = p.expression(bindAnd)
			left, members = p.intersection(left, right), 0
			if b == bindRest && p.tok.kind == '|' {
				p.text = false
				return left
			}
		case p.v2 && text && members > 1:
			p.next()
			outer := p.inText
			p.inText = true
			right = p.expression(bindText)
			p.inText = outer
			left = p.union(left, right)
		default:
			p.next()
			right = p.expression(bindOr)
			if p.v2 && members > 1 && p.text && p.tok.kind == '|' && p.nest() {
				right = p.operators(bindRest, right)
				p.depth--
			}
			left = p.union(left, right)
		}
		text = text && p.text
		members++
	}
	p.text = text
	return left
}

// joins reports whether n is a group that takes in the clause next to it.
func (n *qnode) joins(kind qtype) bool { return n.typ == kind && !n.exact && n.mask == allFields }

func (p *queryParser) intersection(a, b *qnode) *qnode { return p.group(qPhrase, a, b) }

func (p *queryParser) union(a, b *qnode) *qnode { return p.group(qUnion, a, b) }

// group puts two clauses together, in a group that one of them is already when
// it can be: the second only in dialect 2, where the first goes to its end.
func (p *queryParser) group(kind qtype, a, b *qnode) *qnode {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case a.joins(kind):
		return a.add(b)
	case p.v2 && b.joins(kind):
		return b.add(a)
	}
	return newNode(kind).add(a, b)
}

// clause parses one clause with its attributes. In dialect 2 those after the
// whole of a field's expression are the field clause's.
func (p *queryParser) clause(b binding) *qnode {
	kind := p.tok.kind
	if !p.startsClause(kind) {
		p.unexpected()
		return nil
	}
	if kind != '(' {
		p.bare = false
	}
	p.text = true
	var n *qnode
	switch kind {
	case tokWord, tokNumber:
		if !p.v2 {
			n = p.words(false)
			break
		}
		n = p.term()
	case tokStopword, tokAs, tokParam, tokQuoted:
		n = p.term()
	case tokPrefix, tokSuffix, tokInfix:
		n = p.affix()
	case tokPattern:
		n = p.pattern()
	case '"':
		n = p.phrase()
	case '%':
		n = p.fuzzy()
	case '(':
		n = p.parenthesized()
	case '-', '~':
		p.next()
		if p.groups == 0 {
			p.compound = true
		}
		if kind == '-' {
			return notStep(p.expression(bindNot))
		}
		if n = p.expression(bindOptional); n != nil {
			n = newNode(qOptional).add(n)
		}
		return n
	case tokField:
		n = p.fieldClause()
		p.text = false
	case tokIsMissing:
		n = p.missing()
	}
	if p.v2 && b == bindField {
		return n
	}
	for p.tok.kind == tokArrow && !p.star {
		if p.v2 {
			// Nearest vectors are asked of the whole query.
			if ahead := p.lex; ahead.next().kind == '[' {
				if p.groups > 0 {
					p.next()
					p.unexpected()
				}
				return n
			}
		}
		p.next()
		p.attributes(n)
	}
	return n
}

func (p *queryParser) parenthesized() *qnode {
	p.next()
	p.groups++
	var n *qnode
	if p.v2 && p.bare && p.tok.kind == '*' {
		p.next()
		p.star = true
		n = newNode(qWildcard)
	} else {
		n = p.expression(bindAll)
	}
	p.groups--
	p.expect(')')
	return n
}

// words parses dialect 1's words next to each other, which are one clause.
// Unless a quote or a tag's end closes them, a stop word ends them and so does
// a number, but for the second word.
func (p *queryParser) words(closed bool) *qnode {
	first := p.tok
	p.next()
	if p.tok.kind != tokWord && p.tok.kind != tokNumber {
		return tokenNode(normalize(first.text))
	}
	n := newNode(qPhrase).add(listTokenNode(first.text), listTokenNode(p.tok.text))
	p.next()
	for p.tok.kind == tokWord || closed && (p.tok.kind == tokStopword || p.tok.kind == tokNumber) {
		if p.tok.kind != tokStopword {
			n.add(listTokenNode(p.tok.text))
		}
		p.next()
	}
	return n
}

// phrase parses dialect 1's quoted words.
func (p *queryParser) phrase() *qnode {
	p.next()
	if p.tok.kind != tokWord && p.tok.kind != tokNumber {
		p.unexpected()
		return nil
	}
	n := p.words(true)
	n.verbatim = true
	n.exact = n.typ == qPhrase
	p.expect('"')
	return n
}

// term parses a stop word, which is no clause, or dialect 2's word, number,
// parameter or quoted string.
func (p *queryParser) term() *qnode {
	t := p.tok
	p.next()
	switch t.kind {
	case tokWord, tokIsMissing:
		return listTokenNode(t.text)
	case tokAs:
		if p.lex.stopwords["as"] {
			return nil
		}
		return listTokenNode(t.text)
	case tokNumber:
		n := tokenNode(t.text)
		n.verbatim = true
		return n
	case tokParam:
		v := p.param(t.text)
		if _, ok := readNumber(v); ok {
			n := tokenNode(v)
			n.verbatim = true
			return n
		}
		return tokenNode(normalize(v))
	case tokQuoted:
		if t.text == "" {
			return tokenNode("")
		}
		n := newNode(qPhrase)
		n.verbatim, n.exact = true, true
		for _, w := range quotedWords(t.text) {
			n.add(tokenNode(normalize(w)))
		}
		return n
	}
	return nil
}

// quotedWords splits a quoted string where a document's text is split, except
// at a $.
func quotedWords(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case isSpace(c) || isPunct(c) && c != '_' && c != '$':
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func (p *queryParser) affix() *qnode {
	t := p.tok
	p.next()
	n := newNode(qPrefix)
	n.prefix, n.suffix = t.kind != tokSuffix, t.kind != tokPrefix
	if n.str = unescape(t.text); t.param {
		n.str = normalize(p.param(t.text))
	}
	return n
}

func (p *queryParser) pattern() *qnode {
	t := p.tok
	p.next()
	n := newNode(qWildcardQuery)
	if n.str = t.text; t.param {
		n.str = p.param(t.text)
	}
	return n
}

// fuzzy parses a word in one to three pairs of %, the edits it may be away.
func (p *queryParser) fuzzy() *qnode {
	n := newNode(qFuzzy)
	for n.dist < 3 && p.accept('%') {
		n.dist++
	}
	t := p.tok
	switch t.kind {
	case tokWord, tokStopword, tokNumber:
		n.str = normalize(t.text)
	case tokAs, tokIsMissing, tokQuoted:
		n.str = normalize(t.text)
	case tokParam:
		if !p.v2 {
			p.unexpected()
			return nil
		}
		n.str = normalize(p.param(t.text))
	default:
		p.unexpected()
		return nil
	}
	p.next()
	for range n.dist {
		p.expect('%')
	}
	return n
}

// attributes parses => {$name: value; ...} and gives them to the node.
func (p *queryParser) attributes(n *qnode) {
	missing := p.paramErr
	p.expect('{')
	var list [][2]string
	for p.tok.kind == ';' || p.tok.kind == tokParam {
		if p.accept(';') {
			continue
		}
		name := p.tok.text
		p.next()
		p.expect(':')
		value, ok := p.attributeValue()
		if !ok {
			p.unexpected()
			return
		}
		list = append(list, [2]string{name, value})
		if p.tok.kind != ';' {
			break
		}
	}
	p.expect('}')
	if p.err != nil || n == nil {
		return
	}
	if missing != p.paramErr {
		// A parameter that is not there is told before what else is wrong.
		p.fail(p.paramErr)
		return
	}
	if n.knn && p.tok.kind != tokEnd {
		p.unexpected()
		return
	}
	for _, a := range list {
		if err := n.setAttribute(a[0], a[1]); err != nil {
			p.fail(err)
			return
		}
	}
	if n.typ == qToken && n.sounds != soundsUnset {
		p.sounded = append(p.sounded, n)
	}
}

func (p *queryParser) attributeValue() (string, bool) {
	t := p.tok
	value := t.text
	switch t.kind {
	case tokWord, tokNumber:
	case tokParam:
		if !p.v2 {
			return "", false
		}
		if v, ok := p.opts.Params[t.text]; ok {
			value = v
		} else {
			p.param(t.text)
		}
	case tokStopword, tokAs, tokIsMissing, tokQuoted:
		if !p.v2 {
			return "", false
		}
	default:
		return "", false
	}
	p.next()
	return value, true
}

// param returns a parameter's value.
func (p *queryParser) param(name string) string {
	v, ok := p.opts.Params[name]
	if !ok && p.paramErr == nil {
		p.paramErr = CodedError("SEARCH_PARAM_NOT_FOUND ", "Parameter not found `"+CString(name)+"`")
	}
	return v
}

func (p *queryParser) badParam(name, value string) {
	if p.paramErr == nil {
		p.paramErr = CodedError("SEARCH_NUMERIC_VALUE_INVALID ", "Invalid numeric value ("+value+") for parameter `"+name+"`")
	}
}

// bound is an end of a range.
type bound struct {
	value     float64
	exclusive bool
	// param is the parameter that made itself exclusive.
	param string
}

// isNumber reports whether the token starts a number.
func (p *queryParser) isNumber() bool {
	return p.tok.kind == tokNumber || p.tok.kind == '-' || p.v2 && p.tok.kind == tokParam || !p.v2 && p.tok.kind == '('
}

// number parses a number or a parameter, after any minus signs. A parameter
// that is a range's bound may start with a ( of its own.
func (p *queryParser) number(isBound bool) bound {
	t := p.tok
	switch {
	case t.kind == '-':
		p.next()
		b := p.number(isBound)
		b.value = -b.value
		return b
	case t.kind == '(' && !p.v2:
		p.next()
		b := p.number(isBound)
		b.exclusive = true
		return b
	case t.kind == tokNumber:
		p.next()
		v, _ := strconv.ParseFloat(t.text, 64) //nolint:errcheck // one out of range is infinite
		return bound{value: v}
	case t.kind == tokParam && p.v2:
		p.next()
		s := p.param(t.text)
		if _, ok := p.opts.Params[t.text]; !ok {
			return bound{}
		}
		digits, exclusive := s, false
		if isBound {
			digits, exclusive = strings.CutPrefix(s, "(")
		}
		v, ok := readNumber(digits)
		if !ok {
			p.badParam(t.text, s)
		}
		b := bound{value: v, exclusive: exclusive}
		if exclusive {
			b.param = t.text
		}
		return b
	}
	p.unexpected()
	return bound{}
}

func (p *queryParser) rangeBound() bound {
	if p.v2 && p.accept('(') {
		b := p.number(true)
		b.exclusive, b.param = true, ""
		return b
	}
	return p.number(true)
}

// fieldClause parses @field: or @a|b: and what it applies to, or a comparison
// with a number.
func (p *queryParser) fieldClause() *qnode {
	if p.inText {
		p.unexpected()
		return nil
	}
	name := p.tok
	names := []queryToken{name}
	p.next()
	if p.v2 {
		p.field(name)
	}
	for p.accept('|') {
		t := p.tok
		switch {
		case t.kind == tokWord, p.v2 && (t.kind == tokStopword || t.kind == tokAs || t.kind == tokNumber):
		default:
			p.unexpected()
			return nil
		}
		p.next()
		if len(names) == 1 {
			p.checkText(name)
		}
		p.checkText(t)
		names = append(names, t)
	}
	if p.tok.kind == tokCompare && len(names) == 1 {
		return p.compared(name)
	}
	p.expect(':')
	if len(names) == 1 {
		switch p.tok.kind {
		case '{':
			return p.tags(name)
		case '[':
			return p.bracketed(name)
		}
	}
	p.inText = p.v2
	n := p.expression(bindField)
	p.inText = false
	if p.err != nil {
		return nil
	}
	var mask uint64
	for _, t := range names {
		if !p.v2 {
			mask |= p.idx.textFieldBit(unescape(t.text))
		} else if f := p.typed(t, FieldText, "TEXT"); f != nil {
			mask |= f.bit
		}
	}
	n.setMask(mask)
	return n
}

// field looks a clause's field up. Dialect 2 refuses one the index lacks.
func (p *queryParser) field(t queryToken) *Field {
	f := p.idx.Field(unescape(t.text))
	if f == nil && p.v2 {
		p.fail(syntaxAt("Unknown field", t))
	}
	return f
}

// typed is field, of the type the clause is for.
func (p *queryParser) typed(t queryToken, want FieldType, name string) *Field {
	if p.err != nil {
		return nil
	}
	f := p.field(t)
	if f != nil && p.v2 && f.Type != want {
		p.fail(syntaxAt("Expected a "+name+" field", t))
		return nil
	}
	return f
}

func (p *queryParser) checkText(t queryToken) {
	if p.v2 {
		p.typed(t, FieldText, "TEXT")
	}
}

// compared parses the operator and the number of @field>1.
func (p *queryParser) compared(name queryToken) *qnode {
	op := p.tok.text
	p.next()
	v := p.number(false).value
	f := p.typed(name, FieldNumeric, "NUMERIC")
	if f == nil {
		return nil
	}
	n := rangeNode(name, bound{value: math.Inf(-1)}, bound{value: math.Inf(1)})
	if op[0] != '<' {
		n.lo, n.loIncl = v, op != ">"
	}
	if op[0] != '>' {
		n.hi, n.hiIncl = v, op != "<"
	}
	if op == "!=" {
		return newNode(qNot).add(n)
	}
	return n
}

func rangeNode(name queryToken, lo, hi bound) *qnode {
	n := newNode(qNumeric)
	n.field = unescape(name.text)
	n.lo, n.hi, n.loIncl, n.hiIncl = lo.value, hi.value, !lo.exclusive, !hi.exclusive
	return n
}

// missing parses ismissing(@field). Where no field may be named it is a
// word.
func (p *queryParser) missing() *qnode {
	if p.inText {
		return p.term()
	}
	p.text = false
	p.next()
	p.expect('(')
	name := p.tok
	p.expect(tokField)
	if p.tok.kind != ')' {
		p.unexpected()
		return nil
	}
	f := p.field(name)
	if f == nil {
		return nil
	}
	if !f.IndexMissing {
		p.fail(syntaxAt("'ismissing' requires defining the field with 'INDEXMISSING'", name))
		return nil
	}
	p.next()
	n := newNode(qMissing)
	n.field = unescape(name.text)
	return n
}

// tags parses {a | b}. Dialect 1 does not need the }, and takes a | after it
// for one more tag.
func (p *queryParser) tags(name queryToken) *qnode {
	p.next()
	n := newNode(qTag)
	n.field = unescape(name.text)
	n.add(p.tag())
	for {
		if p.accept('|') {
			n.add(p.tag())
			continue
		}
		if p.v2 {
			p.expect('}')
			break
		}
		if !p.accept('}') {
			break
		}
	}
	if p.typed(name, FieldTag, "TAG") == nil {
		return nil
	}
	return n
}

// tag parses a tag: a word, or in dialect 2 several, or an affix or a pattern.
func (p *queryParser) tag() *qnode {
	t := p.tok
	if !p.v2 && (t.kind == tokWord || t.kind == tokNumber) {
		if n := p.words(true); n.typ == qPhrase {
			return n
		}
		return tokenNode(t.text)
	}
	switch p.tok.kind {
	case tokPrefix, tokSuffix, tokInfix:
		return p.affix()
	case tokPattern:
		return p.pattern()
	}
	var words []*qnode
	for {
		t := p.tok
		switch t.kind {
		case tokWord, tokNumber, tokStopword:
			words = append(words, tokenNode(t.text))
			p.next()
		case tokAs, tokIsMissing, tokQuoted:
			words = append(words, tokenNode(t.text))
			p.next()
		case tokParam:
			if p.v2 {
				p.next()
				words = append(words, tokenNode(p.param(t.text)))
				break
			}
			fallthrough
		default:
			if len(words) == 0 {
				p.unexpected()
				return nil
			}
			if len(words) == 1 {
				return words[0]
			}
			return newNode(qPhrase).add(words...)
		}
		if !p.v2 {
			return tokenNode(t.text)
		}
	}
}

// bracketed parses what a field's [...] holds: a numeric range, a circle, and
// in dialect 2 a shape or a vector range.
func (p *queryParser) bracketed(name queryToken) *qnode {
	p.next()
	if p.v2 {
		switch p.tok.kind {
		case tokWord, tokStopword, tokAs, tokIsMissing, tokQuoted:
			return p.command(name)
		}
	}
	lo := p.rangeBound()
	hi := lo
	if !p.v2 || p.tok.kind != ']' || lo.exclusive {
		hi = p.rangeBound()
	}
	written := lo.exclusive && lo.param == "" || hi.exclusive && hi.param == ""
	if p.isNumber() && (!p.v2 || !written) {
		for _, b := range []bound{lo, hi} {
			if b.param != "" {
				p.badParam(b.param, p.opts.Params[b.param])
			}
		}
		return p.circle(name, lo.value, hi.value)
	}
	p.expect(']')
	f := p.typed(name, FieldNumeric, "NUMERIC")
	if f == nil {
		return nil
	}
	n := rangeNode(name, lo, hi)
	n.field = f.Name
	return n
}

func (p *queryParser) circle(name queryToken, lon, lat float64) *qnode {
	n := newNode(qGeo)
	n.field, n.lon, n.lat, n.radius = unescape(name.text), lon, lat, p.number(false).value
	if p.tok.kind != tokWord && !p.v2 {
		p.unexpected()
		return nil
	}
	unit, ok := p.attributeValue()
	if !ok {
		p.unexpected()
		return nil
	}
	p.expect(']')
	n.unit = strings.ToLower(unit)
	if _, ok := geoMeters[n.unit]; !ok {
		err := CodedError("SEARCH_SYNTAX ", "Invalid GeoFilter unit")
		if !p.v2 {
			p.fail(err)
		} else if p.paramErr == nil {
			p.paramErr = err
		}
	}
	f := p.typed(name, FieldGeo, "GEO")
	if f == nil {
		return nil
	}
	n.field = f.Name
	return n
}

// command parses [PREDICATE $shape] or [VECTOR_RANGE radius $vector].
func (p *queryParser) command(name queryToken) *qnode {
	word := p.tok
	p.next()
	arg := p.tok
	if arg.kind == tokParam {
		if ahead := p.lex; ahead.next().kind == ']' {
			p.next()
			p.next()
			return p.shape(name, word, arg)
		}
	}
	if arg.kind != tokParam && !p.isNumber() {
		p.unexpected()
		return nil
	}
	n := newNode(qVector)
	n.field = unescape(name.text)
	n.radius = p.number(false).value
	blob := p.tok
	p.expect(tokParam)
	if p.err != nil {
		return nil
	}
	if !strings.EqualFold(word.text, "VECTOR_RANGE") {
		p.fail(syntaxAt("Syntax error: expecting vector similarity range command", word))
		return nil
	}
	n.str, n.blob = blob.text, p.param(blob.text)
	p.expect(']')
	if p.typed(name, FieldVector, "VECTOR") == nil {
		return nil
	}
	return n
}

func (p *queryParser) shape(name, predicate, arg queryToken) *qnode {
	if p.err != nil {
		return nil
	}
	n := newNode(qGeoShape)
	n.field = unescape(name.text)
	dist, ok := geoPredicates[strings.ToUpper(predicate.text)]
	if !ok {
		p.fail(CodedError("SEARCH_SYNTAX ", "Syntax error: Expecting a geoshape predicate at offset "+strconv.Itoa(arg.pos)))
		return nil
	}
	if p.typed(name, FieldGeoShape, "GEOSHAPE") == nil {
		return nil
	}
	n.dist, n.str = dist, p.param(arg.text)
	return n
}

// nearestVectors parses [KNN k @field $vector name value ... AS name] and its
// attributes, asked of the documents the filter finds.
func (p *queryParser) nearestVectors(filter *qnode) *qnode {
	p.next()
	n := newNode(qVector)
	n.knn, n.byScore = true, p.star
	word := p.tok
	switch word.kind {
	case tokWord, tokStopword, tokAs, tokIsMissing, tokQuoted:
		p.next()
	default:
		p.unexpected()
		return nil
	}
	switch k := p.tok; {
	case k.kind == tokNumber && k.whole:
		p.next()
		n.k = math.MinInt
		if v, err := strconv.ParseInt(k.text, 10, 64); err == nil {
			n.k = int(min(v, math.MaxInt))
		}
	case k.kind == tokParam:
		p.next()
		if s, ok := p.opts.Params[k.text]; !ok {
			p.param(k.text)
		} else if v, err := strconv.ParseInt(s, 10, 64); err != nil || v < 0 {
			p.badParam(k.text, s)
		} else {
			n.k = int(min(v, math.MaxInt))
		}
	default:
		p.unexpected()
		return nil
	}
	name := p.tok
	p.expect(tokField)
	if p.tok.kind == tokParam {
		p.field(name)
	}
	blob := p.tok
	p.expect(tokParam)
	if p.err != nil {
		return nil
	}
	if p.typed(name, FieldVector, "VECTOR") == nil {
		return nil
	}
	if !strings.EqualFold(word.text, "KNN") {
		p.fail(syntaxAt("Syntax error: Expecting Vector Similarity command", word))
		return nil
	}
	n.field = unescape(name.text)
	n.str, n.blob = blob.text, p.param(blob.text)
	n.yield = "__" + n.field + "_score"
	for p.err == nil && p.tok.kind != ']' {
		option := p.tok
		switch option.kind {
		case tokWord, tokStopword, tokQuoted, tokAs:
			p.next()
		default:
			p.unexpected()
			return nil
		}
		value, ok := p.attributeValue()
		if !ok {
			p.unexpected()
			return nil
		}
		if option.kind == tokAs {
			n.yield, n.yieldGiven = value, true
			break
		}
		n.vecAttrs = append(n.vecAttrs, [2]string{option.text, value})
	}
	p.expect(']')
	if p.err != nil {
		return nil
	}
	if !p.star && filter != nil {
		n.add(filter)
	}
	if p.accept(tokArrow) {
		p.attributes(n)
	}
	return n
}
