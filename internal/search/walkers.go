package search

import (
	"cmp"
	"math"
	"slices"
	"sort"
)

// A query is answered by walking the documents in the order of their ids. Each
// node of the query has a walker, which finds the next document the node
// matches and can then tell what it matched there.
type walker interface {
	// seek returns the first document from id on, nil when there is none.
	// Ids only grow from one call to the next.
	seek(id int64) *Document
	// match is what the node matched in the document seek returned last. It
	// holds until the next seek.
	match() *match
	// size is about how many documents the walker finds, never fewer.
	size() int
}

const firstID = math.MinInt64

type matchKind uint8

const (
	// matchTerm is a term or a tag.
	matchTerm matchKind = iota
	// matchAny is a match of a node any document can match, such as a NOT.
	matchAny
	// matchValue is a number, a place or a vector.
	matchValue
	// matchOne and matchAll are groups: some of a union's children, all of
	// an intersection's.
	matchOne
	matchAll
)

// match is what a node of the query matched in a document.
type match struct {
	kind     matchKind
	isTag    bool
	freq     uint32
	term     string
	children []*match
	weight   float64
	idf      float64
	// holders is how many documents have the term or tag.
	holders int
	// at is the place of a term in the document's list.
	at uint32
	// vector is the vector range that matched.
	vector *qnode
}

func (m *match) group() bool { return m.kind == matchOne || m.kind == matchAll }

// postings are documents in the order of their ids.
type postings []*Document

func (p postings) from(id int64) int {
	return sort.Search(len(p), func(i int) bool { return p[i].id >= id })
}

func (p postings) add(d *Document) postings {
	if len(p) == 0 || p[len(p)-1].id <= d.id {
		return append(p, d)
	}
	return slices.Insert(p, p.from(d.id), d)
}

func (p postings) remove(d *Document) postings {
	if i := p.place(d); i >= 0 {
		return slices.Delete(p, i, i+1)
	}
	return p
}

// place is where d is, -1 when it is not there.
func (p postings) place(d *Document) int {
	for i := p.from(d.id); i < len(p) && p[i].id == d.id; i++ {
		if p[i] == d {
			return i
		}
	}
	return -1
}

// after returns the first place from at on whose document has the id or a
// greater one. The next documents are looked at first, then ever farther ones.
func (p postings) after(at int, id int64) int {
	step := 1
	for at+step < len(p) && p[at+step].id < id {
		at += step
		step *= 2
	}
	if at < len(p) && p[at].id < id {
		at++
		rest := p[at:min(at+step, len(p))]
		at += rest.from(id)
	}
	return at
}

// listed walks a list of documents: a term's, a tag's, those a filter holds
// for, or all of them.
type listed struct {
	docs postings
	// spots are a term's places in the documents.
	spots []termSpot
	at    int
	// fields limits a term to the documents that have it in one of them;
	// 0 is no limit.
	fields uint64
	// everything marks the walker of all documents.
	everything bool
	about      int
	found      match
	// label and name describe the walker in FT.PROFILE.
	label, name string
}

func (l *listed) seek(id int64) *Document {
	for l.at = l.docs.after(l.at, id); l.at < len(l.docs); l.at++ {
		d := l.docs[l.at]
		if d.gone {
			continue
		}
		if l.fields == 0 || d.terms.list[l.spots[l.at].at].mask&l.fields != 0 {
			return d
		}
	}
	return nil
}

func (l *listed) match() *match {
	if l.spots != nil {
		spot := l.spots[l.at]
		l.found.at, l.found.freq = spot.at, spot.freq
	}
	return &l.found
}

func (l *listed) size() int {
	if l.spots != nil {
		return l.found.holders
	}
	return max(l.about, len(l.docs))
}

// anyOf walks the documents at least one of its members finds. A few members
// are looked at one by one; many wait in a heap, the one with the lowest
// document on top.
type anyOf struct {
	members []walker
	waiting []waiter
	started bool
	heaped  bool
	// first makes the match that of one member alone, the first at the
	// document.
	first bool
	// on is the place in waiting of a member at the document, the first one
	// unless they are heaped.
	on    int
	found match
	at    []int
	name  string
}

// waiter is a member and the document it is at, nil before its first seek.
type waiter struct {
	doc    *Document
	member int
}

func (w waiter) before(v waiter) bool {
	return w.doc.id < v.doc.id || w.doc.id == v.doc.id && w.member < v.member
}

func newAnyOf(members []walker, first bool, weight float64) *anyOf {
	a := &anyOf{members: members, first: first, heaped: len(members) > unionHeapMin(), found: match{kind: matchOne, weight: weight}}
	a.waiting = make([]waiter, len(members))
	for i := range members {
		a.waiting[i].member = i
	}
	return a
}

func (a *anyOf) seek(id int64) *Document {
	if a.heaped {
		return a.seekHeap(id)
	}
	var best *Document
	for i := 0; i < len(a.waiting); {
		w := &a.waiting[i]
		if w.doc == nil || w.doc.id < id {
			if w.doc = a.members[w.member].seek(id); w.doc == nil {
				// The last member takes the place of one that ended.
				last := len(a.waiting) - 1
				*w = a.waiting[last]
				a.waiting = a.waiting[:last]
				continue
			}
		}
		if best == nil || w.doc.id < best.id {
			best, a.on = w.doc, i
			if a.first && best.id == id {
				break
			}
		}
		i++
	}
	return best
}

func (a *anyOf) seekHeap(id int64) *Document {
	if !a.started {
		a.started = true
		left := a.waiting[:0]
		for _, w := range a.waiting {
			if w.doc = a.members[w.member].seek(id); w.doc != nil {
				left = append(left, w)
			}
		}
		a.waiting = left
		for i := len(a.waiting)/2 - 1; i >= 0; i-- {
			a.sink(i)
		}
	}
	for len(a.waiting) > 0 && a.waiting[0].doc.id < id {
		if d := a.members[a.waiting[0].member].seek(id); d != nil {
			a.waiting[0].doc = d
		} else {
			last := len(a.waiting) - 1
			a.waiting[0] = a.waiting[last]
			a.waiting = a.waiting[:last]
		}
		a.sink(0)
	}
	if len(a.waiting) == 0 {
		return nil
	}
	return a.waiting[0].doc
}

func (a *anyOf) sink(i int) {
	for {
		child := 2*i + 1
		if child >= len(a.waiting) {
			return
		}
		if child+1 < len(a.waiting) && a.waiting[child+1].before(a.waiting[child]) {
			child++
		}
		if !a.waiting[child].before(a.waiting[i]) {
			return
		}
		a.waiting[i], a.waiting[child] = a.waiting[child], a.waiting[i]
		i = child
	}
}

func (a *anyOf) match() *match {
	a.at = a.at[:0]
	id := a.waiting[a.on].doc.id
	switch {
	case a.first:
		a.at = append(a.at, a.waiting[a.on].member)
	case a.heaped:
		a.gather(0, id)
		slices.Sort(a.at)
	default:
		for _, w := range a.waiting[a.on:] {
			if w.doc.id == id {
				a.at = append(a.at, w.member)
			}
		}
	}
	a.found.children = a.found.children[:0]
	for _, i := range a.at {
		a.found.children = append(a.found.children, a.members[i].match())
	}
	return &a.found
}

// gather lists the members at the document with the id, which are all next
// to each other from the top of the heap.
func (a *anyOf) gather(i int, id int64) {
	if i < len(a.waiting) && a.waiting[i].doc.id == id {
		a.at = append(a.at, a.waiting[i].member)
		a.gather(2*i+1, id)
		a.gather(2*i+2, id)
	}
}

// spreadUnion walks what a heaped union that is content with its first member
// does, in the same order, once the documents of all members were noted by slot.
type spreadUnion struct {
	docs  postings
	slots []uint32
	at    int
	// first has, by slot, the number from 1 of the first member that lists the
	// document, and below it, in 32 bits, the place it has there.
	first   []uint64
	members []*listed
	about   int
	found   match
}

// spreadShare is the part of all documents, one in so many, that the members of
// a union list together at least for it to be spread.
const spreadShare = 8

// spread makes a spreadUnion of a. It is nil when some member is not a list or
// when they are short: looking through all documents would take longer.
func (c *docCache) spread(a *anyOf) *spreadUnion {
	u := &spreadUnion{docs: c.all, slots: c.table.order, about: a.size(), found: match{kind: matchOne, weight: a.found.weight, children: make([]*match, 1)}}
	total := 0
	for _, m := range a.members {
		l, ok := m.(*listed)
		if !ok {
			return nil
		}
		total += len(l.docs)
		u.members = append(u.members, l)
	}
	if total < len(c.all)/spreadShare {
		return nil
	}
	u.first = make([]uint64, len(c.table.docs))
	for i, l := range u.members {
		number := uint64(i+1) << 32
		for at, d := range l.docs {
			if d.gone || l.fields != 0 && d.terms.list[l.spots[at].at].mask&l.fields == 0 {
				continue
			}
			if f := &u.first[d.slot]; *f == 0 {
				*f = number | uint64(at)
			}
		}
	}
	return u
}

func (u *spreadUnion) seek(id int64) *Document {
	for u.at = u.docs.after(u.at, id); u.at < len(u.docs); u.at++ {
		if u.first[u.slots[u.at]] != 0 {
			return u.docs[u.at]
		}
	}
	return nil
}

func (u *spreadUnion) match() *match {
	f := u.first[u.slots[u.at]]
	l := u.members[f>>32-1]
	l.at = int(uint32(f))
	u.found.children[0] = l.match()
	return &u.found
}

func (u *spreadUnion) size() int { return u.about }

func (a *anyOf) size() int {
	n := 0
	for _, m := range a.members {
		n += m.size()
	}
	return n
}

// allOf walks the documents all of its members find and accept, when set,
// takes.
type allOf struct {
	members []walker
	docs    []*Document
	ended   bool
	accept  func(*Document) bool
	found   match
}

// newAllOf puts the members that find the fewest documents first, unless
// their order matters. An intersection among them counts for less the more
// members it has, as it finds fewer documents than any of those.
func newAllOf(members []walker, ordered bool, weight float64) *allOf {
	if !ordered {
		byMembers := prioritizeUnionChildren()
		cost := make(map[walker]float64, len(members))
		for _, m := range members {
			cost[m] = float64(m.size())
			switch g := bare(m).(type) {
			case *allOf:
				cost[m] /= float64(len(g.members))
			case *anyOf:
				if byMembers {
					cost[m] *= float64(len(g.members))
				}
			}
		}
		slices.SortStableFunc(members, func(a, b walker) int { return cmp.Compare(cost[a], cost[b]) })
	}
	return &allOf{members: members, docs: make([]*Document, len(members)), found: match{kind: matchAll, weight: weight}}
}

func (a *allOf) seek(id int64) *Document {
	for !a.ended {
		agreed := true
		for i, m := range a.members {
			if a.docs[i] == nil || a.docs[i].id < id {
				if a.docs[i] = m.seek(id); a.docs[i] == nil {
					a.ended = true
					return nil
				}
			}
			if at := a.docs[i].id; at > id {
				id = at
				if i > 0 {
					agreed = false
					break
				}
			}
		}
		if !agreed {
			continue
		}
		if a.accept == nil || a.accept(a.docs[0]) {
			return a.docs[0]
		}
		id++
	}
	return nil
}

func (a *allOf) match() *match {
	a.found.children = a.found.children[:0]
	for _, m := range a.members {
		a.found.children = append(a.found.children, m.match())
	}
	return &a.found
}

func (a *allOf) size() int {
	n := math.MaxInt
	for _, m := range a.members {
		n = min(n, m.size())
	}
	return n
}

// noneOf walks the documents its member does not find.
type noneOf struct {
	listed
	member walker
	next   *Document
	begun  bool
}

func (n *noneOf) seek(id int64) *Document {
	for d := n.listed.seek(id); d != nil; d = n.listed.seek(d.id + 1) {
		if !n.begun || n.next != nil && n.next.id < d.id {
			n.next, n.begun = n.member.seek(d.id), true
		}
		if n.next == nil || n.next.id != d.id {
			return d
		}
	}
	return nil
}

// maybe walks all documents, and matches what its member does in those it
// finds.
type maybe struct {
	listed
	member walker
	next   *Document
	begun  bool
	weight float64
}

func (m *maybe) seek(id int64) *Document {
	d := m.listed.seek(id)
	if d != nil && (!m.begun || m.next != nil && m.next.id < d.id) {
		m.next, m.begun = m.member.seek(d.id), true
	}
	return d
}

func (m *maybe) match() *match {
	if m.next == nil || m.next.id != m.docs[m.at].id {
		return m.listed.match()
	}
	found := m.member.match()
	found.weight = m.weight
	return found
}
