package search

import (
	"encoding/binary"
	"slices"
	"strings"
	"sync"

	"github.com/cachestorm/cachestorm/internal/snowball"
)

// docTerm is one of a document's index terms.
type docTerm struct {
	// mask are the fields that have it.
	mask uint64
	// in is the term's number in the cache the document is filed in, 0 until
	// it is. There are so many of these that a pointer in each would keep the
	// garbage collector busy.
	in uint32
	// at is where the term's positions start in the document's places. They
	// end where the next term's start.
	at uint32
}

// readTerm is a term as the builder found it, and how often the document has
// it, weighted by the fields.
type readTerm struct {
	*word
	freq uint32
}

// termList numbers the terms of a cache, from 1.
type termList struct {
	all  []*termPostings
	free []uint32
}

// add gives p a number.
func (l *termList) add(p *termPostings) {
	if last := len(l.free) - 1; last >= 0 {
		p.number, l.free = l.free[last], l.free[:last]
		l.all[p.number-1] = p
		return
	}
	l.all = append(l.all, p)
	p.number = uint32(len(l.all))
}

// drop frees the number of a term no document in the cache has.
func (l *termList) drop(p *termPostings) {
	l.all[p.number-1] = nil
	l.free = append(l.free, p.number)
}

func (l *termList) at(number uint32) *termPostings { return l.all[number-1] }

// docTerms are the index terms of a document, in the order it first gave
// them, which is that of RediSearch 8.12's forward index.
type docTerms struct {
	list []docTerm
	// read are the terms as the builder found them, until the document is
	// filed.
	read []readTerm
	// places are the positions of each term in the document's text, from 1
	// and increasing: the first one and then the steps between them, as
	// uvarints.
	places string
	// order has the words of the TEXT fields as they follow one another, by
	// place in list, as uvarints.
	order string
}

// find returns the place of a term in the list of a document of the cache, -1
// when it is not there.
func (c *docCache) find(t *docTerms, term string) int {
	p := c.terms[term]
	if p == nil {
		return -1
	}
	return slices.IndexFunc(t.list, func(d docTerm) bool { return d.in == p.number })
}

// positions appends the positions of the term at i to out.
func (t *docTerms) positions(i int, out []int) []int {
	places := t.places[t.list[i].at:]
	if i+1 < len(t.list) {
		places = places[:t.list[i+1].at-t.list[i].at]
	}
	pos := 0
	for k := 0; k < len(places); k++ {
		step := int(places[k])
		if step >= 0x80 {
			step &= 0x7f
			for shift := 7; ; shift += 7 {
				k++
				step |= int(places[k]&0x7f) << shift
				if places[k] < 0x80 {
					break
				}
			}
		}
		pos += step
		out = append(out, pos)
	}
	return out
}

// word is a term as a builder knows it, with what indexing it takes, worked
// out once.
type word struct {
	text string
	// stem is the term of its stem in the language lang, nil when that is the
	// word itself, and sound that of its sound.
	stem    *word
	lang    string
	stemmed bool
	sound   *word
	sounded bool
	// at is the term's place in the list of the document numbered by.
	by uint64
	at uint32
}

// termsBuilder collects the terms of a document being read. Its memory, and
// the words it met, serve one document after another.
type termsBuilder struct {
	words map[string]*word
	// number is that of the document at work.
	number uint64
	list   []docTerm
	read   []readTerm
	// seen are the terms, by place in list, and their positions in the
	// order of the text, and order the words of the TEXT fields.
	seen    []termAtPos
	order   []byte
	maxFreq uint32

	starts, byTerm []uint32
	places         []byte
	token          []byte
}

type termAtPos struct{ term, pos uint32 }

var termsBuilders = sync.Pool{New: func() any { return &termsBuilder{words: make(map[string]*word)} }}

// maxKeptTerms bounds the builders that are kept, and maxKeptWords the words
// they know.
const (
	maxKeptTerms = 1 << 12
	maxKeptWords = 1 << 15
)

// free gives the builder back.
func (b *termsBuilder) free() {
	if len(b.list) > maxKeptTerms || cap(b.seen) > 8*maxKeptTerms {
		return
	}
	if len(b.words) > maxKeptWords {
		clear(b.words)
	}
	clear(b.read)
	b.read = b.read[:0]
	b.list, b.seen, b.order, b.maxFreq = b.list[:0], b.seen[:0], b.order[:0], 0
	termsBuilders.Put(b)
}

// word returns the word a text is.
func (b *termsBuilder) word(text string) *word {
	w := b.words[text]
	if w == nil {
		w = &word{text: strings.Clone(text)}
		b.words[w.text] = w
	}
	return w
}

// tokens calls visit with each word of a text, as Tokenize finds them.
func (b *termsBuilder) tokens(text string, visit func(w *word)) {
	eachToken(text, func(start, end int) {
		token, ascii := b.token[:0], true
		for i := start; i < end; i++ {
			c := text[i]
			if c == '\\' || c < 0x21 || c >= 0x7f {
				ascii = false
				break
			}
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			token = append(token, c)
		}
		b.token = token
		if !ascii {
			if t := normalizeToken(text[start:end]); t != "" {
				visit(b.word(t))
			}
			return
		}
		if len(token) == 0 {
			return
		}
		w := b.words[string(token)]
		if w == nil {
			w = &word{text: string(token)}
			b.words[w.text] = w
		}
		visit(w)
	})
}

// stemOf returns the term of a word's stem, nil when the word is its own.
func (b *termsBuilder) stemOf(w *word, language string) *word {
	if !w.stemmed || w.lang != language {
		w.stem, w.stemmed, w.lang = nil, true, language
		if st, _ := snowball.Stem(language, w.text); st != w.text {
			w.stem = b.word("+" + st)
		}
	}
	return w.stem
}

// soundOf returns the term of a word's sound, nil when it has none.
func (b *termsBuilder) soundOf(w *word) *word {
	if !w.sounded {
		w.sounded = true
		if code := phoneticCode(w.text); code != "" {
			w.sound = b.word(code)
		}
	}
	return w.sound
}

// add counts a term that the text has at pos. A pos of 0 is none.
func (b *termsBuilder) add(w *word, freq uint32, field uint64, pos uint32) {
	if w.by != b.number {
		w.by, w.at = b.number, uint32(len(b.list))
		b.list, b.read = append(b.list, docTerm{}), append(b.read, readTerm{word: w})
	}
	t := &b.list[w.at]
	t.mask |= field
	b.read[w.at].freq += freq
	b.maxFreq = max(b.maxFreq, b.read[w.at].freq)
	if pos != 0 {
		b.seen = append(b.seen, termAtPos{w.at, pos})
	}
}

// note puts a word added at the end of the TEXT field at work.
func (b *termsBuilder) note(w *word) { b.order = binary.AppendUvarint(b.order, uint64(w.at)) }

// done returns the terms collected.
func (b *termsBuilder) done() docTerms {
	if len(b.list) == 0 {
		return docTerms{}
	}
	// The positions are put together term by term: starts[i] is where the
	// next one of term i goes, in the end where those of term i+1 start.
	b.starts = append(b.starts[:0], make([]uint32, len(b.list)+1)...)
	for _, s := range b.seen {
		b.starts[s.term+1]++
	}
	for i := range b.list {
		b.starts[i+1] += b.starts[i]
	}
	b.byTerm = slices.Grow(b.byTerm[:0], len(b.seen))[:len(b.seen)]
	for _, s := range b.seen {
		b.byTerm[b.starts[s.term]] = s.pos
		b.starts[s.term]++
	}
	b.places = b.places[:0]
	from := uint32(0)
	for i := range b.list {
		b.list[i].at = uint32(len(b.places))
		last := uint32(0)
		for _, pos := range b.byTerm[from:b.starts[i]] {
			if pos != last {
				b.places = binary.AppendUvarint(b.places, uint64(pos-last))
			}
			last = pos
		}
		from = b.starts[i]
	}
	return docTerms{list: slices.Clone(b.list), read: slices.Clone(b.read), places: string(b.places), order: string(b.order)}
}

// wordSpan is where the words of a TEXT field are in the order of its
// document's terms.
type wordSpan struct{ from, to uint32 }

// words are the words of a TEXT field of a document of the cache, in the order of
// the text.
func (c *docCache) words(d *Document, field int) []string {
	at := d.field(field).words
	if at.from == at.to {
		return nil
	}
	order := []byte(d.terms.order[at.from:at.to])
	var out []string
	for len(order) > 0 {
		i, n := binary.Uvarint(order)
		order = order[n:]
		out = append(out, c.list.at(d.terms.list[i].in).text)
	}
	return out
}

// termPostings are the documents with a term, in the order of their ids, and
// for each what a query reads of the term there. A document that left the
// index stays, marked gone, until enough of them can be taken out at once.
type termPostings struct {
	text string
	// number is the term's in the cache's list.
	number uint32
	docs   postings
	spots  []termSpot
	// live is how many of the documents are not gone.
	live int
	// seen are the fields the term was indexed in since its postings began:
	// RediSearch's inverted index keeps the fields of every document it took,
	// deleted ones included, until the term is gone, and opens a reader for a
	// field only by them.
	seen   uint64
	blocks blockList
}

// termSpot is the place of a term in its document's list, and its frequency
// there.
type termSpot struct{ at, freq uint32 }

func (p *termPostings) add(d *Document, at int, freq uint32) {
	t := &d.terms.list[at]
	t.in = p.number
	if p.live == 0 {
		p.seen = 0
	}
	p.live++
	p.seen |= t.mask
	spot := termSpot{uint32(at), freq}
	if n := len(p.docs); n == 0 || p.docs[n-1].id <= d.id {
		p.docs, p.spots = append(p.docs, d), append(p.spots, spot)
		return
	}
	i := p.docs.from(d.id)
	p.docs = slices.Insert(p.docs, i, d)
	p.spots = slices.Insert(p.spots, i, spot)
}

// goneShare is the part of a term's documents, one in so many, that may be
// gone ones.
const goneShare = 8

// drop counts out a document just marked gone. All others so marked were
// counted out before.
func (p *termPostings) drop() {
	p.live--
	if (len(p.docs)-p.live)*goneShare <= len(p.docs) {
		return
	}
	to := 0
	for i, d := range p.docs {
		if !d.gone {
			p.docs[to], p.spots[to] = d, p.spots[i]
			to++
		}
	}
	clear(p.docs[to:])
	p.docs, p.spots = p.docs[:to], p.spots[:to]
}

// without takes the items at the given places, in their order, out of a list.
func without[T any](list []T, places []uint32) []T {
	if len(places) == 0 {
		return list
	}
	to := int(places[0])
	for i, at := range places {
		end := len(list)
		if i+1 < len(places) {
			end = int(places[i+1])
		}
		to += copy(list[to:], list[at+1:end])
	}
	clear(list[to:])
	return list[:to]
}
