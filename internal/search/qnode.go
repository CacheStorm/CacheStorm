package search

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/snowball"
	"github.com/cachestorm/cachestorm/internal/store"
)

type qtype uint8

const (
	qPhrase qtype = iota
	qUnion
	qToken
	qPrefix
	qNot
	qOptional
	qNumeric
	qTag
	qGeo
	qFuzzy
	qWildcard
	qVector
	qWildcardQuery
	qMissing
	// qGeoShape is @field:[PREDICATE $shape]: str is the WKT, dist the
	// predicate (see geoshape.go), shape it parsed.
	qGeoShape
	// qIDs is INKEYS: the documents of keys, as RediSearch's id list.
	qIDs
)

// allFields is the field mask of a node no modifier restricts.
const allFields = ^uint64(0)

// Node is a parsed query: a tree of RediSearch query nodes. A nil Node
// matches nothing.
type Node = *qnode

type qnode struct {
	typ      qtype
	children []*qnode
	mask     uint64
	weight   float64
	// weighted marks a node with a $weight attribute.
	weighted bool
	verbatim bool
	// exact marks a quoted phrase, whose words must follow each other.
	exact bool
	// str is a token's term, an affix's or a fuzzy term's text.
	str string
	// raw is a term-list token's text as the query wrote it, which a tag
	// value takes in its own case.
	raw      string
	expanded bool
	// phonetic is the node's $phonetic attribute: 0 unset, 1 true, 2
	// false.
	phonetic int8
	shape    *geoShape
	// slop (with hasSlop) and inOrder constrain where an intersection's
	// terms lie: SLOP and INORDER, or $slop and $inorder.
	slop             int
	hasSlop, inOrder bool
	// slopAttr marks a $slop attribute of 0 or more, and inOrderSet an
	// $inorder one, attrInOrder its value: FT.EXPLAIN prints them, and
	// they check the node's fields' order as SLOP and INORDER do.
	slopAttr, inOrderSet, attrInOrder bool
	// prefix and suffix tell an affix's kind: both for an infix.
	prefix, suffix bool
	dist           int
	// field is a numeric, geo or tag node's field name.
	field          string
	lo, hi         float64
	loIncl, hiIncl bool
	lon, lat       float64
	radius         float64
	unit           string
	// terms are an affix's or a fuzzy term's index terms, in order, which
	// a query fills in before matching.
	terms []string
	// A vector query: KNN (k nearest, the root of a query, whose child is
	// the filter) or a range; str is the blob parameter's name, blob its
	// value, yield the field the distance is returned as.
	knn      bool
	k        int
	byScore  bool
	blob     string
	yield    string
	vecAttrs [][2]string
	// keys are a qIDs node's keys.
	keys map[string]bool
	// keyList are the INKEYS keys in their order, and explainIDs their
	// document ids for FT.EXPLAIN (0 for a key the index lacks).
	keyList    []string
	explainIDs []int64
	// null marks an id list that is RediSearch's NULL node.
	null bool
	// scopeMask is the mask the query gave the node, before INFIELDS,
	// which RediSearch applies when it reads, not to the node.
	scopeMask uint64
	inFields  bool
}

func newNode(t qtype) *qnode { return &qnode{typ: t, mask: allFields, weight: 1} }

// notStep is the parsers' not_step (RediSearch 8.10): the negation of a
// negation is its child.
func notStep(child *qnode) *qnode {
	if child == nil {
		return nil
	}
	if child.typ == qNot {
		return child.children[0]
	}
	return newNode(qNot).add(child)
}

func tokenNode(s string) *qnode {
	n := newNode(qToken)
	n.str = s
	return n
}

// listTokenNode is a term of a term list: normalized, and as written.
func listTokenNode(raw string) *qnode {
	n := tokenNode(normalize(raw))
	n.raw = raw
	return n
}

// tagWord is a word of a tag value as the query wrote it.
func tagWord(w *qnode) string {
	if w.raw != "" {
		return w.raw
	}
	return w.str
}

func (n *qnode) add(children ...*qnode) *qnode {
	n.children = append(n.children, children...)
	return n
}

// setMask restricts n and its children to the fields of mask.
// applyInFields limits the node to INFIELDS's fields, keeping its own.
func (n *qnode) applyInFields(mask uint64) {
	if n == nil {
		return
	}
	if !n.inFields {
		n.scopeMask, n.inFields = n.mask, true
	}
	n.mask &= mask
	for _, c := range n.children {
		c.applyInFields(mask)
	}
}

func (n *qnode) setMask(mask uint64) {
	if n == nil {
		return
	}
	n.mask &= mask
	for _, c := range n.children {
		c.setMask(mask)
	}
}

// textFieldBit is a TEXT field's bit in field masks; 0 for any other.
func (idx *Index) textFieldBit(name string) uint64 {
	f := idx.Field(name)
	if f == nil || f.Type != FieldText || f.NoIndex {
		return 0
	}
	return fieldBit(f.pos)
}

// expand adds stems to the terms of n, as RediSearch's stemming query
// expander does: a term becomes a union of itself, "+stem" and the stem.
func (idx *Index) expand(pn **qnode, lang string) {
	n := *pn
	if n == nil || n.verbatim || n.typ == qPhrase && n.exact || n.typ == qTag {
		return
	}
	// The expander looks at the fields the query gave the node, not at
	// INFIELDS, which RediSearch applies when it reads.
	scope := n.mask
	if n.inFields {
		scope = n.scopeMask
	}
	if scope != allFields && !idx.stemmable(scope) {
		return
	}
	if n.typ != qToken {
		for i := range n.children {
			idx.expand(&n.children[i], lang)
		}
		return
	}
	if n.str == "" {
		return
	}
	u := n
	union := func() {
		if u.typ != qUnion {
			u = newNode(qUnion)
			u.mask = n.mask
			u.add(n)
			*pn = u
		}
	}
	for _, g := range idx.synonymGroups(n.str) {
		union()
		syn := tokenNode(g)
		syn.expanded, syn.mask = true, n.mask
		u.add(syn)
	}
	// RediSearch's default expander: synonyms, then the sound of the
	// word where a field of the query matches by sound, then stems.
	if n.phonetic == 1 || n.phonetic == 0 && idx.phoneticIn(scope) {
		if code := phoneticCode(n.str); code != "" {
			union()
			ph := tokenNode(code)
			ph.expanded, ph.mask = true, n.mask
			u.add(ph)
		}
	}
	st, ok := snowball.Stem(lang, n.str)
	if !ok {
		return
	}
	union()
	mask := scope
	if mask != allFields {
		for i := range idx.Fields {
			if idx.Fields[i].NoStem {
				mask &^= fieldBit(i)
			}
		}
	}
	mask &= n.mask
	plus := tokenNode("+" + st)
	plus.expanded, plus.mask = true, mask
	u.add(plus)
	if st != n.str {
		word := tokenNode(st)
		word.expanded, word.mask = true, mask
		u.add(word)
	}
}

// stemmable reports whether mask holds a TEXT field that stems.
func (idx *Index) stemmable(mask uint64) bool {
	for i := range idx.Fields {
		f := &idx.Fields[i]
		if mask&fieldBit(i) != 0 && f.Type == FieldText && !f.NoStem {
			return true
		}
	}
	return false
}

// Explain renders n as FT.EXPLAIN does. A TAG field's values print
// differently once the field holds a value in st.
func (idx *Index) Explain(n Node, st *store.Store) string {
	if n == nil {
		return "<empty>\n"
	}
	var tagged map[int]bool
	if st != nil {
		tagged = idx.taggedFields(st)
	}
	if st != nil {
		idx.explainIDs(n, st)
	}
	var b strings.Builder
	idx.dump(&b, n, 0, tagged)
	return b.String()
}

// explainIDs gives each INKEYS node the document ids of its keys.
func (idx *Index) explainIDs(n *qnode, st *store.Store) {
	if n == nil {
		return
	}
	if n.typ == qIDs {
		c := idx.cache(st)
		c.mu.Lock()
		c.syncLocked(idx, st)
		n.explainIDs = n.explainIDs[:0]
		for _, k := range n.keyList {
			var id int64
			if d := c.docs[k]; d != nil {
				id = d.id
			}
			n.explainIDs = append(n.explainIDs, id)
		}
		c.mu.Unlock()
	}
	for _, ch := range n.children {
		idx.explainIDs(ch, st)
	}
}

func pad(b *strings.Builder, depth int) { b.WriteString(strings.Repeat("  ", depth)) }

func (idx *Index) dump(b *strings.Builder, n *qnode, depth int, tagged map[int]bool) {
	pad(b, depth)
	idx.dumpMask(b, n)
	children := func() {
		for _, c := range n.children {
			idx.dump(b, c, depth+1, tagged)
		}
		pad(b, depth)
		b.WriteString("}")
	}
	idx.dumpNode(b, n, depth, tagged, children)
}

// dumpMask prints the TEXT fields a node is limited to, as RediSearch
// prefixes it.
func (idx *Index) dumpMask(b *strings.Builder, n *qnode) {
	if n.mask == 0 {
		b.WriteString("@NULL:")
	}
	if n.mask != 0 && n.mask != allFields && n.typ != qNumeric && n.typ != qGeo {
		b.WriteString("@")
		k := 0
		for i := 0; i < 64; i++ {
			if n.mask&(1<<uint(i)) == 0 {
				continue
			}
			if k > 0 {
				b.WriteString("|")
			}
			name := "n/a"
			for j := range idx.Fields {
				if fieldBit(j) == 1<<uint(i) && idx.Fields[j].Type == FieldText {
					name = idx.Fields[j].Name
					break
				}
			}
			b.WriteString(name)
			k++
		}
		b.WriteString(":")
	}
}

func (idx *Index) dumpNode(b *strings.Builder, n *qnode, depth int, tagged map[int]bool, children func()) {
	switch n.typ {
	case qPhrase:
		if n.exact {
			b.WriteString("EXACT {\n")
		} else {
			b.WriteString("INTERSECT {\n")
		}
		children()
	case qToken:
		if n.str == "" {
			b.WriteString(`""`)
		} else {
			b.WriteString(n.str)
		}
		if n.expanded {
			b.WriteString("(expanded)")
		}
		if n.weight != 1 {
			fmt.Fprintf(b, " => {$weight: %s;}", formatG(n.weight))
		}
		b.WriteString("\n")
		return
	case qPrefix:
		kind := "SUFFIX"
		switch {
		case n.prefix && n.suffix:
			kind = "INFIX"
		case n.prefix:
			kind = "PREFIX"
		}
		b.WriteString(kind + "{")
		if n.suffix {
			b.WriteString("*")
		}
		b.WriteString(n.str)
		if n.prefix {
			b.WriteString("*")
		}
		b.WriteString("}")
	case qNot:
		b.WriteString("NOT{\n")
		children()
	case qOptional:
		b.WriteString("OPTIONAL{\n")
		children()
	case qNumeric:
		fmt.Fprintf(b, "NUMERIC {%s %s @%s %s %s}", cfmtF(n.lo), lessSign(n.loIncl), n.field, lessSign(n.hiIncl), cfmtF(n.hi))
	case qIDs:
		if n.null {
			b.WriteString("<empty>")
			break
		}
		// RediSearch lists the document id of each key the index holds.
		b.WriteString("IDS {")
		for _, id := range n.explainIDs {
			if id != 0 {
				fmt.Fprintf(b, "%d,", id)
			}
		}
		b.WriteString("}")
	case qUnion:
		b.WriteString("UNION {\n")
		children()
	case qTag:
		b.WriteString("TAG:@" + n.field + " {\n")
		idx.dumpTagValues(b, n, depth+1, tagged)
		pad(b, depth)
		b.WriteString("}")
	case qGeo:
		fmt.Fprintf(b, "GEO %s:{%s,%s --> %s %s}", n.field, cfmtF(n.lon), cfmtF(n.lat), cfmtF(n.radius), n.unit)
	case qWildcard:
		b.WriteString("<WILDCARD>")
	case qWildcardQuery:
		b.WriteString("WILDCARD{" + n.str + "}")
	case qMissing:
		b.WriteString("ISMISSING{" + n.field + "}")
	case qGeoShape:
		fmt.Fprintf(b, "GEOSHAPE{%d %s}", n.dist, n.str)
	case qVector:
		b.WriteString("VECTOR {")
		if len(n.children) > 0 {
			b.WriteString("\n")
			for _, c := range n.children {
				idx.dump(b, c, depth+1, tagged)
			}
			pad(b, depth)
			b.WriteString("} => {")
		}
		if n.knn {
			fmt.Fprintf(b, "K=%d nearest vectors to `$%s` ", n.k, n.str)
		} else {
			fmt.Fprintf(b, "Vectors that are within %s distance radius from `$%s` ", formatG(n.radius), n.str)
		}
		b.WriteString("in vector index associated with field @" + n.field)
		for _, a := range n.vecAttrs {
			b.WriteString(", " + a[0] + " = " + a[1])
		}
		if n.yield != "" {
			b.WriteString(", yields distance as `" + n.yield + "`")
		}
		b.WriteString("}")
	case qFuzzy:
		b.WriteString("FUZZY{" + n.str + "}")
	}
	if n.weight != 1 || n.slopAttr || n.attrInOrder {
		b.WriteString(" => {")
		if n.weight != 1 {
			fmt.Fprintf(b, " $weight: %s;", formatG(n.weight))
		}
		if n.slopAttr {
			fmt.Fprintf(b, " $slop: %d;", n.slop)
		}
		if n.attrInOrder || n.slopAttr {
			fmt.Fprintf(b, " $inorder: %t;", n.attrInOrder)
		}
		b.WriteString(" }")
	}
	b.WriteString("\n")
}

// dumpTagValues prints a tag node's values as RediSearch does. Once the
// field holds a value (RediSearch has made its tag index), they print as
// they are looked up: unescaped, and lower-cased unless the field is
// CASESENSITIVE; before, as the query wrote them. A value of several words
// is one value, printed on one line (RediSearch 8.12; 8.2 printed it as an
// INTERSECT of its words), an empty word as "".
func (idx *Index) dumpTagValues(b *strings.Builder, n *qnode, depth int, tagged map[int]bool) {
	f := idx.Field(n.field)
	if f == nil || f.Type != FieldTag {
		f = &Field{}
	}
	norm := func(v string) string { return tagValue(f, v) }
	if f.Type != FieldTag || !tagged[f.pos] {
		norm = func(v string) string { return v }
	}
	for _, c := range n.children {
		switch c.typ {
		case qToken, qPhrase:
			pad(b, depth)
			if c.typ == qToken {
				// RediSearch 8.12 prints one word with the fields a scope
				// limits it to, a value of several words without them.
				idx.dumpMask(b, c)
			}
			v := c.str
			if c.typ == qPhrase {
				words := make([]string, len(c.children))
				for i, w := range c.children {
					words[i] = tagWord(w)
					if words[i] == "" {
						words[i] = `""`
					}
				}
				v = strings.Join(words, " ")
			}
			if v = norm(v); v == "" {
				v = `""`
			}
			b.WriteString(v + "\n")
		case qPrefix:
			affix := *c
			affix.str = norm(c.str)
			idx.dump(b, &affix, depth, tagged)
		case qWildcardQuery:
			pattern := *c
			if tagged[f.pos] && f.Type == FieldTag && !f.CaseSensitive {
				pattern.str = strings.ToLower(c.str)
			}
			idx.dump(b, &pattern, depth, tagged)
		default:
			idx.dump(b, c, depth, tagged)
		}
	}
}

func lessSign(incl bool) string {
	if incl {
		return "<="
	}
	return "<"
}

func formatG(f float64) string { return strconv.FormatFloat(f, 'g', 6, 64) }

// FormatCG is C's %g.
func FormatCG(f float64) string {
	switch {
	case f != f:
		if math.Signbit(f) {
			return "-nan"
		}
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'g', 6, 64)
	if strings.Contains(s, "e") {
		mant, exp, _ := strings.Cut(s, "e")
		if strings.Contains(mant, ".") {
			mant = strings.TrimRight(strings.TrimRight(mant, "0"), ".")
		}
		sign := exp[0]
		digits := exp[1:]
		if len(digits) < 2 {
			digits = "0" + digits
		}
		return mant + "e" + string(sign) + digits
	}
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// cfmtF formats like C's %f.
func cfmtF(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	return strconv.FormatFloat(f, 'f', 6, 64)
}

// fillTerms gives each affix and fuzzy node in n the index terms it
// covers: the first ones in order, up to RediSearch's limit.
func (c *docCache) fillTerms(idx *Index, n *qnode) error {
	if n == nil {
		return nil
	}
	switch n.typ {
	case qPrefix, qFuzzy, qWildcardQuery:
		if n.terms != nil {
			return nil
		}
		n.terms = []string{}
		s := strings.ToLower(n.str)
		if n.typ == qPrefix && len(n.str) < minPrefixLength() {
			return nil
		}
		ordered, err := c.eachAffixTerm(idx, n, s, func(t string) {
			if n.typ == qFuzzy && levenshteinWithin(s, t, n.dist) || n.typ == qPrefix && affixMatch(n, s, t) ||
				n.typ == qWildcardQuery && wildcardMatch(s, t) {
				n.terms = append(n.terms, t)
			}
		})
		if err != nil {
			return err
		}
		if !ordered {
			// RediSearch's term trie gives them in order.
			sort.Strings(n.terms)
		}
		if max := maxPrefixExpansions(); len(n.terms) > max {
			n.terms = n.terms[:max]
		}
	case qTag:
		return nil
	}
	for _, ch := range n.children {
		if err := c.fillTerms(idx, ch); err != nil {
			return err
		}
	}
	return nil
}

var errContainsNoSuffixTrie = CodedError("SEARCH_GENERIC ", "Contains query on fields without WITHSUFFIXTRIE support")

// eachAffixTerm calls f with each term a suffix, infix, w'...', prefix or
// fuzzy node is matched against, and reports whether it gave them in
// RediSearch's order. As in RediSearch, an index with a TEXT field
// WITHSUFFIXTRIE takes a suffix's, an infix's or a pattern's terms from its
// suffix trie, which holds only that field's terms, in the trie's order,
// and refuses such a node limited to other fields; a pattern of nothing but
// * (which the trie cannot use), a prefix or a fuzzy term reads every term.
func (c *docCache) eachAffixTerm(idx *Index, n *qnode, s string, f func(string)) (bool, error) {
	suffix := n.typ == qPrefix && n.suffix || n.typ == qWildcardQuery && strings.Trim(s, "*") != ""
	mask := idx.suffixMask()
	if !suffix || mask == 0 {
		for t := range c.terms {
			f(t)
		}
		return false, nil
	}
	if !idx.suffixScopeOK(n, mask) {
		return false, errContainsNoSuffixTrie
	}
	c.suffix.each(n, s, func(t string) {
		// A term no document holds any more has no reader, as in
		// RediSearch, and takes no place in the expansion.
		if _, ok := c.terms[t]; ok {
			f(t)
		}
	})
	return true, nil
}

// suffixScopeOK reports whether a node read from the suffix trie (of the
// fields in mask) is limited to fields the trie covers, or to none.
func (idx *Index) suffixScopeOK(n *qnode, mask uint64) bool {
	m := n.mask
	if n.inFields {
		m = n.scopeMask
	}
	return m == allFields || m&^mask == 0
}

// CheckSuffixScope returns RediSearch's error for a suffix, infix or
// w'...' node limited to a TEXT field without a suffix trie, in an index
// that has one, as FT.EXPLAIN and a search report it.
func (idx *Index) CheckSuffixScope(n Node) error {
	mask := idx.suffixMask()
	if mask == 0 {
		return nil
	}
	var walk func(*qnode) error
	walk = func(n *qnode) error {
		if n == nil || n.typ == qTag {
			return nil
		}
		suffix := n.typ == qPrefix && n.suffix && len(n.str) >= minPrefixLength() ||
			n.typ == qWildcardQuery && strings.Trim(n.str, "*") != ""
		if suffix && !idx.suffixScopeOK(n, mask) {
			return errContainsNoSuffixTrie
		}
		for _, c := range n.children {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(n)
}

// suffixMask is the TEXT fields WITHSUFFIXTRIE.
func (idx *Index) suffixMask() uint64 {
	var m uint64
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.Type == FieldText && f.WithSuffixTrie {
			m |= fieldBit(i)
		}
	}
	return m
}

func affixMatch(n *qnode, s, t string) bool {
	switch {
	case n.typ == qWildcardQuery:
		return wildcardMatch(s, t)
	case n.prefix && n.suffix:
		return strings.Contains(t, s)
	case n.prefix:
		return strings.HasPrefix(t, s)
	default:
		return strings.HasSuffix(t, s)
	}
}

// tagAffixLongEnough reports whether a tag affix is long enough to expand:
// MINPREFIX bounds prefixes, suffixes and infixes, not w'...' patterns.
func tagAffixLongEnough(affix *qnode, want string) bool {
	return affix.typ == qWildcardQuery || len(want) >= minPrefixLength()
}

// wildcardMatch matches a w'...' pattern: * is any run of characters, ?
// any one character.
func wildcardMatch(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	star, mark := -1, 0
	i, j := 0, 0
	for j < len(t) {
		switch {
		case i < len(p) && (p[i] == '?' || p[i] == t[j]):
			i++
			j++
		case i < len(p) && p[i] == '*':
			star, mark = i, j
			i++
		case star >= 0:
			i, mark = star+1, mark+1
			j = mark
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// levenshteinWithin reports whether a and b are at most max edits apart,
// counting runes.
func levenshteinWithin(a, b string, limit int) bool {
	ra, rb := []rune(a), []rune(b)
	if d := len(ra) - len(rb); d > limit || -d > limit {
		return false
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		best := cur[0]
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			best = min(best, cur[j])
		}
		if best > limit {
			return false
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)] <= limit
}

// tagValue is the tag a tag query child names: its text, without escapes,
// in lower case unless the field is case sensitive.
func tagValue(f *Field, s string) string {
	s = unescape(s)
	if !f.CaseSensitive {
		s = strings.ToLower(s)
	}
	return s
}

// unescape drops the backslashes that escape punctuation or spaces.
func unescape(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && isPunctOrSpace(s[i+1]) {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isPunctOrSpace(c byte) bool {
	return isSpace(c) || isPunct(c)
}

// tagChild is the value a tag query child stands for, and whether it is
// an affix or a w'...' pattern to match tags against.
func tagChild(f *Field, c *qnode) (string, *qnode) {
	switch c.typ {
	case qPrefix:
		return tagValue(f, c.str), c
	case qWildcardQuery:
		if f.CaseSensitive {
			return c.str, c
		}
		return strings.ToLower(c.str), c
	case qPhrase:
		words := make([]string, len(c.children))
		for i, w := range c.children {
			words[i] = tagWord(w)
		}
		return tagValue(f, strings.Join(words, " ")), nil
	}
	return tagValue(f, c.str), nil
}

// matchTag scores a document's tags against a tag node: each child of the
// union scores on its own, and an affix scores its first tag in order.
func (idx *Index) matchTag(n *qnode, doc *Document, stats *Stats) (bool, float64) {
	f := idx.Field(n.field)
	if f == nil || f.Type != FieldTag {
		return false, 0
	}
	tags := doc.field(f.pos).strs
	matched, total := false, 0.0
	for _, c := range n.children {
		want, affix := tagChild(f, c)
		best, found := "", false
		for _, tag := range tags {
			ok := tag == want
			if affix != nil {
				ok = tagAffixLongEnough(affix, want) && affixMatch(affix, want, tag)
			}
			if ok && (!found || tag < best) {
				best, found = tag, true
			}
		}
		if found {
			matched = true
			if !stats.noTagScore {
				total += stats.bm25(stats.idf(stats.tagDocs(f.pos, best)), 1, doc)
			}
		}
	}
	return matched, total * n.weight
}

func (idx *Index) exactPhrase(n *qnode, doc *Document) bool {
	stream := idx.wordStream(doc)
	children := n.children
	if len(children) > 0 && children[0].typ == qIDs {
		// INKEYS's id list has no positions to count.
		children = children[1:]
	}
	offsets := make([][]int, len(children))
	for i, c := range children {
		if c.typ != qToken {
			return false
		}
		for _, sw := range stream {
			if sw.w == c.str {
				offsets[i] = append(offsets[i], sw.pos)
			}
		}
	}
	return withinRangeInOrder(offsets, 0)
}

// withinRangeInOrder and withinRangeUnordered are RediSearch 8.10's range
// checks over each term's positions; a single list is always within.
func withinRangeInOrder(offsets [][]int, maxSlop int) bool {
	return withinRangeInts(offsets, maxSlop, true)
}

func withinRangeUnordered(offsets [][]int, maxSlop int) bool {
	return withinRangeInts(offsets, maxSlop, false)
}

func withinRangeInts(offsets [][]int, maxSlop int, inOrder bool) bool {
	if len(offsets) <= 1 {
		return true
	}
	lists := make([][]uint32, len(offsets))
	for i, o := range offsets {
		lists[i] = make([]uint32, len(o))
		for k, p := range o {
			lists[i][k] = uint32(p)
		}
	}
	return withinRangeLists(lists, maxSlop, inOrder)
}

// applySlop gives the intersections of a query SLOP and INORDER, where
// their own attributes do not say otherwise.
func applySlop(n *qnode, opts QueryOptions) {
	if n == nil {
		return
	}
	if n.typ == qPhrase && !n.exact {
		if opts.HasSlop && !n.hasSlop {
			n.slop, n.hasSlop = opts.Slop, true
		}
		if opts.InOrder {
			n.inOrder = true
		}
	}
	for _, c := range n.children {
		applySlop(c, opts)
	}
}

// phraseWithin reports whether doc holds the intersection's terms within
// its slop, in order with inOrder, as RediSearch's IndexResult_IsWithinRange
// checks their positions: children without positions (negations, numeric
// or tag filters) are left out.
func (idx *Index) phraseWithin(n *qnode, doc *Document) bool {
	stream := idx.wordStream(doc)
	var offsets [][]int
	for _, c := range n.children {
		if pos := idx.nodeOffsets(c, stream); len(pos) > 0 {
			offsets = append(offsets, pos)
		}
	}
	if len(offsets) == 0 {
		return true
	}
	slop := math.MaxInt32
	if n.hasSlop {
		slop = n.slop
	}
	if n.inOrder {
		return withinRangeInOrder(offsets, slop)
	}
	return withinRangeUnordered(offsets, slop)
}

// streamWord is a word of a document's text and the field it is in.
type streamWord struct {
	w string
	f *Field
	// lang is the document's language, which stemmed the word.
	lang string
	// pos is the word's position in the document, from 1.
	pos int
}

// wordStream is the document's indexed words in position order:
// RediSearch's term offsets, with their fields and positions.
func (idx *Index) wordStream(doc *Document) []streamWord {
	var out []streamWord
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.Type == FieldText {
			for _, w := range doc.field(i).strs {
				out = append(out, streamWord{w, f, doc.lang, doc.position(len(out))})
			}
		}
	}
	return out
}

// nodeOffsets are the positions, from 1, of the words a query node matches
// in the document's text: its terms, their stems, sounds and synonyms.
func (idx *Index) nodeOffsets(n *qnode, stream []streamWord) []int {
	var terms []string
	var collect func(*qnode)
	collect = func(n *qnode) {
		if n.typ == qToken {
			terms = append(terms, n.str)
		}
		if n.typ == qNot {
			return
		}
		for _, c := range n.children {
			collect(c)
		}
	}
	collect(n)
	var out []int
	for _, sw := range stream {
		for _, t := range terms {
			if idx.termAt(t, sw) {
				out = append(out, sw.pos)
				break
			}
		}
	}
	return out
}

// termAt reports whether index term t was recorded at a word: the word
// itself, "+stem" in a field that stems, "<sound" in a PHONETIC field,
// "~group" for a word of a synonym group.
func (idx *Index) termAt(t string, sw streamWord) bool {
	switch {
	case sw.w == t:
		return true
	case strings.HasPrefix(t, "+"):
		if sw.f.NoStem || len(sw.w) < minStemLength() || sw.w == t[1:] {
			return false
		}
		st, ok := snowball.Stem(sw.lang, sw.w)
		return ok && st == t[1:]
	case strings.HasPrefix(t, "<"):
		return sw.f.Phonetic && len(sw.w) >= minPhoneticLength() && phoneticCode(sw.w) == t
	case strings.HasPrefix(t, "~"):
		return hasString(idx.synonymGroups(sw.w), t)
	}
	return false
}

// applySlopAttribute applies $slop (a number, negative for none) or
// $inorder (true/1 or false/0) to a node.
// applyAttribute applies one => {$name: value} attribute as RediSearch
// 8.12's QueryNode_ApplyAttribute does: an empty value is refused first;
// a vector node takes its search parameters, kept for its iterator to
// resolve, and SHARD_K_RATIO; an attribute nothing takes is refused.
func applyAttribute(n *qnode, name, v string) error {
	invalid := func() error {
		return CodedError("SEARCH_SYNTAX ", "Invalid value ("+v+") for `"+name+"`")
	}
	if v == "" {
		return invalid()
	}
	lname := strings.ToLower(name)
	switch {
	case lname == "slop" || lname == "inorder":
		if applySlopAttribute(n, lname, v) != nil {
			return invalid()
		}
		return nil
	case lname == "weight":
		w, ok := FastFloatWhole(CString(v))
		if !ok || w < 0 {
			return invalid()
		}
		n.weight, n.weighted = w, true
		return nil
	case lname == "phonetic":
		ph, err := phoneticAttribute(v)
		if err != nil {
			return invalid()
		}
		n.phonetic = ph
		return nil
	case lname == "yield_distance_as" && n.typ == qVector:
		n.yield = v
		return nil
	case n.typ == qVector && lname == "shard_k_ratio":
		r, ok := FastFloatWhole(CString(v))
		if !ok {
			return CodedError("SEARCH_QUERY_BAD ", "Invalid shard k ratio value '"+CString(v)+"'")
		}
		if r <= 0 || r > 1 {
			return CodedError("SEARCH_QUERY_BAD ", "Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got "+FormatCG(r)+")")
		}
		return nil
	case n.typ == qVector && (lname == "ef_runtime" || lname == "epsilon" || lname == "hybrid_policy" || lname == "batch_size" || lname == "rerank"):
		n.vecAttrs = append(n.vecAttrs, [2]string{name, v})
		return nil
	}
	return CodedError("SEARCH_OPTION_INVALID ", "Invalid attribute "+name)
}

func applySlopAttribute(n *qnode, name, v string) error {
	if name == "slop" {
		s, err := strconv.Atoi(v)
		if err != nil || s < -1 {
			return errors.New("Invalid value (" + v + ") for `slop`") //nolint:staticcheck // RediSearch's reply text
		}
		if s >= 0 {
			n.slop, n.hasSlop, n.slopAttr = s, true, true
		} else {
			n.hasSlop, n.slopAttr = false, false
		}
		return nil
	}
	switch strings.ToLower(v) {
	case "true", "1":
		n.inOrder, n.inOrderSet, n.attrInOrder = true, true, true
	case "false", "0":
		n.inOrder, n.inOrderSet, n.attrInOrder = false, true, false
	default:
		return errors.New("Invalid value (" + v + ") for `inorder`") //nolint:staticcheck // RediSearch's reply text
	}
	return nil
}
