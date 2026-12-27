package store

import (
	"bytes"
	"encoding/binary"
	"slices"
)

// A list keeps its elements packed in chunks of at most listChunkBytes, as
// a linked list of arrays would. An entry is its length as an uvarint,
// the bytes, and the length again written backwards, so a chunk can be
// walked from either end.
//
// Bytes once written to a chunk's buffer are never written again: popping
// moves the chunk's live window, pushing appends past the highest byte ever
// written or prepends before the lowest, and any other change builds a new
// buffer. An element handed out as a slice of a buffer therefore stays
// valid after the list changes, as the elements of the slice it replaces
// did.
const listChunkBytes = 4096

type listChunk struct {
	// buf[lo:] are the live entries; the capacity after them is room to
	// append in unless backUsed, and the bytes before lo room to prepend in
	// unless frontUsed: entries popped from that end were written there.
	buf                 []byte
	lo                  int
	n                   int32
	frontUsed, backUsed bool
}

func uvarintLen(x int) int {
	n := 1
	for x >= 0x80 {
		x >>= 7
		n++
	}
	return n
}

func listEntrySize(n int) int { return 2*uvarintLen(n) + n }

// putListEntry writes an entry for el at buf[off:], which has room for it.
func putListEntry(buf []byte, off int, el []byte) {
	off += binary.PutUvarint(buf[off:], uint64(len(el)))
	off += copy(buf[off:], el)
	x := uint64(len(el))
	k := uvarintLen(len(el))
	for i := k - 1; i >= 0; i-- {
		b := byte(x & 0x7f)
		if i != 0 {
			b |= 0x80
		}
		buf[off+i] = b
		x >>= 7
	}
}

// entryAt returns the bounds of the entry starting at off: its bytes
// buf[ds:de] and its end.
func (c *listChunk) entryAt(off int) (ds, de, end int) {
	n, k := binary.Uvarint(c.buf[off:])
	ds = off + k
	de = ds + int(n)
	return ds, de, de + k
}

// entryBefore returns the bounds of the entry ending at end: its start and
// its bytes buf[ds:de].
func (c *listChunk) entryBefore(end int) (start, ds, de int) {
	var x uint64
	shift, k := 0, 0
	for i := end - 1; ; i-- {
		b := c.buf[i]
		x |= uint64(b&0x7f) << shift
		shift += 7
		k++
		if b&0x80 == 0 {
			break
		}
	}
	de = end - k
	ds = de - int(x)
	return ds - k, ds, de
}

func (c *listChunk) elem(ds, de int) []byte { return c.buf[ds:de:de] }

func (c *listChunk) live() int { return len(c.buf) - c.lo }

// newListChunk returns a chunk for the entries old, with room for more bytes
// after them, or before them with front.
func newListChunk(old []byte, n int32, more int, front bool) listChunk {
	buf := slices.Grow([]byte(nil), len(old)+more)
	c := listChunk{n: n}
	if front {
		buf = buf[:cap(buf)]
		c.lo = len(buf) - len(old)
	} else {
		buf = buf[:len(old)]
	}
	copy(buf[c.lo:], old)
	c.buf = buf
	return c
}

// listRoom is the room to make for an entry of need bytes in a chunk that
// holds live bytes, when entries of batch bytes, it included, are coming. A
// chunk that grows gets a little more than it needs, which keeps the copying
// constant for an element; one that is filled in one go fits.
func listRoom(live, need, batch int) int {
	room := batch
	if live > 0 {
		share := 8
		if live >= 512 {
			share = 4
		}
		room = max(room, need+(live+need)/share)
	}
	return max(min(room, listChunkBytes-live), need)
}

// listChunks is the element storage of a ListValue. A list of one chunk, as
// most are, has it in one; more holds the chunks of a longer list, which has
// nothing in one.
type listChunks struct {
	one  listChunk
	more *listRun
}

type listRun struct {
	chunks []*listChunk
	count  int
}

func (l *listChunks) len() int {
	if l.more != nil {
		return l.more.count
	}
	return int(l.one.n)
}

// size is the number of chunks.
func (l *listChunks) size() int {
	switch {
	case l.more != nil:
		return len(l.more.chunks)
	case l.one.n > 0:
		return 1
	}
	return 0
}

func (l *listChunks) chunk(i int) *listChunk {
	if l.more != nil {
		return l.more.chunks[i]
	}
	return &l.one
}

// run returns the chunks as a run, which it makes for a list of one chunk.
func (l *listChunks) run() *listRun {
	if l.more == nil {
		l.more = &listRun{}
		if l.one.n > 0 {
			first := l.one
			l.more.chunks, l.more.count = []*listChunk{&first}, int(first.n)
		}
		l.one = listChunk{}
	}
	return l.more
}

// shrink drops the run of a list that has come down to one chunk or none.
func (l *listChunks) shrink() {
	if l.more == nil || len(l.more.chunks) > 1 {
		return
	}
	chunks := l.more.chunks
	l.one, l.more = listChunk{}, nil
	if len(chunks) == 1 {
		l.one = *chunks[0]
	}
}

func (l *listChunks) noteCount(d int) {
	if l.more != nil {
		l.more.count += d
	}
}

// pushBack appends el, the first of elements whose entries take batch bytes.
func (l *listChunks) pushBack(el []byte, batch int) {
	need := listEntrySize(len(el))
	var c *listChunk
	if l.more != nil {
		c = l.more.chunks[len(l.more.chunks)-1]
		l.more.count++
	} else if l.one.n > 0 {
		c = &l.one
	}
	switch {
	case c != nil && !c.backUsed && len(c.buf)+need <= min(cap(c.buf), c.lo+listChunkBytes):
	case c == nil:
		l.one = newListChunk(nil, 0, listRoom(0, need, batch), false)
		c = &l.one
	case c.live()+need > listChunkBytes:
		nc := newListChunk(nil, 0, listRoom(0, need, max(batch, min(2*need, listChunkBytes))), false)
		if l.more == nil {
			l.run().count++
		}
		l.more.chunks = append(l.more.chunks, &nc)
		c = &nc
	default:
		*c = newListChunk(c.buf[c.lo:], c.n, listRoom(c.live(), need, batch), false)
	}
	end := len(c.buf)
	c.buf = c.buf[:end+need]
	putListEntry(c.buf, end, el)
	c.n++
}

// pushFront prepends el, the first of elements whose entries take batch bytes.
func (l *listChunks) pushFront(el []byte, batch int) {
	need := listEntrySize(len(el))
	var c *listChunk
	if l.size() > 0 {
		c = l.chunk(0)
	}
	switch {
	case c == nil:
		l.one = newListChunk(nil, 0, listRoom(0, need, batch), true)
		c = &l.one
	case c.live()+need > listChunkBytes:
		nc := newListChunk(nil, 0, listRoom(0, need, max(batch, min(2*need, listChunkBytes))), true)
		r := l.run()
		r.chunks = slices.Insert(r.chunks, 0, &nc)
		c = &nc
	case c.frontUsed || c.lo < need:
		*c = newListChunk(c.buf[c.lo:], c.n, listRoom(c.live(), need, batch), true)
	}
	c.lo -= need
	putListEntry(c.buf, c.lo, el)
	c.n++
	l.noteCount(1)
}

func (l *listChunks) popFront() []byte {
	c := l.chunk(0)
	ds, de, end := c.entryAt(c.lo)
	el := c.elem(ds, de)
	c.lo, c.frontUsed = end, true
	c.n--
	l.noteCount(-1)
	if c.n == 0 {
		l.dropChunk(0)
	}
	return el
}

func (l *listChunks) popBack() []byte {
	k := l.size() - 1
	c := l.chunk(k)
	start, ds, de := c.entryBefore(len(c.buf))
	el := c.elem(ds, de)
	c.buf, c.backUsed = c.buf[:start], true
	c.n--
	l.noteCount(-1)
	if c.n == 0 {
		l.dropChunk(k)
	}
	return el
}

// dropChunk takes out the first or the last chunk.
func (l *listChunks) dropChunk(i int) {
	if l.more == nil {
		l.one = listChunk{}
		return
	}
	r := l.more
	r.chunks[i] = nil
	if i == 0 {
		r.chunks = r.chunks[1:]
	} else {
		r.chunks = r.chunks[:i]
	}
	l.shrink()
}

// locate returns the chunk holding element i and i's offset in it.
func (l *listChunks) locate(i int) (int, int) {
	if i < l.len()/2 {
		for ci := range l.size() {
			n := int(l.chunk(ci).n)
			if i < n {
				return ci, i
			}
			i -= n
		}
	}
	j := l.len() - 1 - i
	for ci := l.size() - 1; ci >= 0; ci-- {
		n := int(l.chunk(ci).n)
		if j < n {
			return ci, n - 1 - j
		}
		j -= n
	}
	return -1, -1
}

// entry returns the bounds of the off-th entry of chunk c.
func (c *listChunk) entry(off int) (start, ds, de, end int) {
	if off < int(c.n)/2 {
		start = c.lo
		for {
			ds, de, end = c.entryAt(start)
			if off == 0 {
				return start, ds, de, end
			}
			start = end
			off--
		}
	}
	end = len(c.buf)
	for j := int(c.n) - 1; ; j-- {
		start, ds, de = c.entryBefore(end)
		if j == off {
			return start, ds, de, end
		}
		end = start
	}
}

func (l *listChunks) at(i int) []byte {
	ci, off := l.locate(i)
	c := l.chunk(ci)
	_, ds, de, _ := c.entry(off)
	return c.elem(ds, de)
}

// each calls fn on elements from index from on, or backwards with
// reverse, until fn returns false.
func (l *listChunks) each(from int, reverse bool, fn func(i int, el []byte) bool) {
	if from < 0 || from >= l.len() {
		return
	}
	ci, off := l.locate(from)
	i := from
	if reverse {
		for ; ci >= 0; ci-- {
			c := l.chunk(ci)
			_, _, _, end := c.entry(off)
			for k := off; k >= 0; k-- {
				start, ds, de := c.entryBefore(end)
				if !fn(i, c.elem(ds, de)) {
					return
				}
				i--
				end = start
			}
			if ci > 0 {
				off = int(l.chunk(ci-1).n) - 1
			}
		}
		return
	}
	for ; ci < l.size(); ci++ {
		c := l.chunk(ci)
		start, _, _, _ := c.entry(off)
		for k := off; k < int(c.n); k++ {
			ds, de, end := c.entryAt(start)
			if !fn(i, c.elem(ds, de)) {
				return
			}
			i++
			start = end
		}
		off = 0
	}
}

// all returns the elements as slices of the chunks.
func (l *listChunks) all() [][]byte {
	out := make([][]byte, 0, l.len())
	l.each(0, false, func(_ int, el []byte) bool {
		out = append(out, el)
		return true
	})
	return out
}

// setAt replaces the off-th element of chunk ci in a new buffer for the
// chunk.
func (l *listChunks) setAt(ci, off int, el []byte) {
	c := l.chunk(ci)
	start, _, _, end := c.entry(off)
	need := listEntrySize(len(el))
	entry := make([]byte, need)
	putListEntry(entry, 0, el)
	*c = joinedChunk(int(c.n), c.buf[c.lo:start], entry, c.buf[end:])
}

func (l *listChunks) clone() listChunks {
	if l.more == nil {
		return listChunks{one: joinedChunk(int(l.one.n), l.one.buf[l.one.lo:])}
	}
	r := &listRun{count: l.more.count, chunks: make([]*listChunk, len(l.more.chunks))}
	for i, ch := range l.more.chunks {
		c := joinedChunk(int(ch.n), ch.buf[ch.lo:])
		r.chunks[i] = &c
	}
	return listChunks{more: r}
}

// trim keeps elements [start, stop], valid indexes with start <= stop.
func (l *listChunks) trim(start, stop int) {
	for i := l.len() - 1; i > stop; i-- {
		l.popBack()
	}
	for i := 0; i < start; i++ {
		l.popFront()
	}
}

// joinedChunk is a chunk of n entries, which are the parts one after another.
func joinedChunk(n int, parts ...[]byte) listChunk {
	return listChunk{buf: bytes.Join(parts, nil), n: int32(n)}
}

// insertAt puts el before element i, or at the end when i is count.
func (l *listChunks) insertAt(i int, el []byte) {
	switch i {
	case 0:
		l.pushFront(el, 0)
		return
	case l.len():
		l.pushBack(el, 0)
		return
	}
	ci, off := l.locate(i)
	c := l.chunk(ci)
	at, _, _, _ := c.entry(off)
	entry := make([]byte, listEntrySize(len(el)))
	putListEntry(entry, 0, el)
	before, after := c.buf[c.lo:at], c.buf[at:]
	l.noteCount(1)
	if c.live()+len(entry) <= listChunkBytes {
		*c = joinedChunk(int(c.n)+1, before, entry, after)
		return
	}
	var parts []*listChunk
	add := func(n int, entries ...[]byte) {
		nc := joinedChunk(n, entries...)
		parts = append(parts, &nc)
	}
	rest := int(c.n) - off
	if off > 0 {
		add(off, before)
	}
	if len(after)+len(entry) <= listChunkBytes {
		add(rest+1, entry, after)
	} else {
		add(1, entry)
		add(rest, after)
	}
	solo := l.more == nil
	r := l.run()
	r.chunks = slices.Replace(r.chunks, ci, ci+1, parts...)
	if solo {
		r.count++
	}
}

// removeAt takes out the elements with the ascending indexes idx.
func (l *listChunks) removeAt(idx []int) {
	if len(idx) == 0 {
		return
	}
	if l.more == nil {
		l.one = l.one.without(idx, 0)
		if l.one.n == 0 {
			l.one = listChunk{}
		}
		return
	}
	r := l.more
	r.count -= len(idx)
	kept := make([]*listChunk, 0, len(r.chunks))
	first := 0
	for _, c := range r.chunks {
		n := int(c.n)
		in, _ := slices.BinarySearch(idx, first+n)
		if in > 0 {
			nc := c.without(idx[:in], first)
			c = &nc
		}
		first += n
		idx = idx[in:]
		if k := len(kept) - 1; in > 0 && k >= 0 && kept[k].live()+c.live() <= listChunkBytes {
			p := kept[k]
			nc := joinedChunk(int(p.n+c.n), p.buf[p.lo:], c.buf[c.lo:])
			kept[k] = &nc
		} else if c.n > 0 {
			kept = append(kept, c)
		}
	}
	r.chunks = kept
	l.shrink()
}

// without is c without the entries of the ascending indexes idx, c's first
// entry being number first.
func (c *listChunk) without(idx []int, first int) listChunk {
	parts := make([][]byte, 0, len(idx)+1)
	from, off := c.lo, c.lo
	for i := 0; len(idx) > 0; i++ {
		_, _, end := c.entryAt(off)
		if first+i == idx[0] {
			parts = append(parts, c.buf[from:off])
			from = end
			idx = idx[1:]
		}
		off = end
	}
	return joinedChunk(int(c.n)-len(parts), append(parts, c.buf[from:])...)
}

// slice returns elements [start, end) as slices of the chunks.
func (l *listChunks) slice(start, end int) [][]byte {
	out := make([][]byte, 0, max(end-start, 0))
	if start >= end {
		return out
	}
	l.each(start, false, func(_ int, el []byte) bool {
		out = append(out, el)
		return len(out) < end-start
	})
	return out
}
