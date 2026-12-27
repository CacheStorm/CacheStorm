package search

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// suffixIndex finds the terms of the TEXT fields WITHSUFFIXTRIE that end
// with, contain or match something. It files a term under each of its
// suffixes. Reading goes through the suffixes in byte order and, under one,
// the terms in the order they came. The order counts: a union of a query's
// terms stops at the first one a document has, and that one scores it. A term
// stays once added, as in Redis.
type suffixIndex struct {
	terms map[string][]string
	known map[string]struct{}
	// sorted holds the suffixes in order but those in fresh, which came
	// since the last read. Queries read side by side, so the first one
	// merges them under mu.
	mu            sync.Mutex
	sorted, fresh []string
}

func newSuffixIndex() *suffixIndex {
	return &suffixIndex{terms: make(map[string][]string), known: make(map[string]struct{})}
}

func (x *suffixIndex) has(term string) bool {
	_, ok := x.known[term]
	return ok
}

func (x *suffixIndex) add(term string) {
	if x.has(term) {
		return
	}
	x.known[term] = struct{}{}
	for at := range term {
		suffix := term[at:]
		terms, ok := x.terms[suffix]
		if !ok {
			x.fresh = append(x.fresh, suffix)
		}
		x.terms[suffix] = append(terms, term)
	}
}

// settle merges the fresh suffixes into the sorted ones, from the back so
// that it needs no second list.
func (x *suffixIndex) settle() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.fresh) == 0 {
		return
	}
	slices.Sort(x.fresh)
	a, b := len(x.sorted)-1, len(x.fresh)-1
	x.sorted = append(x.sorted, x.fresh...)
	for at := len(x.sorted) - 1; b >= 0; at-- {
		if a >= 0 && x.sorted[a] > x.fresh[b] {
			x.sorted[at] = x.sorted[a]
			a--
		} else {
			x.sorted[at] = x.fresh[b]
			b--
		}
	}
	x.fresh = nil
}

// startingWith calls fn with each suffix that starts with prefix, in order.
func (x *suffixIndex) startingWith(prefix string, fn func(suffix string)) {
	x.settle()
	for i := sort.SearchStrings(x.sorted, prefix); i < len(x.sorted) && strings.HasPrefix(x.sorted[i], prefix); i++ {
		fn(x.sorted[i])
	}
}

// each calls fn with the terms a suffix, infix or w'...' node matches with
// the text s. An infix gives a term once for each place it is found in.
func (x *suffixIndex) each(n *qnode, s string, fn func(term string)) {
	all := func(suffix string) {
		for _, term := range x.terms[suffix] {
			fn(term)
		}
	}
	switch {
	case n.typ == qWildcardQuery:
		part := patternKey(s)
		if part == "" {
			return
		}
		// The part starts with the text before its first wildcard.
		fixed := part
		if i := strings.IndexAny(part, "*?"); i >= 0 {
			fixed = part[:i]
		}
		x.startingWith(fixed, func(suffix string) {
			if !wildcardMatch(part, suffix) {
				return
			}
			for _, term := range x.terms[suffix] {
				if wildcardMatch(s, term) {
					fn(term)
				}
			}
		})
	case n.prefix:
		x.startingWith(s, all)
	default:
		all(s)
	}
}

// patternKey picks the part of a pattern to look suffixes up by. The parts
// lie between the *s; a part a * follows takes it along, and then its matches
// are the suffixes that start with it rather than equal it. The longest part
// is the best, a ? in it counting against it and a * after it for more, and
// the last among equals: Redis picks the same, which decides the order terms
// are read in.
func patternKey(pattern string) string {
	const openEnd = 5
	best, bestWorth := "", 0
	for rest := pattern; rest != ""; {
		part, after, open := strings.Cut(rest, "*")
		rest = after
		if part == "" {
			continue
		}
		worth := utf8.RuneCountInString(part) - strings.Count(part, "?")
		if open {
			worth -= openEnd
			part += "*"
		}
		if best == "" || worth >= bestWorth {
			best, bestWorth = part, worth
		}
	}
	return best
}
