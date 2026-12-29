package store

import (
	"encoding/binary"
	"math/bits"
	"math/rand/v2"
	"slices"
	"unsafe"
)

// wideHash holds the fields of a hash that is too large for one packed buffer.
//
// While Redis would keep the hash in a listpack they lie in chunks, small
// packed buffers that together have the listpack's order. A chunk has a byte
// of the hash of each of its fields, so a search reads the fields of few of
// them, and a change copies one chunk.
//
// Otherwise, and past hashChunkedMax fields or with an entry longer than
// hashChunkedLen, which only other limits than the usual ones allow in a
// listpack, they are nodes of a table and have no order.
type wideHash struct {
	table textTable
	// chunks is nil when the fields are in table; the hash's lpN counts them.
	chunks []fieldChunk
}

const (
	hashChunkedMax = 1024
	hashChunkedLen = 1024

	chunkFields = 16
	// chunkMerge is the most fields two neighbors have when a deletion makes
	// them one.
	chunkMerge = 12
)

// fieldChunk is up to chunkFields fields, tags having a byte for each. Its
// buffer is copied to change it, as that of a packed hash is.
type fieldChunk struct {
	tags [chunkFields]uint8
	data *byte
	size uint32
	n    uint8
}

func (c *fieldChunk) fields() packedFields { return unsafe.Slice(c.data, c.size) }

func (c *fieldChunk) set(buf []byte) { c.data, c.size = unsafe.SliceData(buf), uint32(len(buf)) }

func fieldTag(field string) uint8 { return uint8(hashKey(field)) }

// nth is the entry at index i, which is in range.
func (lp packedFields) nth(i int) lpEntry {
	off := 0
	for i *= 2; i > 0; i-- {
		n := int(lp[off])
		if off++; n >= 0x80 {
			u, k := binary.Uvarint(lp[off-1:])
			n, off = int(u), off-1+k
		}
		off += n
	}
	return lp.at(off)
}

// find returns where field is: the index of its chunk, or -1, its index there
// and its entry.
func (w *wideHash) find(field string) (int, int, lpEntry) {
	want := uint64(fieldTag(field)) * everyByte
	for at := range w.chunks {
		c := &w.chunks[at]
		for from := 0; from < chunkFields; from += 8 {
			diff := binary.LittleEndian.Uint64(c.tags[from:]) ^ want
			for m := (diff - everyByte) &^ diff & highBits; m != 0; m &= m - 1 {
				i := from + bits.TrailingZeros64(m)>>3
				if i >= int(c.n) {
					break
				}
				lp := c.fields()
				if e := lp.nth(i); lp.field(e) == field {
					return at, i, e
				}
			}
		}
	}
	return -1, 0, lpEntry{}
}

func (w *wideHash) get(field string) ([]byte, bool) {
	if w.chunks == nil {
		if text := w.table.get(field); text != nil {
			return text.value(), true
		}
		return nil, false
	}
	at, _, e := w.find(field)
	if at < 0 {
		return nil, false
	}
	return w.chunks[at].fields().val(e), true
}

func (w *wideHash) each(fn func(field string, val []byte) bool) {
	if w.chunks == nil {
		w.table.each(func(slot **nodeText) bool { return fn((*slot).string(), (*slot).value()) })
		return
	}
	for i := range w.chunks {
		lp := w.chunks[i].fields()
		if !lp.each(func(e lpEntry) bool { return fn(lp.field(e), lp.val(e)) }) {
			return
		}
	}
}

// draw is a random one of the n fields.
func (w *wideHash) draw(n int) string {
	if w.chunks == nil {
		return w.table.draw().string()
	}
	at, i := w.locate(rand.IntN(n))
	lp := w.chunks[at].fields()
	return lp.field(lp.nth(i))
}

// locate returns the chunk of the field at index i and its index there, or the
// end of the last chunk when there are only i fields.
func (w *wideHash) locate(i int) (int, int) {
	at := 0
	for at < len(w.chunks)-1 && i >= int(w.chunks[at].n) {
		i -= int(w.chunks[at].n)
		at++
	}
	return at, i
}

// add puts entry, the bytes of a field and its value, before field i of chunk
// at, which there is one of.
func (w *wideHash) add(at, i int, tag uint8, entry []byte) {
	if w.chunks[at].n == chunkFields {
		if i == chunkFields && at == len(w.chunks)-1 {
			w.chunks = append(w.chunks, fieldChunk{})
			at, i = at+1, 0
		} else {
			w.split(at)
			if half := int(w.chunks[at].n); i > half {
				at, i = at+1, i-half
			}
		}
	}
	c := &w.chunks[at]
	lp := c.fields()
	off := len(lp)
	if i < int(c.n) {
		off = lp.nth(i).start
	}
	c.set(lp.splice(off, off, entry))
	copy(c.tags[i+1:], c.tags[i:c.n])
	c.tags[i] = tag
	c.n++
}

// split makes two chunks of a full one.
func (w *wideHash) split(at int) {
	const half = chunkFields / 2
	c := w.chunks[at]
	lp := c.fields()
	cut := lp.nth(half).start
	low, high := fieldChunk{n: half}, fieldChunk{n: half}
	copy(low.tags[:], c.tags[:half])
	copy(high.tags[:], c.tags[half:])
	low.set(slices.Clone(lp[:cut]))
	high.set(slices.Clone(lp[cut:]))
	w.chunks[at] = low
	w.chunks = slices.Insert(w.chunks, at+1, high)
}

// drop takes field i, whose entry is e, out of chunk at, and joins the chunk
// with a neighbor when both have few.
func (w *wideHash) drop(at, i int, e lpEntry) {
	c := &w.chunks[at]
	if c.n == 1 {
		w.chunks = slices.Delete(w.chunks, at, at+1)
		return
	}
	c.set(c.fields().splice(e.start, e.end, nil))
	copy(c.tags[i:], c.tags[i+1:c.n])
	c.n--
	switch {
	case at+1 < len(w.chunks) && c.n+w.chunks[at+1].n <= chunkMerge:
	case at > 0 && w.chunks[at-1].n+c.n <= chunkMerge:
		at--
	default:
		return
	}
	low, high := &w.chunks[at], &w.chunks[at+1]
	copy(low.tags[low.n:], high.tags[:high.n])
	low.set(slices.Concat(low.fields(), high.fields()))
	low.n += high.n
	w.chunks = slices.Delete(w.chunks, at+1, at+2)
}

// move puts the field at index from before the one at index to, which is
// another.
func (w *wideHash) move(from, to int) {
	at, i := w.locate(from)
	c := w.chunks[at]
	lp := c.fields()
	e := lp.nth(i)
	if from < to {
		to--
	}
	w.drop(at, i, e)
	at, i2 := w.locate(to)
	w.add(at, i2, c.tags[i], lp[e.start:e.end])
}

// chunksOf divides packed fields into full chunks.
func chunksOf(lp packedFields, n int) []fieldChunk {
	chunks := make([]fieldChunk, 0, (n+chunkFields-1)/chunkFields+1)
	for off := 0; off < len(lp); {
		var c fieldChunk
		start := off
		for ; off < len(lp) && c.n < chunkFields; c.n++ {
			e := lp.at(off)
			c.tags[c.n] = fieldTag(lp.field(e))
			off = e.end
		}
		c.set(slices.Clone(lp[start:off]))
		chunks = append(chunks, c)
	}
	return chunks
}

func (w *wideHash) clone() *wideHash {
	if w.chunks != nil {
		return &wideHash{chunks: slices.Clone(w.chunks)}
	}
	return &wideHash{table: w.table.clone()}
}

// fieldNode is a field and its value in one allocation: the text, the value's
// length as a varint, and the value.
type fieldNode struct{ nodeText }

func newFieldNode(field string, val []byte) *fieldNode {
	at := textSize(len(field))
	buf := make([]byte, at+uvarintLen(len(val))+len(val))
	putText(buf, field)
	copy(buf[at+binary.PutUvarint(buf[at:], uint64(len(val))):], val)
	return (*fieldNode)(unsafe.Pointer(unsafe.SliceData(buf)))
}

// value is the value behind the text of a fieldNode.
func (t *nodeText) value() []byte {
	at := textSize(len(t.string()))
	n := int(*t.at(at))
	if at++; n >= 0x80 {
		n &= 0x7F
		for shift := 7; ; shift += 7 {
			b := *t.at(at)
			at++
			n |= int(b&0x7F) << shift
			if b < 0x80 {
				break
			}
		}
	}
	if n == 0 {
		return []byte{}
	}
	return unsafe.Slice(t.at(at), n)
}

// ordered reports whether the hash keeps its fields in the listpack's order.
func (v *HashValue) ordered() bool { return v.wide == nil || v.wide.chunks != nil }

// setPacked makes buf, which has the hash's lpN fields, what the hash holds,
// in the form it is in, which is not a table.
func (v *HashValue) setPacked(buf []byte) {
	if v.wide != nil {
		v.wide.chunks = chunksOf(buf, int(v.lpN))
		return
	}
	v.setLp(buf)
}

// widen moves a packed hash to chunks or a table, before an entry of the given
// size is put there.
func (v *HashValue) widen(size int) {
	was, lp := v.formShift(), v.lp()
	v.wide = &wideHash{}
	if chunked := !v.big && size <= hashChunkedLen; chunked && lp.each(func(e lpEntry) bool { return e.end-e.start <= hashChunkedLen }) {
		v.wide.chunks = chunksOf(lp, int(v.lpN))
	} else {
		v.wide.table.presize(int(v.lpN) + 1)
		v.fillTable(lp)
	}
	v.setLp(nil)
	v.size.shift(v.formShift() - was)
}

func (v *HashValue) fillTable(lp packedFields) {
	lp.each(func(e lpEntry) bool {
		field := lp.field(e)
		v.wide.table.insert(hashKey(field), &newFieldNode(field, lp.val(e)).nodeText)
		return true
	})
	v.lpN = 0
}

// toTable moves a hash from chunks to a table.
func (v *HashValue) toTable() {
	was, chunks := v.formShift(), v.wide.chunks
	v.wide.chunks = nil
	v.wide.table.presize(int(v.lpN) + 1)
	for i := range chunks {
		v.fillTable(chunks[i].fields())
	}
	v.size.shift(v.formShift() - was)
}

func (v *HashValue) putWide(field string, val []byte) ([]byte, bool) {
	w := v.wide
	if w.chunks != nil {
		size := lpEntrySize(field, val)
		at, _, e := w.find(field)
		if size > hashChunkedLen || at < 0 && v.lpN >= hashChunkedMax {
			v.toTable()
			return v.putWide(field, val)
		}
		entry := lpAppend(make([]byte, 0, size), field, val)
		if at >= 0 {
			c := &w.chunks[at]
			lp := c.fields()
			c.set(lp.splice(e.start, e.end, entry))
			return lp.val(e), true
		}
		if len(w.chunks) == 0 {
			w.chunks = append(w.chunks, fieldChunk{})
		}
		at = len(w.chunks) - 1
		w.add(at, int(w.chunks[at].n), fieldTag(field), entry)
		v.lpN++
		v.size.shift(hashChunkedOverhead - hashFieldOverhead)
		v.noteCountLocked()
		return nil, false
	}
	h := hashKey(field)
	node := &newFieldNode(field, val).nodeText
	if slot := w.table.slot(h, field); slot != nil {
		old := *slot
		*slot = node
		return old.value(), true
	}
	w.table.insert(h, node)
	v.noteCountLocked()
	return nil, false
}

func (v *HashValue) delWide(field string) ([]byte, bool) {
	w := v.wide
	if w.chunks == nil {
		h := hashKey(field)
		slot := w.table.slot(h, field)
		if slot == nil {
			return nil, false
		}
		old := *slot
		w.table.remove(h, field)
		return old.value(), true
	}
	at, i, e := w.find(field)
	if at < 0 {
		return nil, false
	}
	old := w.chunks[at].fields().val(e)
	w.drop(at, i, e)
	v.lpN--
	v.size.shift(hashFieldOverhead - hashChunkedOverhead)
	return old, true
}
