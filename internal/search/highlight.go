package search

import (
	"cmp"
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cachestorm/cachestorm/internal/store"
)

// HIGHLIGHT marks the words of a field the query matched. SUMMARIZE keeps
// passages of the field: runs of matched words close to each other, with
// some of the text around them.

// The modes a returned field is summarized in.
const (
	HighlightMode = 1 << iota
	SynopsisMode
)

// SummarizeSpec is how a field is highlighted or summarized: Open and
// Close go around a matched word, Frags is how many passages a summary
// has, Len how many words of context each gets, and Separator ends each.
type SummarizeSpec struct {
	Mode        int
	Open, Close string
	Frags, Len  int
	Separator   string
}

const (
	// passageReach is the distance, in words, from one matched word to
	// the next up to which both are in one passage.
	passageReach = 8
	// wordBytes is the room a word of context is given.
	wordBytes = 6
)

// matchedTerm is a term the query found in a document, with its inverse
// document frequency, the one TFIDF takes.
type matchedTerm struct {
	term string
	idf  float64
}

// DocHighlighter summarizes the fields of one document a search returned.
type DocHighlighter struct {
	idx   *Index
	doc   *Document
	found bool
	terms []matchedTerm
}

// Highlighters reads what query n matched in each of docs, which a search of n
// returned. The fields of a document n no longer finds are left alone.
func (idx *Index) Highlighters(st *store.Store, n Node, opts QueryOptions, docs []*Document) []*DocHighlighter {
	out := make([]*DocHighlighter, len(docs))
	for i, doc := range docs {
		out[i] = &DocHighlighter{idx: idx, doc: doc}
	}
	if n == nil || len(docs) == 0 {
		return out
	}
	vectors := make(map[*qnode][]float64)
	if idx.checkVectors(st, n, opts, vectors) != nil {
		return out
	}
	if n.typ == qVector && n.knn {
		// The words are those of the filter in front of the KNN.
		if len(n.children) == 0 {
			for _, h := range out {
				h.found = true
			}
			return out
		}
		n = n.children[0]
	}
	c, done := idx.reading(st)
	defer done()
	if c.fillTerms(idx, n) != nil {
		return out
	}
	e := newScoreEngine(idx, c, vectors)
	it := e.build(n, allFields)
	if it == nil {
		return out
	}
	// The results go by in the order of their ids.
	byID := slices.Clone(out)
	slices.SortFunc(byID, func(a, b *DocHighlighter) int { return cmp.Compare(a.doc.id, b.doc.id) })
	id := int64(firstID)
	for _, h := range byID {
		if !e.reorders {
			id = h.doc.id
		}
		d := it.seek(id)
		for d != nil && d.id < h.doc.id {
			d = it.seek(d.id + 1)
		}
		if d == nil {
			break
		}
		if h.found = d.id == h.doc.id; h.found {
			h.collect(e, it.match())
		}
		id = d.id
	}
	return out
}

// collect lists the text terms of a result, in the query's order.
func (h *DocHighlighter) collect(e *scoreEngine, r *match) {
	if r.kind == matchTerm {
		if !r.isTag && r.term != "" {
			h.terms = append(h.terms, matchedTerm{r.term, e.rarityOf(r)})
		}
		return
	}
	for _, c := range r.children {
		h.collect(e, c)
	}
}

// mark is a matched word of a field: its bytes, its place among the
// field's indexed words, and the term that matched it.
type mark struct {
	start, end int
	word       int
	term       int
}

// marks finds the matched words of text, the value of the TEXT field name.
func (h *DocHighlighter) marks(name, text string) []mark {
	f := h.idx.Field(name)
	if f == nil || f.Type != FieldText || len(h.terms) == 0 {
		return nil
	}
	at := h.doc.field(f.pos).words
	order := []byte(h.doc.terms.order[at.from:at.to])
	// matched keeps the term each different word matched plus one, -1 for
	// none: finding out may take stemming it.
	matched := make([]int32, len(h.doc.terms.list))
	var out []mark
	word, same := 0, true
	eachToken(text, func(start, end int) {
		if !same || start == end {
			return
		}
		token := text[start:end]
		if len(order) > 0 {
			i, n := binary.Uvarint(order)
			if indexed := h.doc.terms.text(int(i)); tokenIs(token, indexed) {
				if matched[i] == 0 {
					sw := streamWord{w: indexed, f: f, lang: h.doc.lang}
					matched[i] = -1
					if t := slices.IndexFunc(h.terms, func(t matchedTerm) bool { return h.idx.termAt(t.term, sw) }); t >= 0 {
						matched[i] = int32(t) + 1
					}
				}
				if t := matched[i]; t > 0 {
					out = append(out, mark{start, wordEnd(text, start), word, int(t) - 1})
				}
				order = order[n:]
				word++
				return
			}
		}
		if t := normalizeToken(token); t != "" && !h.idx.Stopwords[t] {
			// Not the text that was indexed: a value a step wrote, or
			// another field returned under this one's name.
			same = false
		}
	})
	if !same || len(order) > 0 {
		return nil
	}
	return out
}

// tokenIs reports whether word is the normalized form of token, which most
// often takes no more than reading both.
func tokenIs(token, word string) bool {
	for i := 0; i < len(token); i++ {
		c := token[i]
		if c <= ' ' || c == '\\' || c >= 0x7f {
			return normalizeToken(token) == word
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if i == len(word) || word[i] != c {
			return false
		}
	}
	return len(token) == len(word)
}

// wordEnd is where the word at start stops: at a separator, though an
// escaped one is part of the indexed word.
func wordEnd(text string, start int) int {
	for i := start; i < len(text); i++ {
		if tokenSeparators[text[i]] {
			return i
		}
	}
	return len(text)
}

// Summarize returns the value text of the field name highlighted or
// summarized, and false when it stays as it is.
func (h *DocHighlighter) Summarize(name, text string, spec SummarizeSpec) (string, bool) {
	if !h.found {
		return "", false
	}
	marks := h.marks(name, text)
	switch {
	case spec.Mode&SynopsisMode == 0:
		if len(marks) == 0 {
			return "", false
		}
		var b strings.Builder
		b.WriteString(text[:marks[0].start])
		writeMarked(&b, text, marks, spec)
		b.WriteString(text[marks[len(marks)-1].end:])
		return b.String(), true
	case len(marks) > 0:
		return h.synopsis(text, marks, spec), true
	case spec.Mode&HighlightMode != 0:
		return "", false
	}
	return opening(text, bytesFor(int64(spec.Frags)*int64(spec.Len)+1, text)), true
}

// bytesFor is the room n words are given, no more than text has.
func bytesFor(n int64, text string) int {
	return int(min(n*wordBytes, int64(len(text))))
}

// writeMarked writes text from the first mark to the last, tagging the
// marks when the spec highlights.
func writeMarked(b *strings.Builder, text string, marks []mark, spec SummarizeSpec) {
	at := marks[0].start
	for _, m := range marks {
		b.WriteString(text[at:m.start])
		if spec.Mode&HighlightMode != 0 {
			b.WriteString(spec.Open)
			b.WriteString(text[m.start:m.end])
			b.WriteString(spec.Close)
		} else {
			b.WriteString(text[m.start:m.end])
		}
		at = m.end
	}
}

// passage is a run of marks and the rarity of the terms in it, each
// counted once.
type passage struct {
	marks []mark
	score float64
}

func (p passage) start() int { return p.marks[0].start }
func (p passage) end() int   { return p.marks[len(p.marks)-1].end }

// unmatched counts the indexed words between the passage's marks.
func (p passage) unmatched() int {
	return p.marks[len(p.marks)-1].word - p.marks[0].word + 1 - len(p.marks)
}

// passages cuts marks where two neighbours are too far apart.
func (h *DocHighlighter) passages(marks []mark) []passage {
	var out []passage
	for from := 0; from < len(marks); {
		to := from + 1
		for to < len(marks) && marks[to].word-marks[to-1].word <= passageReach {
			to++
		}
		p := passage{marks: marks[from:to]}
		seen := make(map[int]bool, len(h.terms))
		for _, m := range p.marks {
			if !seen[m.term] {
				seen[m.term] = true
				p.score += h.terms[m.term].idf
			}
		}
		out = append(out, p)
		from = to
	}
	return out
}

// synopsis writes the best passages in the order the text has them.
func (h *DocHighlighter) synopsis(text string, marks []mark, spec SummarizeSpec) string {
	ps := h.passages(marks)
	if len(ps) > spec.Frags {
		slices.SortStableFunc(ps, func(a, b passage) int {
			switch {
			case a.score > b.score:
				return -1
			case a.score < b.score:
				return 1
			}
			return 0
		})
		ps = ps[:spec.Frags]
		slices.SortFunc(ps, func(a, b passage) int { return a.start() - b.start() })
	}
	var out, b strings.Builder
	for i, p := range ps {
		from, to := p.start(), p.end()
		if room := spec.Len - p.unmatched(); room > 0 {
			lo, hi := 0, len(text)
			if i > 0 {
				lo = ps[i-1].end()
			}
			if i+1 < len(ps) {
				hi = ps[i+1].start()
			}
			room = bytesFor(int64(room/2), text)
			from = contextStart(text, max(lo, from-room), from)
			to = contextEnd(text, to, hi, room)
		}
		b.Reset()
		b.WriteString(text[from:p.start()])
		writeMarked(&b, text, p.marks, spec)
		b.WriteString(text[p.end():to])
		out.WriteString(joinBlanks(b.String()))
		out.WriteString(spec.Separator)
	}
	return out.String()
}

// contextStart is where the first whole word of text[lo:at] starts: a word
// is whole when a separator before it is in there too.
func contextStart(text string, lo, at int) int {
	for lo < at && !tokenSeparators[text[lo]] {
		lo++
	}
	for lo < at && tokenSeparators[text[lo]] {
		lo++
	}
	return lo
}

// contextEnd is where the last whole word ends that starts after at and
// has its separator within room bytes and before hi. The separator at at
// itself is kept in any case.
func contextEnd(text string, at, hi, room int) int {
	if at >= hi {
		return at
	}
	end := at + min(room, hi-1-at)
	for end > at && !tokenSeparators[text[end]] {
		end--
	}
	for end > at && tokenSeparators[text[end-1]] {
		end--
	}
	return max(end, at+1)
}

// opening is the summary of a field without a matched word: its first
// words, in at most limit bytes.
func opening(text string, limit int) string {
	if text == "" {
		return ""
	}
	end := min(limit, len(text))
	for end > 1 && !tokenSeparators[text[end-1]] && !isBlank(text[end-1]) {
		end--
	}
	if end == 1 && text[0] >= utf8.RuneSelf {
		_, end = utf8.DecodeRuneInString(text)
		if end > limit {
			return ""
		}
	}
	return strings.TrimSuffix(joinBlanks(text[:end]), " ")
}

func isBlank(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' }

// joinBlanks turns each run of white space into one space.
func joinBlanks(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case !isBlank(s[i]):
			b = append(b, s[i])
		case i == 0 || !isBlank(s[i-1]):
			b = append(b, ' ')
		}
	}
	return string(b)
}
