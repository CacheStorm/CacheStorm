package search

import (
	"bytes"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// maxSuggestRunes is one more than the runes a stored string can have.
	maxSuggestRunes = 256
	// maxPrefixRunes is the longest prefix that can be completed.
	maxPrefixRunes = 100
)

// Suggestions is an auto-complete dictionary: a radix tree of the strings,
// byte for byte as they were given, branching between characters. Every node
// knows the best score at or below it, which lets Complete visit branches
// best first and stop at the last suggestion asked for.
type Suggestions struct {
	root suggestNode
	size int
	// nodes counts the tree's nodes but the root, text the bytes of its
	// labels and payloads.
	nodes, text int
}

type suggestNode struct {
	label string
	kids  []*suggestNode // by their labels' first rune
	entry *suggestEntry
	best  float32
}

type suggestEntry struct {
	score   float32
	payload []byte
}

// Suggestion is one completion.
type Suggestion struct {
	Str     []byte
	Payload []byte
	Score   float32
}

func NewSuggestions() *Suggestions { return &Suggestions{} }

func (t *Suggestions) Size() int { return t.size }

// runeAt is the first character of s and its length. A byte that is not
// UTF-8 is a character of its own, from the surrogates, which no valid text
// decodes to.
func runeAt(s string) (rune, int) {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && n == 1 {
		return 0xDC00 + rune(s[0]), 1
	}
	return r, n
}

func runesOf(s string) []rune {
	out := make([]rune, 0, len(s))
	for s != "" {
		r, n := runeAt(s)
		out = append(out, r)
		s = s[n:]
	}
	return out
}

// foldCase is the first character of r's full case folding.
func foldCase(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}
	i := sort.Search(len(foldTable), func(i int) bool { return foldTable[i][0] >= uint32(r) })
	if i < len(foldTable) && foldTable[i][0] == uint32(r) {
		return rune(foldTable[i][1])
	}
	return r
}

// outranks orders scores, with NaN (an infinity less an infinity) on top.
func outranks(a, b float32) bool { return a > b || a != a && b == b }

// commonRunes is the length of the characters a and b both start with.
func commonRunes(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) {
		ra, la := runeAt(a[n:])
		rb, _ := runeAt(b[n:])
		if ra != rb {
			break
		}
		n += la
	}
	return n
}

// kid finds the branch that starts with s's first character, or its place.
func (n *suggestNode) kid(s string) (int, bool) {
	r, _ := runeAt(s)
	i := sort.Search(len(n.kids), func(i int) bool {
		k, _ := runeAt(n.kids[i].label)
		return k >= r
	})
	if i == len(n.kids) {
		return i, false
	}
	k, _ := runeAt(n.kids[i].label)
	return i, k == r
}

func (n *suggestNode) refresh() {
	first := true
	if n.entry != nil {
		n.best, first = n.entry.score, false
	}
	for _, k := range n.kids {
		if first || outranks(k.best, n.best) {
			n.best, first = k.best, false
		}
	}
}

// Insert adds s with a score, or sets the score it has (with incr, adds to
// it); an empty payload leaves the one it has. Empty strings and those of 256
// characters or more are ignored.
func (t *Suggestions) Insert(s []byte, score float64, incr bool, payload []byte) {
	if len(s) == 0 || utf8.RuneCount(s) >= maxSuggestRunes {
		return
	}
	n, rest := &t.root, string(s)
	path := append(make([]*suggestNode, 0, 24), n)
	for rest != "" {
		i, found := n.kid(rest)
		if !found {
			k := &suggestNode{label: rest}
			n.kids = append(n.kids, nil)
			copy(n.kids[i+1:], n.kids[i:])
			n.kids[i] = k
			t.nodes++
			t.text += len(rest)
			n, rest = k, ""
			path = append(path, n)
			break
		}
		k := n.kids[i]
		if c := commonRunes(k.label, rest); c < len(k.label) {
			upper := &suggestNode{label: k.label[:c], kids: []*suggestNode{k}, best: k.best}
			k.label = k.label[c:]
			n.kids[i] = upper
			k = upper
			t.nodes++
		}
		n, rest = k, rest[len(k.label):]
		path = append(path, n)
	}
	if n.entry == nil {
		n.entry = &suggestEntry{}
		t.size++
	}
	if incr {
		n.entry.score += float32(score)
	} else {
		n.entry.score = float32(score)
	}
	if len(payload) > 0 {
		t.text += len(payload) - len(n.entry.payload)
		n.entry.payload = bytes.Clone(payload)
	}
	for i := len(path) - 1; i >= 0; i-- {
		path[i].refresh()
	}
}

// Delete removes s and reports whether it was there.
func (t *Suggestions) Delete(s []byte) bool {
	n, rest := &t.root, string(s)
	path := append(make([]*suggestNode, 0, 24), n)
	for rest != "" {
		i, found := n.kid(rest)
		if !found || !strings.HasPrefix(rest, n.kids[i].label) {
			return false
		}
		n = n.kids[i]
		rest = rest[len(n.label):]
		path = append(path, n)
	}
	if n.entry == nil {
		return false
	}
	t.text -= len(n.entry.payload)
	n.entry = nil
	t.size--
	for i := len(path) - 1; i >= 0; i-- {
		n := path[i]
		if i > 0 && n.entry == nil {
			switch len(n.kids) {
			case 0:
				up := path[i-1]
				at, _ := up.kid(n.label)
				up.kids = slices.Delete(up.kids, at, at+1)
				t.nodes--
				t.text -= len(n.label)
				continue
			case 1:
				k := n.kids[0]
				k.label = n.label + k.label
				*n = *k
				t.nodes--
			}
		}
		n.refresh()
	}
	return true
}

// Each calls fn for every string, in order.
func (t *Suggestions) Each(fn func(s []byte, score float32, payload []byte)) {
	var buf []byte
	var walk func(n *suggestNode)
	walk = func(n *suggestNode) {
		at := len(buf)
		buf = append(buf, n.label...)
		if n.entry != nil {
			fn(buf, n.entry.score, n.entry.payload)
		}
		for _, k := range n.kids {
			walk(k)
		}
		buf = buf[:at]
	}
	walk(&t.root)
}

func (t *Suggestions) Clone() *Suggestions {
	var dup func(n *suggestNode) *suggestNode
	dup = func(n *suggestNode) *suggestNode {
		c := *n
		if n.entry != nil {
			e := *n.entry
			c.entry = &e
		}
		c.kids = make([]*suggestNode, len(n.kids))
		for i, k := range n.kids {
			c.kids[i] = dup(k)
		}
		return &c
	}
	return &Suggestions{root: *dup(&t.root), size: t.size, nodes: t.nodes, text: t.text}
}

// Bytes estimates the memory the dictionary takes.
func (t *Suggestions) Bytes() int64 {
	return int64(64 + 80*t.nodes + 32*t.size + t.text)
}

// suggestStep is a place Complete can go on from: a node with all below it,
// or a finished suggestion. rank is its score or, for a node, one that
// nothing below it passes.
type suggestStep struct {
	node  *suggestNode
	entry *suggestEntry
	key   string
	rank  float32
	// row is the last row of the edit distance table between the prefix and
	// key, kept while more characters can still bring them closer.
	row []uint8
	// dist is the least distance between the prefix and a beginning of key.
	dist uint8
	// runes counts key's characters, same how many of the first are the
	// prefix's, case included.
	runes, same int
}

// compareSteps orders steps by rank and, among equal ones, puts the string
// that comes first alphabetically on top.
func compareSteps(a, b *suggestStep) int {
	switch {
	case outranks(a.rank, b.rank):
		return 1
	case outranks(b.rank, a.rank):
		return -1
	}
	return strings.Compare(b.key, a.key)
}

const farEdits = math.MaxUint8

type completion struct {
	prefix  []rune // case folded
	size    int    // the prefix's bytes, its length in scores
	maxDist uint8
	row     []uint8
}

// weigh is a suggestion's score: a power of e less for each edit, and less
// the more its length differs from the prefix's.
func (c *completion) weigh(score float32, dist uint8, runes int) float32 {
	if dist > 0 {
		score = float32(float64(score) * math.Exp(-2*float64(dist)))
	}
	if d := max(runes-c.size, c.size-runes); d > 0 {
		score = float32(float64(score) / math.Sqrt(float64(1+d)))
	}
	return score
}

// whole reports whether a string is taken for the prefix itself, which puts
// it above others: one as long that begins with the same half.
func (c *completion) whole(runes, same int) bool {
	return runes == len(c.prefix) && 2*same >= runes
}

// walk takes a step on from s into node k, or gives nil when nothing below k
// is within the distance.
func (c *completion) walk(s *suggestStep, k *suggestNode) *suggestStep {
	dist, runes, same := s.dist, s.runes, s.same
	open := s.row != nil
	c.row = append(c.row[:0], s.row...)
	for rest := k.label; rest != ""; {
		r, n := runeAt(rest)
		rest = rest[n:]
		if same == runes && same < len(c.prefix) && c.prefix[same] == r {
			same++
		}
		runes++
		if !open {
			continue
		}
		least := editRow(c.row, c.prefix, foldCase(r), c.maxDist+1)
		if d := c.row[len(c.prefix)]; d <= c.maxDist {
			dist = min(dist, d)
		}
		if open = least < dist; open && least > c.maxDist {
			return nil
		}
	}
	to := &suggestStep{node: k, key: s.key + k.label, rank: k.best, dist: dist, runes: runes, same: same}
	if open {
		to.row = append([]uint8(nil), c.row...)
		dist = min(dist, slices.Min(c.row))
	}
	if k.best == k.best {
		to.rank = c.weigh(max(k.best, 0), dist, max(runes, c.size))
		if runes <= len(c.prefix) && (same == runes || 2*same >= len(c.prefix)) {
			to.rank = max(to.rank, c.weigh(math.MaxInt32, dist, len(c.prefix)))
		}
	}
	return to
}

// editRow turns the edit distances between a word and every beginning of
// target into those of the word followed by r, none above most, and returns
// the least.
func editRow(row []uint8, target []rune, r rune, most uint8) uint8 {
	diagonal := row[0]
	row[0] = min(row[0]+1, most)
	least := row[0]
	for i, t := range target {
		d := diagonal
		if t != r {
			d++
		}
		diagonal = row[i+1]
		row[i+1] = min(d, diagonal+1, row[i]+1, most)
		least = min(least, row[i+1])
	}
	return least
}

func firstRow(n int, most uint8) []uint8 {
	row := make([]uint8, n+1)
	for i := range row {
		row[i] = uint8(min(i, int(most)))
	}
	return row
}

// Complete returns up to num of the strings that begin with prefix, case
// aside, or within maxDist edits of it, best first and equal ones in order.
// With trim, those scoring a tenth of the best or less are left out. ok is
// false for a prefix of more than 100 characters.
func (t *Suggestions) Complete(prefix []byte, num, maxDist int, trim bool) (found []Suggestion, ok bool) {
	c := &completion{prefix: runesOf(string(prefix)), size: len(prefix), maxDist: uint8(maxDist)}
	if len(c.prefix) > maxPrefixRunes {
		return nil, false
	}
	for i, r := range c.prefix {
		c.prefix[i] = foldCase(r)
	}
	start := &suggestStep{node: &t.root, dist: farEdits}
	if len(prefix) == 0 {
		start.dist = 0
	} else {
		start.row = firstRow(len(c.prefix), c.maxDist+1)
	}
	queue := extremes[*suggestStep]{cmp: compareSteps}
	queue.push(start)
	for len(queue.items) > 0 && len(found) < num {
		s := queue.popGreatest()
		if s.entry != nil {
			if trim && len(found) > 0 && s.rank <= found[0].Score/10 {
				break
			}
			found = append(found, Suggestion{Str: []byte(s.key), Payload: s.entry.payload, Score: s.rank})
			continue
		}
		if e := s.node.entry; e != nil && s.dist != farEdits {
			score := e.score
			if c.whole(s.runes, s.same) {
				score = math.MaxInt32
			}
			queue.push(&suggestStep{entry: e, key: s.key, rank: c.weigh(score, s.dist, s.runes)})
		}
		for _, k := range s.node.kids {
			if next := c.walk(s, k); next != nil {
				queue.push(next)
			}
		}
	}
	return found, true
}
