package store

import (
	"bytes"
	"encoding/binary"
	"iter"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"unsafe"
)

// Redis keeps a hash of at most hash-max-listpack-entries fields, none of
// them or their values longer than hash-max-listpack-value bytes, in a
// listpack, which lists fields in the order they were added; fields given an
// expiry move to the front, soonest first. A hash that outgrows the listpack
// becomes a hash table for good, and its order is the table's.
//
// HashValue holds a hash of at most hashSmallMax fields and hashSmallBytes
// bytes packed in one buffer (lp), in the listpack's order while the hash
// would be a listpack, and a bigger one in a wideHash (hash_wide.go).
//
// The buffer is copy-on-write: a value or field read from it stays valid
// after the hash changes, because every change builds a new buffer.
var (
	hashListpackEntries atomic.Int64
	hashListpackValue   atomic.Int64
)

// hashSmallMax and hashSmallBytes bound the packed form, whose lookups
// are linear, as a listpack's are, and whose changes copy it.
const (
	hashSmallMax   = 128
	hashSmallBytes = 16 << 10
)

// packedFields are fields and their values, each with its length before it.
type packedFields []byte

// lpEntry locates one field in packed fields: the field is lp[fs:fe], the
// value lp[vs:end].
type lpEntry struct {
	start, fs, fe, vs, end int
}

func (lp packedFields) at(off int) lpEntry {
	e := lpEntry{start: off}
	n := int(lp[off])
	if off++; n >= 0x80 {
		u, k := binary.Uvarint(lp[e.start:])
		n, off = int(u), e.start+k
	}
	e.fs = off
	e.fe = off + n
	n = int(lp[e.fe])
	if off = e.fe + 1; n >= 0x80 {
		u, k := binary.Uvarint(lp[e.fe:])
		n, off = int(u), e.fe+k
	}
	e.vs, e.end = off, off+n
	return e
}

func (lp packedFields) field(e lpEntry) string {
	return unsafe.String(&lp[e.fs], e.fe-e.fs)
}

func (lp packedFields) val(e lpEntry) []byte { return lp[e.vs:e.end:e.end] }

// each calls fn on each entry until it returns false, which it then returns.
func (lp packedFields) each(fn func(e lpEntry) bool) bool {
	for off := 0; off < len(lp); {
		e := lp.at(off)
		if !fn(e) {
			return false
		}
		off = e.end
	}
	return true
}

// splice returns a new buffer: lp with lp[from:to] replaced by ins.
func (lp packedFields) splice(from, to int, ins []byte) []byte {
	buf := make([]byte, 0, len(lp)-(to-from)+len(ins))
	buf = append(buf, lp[:from]...)
	buf = append(buf, ins...)
	return append(buf, lp[to:]...)
}

func lpAppend(buf []byte, field string, val []byte) []byte {
	buf = binary.AppendUvarint(buf, uint64(len(field)))
	buf = append(buf, field...)
	buf = binary.AppendUvarint(buf, uint64(len(val)))
	return append(buf, val...)
}

func lpEntrySize(field string, val []byte) int {
	return uvarintLen(len(field)) + len(field) + uvarintLen(len(val)) + len(val)
}

func init() {
	hashListpackEntries.Store(512)
	hashListpackValue.Store(64)
}

// SetHashListpackLimits sets hash-max-listpack-entries and
// hash-max-listpack-value.
func SetHashListpackLimits(entries, value int64) {
	hashListpackEntries.Store(entries)
	hashListpackValue.Store(value)
}

// NewHash returns an empty hash sized for n fields.
func NewHash(n int) *HashValue {
	v := &HashValue{}
	if n > hashSmallMax && int64(n) > hashListpackEntries.Load() {
		v.wide = &wideHash{}
		v.wide.table.presize(n)
		v.size.shift(v.formShift())
	}
	return v
}

// NewHashFrom returns a hash of the fields, in no particular order.
func NewHashFrom(fields map[string][]byte) *HashValue {
	v := NewHash(len(fields))
	for f, val := range fields {
		v.SetFieldKeepTTL(f, val)
	}
	return v
}

// Big reports whether the hash outgrew Redis' listpack encoding. The caller
// holds the value's lock.
func (v *HashValue) Big() bool { return v.big }

// Len is the number of fields. The caller holds the value's lock.
func (v *HashValue) Len() int {
	if v.wide != nil && v.wide.chunks == nil {
		return v.wide.table.n
	}
	return int(v.lpN)
}

// Get returns field's value. The caller holds the value's lock.
func (v *HashValue) Get(field string) ([]byte, bool) {
	if v.wide != nil {
		return v.wide.get(field)
	}
	if e, ok := v.find(field); ok {
		return v.lp().val(e), true
	}
	return nil, false
}

// Field returns field's value, nil when it is not set. The caller holds the
// value's lock.
func (v *HashValue) Field(field string) []byte {
	val, _ := v.Get(field)
	return val
}

// Has reports whether field is set. The caller holds the value's lock.
func (v *HashValue) Has(field string) bool {
	_, ok := v.Get(field)
	return ok
}

// find looks field up in a packed hash.
func (v *HashValue) find(field string) (lpEntry, bool) {
	lp := v.lp()
	for off := 0; off < len(lp); {
		start, n := off, int(lp[off])
		if off++; n >= 0x80 {
			u, k := binary.Uvarint(lp[start:])
			n, off = int(u), start+k
		}
		fe := off + n
		if n == len(field) && string(lp[off:fe]) == field {
			return lp.at(start), true
		}
		n = int(lp[fe])
		if off = fe + 1; n >= 0x80 {
			u, k := binary.Uvarint(lp[fe:])
			n, off = int(u), fe+k
		}
		off += n
	}
	return lpEntry{}, false
}

// Range calls fn for every field, in Redis' order while the hash is small,
// until fn returns false. The caller holds the value's lock, and fn does not
// change the hash.
func (v *HashValue) Range(fn func(field string, val []byte) bool) {
	if v.wide != nil {
		v.wide.each(fn)
		return
	}
	lp := v.lp()
	lp.each(func(e lpEntry) bool { return fn(lp.field(e), lp.val(e)) })
}

// Draw returns a field chosen at random, each as likely as another, and
// whether there is one. The caller holds the value's lock.
func (v *HashValue) Draw() (string, bool) {
	n := v.Len()
	switch {
	case n == 0:
		return "", false
	case v.wide != nil:
		return v.wide.draw(n), true
	}
	lp := v.lp()
	e := lp.nth(rand.IntN(n))
	return lp.field(e), true
}

// All yields the fields and values as Range does.
func (v *HashValue) All() iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) { v.Range(yield) }
}

// Fields returns a copy of the fields and their values.
func (v *HashValue) Fields() map[string][]byte {
	m := make(map[string][]byte, v.Len())
	v.Range(func(f string, val []byte) bool {
		m[f] = val
		return true
	})
	return m
}

// put stores a copy of val under field, a new field going last, and returns
// the old value. The caller holds the value's write lock.
func (v *HashValue) put(field string, val []byte) ([]byte, bool) {
	return v.putAt(v.locate(field), field, val)
}

// fieldSpot is where a field is in a hash, or that it is not there. It holds
// until the hash next changes; putAt notices a change of form by itself.
type fieldSpot struct {
	form  hashForm
	found bool
	// chunk and entry are the place in a chunk, entry alone that in a packed
	// hash.
	chunk int
	entry lpEntry
	// slot is the place in a table and hash the field's hash.
	slot **nodeText
	hash uint64
}

type hashForm uint8

const (
	hashPacked hashForm = iota
	hashChunked
	hashTable
)

func (v *HashValue) form() hashForm {
	switch {
	case v.wide == nil:
		return hashPacked
	case v.wide.chunks != nil:
		return hashChunked
	}
	return hashTable
}

func (v *HashValue) locate(field string) fieldSpot {
	at := fieldSpot{form: v.form()}
	switch at.form {
	case hashPacked:
		at.entry, at.found = v.find(field)
	case hashChunked:
		at.chunk, _, at.entry = v.wide.find(field)
		at.found = at.chunk >= 0
	default:
		at.hash = hashKey(field)
		at.slot = v.wide.table.slot(at.hash, field)
		at.found = at.slot != nil
	}
	return at
}

// valueAt is the value of the field found at at.
func (v *HashValue) valueAt(at fieldSpot) []byte {
	switch at.form {
	case hashPacked:
		return v.lp().val(at.entry)
	case hashChunked:
		return v.wide.chunks[at.chunk].fields().val(at.entry)
	}
	return (*at.slot).value()
}

// putAt is put for a field that locate returned at for.
func (v *HashValue) putAt(at fieldSpot, field string, val []byte) ([]byte, bool) {
	switch form := v.form(); {
	case form != at.form:
		return v.put(field, val)
	case form == hashPacked:
		return v.putPacked(at.entry, at.found, field, val)
	case form == hashChunked:
		return v.putChunked(at, field, val)
	}
	node := &newFieldNode(field, val).nodeText
	if at.found {
		old := *at.slot
		*at.slot = node
		return old.value(), true
	}
	v.wide.table.insert(at.hash, node)
	v.noteCountLocked()
	return nil, false
}

// putPacked is putAt for a packed hash in which find returned e and ok.
func (v *HashValue) putPacked(e lpEntry, ok bool, field string, val []byte) ([]byte, bool) {
	size := lpEntrySize(field, val)
	lp := v.lp()
	if len(lp)-(e.end-e.start)+size > hashSmallBytes || !ok && v.lpN >= hashSmallMax {
		v.widen(size)
		return v.put(field, val)
	}
	if ok {
		old := lp.val(e)
		if bytes.Equal(old, val) {
			return old, true
		}
		// A new buffer, not an overwrite: readers may still hold slices
		// of the old one after they release the lock.
		buf := make([]byte, 0, len(lp)-(e.end-e.start)+size)
		buf = append(buf, lp[:e.start]...)
		buf = lpAppend(buf, field, val)
		v.setLp(append(buf, lp[e.end:]...))
		return old, true
	}
	// An exact-size copy, as Redis reallocates a listpack: doubling
	// would leave up to half of every small hash unused.
	buf := make([]byte, len(lp), len(lp)+size)
	copy(buf, lp)
	v.setLp(lpAppend(buf, field, val))
	v.lpN++
	v.size.shift(hashPackedOverhead - hashFieldOverhead)
	v.noteCountLocked()
	return nil, false
}

func (v *HashValue) del(field string) ([]byte, bool) {
	if v.wide != nil {
		return v.delWide(field)
	}
	e, ok := v.find(field)
	if !ok {
		return nil, false
	}
	lp := v.lp()
	v.setLp(lp.splice(e.start, e.end, nil))
	v.lpN--
	v.size.shift(hashFieldOverhead - hashPackedOverhead)
	return lp.val(e), true
}

// SetOrder puts the fields, every field of the hash, in that order, for
// code that loaded them in another. The caller holds the value's write lock.
func (v *HashValue) SetOrder(fields []string) {
	if v.ordered() && len(fields) == v.Len() {
		var buf []byte
		for _, f := range fields {
			if val, ok := v.Get(f); ok {
				buf = lpAppend(buf, f, val)
			}
		}
		v.setPacked(buf)
	}
	if int64(len(fields)) > hashListpackEntries.Load() {
		v.convertLocked()
		return
	}
	limit := hashListpackValue.Load()
	for _, f := range fields {
		val, _ := v.Get(f)
		if int64(len(f)) > limit || int64(len(val)) > limit {
			v.convertLocked()
			return
		}
	}
}

func (v *HashValue) convertLocked() {
	v.big = true
	if v.wide != nil && v.wide.chunks != nil {
		v.toTable()
	}
}

// FitEncoding converts the hash when field or val is too long for the
// listpack. The caller holds the value's write lock.
func (v *HashValue) FitEncoding(field string, val []byte) {
	if limit := hashListpackValue.Load(); !v.big && (int64(len(field)) > limit || int64(len(val)) > limit) {
		v.convertLocked()
	}
}

func (v *HashValue) noteCountLocked() {
	if !v.big && int64(v.Len()) > hashListpackEntries.Load() {
		v.convertLocked()
	}
}

// orderPlaceLocked finds field its place in the order of a small hash after its
// expiry changed from old to at; 0 is none, and ttlOf tells the others'. The
// fields that expire come first, the soonest at the front. A field that does not
// pass its neighbor on the side it moves to stays; otherwise it goes before all
// that expire when it does or later, and one without an expiry goes last.
func (v *HashValue) orderPlaceLocked(field string, old, at int64, ttlOf func(string) int64) {
	if at == old || v.big || !v.ordered() {
		return
	}
	fields := v.orderedFieldsLocked()
	from := slices.Index(fields, field)
	if from < 0 {
		return
	}
	due := func(at int64) uint64 { return uint64(at) - 1 } // none is the latest
	if due(at) > due(old) {
		if from == len(fields)-1 || due(ttlOf(fields[from+1])) >= due(at) {
			return
		}
	} else if from == 0 || due(ttlOf(fields[from-1])) <= due(at) {
		return
	}
	to := len(fields)
	if at != 0 {
		to = slices.IndexFunc(fields, func(f string) bool { return f != field && due(ttlOf(f)) >= due(at) })
		if to < 0 {
			to = len(fields)
		}
	}
	v.moveFieldLocked(from, to)
}

// moveFieldLocked puts the field at index from before the one at index to.
func (v *HashValue) moveFieldLocked(from, to int) {
	if to == from || to == from+1 {
		return
	}
	if v.wide != nil {
		v.wide.move(from, to)
		return
	}
	lp := v.lp()
	moved, target := lp.nth(from), len(lp)
	if to < int(v.lpN) {
		target = lp.nth(to).start
	}
	entry := lp[moved.start:moved.end]
	if target < moved.start {
		v.setLp(slices.Concat(lp[:target], entry, lp[target:moved.start], lp[moved.end:]))
	} else {
		v.setLp(slices.Concat(lp[:moved.start], lp[moved.end:target], entry, lp[target:]))
	}
}

// orderedFieldsLocked lists the fields in order.
func (v *HashValue) orderedFieldsLocked() []string {
	out := make([]string, 0, v.Len())
	v.Range(func(f string, _ []byte) bool {
		out = append(out, f)
		return true
	})
	return out
}

// NewLoadedHash builds a hash from fields and values loaded in order, items
// alternating them, in one pass. It copies them, so they may share the
// loader's input. Setting them one at a time searched and copied the packed
// buffer for each field, quadratic in the fields, which made the small
// hashes of a snapshot slower to load than everything else in it. It
// reports false when a field repeats.
func NewLoadedHash(items []string) (*HashValue, bool) {
	n := len(items) / 2
	if !uniqueFields(items) {
		return nil, false
	}
	limit := hashListpackValue.Load()
	tooLong := false
	var size int64
	packed, longest := 0, 0
	for i := 0; i+1 < len(items); i += 2 {
		f, val := items[i], items[i+1]
		size += int64(len(f)) + int64(len(val)) + hashFieldOverhead
		entry := uvarintLen(len(f)) + len(f) + uvarintLen(len(val)) + len(val)
		packed += entry
		longest = max(longest, entry)
		if int64(len(f)) > limit || int64(len(val)) > limit {
			tooLong = true
		}
	}
	v := &HashValue{}
	v.big = tooLong || int64(n) > hashListpackEntries.Load()
	if n <= hashSmallMax && packed <= hashSmallBytes || !v.big && n <= hashChunkedMax && longest <= hashChunkedLen {
		buf := make([]byte, 0, packed)
		for i := 0; i+1 < len(items); i += 2 {
			buf = lpAppend(buf, items[i], unsafe.Slice(unsafe.StringData(items[i+1]), len(items[i+1])))
		}
		v.lpN = uint16(n)
		if n > hashSmallMax || packed > hashSmallBytes {
			v.wide = &wideHash{chunks: []fieldChunk{}}
		}
		v.setPacked(buf)
	} else {
		v.wide = &wideHash{}
		v.wide.table.presize(n)
		for i := 0; i+1 < len(items); i += 2 {
			v.wide.table.insert(hashKey(items[i]), &newFieldNode(items[i], []byte(items[i+1])).nodeText)
		}
	}
	v.size.set(size + v.formShift())
	return v, true
}

// uniqueFields reports whether no field of items, which alternates fields
// and values, repeats.
func uniqueFields(items []string) bool {
	n := len(items) / 2
	if n <= 16 {
		for i := 0; i < len(items); i += 2 {
			for j := i + 2; j < len(items); j += 2 {
				if items[i] == items[j] {
					return false
				}
			}
		}
		return true
	}
	seen := make(map[string]struct{}, n)
	for i := 0; i < len(items); i += 2 {
		if _, ok := seen[items[i]]; ok {
			return false
		}
		seen[items[i]] = struct{}{}
	}
	return true
}
