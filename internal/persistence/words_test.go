package persistence

import (
	"slices"
	"testing"
)

func TestSplitWords(t *testing.T) {
	for in, want := range map[string][]string{
		"":                           nil,
		"file a.aof  seq\t1":         {"file", "a.aof", "seq", "1"},
		`file "a b\"\x41\n\q" seq 1`: {"file", "a b\"A\nq", "seq", "1"},
		`'it\'s \n' ""`:              {"it's \\n", ""},
		`a"b c`:                      {`a"b`, "c"},
	} {
		got, err := splitWords(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`"a`, `'a`, `"a"b`, `x 'a\'`} {
		if got, err := splitWords(in); err == nil {
			t.Errorf("%q: %q, want an error", in, got)
		}
	}
}
