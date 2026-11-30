package search

import (
	"sort"
	"strings"
)

// suffixTrie is RediSearch's suffix trie for an index's TEXT fields
// WITHSUFFIXTRIE (src/suffix.c, 8.12): each term is filed under every
// suffix of it, rune by rune, in the order terms were first added. A suffix
// query reads one suffix's terms, an infix query the suffixes that start
// with it, and a w'...' pattern the suffixes that match its most selective
// part, all in the trie's order: suffixes sorted, each suffix's terms in
// the order they came. The order matters: a union of affix terms stops at
// its first matching term, which then scores the document. As in
// RediSearch, a term stays once added.
type suffixTrie struct {
	added    map[string]struct{}
	suffixes map[string][]string
	// keys are the suffixes, sorted when sorted is set.
	keys   []string
	sorted bool
}

func newSuffixTrie() *suffixTrie {
	return &suffixTrie{added: make(map[string]struct{}), suffixes: make(map[string][]string), sorted: true}
}

func (t *suffixTrie) has(term string) bool {
	_, ok := t.added[term]
	return ok
}

func (t *suffixTrie) add(term string) {
	if _, ok := t.added[term]; ok {
		return
	}
	t.added[term] = struct{}{}
	for j := range term {
		s := term[j:]
		list, ok := t.suffixes[s]
		if !ok {
			t.keys = append(t.keys, s)
			t.sorted = false
		}
		t.suffixes[s] = append(list, term)
	}
}

func (t *suffixTrie) sortedKeys() []string {
	if !t.sorted {
		sort.Strings(t.keys)
		t.sorted = true
	}
	return t.keys
}

// each calls f with the terms an affix or pattern node reads from the
// trie, in RediSearch's order; a term may come more than once.
func (t *suffixTrie) each(n *qnode, s string, f func(string)) {
	switch {
	case n.typ == qPrefix && !n.prefix:
		for _, term := range t.suffixes[s] {
			f(term)
		}
	case n.typ == qPrefix:
		keys := t.sortedKeys()
		for i := sort.SearchStrings(keys, s); i < len(keys) && strings.HasPrefix(keys[i], s); i++ {
			for _, term := range t.suffixes[keys[i]] {
				f(term)
			}
		}
	case n.typ == qWildcardQuery:
		token := wildcardToken(s)
		for _, key := range t.sortedKeys() {
			if !wildcardMatch(token, key) {
				continue
			}
			for _, term := range t.suffixes[key] {
				if wildcardMatch(s, term) {
					f(term)
				}
			}
		}
	}
}

// wildcardToken is the part of a pattern RediSearch 8.12 looks the
// suffix trie up by (Suffix_ChooseToken_rune): of the runs between *s, the
// longest, less one for each ?, less 5 for a run a * follows, the later of
// equals; with the * that follows it.
func wildcardToken(pattern string) string {
	p := []rune(pattern)
	best, bestScore := "", -1<<31
	for i := 0; i < len(p); {
		for i < len(p) && p[i] == '*' {
			i++
		}
		if i == len(p) {
			break
		}
		start, score := i, 1
		for i < len(p) && p[i] != '*' {
			if p[i] == '?' {
				score--
			}
			i++
		}
		score += i - start
		if i < len(p) {
			score -= 5
		}
		if score >= bestScore {
			bestScore = score
			best = string(p[start:i])
			if i < len(p) {
				best += "*"
			}
		}
	}
	return best
}
