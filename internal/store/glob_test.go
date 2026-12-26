package store

import (
	"strings"
	"testing"
)

// The answers are those of Redis 8.12.
func TestMatchPatternElements(t *testing.T) {
	for _, c := range []struct {
		pattern, matches, not string
	}{
		{"", "", "a"},
		{"abc", "abc", "ab abcd abd"},
		{"a?c", "abc a?c", "ac abbc"},
		{"*", "a ab", ""},
		{"a*c", "ac abc abcbc", "a abcb"},
		{"*ab*ab", "abab xabxxab", "ab abxa"},
		{"[abc]x", "ax cx", "dx x abx"},
		{"[^abc]x", "dx ^x", "ax"},
		{"[a-c]", "a b c", "d -"},
		{"[c-a]", "a b c", "d"},
		{"[a\\]b]", "] b", "\\"},
		{"[ab", "a b", "c ["},
		{"[a-]", "a ^ ]", "- b"},
		{"\\*", "*", "a \\*"},
		{"a\\", "a\\", "a"},
		{"[^", "a", "ab"},
		{"[", "", "["},
		{"[]a", "", "a ]"},
	} {
		for _, s := range strings.Fields(c.matches) {
			if !MatchPattern(s, c.pattern) {
				t.Errorf("%q does not match %q", s, c.pattern)
			}
		}
		for _, s := range strings.Fields(c.not) {
			if MatchPattern(s, c.pattern) {
				t.Errorf("%q matches %q", s, c.pattern)
			}
		}
	}
	if !MatchPattern("", "") || MatchPattern("", "*") || MatchPattern("", "?") {
		t.Error("an empty string matches the empty pattern only")
	}
}

func TestMatchPatternManyStars(t *testing.T) {
	s := strings.Repeat("a", 5000)
	if MatchPattern(s, strings.Repeat("a*", 2000)+"b") || !MatchPattern(s, strings.Repeat("a*", 2000)) {
		t.Error("wrong answer for a pattern with 2000 stars")
	}
}
