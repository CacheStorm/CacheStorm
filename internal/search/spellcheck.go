package search

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cachestorm/cachestorm/internal/store"
)

// dictionaryTerm reports whether a dictionary holds t: not when it is empty
// or has 256 characters or more.
func dictionaryTerm(t string) bool {
	return t != "" && utf8.RuneCountInString(t) < maxSuggestRunes
}

// DictAdd adds terms to a dictionary and returns how many were new.
func (m *IndexManager) DictAdd(name string, terms []string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.dicts[name]
	added := 0
	for _, t := range terms {
		if !dictionaryTerm(t) || d[t] {
			continue
		}
		if d == nil {
			d = map[string]bool{}
			if m.dicts == nil {
				m.dicts = map[string]map[string]bool{}
			}
			m.dicts[name] = d
		}
		d[t] = true
		added++
	}
	return added
}

// DictDel deletes terms from a dictionary and returns how many it held; a
// dictionary goes with its last one.
func (m *IndexManager) DictDel(name string, terms []string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.dicts[name]
	before := len(d)
	for _, t := range terms {
		delete(d, t)
	}
	deleted := before - len(d)
	if len(d) == 0 {
		delete(m.dicts, name)
	}
	return deleted
}

// DictDump returns a dictionary's terms in order.
func (m *IndexManager) DictDump(name string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return slices.Sorted(maps.Keys(m.dicts[name]))
}

// DictExists reports whether a dictionary has terms.
func (m *IndexManager) DictExists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.dicts[name]) > 0
}

// dictCommandsLocked are the FT.DICTADD commands that make the dictionaries
// again.
func (m *IndexManager) dictCommandsLocked() [][]string {
	var out [][]string
	for _, name := range slices.Sorted(maps.Keys(m.dicts)) {
		out = append(out, append([]string{"FT.DICTADD", name}, slices.Sorted(maps.Keys(m.dicts[name]))...))
	}
	return out
}

// SpellTerm is a query term FT.SPELLCHECK reports: Found when the index has
// it, else with the terms suggested for it, best first, and their scores.
type SpellTerm struct {
	Term        string
	Found       bool
	Suggestions []string
	Scores      []float64
}

type spellChecker struct {
	cache    *docCache
	distance uint8
	include  []string
	exclude  map[string]bool
	divisor  float64
	full     bool
}

// SpellCheck looks up the query's terms. One that neither the index nor an
// EXCLUDE dictionary has gets the index's terms within distance edits, when
// they were indexed in the fields searched, by the share of the documents
// that have them in any field (with full, their number), and after them the
// INCLUDE dictionaries' terms that the index lacks. It also returns the number of documents.
func (m *IndexManager) SpellCheck(idx *Index, st *store.Store, n Node, distance int, include, exclude []string, full bool) ([]SpellTerm, int) {
	s := &spellChecker{distance: uint8(distance), exclude: map[string]bool{}, divisor: 1, full: full}
	m.mu.RLock()
	for _, name := range include {
		s.include = append(s.include, slices.Sorted(maps.Keys(m.dicts[name]))...)
	}
	for _, name := range exclude {
		for t := range m.dicts[name] {
			s.exclude[strings.ToLower(t)] = true
		}
	}
	m.mu.RUnlock()

	c := idx.cache(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncLocked(idx, st)
	s.cache = c
	if !full && len(c.docs) > 0 {
		s.divisor = float64(len(c.docs))
	}
	return s.check(n, nil), len(c.docs)
}

func (s *spellChecker) check(n Node, out []SpellTerm) []SpellTerm {
	if n == nil {
		return out
	}
	if n.typ == qToken && !n.expanded {
		term := strings.ToLower(n.str)
		switch {
		case len(s.cache.terms[term]) > 0:
			if s.full {
				out = append(out, SpellTerm{Term: term, Found: true})
			}
		case !s.exclude[term]:
			out = append(out, s.suggest(term, n.mask))
		}
	}
	for _, child := range n.children {
		out = s.check(child, out)
	}
	return out
}

func (s *spellChecker) suggest(term string, mask uint64) SpellTerm {
	type candidate struct {
		term  string
		score float64
	}
	var found []candidate
	seen := map[string]bool{}
	near := nearTo(term, s.distance)
	for t, docs := range s.cache.terms {
		if s.cache.termMasks[t]&mask != 0 && near(t) {
			seen[t] = true
			found = append(found, candidate{t, float64(len(docs)) / s.divisor})
		}
	}
	for _, t := range s.include {
		if lower := strings.ToLower(t); !seen[lower] && len(s.cache.terms[t]) == 0 && near(t) {
			seen[lower] = true
			found = append(found, candidate{term: t})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score > found[j].score
		}
		return found[i].term < found[j].term
	})
	out := SpellTerm{Term: term}
	for _, f := range found {
		out.Suggestions = append(out.Suggestions, f.term)
		out.Scores = append(out.Scores, f.score)
	}
	return out
}

// nearTo returns a test of whether a word, case aside, is within most edits
// of term. A word one edit further passes too when the edit that is too many
// is at its last character, so two swapped letters at a word's end count as
// one edit.
func nearTo(term string, most uint8) func(string) bool {
	target := runesOf(term)
	start := firstRow(len(target), most+1)
	row := make([]uint8, len(start))
	return func(word string) bool {
		copy(row, start)
		before := row[len(target)]
		for word != "" {
			r, n := runeAt(word)
			word = word[n:]
			before = row[len(target)]
			if editRow(row, target, unicode.ToLower(r), most+1) > most {
				return false
			}
		}
		return min(before, row[len(target)]) <= most
	}
}
