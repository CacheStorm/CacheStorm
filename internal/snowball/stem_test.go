package snowball

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// testdata/redisearch_stems.txt holds "language word stem" lines, and
// testdata/english.txt "word stem" lines: the stems Redis 8.2's RediSearch
// expands the words to (FT.EXPLAIN ... LANGUAGE language shows them as
// "+stem" terms). The words are samples of Snowball's vocabularies.
func TestStemsMatchRediSearch(t *testing.T) {
	check := func(path string, fields int) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		n := 0
		for sc.Scan() {
			parts := strings.Fields(sc.Text())
			if len(parts) != fields {
				t.Fatalf("%s: bad line %q", path, sc.Text())
			}
			lang := "english"
			if fields == 3 {
				lang, parts = parts[0], parts[1:]
			}
			if got, ok := Stem(lang, parts[0]); !ok || got != parts[1] {
				t.Errorf("%s %s: got %s, want %s", lang, parts[0], got, parts[1])
			}
			n++
		}
		if n < 1000 {
			t.Fatalf("%s: read %d words", path, n)
		}
	}
	check("testdata/redisearch_stems.txt", 3)
	check("testdata/english.txt", 2)
}

func TestNoStemmer(t *testing.T) {
	if Has("chinese") || Has("klingon") {
		t.Fatal("no stemmer expected")
	}
	if got, ok := Stem("chinese", "running"); ok || got != "running" {
		t.Fatalf("got %q %v", got, ok)
	}
}
