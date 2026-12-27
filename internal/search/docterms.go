package search

import (
	"encoding/binary"
	"slices"
	"sync"
)

// docTerm is one of a document's index terms.
type docTerm struct {
	term string
	// freq is how often the document has it, weighted by the fields, and mask
	// the fields that do.
	freq uint32
	// at is where the term's positions start in the document's places. They
	// end where the next term's start.
	at   uint32
	mask uint64
}

// docTerms are the index terms of a document, in the order it first gave
// them, which is that of RediSearch 8.12's forward index.
type docTerms struct {
	list []docTerm
	// places are the positions of each term in the document's text, from 1
	// and increasing: the first one and then the steps between them, as
	// uvarints.
	places string
}

// find returns the place of a term in the list, -1 when it is not there.
func (t *docTerms) find(term string) int {
	for i := range t.list {
		if t.list[i].term == term {
			return i
		}
	}
	return -1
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

// termsBuilder collects the terms of a document being read. Its memory serves
// one document after another.
type termsBuilder struct {
	index map[string]uint32
	list  []docTerm
	// seen are the terms, by place in list, and their positions in the
	// order of the text.
	seen    []termAtPos
	maxFreq uint32

	starts, byTerm []uint32
	places         []byte
}

type termAtPos struct{ term, pos uint32 }

var termsBuilders = sync.Pool{New: func() any { return &termsBuilder{index: make(map[string]uint32)} }}

// maxKeptTerms bounds the builders that are kept.
const maxKeptTerms = 1 << 12

// free gives the builder back.
func (b *termsBuilder) free() {
	if len(b.list) > maxKeptTerms || cap(b.seen) > 8*maxKeptTerms {
		return
	}
	clear(b.index)
	clear(b.list)
	b.list, b.seen, b.maxFreq = b.list[:0], b.seen[:0], 0
	termsBuilders.Put(b)
}

// add counts a term that the text has at pos. A pos of 0 is none.
func (b *termsBuilder) add(term string, freq uint32, field uint64, pos uint32) {
	i, ok := b.index[term]
	if !ok {
		i = uint32(len(b.list))
		b.index[term] = i
		b.list = append(b.list, docTerm{term: term})
	}
	t := &b.list[i]
	t.freq += freq
	t.mask |= field
	b.maxFreq = max(b.maxFreq, t.freq)
	if pos != 0 {
		b.seen = append(b.seen, termAtPos{i, pos})
	}
}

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
	return docTerms{list: slices.Clone(b.list), places: string(b.places)}
}

// termPostings are the documents with a term, in the order of their ids, and
// for each what a query reads of the term there.
type termPostings struct {
	docs  postings
	spots []termSpot
}

// termSpot is the place of a term in its document's list, and its frequency
// there.
type termSpot struct{ at, freq uint32 }

func (p *termPostings) add(d *Document, at int) {
	spot := termSpot{uint32(at), d.terms.list[at].freq}
	if n := len(p.docs); n == 0 || p.docs[n-1].id <= d.id {
		p.docs, p.spots = append(p.docs, d), append(p.spots, spot)
		return
	}
	i := p.docs.from(d.id)
	p.docs = slices.Insert(p.docs, i, d)
	p.spots = slices.Insert(p.spots, i, spot)
}

func (p *termPostings) remove(d *Document) {
	for i := p.docs.from(d.id); i < len(p.docs) && p.docs[i].id == d.id; i++ {
		if p.docs[i] == d {
			p.docs = slices.Delete(p.docs, i, i+1)
			p.spots = slices.Delete(p.spots, i, i+1)
			return
		}
	}
}
