package search

import (
	"sort"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// FT.SEARCH's HIGHLIGHT and SUMMARIZE, ported from RediSearch 8.2
// (src/highlight_processor.c, src/fragmenter.c): a document's TEXT field
// is cut into fragments around the positions where the query's terms were
// indexed, read from the result the query's root iterator gives for the
// document when skipped to it.

// The modes a returned field is summarized in.
const (
	HighlightMode = 1
	SynopsisMode  = 2
)

// SummarizeSpec is how a field is highlighted or summarized.
type SummarizeSpec struct {
	Mode int
	// Open and Close are the highlight tags; HasTags is false where
	// RediSearch's are NULL (a field only summarized).
	Open, Close string
	HasTags     bool
	Frags, Len  int
	Separator   string
}

const (
	fragMaxDistance = 8
	fragEstWordSize = 6
	offsetEOF       = int64(^uint32(0))
)

// hlTerm is one position of a query term in a document, as RediSearch's
// offset iterator gives it.
type hlTerm struct {
	pos   int64
	id    *rsResult
	score float32
}

// DocHighlighter summarizes the fields of one result.
type DocHighlighter struct {
	idx  *Index
	doc  *Document
	ok   bool
	hits []hlTerm
}

// Highlighter reads the query's result for doc (a document a search of n
// returned) as RediSearch's highlighter does. A document the root
// iterator does not find when skipped to is left as it is.
func (idx *Index) Highlighter(st *store.Store, n Node, doc *Document) *DocHighlighter {
	h := &DocHighlighter{idx: idx, doc: doc}
	root := n
	if root != nil && root.typ == qVector && root.knn {
		root = nil
		if len(n.children) > 0 {
			root = n.children[0]
		}
	}
	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	cached := c.docs[doc.Key]
	if cached == nil || cached.id == 0 {
		return h
	}
	if root != nil {
		if err := c.fillTerms(idx, root); err != nil {
			return h
		}
	}
	e := newScoreEngine(idx, c, c.stats)
	var it rsIter
	if root != nil {
		it = e.build(root, allFields)
	}
	if it == nil {
		return h
	}
	id := e.docID(cached)
	rc, r := it.skipTo(id)
	if rc != readOK || r == nil || r.docID != id {
		return h
	}
	h.doc, h.ok = cached, true
	h.hits = e.offsetStream(r, idx.wordStream(cached))
	return h
}

// offsetStream is RSIndexResult_IterateOffsets read to its end: a term's
// positions, an aggregate's children's merged by position (the first
// child first on a tie), none for virtual, numeric and tag results.
func (e *scoreEngine) offsetStream(r *rsResult, stream []streamWord) []hlTerm {
	switch {
	case r.typ == resTerm:
		if r.tagDocs > 0 || r.term == "" {
			return nil
		}
		var out []hlTerm
		for _, p := range e.offsets(r, stream) {
			// The fragmenter scores a term by its query term's IDF.
			out = append(out, hlTerm{pos: int64(p), id: r, score: float32(e.tfidfIDF(r))})
		}
		return out
	case r.typ&(resUnion|resIntersect) != 0:
		if len(r.children) == 1 {
			return e.offsetStream(r.children[0], stream)
		}
		lists := make([][]hlTerm, len(r.children))
		for i, c := range r.children {
			lists[i] = e.offsetStream(c, stream)
		}
		var out []hlTerm
		for {
			best := -1
			for i, l := range lists {
				if len(l) > 0 && (best < 0 || l[0].pos < lists[best][0].pos) {
					best = i
				}
			}
			if best < 0 {
				return out
			}
			out = append(out, lists[best][0])
			lists[best] = lists[best][1:]
		}
	}
	return nil
}

// Summarize returns the field's value highlighted or summarized as spec
// says, and false when RediSearch leaves the value as it is. text is the
// value the reply holds, name the field it is returned as.
func (h *DocHighlighter) Summarize(name, text string, spec SummarizeSpec) (string, bool) {
	if !h.ok {
		return "", false
	}
	frags, ok := h.fragmentize(name, text)
	if !ok {
		if spec.Mode == SynopsisMode {
			return trimField(text, spec), true
		}
		return "", false
	}
	open, closeTag := "", ""
	if spec.HasTags {
		open, closeTag = spec.Open, spec.Close
	}
	if spec.Mode == HighlightMode {
		var b strings.Builder
		pre := 0
		for _, f := range frags.frags {
			pre = f.write(&b, text, open, closeTag, pre)
		}
		b.WriteString(text[pre:])
		return b.String(), true
	}
	n := min(spec.Frags, len(frags.frags))
	if n < 0 {
		n = 0
	}
	var out []byte
	for _, part := range frags.highlightFragments(text, open, closeTag, spec.Len, n) {
		out = append(out, stripDuplicateSpaces(part)...)
		out = append(out, spec.Separator...)
	}
	return string(out), true
}

type termLoc struct {
	offset, length int
	id             *rsResult
}

type fragment struct {
	buf, length  int
	lastMatchPos int64
	totalTokens  int
	numMatches   int
	fragPos      int
	score        float32
	locs         []termLoc
}

type fragmentList struct {
	frags         []*fragment
	toksSinceLast int
	docLen        int
}

func (fl *fragmentList) addMatchingTerm(id *rsResult, tokPos int64, tokBuf, tokLen int, score float32) {
	var cur *fragment
	if len(fl.frags) > 0 {
		cur = fl.frags[len(fl.frags)-1]
		if uint32(tokPos-cur.lastMatchPos) > fragMaxDistance {
			cur = nil
		}
	}
	if cur == nil {
		cur = &fragment{fragPos: len(fl.frags), buf: tokBuf}
		fl.frags = append(fl.frags, cur)
		fl.toksSinceLast = 0
	}
	seen := false
	for _, l := range cur.locs {
		if l.id == id {
			seen = true
			break
		}
	}
	if !seen {
		cur.score += score
	}
	cur.length = tokBuf - cur.buf + tokLen
	cur.lastMatchPos = tokPos
	cur.numMatches++
	cur.totalTokens += fl.toksSinceLast + 1
	fl.toksSinceLast = 0
	cur.locs = append(cur.locs, termLoc{offset: tokBuf - cur.buf, length: tokLen, id: id})
}

// fragmentize cuts a field into fragments from the result's term positions
// and the field's byte offsets; false when the field is not a TEXT field
// of the schema or no fragment came of it.
func (h *DocHighlighter) fragmentize(name, text string) (*fragmentList, bool) {
	f := h.idx.Field(name)
	if f == nil || f.Type != FieldText || f.NoIndex {
		return nil, false
	}
	// The field's positions in the document's word stream, and the byte
	// offset in its text of each of its words.
	first := int64(1)
	var count, ord int
	for i := range h.idx.Fields {
		g := &h.idx.Fields[i]
		if g.Type != FieldText {
			continue
		}
		if g == f {
			first, count = int64(h.doc.position(ord)), len(h.doc.field(i).strs)
			break
		}
		ord += len(h.doc.field(i).strs)
	}
	if count == 0 {
		return nil, false
	}
	var bytes []int
	for _, sp := range tokenSpans(text) {
		if !h.idx.Stopwords[sp.tok] {
			bytes = append(bytes, sp.start)
		}
	}
	last := first + int64(count) - 1
	curPos := first - 1
	byteNext := func() int64 {
		curPos++
		if curPos > last || int(curPos-first) >= len(bytes) {
			return offsetEOF
		}
		return int64(bytes[curPos-first])
	}
	oi := 0
	var rec *rsResult
	var recScore float32
	offNext := func() int64 {
		if oi >= len(h.hits) {
			return offsetEOF
		}
		t := h.hits[oi]
		oi++
		rec, recScore = t.id, t.score
		return t.pos
	}
	curByte := byteNext()
	curTok := offNext()
	for curPos > curTok {
		curTok = offNext()
	}
	fl := &fragmentList{docLen: len(text)}
	lastTokPos := int64(-1)
	lastByteEnd := 0
	for rec != nil && curByte != offsetEOF && curTok != offsetEOF {
		if curPos < curTok {
			curByte = byteNext()
			fl.toksSinceLast++
			continue
		}
		id, score, tokPos, bytePos := rec, recScore, curTok, int(curByte)
		next := offNext()
		if next != curTok {
			curByte = byteNext()
		}
		curTok = next
		if tokPos == lastTokPos || bytePos < lastByteEnd || bytePos > len(text) {
			continue
		}
		n := 0
		for i := bytePos; i < len(text) && !tokenSeparators[text[i]]; i++ {
			n++
		}
		fl.addMatchingTerm(id, tokPos, bytePos, n, score)
		lastTokPos, lastByteEnd = tokPos, bytePos+n
	}
	return fl, len(fl.frags) > 0
}

// write writes a fragment's text from pre with its terms between tags,
// and returns where it stopped.
func (f *fragment) write(b *strings.Builder, doc, open, closeTag string, pre int) int {
	for _, l := range f.locs {
		at := f.buf + l.offset
		if at > pre {
			b.WriteString(doc[pre:at])
		}
		b.WriteString(open)
		b.WriteString(doc[at : at+l.length])
		b.WriteString(closeTag)
		pre = at + l.length
	}
	return pre
}

// highlightFragments returns the n best fragments in their order in the
// text, each with its context.
func (fl *fragmentList) highlightFragments(doc, open, closeTag string, contextLen, n int) []string {
	sorted := append([]*fragment(nil), fl.frags...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].score > sorted[j].score })
	picked := append([]*fragment(nil), sorted[:n]...)
	sort.Slice(picked, func(i, j int) bool { return picked[i].fragPos < picked[j].fragPos })
	out := make([]string, 0, n)
	for i, f := range picked {
		limitBefore, limitAfter := 0, len(doc)-1
		if i > 0 {
			limitBefore = picked[i-1].buf + picked[i-1].length
		}
		if i+1 < len(picked) {
			limitAfter = picked[i+1].buf
		}
		var b strings.Builder
		before, after := fl.context(doc, f, limitBefore, limitAfter, contextLen)
		b.WriteString(before)
		f.write(&b, doc, open, closeTag, f.buf)
		b.WriteString(after)
		out = append(out, b.String())
	}
	return out
}

// context is FragmentList_FindContext: up to contextLen words around the
// fragment, counting the unmatched words inside it, cut at separators.
func (fl *fragmentList) context(doc string, f *fragment, limitBefore, limitAfter, contextLen int) (string, string) {
	inside := f.totalTokens - f.numMatches
	if contextLen <= inside {
		return "", ""
	}
	size := (contextLen - inside) / 2 * fragEstWordSize
	end := f.buf + f.length
	limitBefore = max(f.buf-size, limitBefore)
	limitAfter = min(end+size, limitAfter)
	for limitBefore < f.buf && !tokenSeparators[doc[limitBefore]] {
		limitBefore++
	}
	for limitBefore < f.buf && tokenSeparators[doc[limitBefore]] {
		limitBefore++
	}
	for limitAfter > end && !tokenSeparators[doc[limitAfter]] {
		limitAfter--
	}
	for limitAfter > end && tokenSeparators[doc[limitAfter]] {
		limitAfter--
	}
	after := ""
	if limitAfter >= end && limitAfter < len(doc) {
		after = doc[end : limitAfter+1]
	}
	return doc[limitBefore:f.buf], after
}

// trimField is what SUMMARIZE gives a field it cannot fragment: the first
// words that fit in the summary's size, cut at a separator.
func trimField(text string, spec SummarizeSpec) string {
	head := fragEstWordSize*spec.Len*spec.Frags + fragEstWordSize
	head = min(max(head, 0), len(text))
	b := stripDuplicateSpaces(text[:head])
	for len(b) > 1 && !tokenSeparators[b[len(b)-1]] {
		b = b[:len(b)-1]
	}
	for len(b) > 0 && isCSpace(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	return string(b)
}

// stripDuplicateSpaces turns each run of C whitespace into one space.
func stripDuplicateSpaces(s string) []byte {
	out := make([]byte, 0, len(s))
	last := false
	for i := 0; i < len(s); i++ {
		if isCSpace(s[i]) {
			if !last {
				out = append(out, ' ')
			}
			last = true
			continue
		}
		last = false
		out = append(out, s[i])
	}
	return out
}
