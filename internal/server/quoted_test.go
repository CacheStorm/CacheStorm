package server

import "testing"

func TestAppendQuoted(t *testing.T) {
	for in, want := range map[string]string{
		"":                       `""`,
		"plain text":             `"plain text"`,
		"a\"b\\c":                `"a\"b\\c"`,
		"\n\r\t\a\b":             `"\n\r\t\a\b"`,
		"\x00\x1f~\x7f\xc3\xa9x": `"\x00\x1f~\x7f\xc3\xa9x"`,
	} {
		if got := string(appendQuoted(nil, []byte(in))); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}
