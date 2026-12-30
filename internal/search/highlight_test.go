package search

import (
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func highlighterFor(text string, terms ...string) *DocHighlighter {
	idx, err := ParseIndex("idx", []string{"STOPWORDS", "0", "SCHEMA", "b", "TEXT"})
	if err != nil {
		panic(err)
	}
	h := &DocHighlighter{idx: idx, found: true, doc: documentOf(idx, text)}
	for i, term := range terms {
		h.terms = append(h.terms, matchedTerm{term, float64(i + 1)})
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
	h := highlighterFor(text, "foo")
	most := SummarizeSpec{Mode: SynopsisMode, Frags: math.MaxUint16, Len: math.MaxInt32, Separator: "|"}
	for _, c := range []struct{ query, text, want string }{
		{"foo", text, "foo |"},
		{"none", text, "one foo"},
		{"none", "", ""},
	} {
		h.terms[0].term = c.query
		h.doc = documentOf(h.idx, c.text)
		if got, ok := h.Summarize("b", c.text, most); !ok || got != c.want {
			t.Errorf("%s in %q: %q %v, want %q", c.query, c.text, got, ok, c.want)
		}
	}
	h.terms[0].term = "foo"
	h.doc = documentOf(h.idx, text)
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
