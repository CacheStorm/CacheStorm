package store

import (
	"encoding/binary"
	"iter"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unsafe"
)

// A set has an encoding, which is the one Redis reports for a set with its
// history and which sets the order of its members, and a form it is held in.
//
// The encodings are intset (integers, in increasing order), listpack (in the
// order the members came), listpackex (see set_ttl.go) and hashtable (in no
// order). A set only ever moves on from the first to the last of them, by
// encodingWith, but for the results of commands, which start anew. One that
// was made without the commands has none.
//
// The forms are a buffer, lp, for a small intset or listpack, and a table for
// the others. The table of an intset, listpack or listpackex has the members in
// order beside it.

type setEncoding uint8

const (
	setEncNone setEncoding = iota
	setEncIntset
	setEncListpack
	setEncListpackEx
	setEncHashtable
)

var setEncodingNames = [...]string{"", "intset", "listpack", "listpackex", "hashtable"}

// The buffer forms are searched from end to end or copied by a change, so a
// larger set, which the limits below can allow, gets a
// table.
const (
	setIntsMax = 512
	setLpMax   = 128
	setLpBytes = 16 << 10
)

// longestInteger is the length of the longest member of an intset.
const longestInteger = len("-9223372036854775808")

var setMaxIntsetEntries, setMaxListpackEntries, setMaxListpackValue atomic.Int64

func init() { SetSetEncodingLimits(512, 128, 64) }

// SetSetEncodingLimits sets set-max-intset-entries, set-max-listpack-entries
// and set-max-listpack-value.
func SetSetEncodingLimits(intset, entries, value int64) {
	setMaxIntsetEntries.Store(intset)
	setMaxListpackEntries.Store(entries)
	setMaxListpackValue.Store(value)
}

// setInteger reads a member that an intset can hold: an int64 written the one
// way strconv writes it.
func setInteger(s string) (int64, bool) {
	if len(s) == 0 || len(s) > longestInteger || s[0] > '9' {
		return 0, false
	}
	digits := s
	if s[0] == '-' {
		digits = s[1:]
	}
	if digits == "" || digits[0] < '0' || digits[0] > '9' || digits[0] == '0' && len(s) > 1 {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// Encoding is the encoding Redis has for the set, "" when that is not known.
// The caller holds the value's lock.
func (v *SetValue) Encoding() string { return setEncodingNames[v.enc] }

// NewSetFrom returns a set of members with no encoding.
func NewSetFrom(members map[string]struct{}) *SetValue {
	v := newTableSet(len(members))
	for m := range members {
		v.table.add(m)
	}
	return v
}

// newTableSet returns an empty set in the table form, with room for n members.
func newTableSet(n int) *SetValue {
	v := &SetValue{table: &setTable{}}
	v.table.presize(n)
	v.size.shift(setBaseSize - setCompactBase)
	return v
}

// NewIntsetSet returns an empty intset.
func NewIntsetSet() *SetValue { return &SetValue{enc: setEncIntset} }

// NewListpackSet returns an empty listpack.
func NewListpackSet() *SetValue { return &SetValue{enc: setEncListpack} }

func newHashtableSet(size int) *SetValue {
	v := newTableSet(size)
	v.enc = setEncHashtable
	return v
}

// NewLargeSet returns the set of members, which are all different, or nil when
// they are so few that a compact encoding might hold them.
func NewLargeSet(members []string) *SetValue {
	if n := int64(len(members)); n <= setMaxIntsetEntries.Load() || n <= setMaxListpackEntries.Load() {
		return nil
	}
	v := newHashtableSet(len(members))
	for _, m := range members {
		v.table.add(m)
	}
	return v
}

// encodingWith is the encoding of the set once member is added.
func (v *SetValue) encodingWith(member string) setEncoding {
	switch v.enc {
	case setEncIntset:
		if _, ok := setInteger(member); ok {
			if int64(v.Card()) < setMaxIntsetEntries.Load() {
				return setEncIntset
			}
			return setEncHashtable
		}
		if v.fitsListpack(len(member)) && v.integersFitListpack() {
			return setEncListpack
		}
		return setEncHashtable
	case setEncListpack, setEncListpackEx:
		if !v.fitsListpack(len(member)) {
			return setEncHashtable
		}
	}
	return v.enc
}

// fitsListpack reports whether a listpack of the set's size takes one more
// member, of length bytes.
func (v *SetValue) fitsListpack(length int) bool {
	return int64(v.Card()) < setMaxListpackEntries.Load() && int64(length) <= setMaxListpackValue.Load()
}

// integersFitListpack reports whether no member of the intset is too long for
// a listpack. The longest is the first or the last.
func (v *SetValue) integersFitListpack() bool {
	limit := setMaxListpackValue.Load()
	if limit >= int64(longestInteger) || v.Card() == 0 {
		return true
	}
	first, last := "", ""
	if v.table != nil {
		first, last = v.order()[0], v.order()[len(v.order())-1]
	} else {
		ints := intset(v.lp())
		first, last = strconv.FormatInt(ints.at(0), 10), strconv.FormatInt(ints.at(ints.Len()-1), 10)
	}
	return int64(max(len(first), len(last))) <= limit
}

// PrepareAdd is called before a command adds n members, of which first is the
// first, though it may turn out that some are there already. It gives an
// empty set its encoding, and makes a hash table of one that n members alone would
// outgrow. The caller holds the value's write lock.
func (v *SetValue) PrepareAdd(first string, n int) {
	if v.Card() == 0 {
		v.create(first, n)
		return
	}
	switch v.enc {
	case setEncIntset:
		if int64(n) <= setMaxIntsetEntries.Load() {
			return
		}
	case setEncListpack, setEncListpackEx:
		if int64(n) <= setMaxListpackEntries.Load() {
			return
		}
	default:
		return
	}
	v.convertLocked()
	v.invalidateScan()
}

// create gives an empty set the encoding for n members, of which first is one.
func (v *SetValue) create(first string, n int) {
	v.size.shift(-v.formShift())
	v.table = nil
	v.setOrder(nil)
	v.setTTLs(nil)
	_, integer := setInteger(first)
	switch {
	case integer && int64(n) <= setMaxIntsetEntries.Load():
		v.enc = setEncIntset
	case int64(n) <= setMaxListpackEntries.Load():
		v.enc = setEncListpack
	default:
		v.convertLocked()
	}
}

// Card is the number of members. The caller holds the value's lock.
func (v *SetValue) Card() int {
	switch {
	case v.table != nil:
		return v.table.n
	case v.enc == setEncIntset:
		return intset(v.lp()).Len()
	}
	return int(v.lpN)
}

// Has reports whether member is in the set. The caller holds the value's
// lock.
func (v *SetValue) Has(member string) bool {
	switch {
	case v.table != nil:
		return v.table.has(member)
	case len(v.lp()) == 0:
		return false
	case v.enc == setEncIntset:
		n, ok := setInteger(member)
		if ok {
			_, ok = intset(v.lp()).search(n)
		}
		return ok
	}
	start, _ := findPacked(v.lp(), member)
	return start >= 0
}

// The buffer of a listpack is its members in order, each after its length as
// a uvarint. It is not changed in place, so that a member read from it can be
// kept without a copy.

func appendPacked(buf []byte, member string) []byte {
	return append(binary.AppendUvarint(buf, uint64(len(member))), member...)
}

// nextPacked returns the bounds of the text of the member at off, the end of
// which is where the next one starts.
func nextPacked(buf []byte, off int) (start, end int) {
	if n := buf[off]; n < 0x80 {
		return off + 1, off + 1 + int(n)
	}
	n, k := binary.Uvarint(buf[off:])
	return off + k, off + k + int(n)
}

// findPacked returns the bounds of member with its length, -1 when it is not
// in buf.
func findPacked(buf []byte, member string) (from, to int) {
	for off := 0; off < len(buf); {
		start, end := nextPacked(buf, off)
		if end-start == len(member) && string(buf[start:end]) == member {
			return off, end
		}
		off = end
	}
	return -1, -1
}

func packedText(buf []byte, start, end int) string {
	if start == end {
		return ""
	}
	return unsafe.String(&buf[start], end-start)
}

// Range calls fn for each member, in the encoding's order when it has one,
// until fn returns false. The caller holds the value's lock.
func (v *SetValue) Range(fn func(member string) bool) {
	if v.table != nil || v.enc != setEncIntset {
		v.RangeTransient(fn)
		return
	}
	ints := intset(v.lp())
	for i := range ints.Len() {
		if !fn(strconv.FormatInt(ints.at(i), 10)) {
			return
		}
	}
}

// RangeTransient is Range for a caller that is done with a member when fn
// returns: the members of an intset are all written in one buffer.
func (v *SetValue) RangeTransient(fn func(member string) bool) {
	switch {
	case v.table != nil && len(v.order()) == v.table.n:
		for _, m := range v.order() {
			if !fn(m) {
				return
			}
		}
	case v.table != nil:
		v.table.each(fn)
	case v.enc == setEncIntset:
		ints := intset(v.lp())
		var buf []byte
		for i := range ints.Len() {
			if buf == nil {
				buf = make([]byte, 0, longestInteger)
			}
			buf = strconv.AppendInt(buf[:0], ints.at(i), 10)
			if !fn(packedText(buf, 0, len(buf))) {
				return
			}
		}
	default:
		for off := 0; off < len(v.lp()); {
			start, end := nextPacked(v.lp(), off)
			if !fn(packedText(v.lp(), start, end)) {
				return
			}
			off = end
		}
	}
}

// RangeIntegers calls fn for each member of a set kept as integers, and returns
// false for any other. The caller holds the value's lock.
func (v *SetValue) RangeIntegers(fn func(int64)) bool {
	if v.table != nil || v.enc != setEncIntset {
		return false
	}
	ints := intset(v.lp())
	for i := range ints.Len() {
		fn(ints.at(i))
	}
	return true
}

// All is Range as an iterator. The caller holds the value's lock and does not
// change the set meanwhile.
func (v *SetValue) All() iter.Seq[string] { return v.Range }

// Draw returns a member chosen at random, each as likely as another, and
// whether there is one. The caller holds the value's lock.
func (v *SetValue) Draw() (string, bool) {
	n := v.Card()
	switch {
	case n == 0:
		return "", false
	case v.table != nil:
		return v.table.draw(), true
	case v.enc == setEncIntset:
		return strconv.FormatInt(intset(v.lp()).at(rand.IntN(n)), 10), true
	}
	start, end := nextPacked(v.lp(), 0)
	for range rand.IntN(n) {
		start, end = nextPacked(v.lp(), end)
	}
	return packedText(v.lp(), start, end), true
}

// Map is a copy of the members.
func (v *SetValue) Map() map[string]struct{} {
	out := make(map[string]struct{}, v.Card())
	for m := range v.All() {
		out[m] = struct{}{}
	}
	return out
}

// SaveOrder is the members as they are saved: in their order when they have
// one, or else sorted. The caller holds the value's lock.
func (v *SetValue) SaveOrder() []string {
	out := slices.AppendSeq(make([]string, 0, v.Card()), v.All())
	if v.enc == setEncNone || v.enc == setEncHashtable {
		slices.Sort(out)
	}
	return out
}

// addNewLocked adds a member that is not in the set, but for its size at the
// table form's rate.
func (v *SetValue) addNewLocked(member string) {
	if v.enc == setEncNone && v.Card() == 0 {
		v.create(member, 1)
	}
	switch v.encodingWith(member) {
	case v.enc:
	case setEncListpack:
		v.integersToListpack()
	default:
		v.convertLocked()
	}
	if v.table == nil && v.enc != setEncIntset &&
		(v.lpN >= setLpMax || len(v.lp())+uvarintLen(len(member))+len(member) > setLpBytes) {
		v.toTable()
	}

	switch {
	case v.table != nil:
		v.table.add(member)
		switch v.enc {
		case setEncIntset:
			i, _ := v.findOrdered(member)
			v.setOrder(slices.Insert(v.order(), i, strings.Clone(member)))
		case setEncListpack, setEncListpackEx:
			v.setOrder(append(v.order(), strings.Clone(member)))
		}
		return
	case v.enc == setEncIntset:
		n, _ := setInteger(member)
		i, _ := intset(v.lp()).search(n)
		grown := intset(v.lp()).insert(i, n)
		v.size.shift(int64(len(grown)-len(v.lp())) - setMemberSize(member))
		v.setLp(grown)
	default:
		buf := make([]byte, 0, len(v.lp())+uvarintLen(len(member))+len(member))
		v.setLp(appendPacked(append(buf, v.lp()...), member))
		v.lpN++
		v.size.shift(setListpackOverhd - setMemberOverhead)
	}
	v.spillLarge()
}

// removeLocked removes member, but for its expiry and its size at the map
// form's rate, and reports whether it was there.
func (v *SetValue) removeLocked(member string) bool {
	switch {
	case v.table != nil:
		if !v.table.remove(member) {
			return false
		}
		if len(v.order()) > 0 {
			if i, ok := v.findOrdered(member); ok {
				v.setOrder(slices.Delete(v.order(), i, i+1))
			}
		}
		return true
	case len(v.lp()) == 0:
		return false
	case v.enc == setEncIntset:
		n, ok := setInteger(member)
		if !ok {
			return false
		}
		i, ok := intset(v.lp()).search(n)
		if !ok {
			return false
		}
		shrunk := intset(v.lp()).remove(i)
		v.size.shift(int64(len(shrunk)-len(v.lp())) + setMemberSize(member))
		v.setLp(shrunk)
	default:
		from, to := findPacked(v.lp(), member)
		if from < 0 {
			return false
		}
		v.setLp(append(append(make([]byte, 0, len(v.lp())-(to-from)), v.lp()[:from]...), v.lp()[to:]...))
		v.lpN--
		v.size.shift(setMemberOverhead - setListpackOverhd)
	}
	return true
}

// findOrdered returns the place of member in order, and whether it is there.
// In an intset it is otherwise the place it belongs in.
func (v *SetValue) findOrdered(member string) (int, bool) {
	if v.enc != setEncIntset {
		i := slices.Index(v.order(), member)
		return i, i >= 0
	}
	n, _ := setInteger(member)
	return slices.BinarySearchFunc(v.order(), n, func(m string, n int64) int {
		at, _ := setInteger(m)
		switch {
		case at < n:
			return -1
		case at > n:
			return 1
		}
		return 0
	})
}

// integersToListpack makes a listpack of an intset.
func (v *SetValue) integersToListpack() {
	if v.table == nil {
		var buf []byte
		count := v.Card()
		v.RangeTransient(func(m string) bool {
			buf = appendPacked(buf, m)
			return true
		})
		v.size.shift(int64(count)*(setListpackOverhd-setMemberOverhead) - v.formShift())
		v.setLp(buf)
		v.lpN = uint16(count)
	}
	v.enc = setEncListpack
	v.spillLarge()
}

// spillLarge gives a set too large for its buffer a table.
func (v *SetValue) spillLarge() {
	if v.table != nil {
		return
	}
	if v.enc == setEncIntset && intset(v.lp()).Len() > setIntsMax ||
		v.enc != setEncIntset && (v.lpN > setLpMax || len(v.lp()) > setLpBytes) {
		v.toTable()
	}
}

// toTable puts a set in the table form. It keeps its encoding and order.
func (v *SetValue) toTable() {
	if v.table != nil {
		return
	}
	order := make([]string, 0, v.Card()+1)
	table := &setTable{}
	table.presize(v.Card() + 1)
	v.RangeTransient(func(m string) bool {
		table.add(m)
		order = append(order, strings.Clone(m))
		return true
	})
	v.size.shift(setBaseSize - setCompactBase - v.formShift())
	v.table = table
	v.setOrder(order)
	v.setLp(nil)
	v.lpN = 0
}

// convertLocked makes a hash table of the set. Members with equal expiries
// expire in the order they had.
func (v *SetValue) convertLocked() {
	v.toTable()
	if t := v.ttls(); t != nil && v.enc == setEncListpackEx {
		t.renumber(v.order())
	}
	v.enc = setEncHashtable
	v.setOrder(nil)
}

// MaybeConvertToIntset makes an intset of a set of integers only, when one may
// have as many and no expiry is in the way. The caller holds the value's write
// lock.
func (v *SetValue) MaybeConvertToIntset() {
	if v.enc == setEncIntset || v.HasExpireSupport() || int64(v.Card()) > setMaxIntsetEntries.Load() {
		return
	}
	for m := range v.All() {
		if _, ok := setInteger(m); !ok {
			return
		}
	}
	v.become(NewIntsetSet(), v.SaveOrder())
}

// KeepOnly leaves the members keep in the set, in a new encoding: they are
// added in their order to an empty intset, or listpack if it was not one. The
// caller holds the value's write lock.
func (v *SetValue) KeepOnly(keep []string) {
	if v.HasExpireSupport() {
		v.keepOnlyEx(keep)
		return
	}
	if v.enc == setEncIntset {
		v.become(NewIntsetSet(), keep)
	} else {
		v.become(NewListpackSet(), keep)
	}
}

// become gives v the encoding and form that the empty set next has once
// members are added to it. The strings may be of v's buffer.
func (v *SetValue) become(next *SetValue, members []string) {
	for _, m := range members {
		next.AddMember(m)
	}
	next.SizeOf()
	v.table = next.table
	v.setOrder(next.order())
	v.lpData, v.lpSize, v.lpN = next.lpData, next.lpSize, next.lpN
	v.enc = next.enc
	v.size.copy(&next.size)
	v.invalidateScan()
}

// SetListpackOrder fills the empty set with the members of a saved listpack,
// in their order: a listpack again, or a hash table when that may not have as
// many. The caller holds the value's write lock.
func (v *SetValue) SetListpackOrder(members []string) {
	if int64(len(members)) > setMaxListpackEntries.Load() {
		v.become(newHashtableSet(len(members)), members)
		return
	}
	size := 0
	for _, m := range members {
		size += uvarintLen(len(m)) + len(m)
	}
	next := NewListpackSet()
	if len(members) > setLpMax || size > setLpBytes {
		order := make([]string, len(members))
		next.table = &setTable{}
		next.table.presize(len(members))
		for i, m := range members {
			next.table.add(m)
			order[i] = strings.Clone(m)
		}
		next.setOrder(order)
	} else {
		buf := make([]byte, 0, size)
		for _, m := range members {
			buf = appendPacked(buf, m)
		}
		next.setLp(buf)
		next.lpN = uint16(len(members))
	}
	next.size.shift(next.formShift())
	v.become(next, nil)
}

// NewLoadedSet makes a set of the members of a saved one that was no
// listpack: a hash table when they are more than an intset may have, or else
// an intset, which they turn into what they need. It copies them.
func NewLoadedSet(members []string) *SetValue {
	v := NewIntsetSet()
	if int64(len(members)) > setMaxIntsetEntries.Load() {
		v = newHashtableSet(len(members))
	}
	for _, m := range members {
		v.AddMember(m)
	}
	return v
}
