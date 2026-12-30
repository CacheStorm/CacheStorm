package search

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func highlighterFor(text string, terms ...string) *DocHighlighter {
	idx, err := ParseIndex("idx", []string{"STOPWORDS", "0", "SCHEMA", "b", "TEXT"})
	if err != nil {
		panic(err)
	}
	c, doc := &docCache{}, documentOf(idx, text)
	c.reset()
	c.index(idx, doc, true)
	h := &DocHighlighter{highlighting: &highlighting{idx: idx, cache: c, stop: newStopFilter(idx.Stopwords)}, found: true, doc: doc}
	for i, term := range terms {
		if at := c.find(&doc.terms, term); at >= 0 {
			h.terms = append(h.terms, matchedTerm{at, float64(i + 1)})
		}
	}
	return h
}

// Whatever the text, taking the tags out of a highlighted value gives the
// value back, and a summary is made of pieces of the text, no more than
// asked, with every tagged word one the query matched.
func TestHighlightKeepsTheText(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pieces := []string{"foo", "bar", "zz", "a\\-b", "\\", " ", " ", " ", ",", "\n", "\t", "\x01", "ç", "\xff", "longerword"}
	for range 20000 {
		var b strings.Builder
		for range rng.Intn(60) {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		text := b.String()
		h := highlighterFor(text, "foo", "bar")
		out, ok := h.Summarize("b", text, SummarizeSpec{Mode: HighlightMode, Open: "<<", Close: ">>"})
		if ok && strings.NewReplacer("<<", "", ">>", "").Replace(out) != text {
			t.Fatalf("%q highlighted as %q", text, out)
		}
		spec := SummarizeSpec{Mode: SynopsisMode | HighlightMode, Open: "<<", Close: ">>", Frags: rng.Intn(4), Len: rng.Intn(12), Separator: "|"}
		out, marked := h.Summarize("b", text, spec)
		if marked != ok {
			t.Fatalf("%q: highlighted %v, summarized %v", text, ok, marked)
		}
		if !marked {
			continue
		}
		// A tag may stand between two blanks, which then stay two.
		solid := func(s string) string {
			return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < 0x80 && isBlank(byte(r)) }), "")
		}
		parts := strings.Split(out, "|")
		if last := parts[len(parts)-1]; last != "" || len(parts)-1 > spec.Frags {
			t.Fatalf("%q: %d passages of %d asked in %q", text, len(parts)-1, spec.Frags, out)
		}
		for _, part := range parts[:len(parts)-1] {
			if !strings.Contains(solid(text), solid(strings.NewReplacer("<<", "", ">>", "").Replace(part))) {
				t.Fatalf("%q: %q is not in it", text, part)
			}
			for _, tagged := range strings.Split(part, "<<")[1:] {
				word, _, _ := strings.Cut(tagged, ">>")
				if strings.Contains(word, "\\") {
					continue // the tag ends at the separator the backslash escapes
				}
				if n := strings.TrimSpace(normalizeToken(word)); n != "foo" && n != "bar" {
					t.Fatalf("%q: %q tagged", text, word)
				}
			}
		}
	}
}

func documentOf(idx *Index, text string) *Document {
	d, _ := idx.Load("k", store.NewEntry(hashOf("b", text)), false)
	return d
}

func TestSummaryOpeningKeepsFirstRune(t *testing.T) {
	for _, text := range []string{"apple", "éclair", "東京", "😀abc"} {
		h := highlighterFor(text, "missing")
		got, ok := h.Summarize("b", text, SummarizeSpec{Mode: SynopsisMode, Frags: 1, Len: 1})
		if !ok || got != string([]rune(text)[0]) {
			t.Errorf("summary of %q: %q, ok %v", text, got, ok)
		}
	}
}

func TestHighlightAtTheLimits(t *testing.T) {
	text := "one foo two"
	most := SummarizeSpec{Mode: SynopsisMode, Frags: math.MaxUint16, Len: math.MaxInt32, Separator: "|"}
	for _, c := range []struct{ query, text, want string }{
		{"foo", text, "foo |"},
		{"none", text, "one foo"},
		{"none", "", ""},
	} {
		h := highlighterFor(c.text, c.query)
		if got, ok := h.Summarize("b", c.text, most); !ok || got != c.want {
			t.Errorf("%s in %q: %q %v, want %q", c.query, c.text, got, ok, c.want)
		}
	}
	h := highlighterFor(text, "foo")
	for _, other := range []string{"foo", "one foo two three", "one bar foo", ""} {
		if got, ok := h.Summarize("b", other, SummarizeSpec{Mode: HighlightMode, Open: "<", Close: ">"}); ok {
			t.Errorf("%q, not the indexed text, highlighted as %q", other, got)
		}
	}
}

// tokenIs answers as normalizing the token would.
func TestTokenIsNormalizes(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	pieces := []string{"a", "B", "z", "Z", "0", "\\", "\\ ", " ", "\t", "\x01", "\x7f", "ç", "Ç", "İ", "K", "\xff"}
	word := func() string {
		var b strings.Builder
		for range rng.Intn(5) {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		return b.String()
	}
	for range 200000 {
		token, other := word(), normalizeToken(word())
		if rng.Intn(2) == 0 {
			other = normalizeToken(token)
		}
		if got, want := tokenIs(token, other), normalizeToken(token) == other; got != want {
			t.Fatalf("tokenIs(%q, %q) = %v", token, other, got)
		}
	}
}

// The words marked are those a comparison of each with the query's terms finds,
// in texts with stopwords, escapes, capitals and other alphabets, and as long as
// the words are those that were indexed.
func TestMarksAreTheWordsOfTheTerms(t *testing.T) {
	idx, r, st := wordyIndex(t), rand.New(rand.NewSource(5)), store.NewStore()
	extra := []string{"The", "of", "A", `foo\-bar`, `\`, "Straße", "ÇOK", "\x01", "x\x01y", "", "K", `the\`, "running,runs", "RUN"}
	text := func(most int) string {
		words := strings.Split(wordyText(r, most), " ")
		for i := range words {
			if r.Intn(3) == 0 {
				words[i] = extra[r.Intn(len(extra))]
			}
		}
		return strings.Join(words, []string{" ", ", ", "  ", "\t"}[r.Intn(4)])
	}
	marked, resent := 0, 0
	for i := range 1500 {
		key := fmt.Sprint("d", r.Intn(20))
		fields := []string{"title", text(4), "body", text(60), "plain", text(8)}
		st.Set(key, hashOf(fields...), store.SetOptions{})
		idx.Touch(st, key)
		n, err := ParseQuery(idx, strings.Join(slices.DeleteFunc(strings.Fields(wordyText(r, 4)+" run f*"), func(string) bool { return r.Intn(3) == 0 }), "|"), QueryOptions{})
		if err != nil {
			continue
		}
		docs, err := idx.Matches(st, n, QueryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range idx.Highlighters(st, n, QueryOptions{}, docs) {
			if !h.found {
				t.Fatalf("%s is not found again", h.doc.Key)
			}
			doc := idx.Content(st, h.doc.Key)
			for _, kv := range doc.Fields {
				if f := idx.Field(kv[0]); f == nil || f.Type != FieldText {
					continue
				}
				sent := kv[1]
				switch r.Intn(4) {
				case 0:
					sent = strings.ReplaceAll(sent, " ", " ,")
				case 1:
					sent += " another"
				}
				got, want := slices.Clone(h.marks(kv[0], sent)), comparedMarks(h, kv[0], sent)
				if len(got) != len(want) || len(got) > 0 && !slices.Equal(got, want) {
					t.Fatalf("%d: %q of %q marks %v, want %v", i, kv[0], sent, got, want)
				}
				marked += len(got)
				if sent != kv[1] {
					resent += len(got)
				}
			}
		}
	}
	if marked < 1000 || resent < 100 {
		t.Errorf("only %d words were marked, %d in other texts", marked, resent)
	}
}

func comparedMarks(h *DocHighlighter, name, text string) []mark {
	f, c := h.idx.Field(name), h.cache
	words := c.words(h.doc, f.pos)
	var out []mark
	at := 0
	for _, s := range tokenSpans(text) {
		if h.idx.Stopwords[s.tok] {
			continue
		}
		if at == len(words) || words[at] != s.tok {
			return nil
		}
		sw := streamWord{w: s.tok, f: f, lang: h.doc.lang}
		if i := slices.IndexFunc(h.terms, func(m matchedTerm) bool { return h.idx.termAt(c.list.at(h.doc.terms.list[m.at].in).text, sw) }); i >= 0 {
			out = append(out, mark{s.start, wordEnd(text, s.start), at, i})
		}
		at++
	}
	if at != len(words) {
		return nil
	}
	return out
}

func TestStopFilterKnowsTheStopwords(t *testing.T) {
	words := stopwordSet(DefaultStopwords)
	for _, w := range []string{"stopword", "stopwords", "averyveryverylongone", "42", "a_b"} {
		words[w] = true
	}
	f := newStopFilter(words)
	tried := []string{"stopwore", "tha", "thf", "x", "zz", "b", "AS", "THEIR", "StopWord", "STOPWORDS", "stopwordz", "A_B", "a?b", "4", "442"}
	for w := range words {
		tried = append(tried, w, strings.ToUpper(w), w+"s", w[1:]+w[:1])
	}
	for _, w := range tried {
		if got, want := f.has(w), words[strings.ToLower(w)]; got != want {
			t.Errorf("%q: %v, want %v", w, got, want)
		}
	}
	none := newStopFilter(nil)
	if none.has("the") {
		t.Error("a filter without words has one")
	}
}
