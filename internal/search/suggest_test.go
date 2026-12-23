package search

import (
	"cmp"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func editDistance(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return len(a) + len(b)
	}
	table := make([][]int, len(a)+1)
	for i := range table {
		table[i] = make([]int, len(b)+1)
		table[i][0] = i
	}
	for j := range table[0] {
		table[0][j] = j
	}
	for i, x := range a {
		for j, y := range b {
			change := 1
			if x == y {
				change = 0
			}
			table[i+1][j+1] = min(table[i][j]+change, table[i][j+1]+1, table[i+1][j]+1)
		}
	}
	return table[len(a)][len(b)]
}

func randomWord(r *rand.Rand, alphabet []string, most int) string {
	var b strings.Builder
	for range r.Intn(most + 1) {
		b.WriteString(alphabet[r.Intn(len(alphabet))])
	}
	return b.String()
}

func foldedRunes(s string) []rune {
	out := runesOf(s)
	for i, r := range out {
		out[i] = foldCase(r)
	}
	return out
}

// everyCompletion scores each string by itself.
func everyCompletion(scores map[string]float32, prefix string, dist int) []Suggestion {
	target := foldedRunes(prefix)
	var out []Suggestion
	for s, score := range scores {
		runes, folded := runesOf(s), foldedRunes(s)
		best := len(target)
		for i := range folded {
			best = min(best, editDistance(folded[:i+1], target))
		}
		if best > dist {
			continue
		}
		if half := (len(runes) + 1) / 2; len(runes) == len(target) && slices.Equal(runes[:half], target[:half]) {
			score = math.MaxInt32
		}
		v := float64(score)
		if best > 0 {
			v = float64(float32(v * math.Exp(-2*float64(best))))
		}
		if d := math.Abs(float64(len(runes) - len(prefix))); d > 0 {
			v /= math.Sqrt(1 + d)
		}
		out = append(out, Suggestion{Str: []byte(s), Score: float32(v)})
	}
	slices.SortFunc(out, func(a, b Suggestion) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), strings.Compare(string(a.Str), string(b.Str)))
	})
	return out
}

func shown(found []Suggestion) string {
	var b strings.Builder
	for _, s := range found {
		fmt.Fprintf(&b, "%q %v, ", s.Str, s.Score)
	}
	return b.String()
}

func suggestNodes(n *suggestNode) (nodes, text int) {
	nodes, text = 1, len(n.label)
	if n.entry != nil {
		text += len(n.entry.payload)
	}
	for _, k := range n.kids {
		a, b := suggestNodes(k)
		nodes, text = nodes+a, text+b
	}
	return nodes, text
}

func checkSuggestNode(t *testing.T, n *suggestNode, root bool) {
	t.Helper()
	want := *n
	want.refresh()
	if len(n.kids) > 0 && want.best != n.best || !root && (n.label == "" || n.entry == nil && len(n.kids) < 2) {
		t.Fatalf("node %q: best %v, kids %d", n.label, n.best, len(n.kids))
	}
	for i, k := range n.kids {
		if at, found := n.kid(k.label); at != i || !found {
			t.Fatalf("branch %q of %q is out of place", k.label, n.label)
		}
		checkSuggestNode(t, k, false)
	}
}

func TestSuggestionsCompleteBestFirst(t *testing.T) {
	alphabet := []string{"a", "a", "b", "B", "c", "é", "É", "ß", "İ", "日", "😀", "\xff", "\xc3", "\x00"}
	for seed := range int64(6000) {
		r := rand.New(rand.NewSource(seed))
		letters := alphabet[:2+r.Intn(len(alphabet)-1)]
		dict, scores := NewSuggestions(), map[string]float32{}
		for range 1 + r.Intn(30) {
			s := randomWord(r, letters, 6)
			if r.Intn(4) == 0 {
				_, had := scores[s]
				delete(scores, s)
				if dict.Delete([]byte(s)) != had {
					t.Fatalf("seed %d: Delete(%q) != %v", seed, s, had)
				}
			} else if s != "" {
				score, incr := float32(r.Intn(40)-8)/4, r.Intn(3) == 0
				dict.Insert([]byte(s), float64(score), incr, []byte(randomWord(r, letters, 2)))
				if incr {
					score += scores[s]
				}
				scores[s] = score
			}
			checkSuggestNode(t, &dict.root, true)
			if nodes, text := suggestNodes(&dict.root); nodes-1 != dict.nodes || text != dict.text {
				t.Fatalf("seed %d: counted %d nodes and %d bytes, there are %d and %d", seed, dict.nodes, dict.text, nodes-1, text)
			}
		}
		if dict.Size() != len(scores) {
			t.Fatalf("seed %d: size %d, want %d", seed, dict.Size(), len(scores))
		}
		dict = dict.Clone()
		held := 0
		dict.Each(func(s []byte, score float32, _ []byte) {
			if want, ok := scores[string(s)]; !ok || want != score {
				t.Fatalf("seed %d: Each gave %q %v, want %v", seed, s, score, want)
			}
			held++
		})
		if held != len(scores) {
			t.Fatalf("seed %d: Each gave %d strings of %d", seed, held, len(scores))
		}
		for range 6 {
			prefix, dist, most := randomWord(r, letters, 5), r.Intn(3), 1+r.Intn(8)
			want := everyCompletion(scores, prefix, dist)
			got, ok := dict.Complete([]byte(prefix), most, dist, false)
			if want = want[:min(most, len(want))]; !ok || shown(got) != shown(want) {
				t.Fatalf("seed %d: Complete(%q, %d, %d) = %s want %s", seed, prefix, most, dist, shown(got), shown(want))
			}
		}
	}
}

func TestSuggestionsOdds(t *testing.T) {
	dict := NewSuggestions()
	for i, s := range []string{"aa", "ab", "ac", "ad"} {
		dict.Insert([]byte(s), []float64{100, 50, 10.5, 10}[i], false, nil)
	}
	if got, _ := dict.Complete([]byte("a"), 9, 0, true); len(got) != 3 {
		t.Fatalf("trimmed to %s", shown(got))
	}
	dict.Insert([]byte("aa"), 1, false, []byte("p"))
	dict.Insert([]byte("aa"), math.Inf(1), false, nil)
	dict.Insert([]byte("aa"), math.Inf(-1), true, []byte{})
	if got, _ := dict.Complete([]byte("a"), 1, 0, false); string(got[0].Str) != "aa" || got[0].Score == got[0].Score || string(got[0].Payload) != "p" {
		t.Fatalf("got %s", shown(got))
	}
	for n, kept := range map[int]bool{0: false, 255: true, 256: false} {
		if dict := NewSuggestions(); true {
			dict.Insert([]byte(strings.Repeat("é", n)), 1, false, nil)
			if (dict.Size() == 1) != kept {
				t.Fatalf("a string of %d characters: size %d", n, dict.Size())
			}
		}
	}
	if _, ok := dict.Complete([]byte(strings.Repeat("é", 100)), 1, 1, false); !ok {
		t.Fatal("a prefix of 100 characters was refused")
	}
	if _, ok := dict.Complete([]byte(strings.Repeat("é", 101)), 1, 1, false); ok {
		t.Fatal("a prefix of 101 characters was taken")
	}
}

func TestSpellingNearTo(t *testing.T) {
	for _, c := range []struct {
		term, word string
		most       uint8
		want       bool
	}{
		{"help", "helpx", 1, true}, {"help", "helpxx", 1, false}, {"help", "HEL", 1, true}, {"help", "he", 1, false},
		{"hlep", "help", 1, false}, {"hepl", "help", 1, true}, {"café", "CAFÉS", 1, true}, {"a", "", 1, true},
	} {
		if got := nearTo(c.term, c.most)(c.word); got != c.want {
			t.Errorf("nearTo(%q, %d)(%q) = %v", c.term, c.most, c.word, got)
		}
	}
	r := rand.New(rand.NewSource(1))
	letters := []string{"a", "b", "c", "é"}
	for range 100000 {
		term, most := randomWord(r, letters, 7), uint8(1+r.Intn(4))
		near := nearTo(term, most)
		word := randomWord(r, letters, 8)
		d := editDistance([]rune(term), []rune(word))
		if got := near(word); d <= int(most) && !got || d > int(most)+1 && got {
			t.Fatalf("nearTo(%q, %d)(%q) = %v at distance %d", term, most, word, got, d)
		}
	}
}
