package command

import (
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"math"
	"strconv"

	"github.com/cachestorm/cachestorm/internal/store"
)

// DEBUG DIGEST and DEBUG DIGEST-VALUE reduce the dataset, or a value, to 20
// bytes that are the same on every server holding the same data, Redis
// included, so that a master and its replica can be compared.

// digest is a running SHA-1. What is added counts in any order; what is
// appended counts in the order it came.
type digest [sha1.Size]byte

func (d *digest) add(p []byte) {
	for i, b := range sha1.Sum(p) {
		d[i] ^= b
	}
}

func (d *digest) append(p []byte) {
	d.add(p)
	*d = sha1.Sum(d[:])
}

func (d *digest) appendInt(n int64) { d.append(strconv.AppendInt(nil, n, 10)) }

func (d *digest) appendUint32(n uint32) { d.append(binary.BigEndian.AppendUint32(nil, n)) }

// The number each type starts its values' digests with.
const (
	digestString uint32 = iota
	digestList
	digestSet
	digestSortedSet
	digestHash
	digestModule
	digestStream
	digestArray
)

// Marks of a key, a hash field and a set member that have an expiry. When it
// is does not count.
const (
	digestKeyExpires    = "!!expire!!"
	digestFieldExpires  = "!!hexpire!!"
	digestMemberExpires = "!!sexpire!!"
)

// rlocker is a value that others may be changing.
type rlocker interface {
	RLock()
	RUnlock()
}

// entry appends the value of e and whether it expires.
func (d *digest) entry(e *store.Entry) {
	if data, ok := stringValueOf(e.Value()); ok {
		d.appendUint32(digestString)
		d.append(data)
	} else {
		d.collection(e.Value())
	}
	if e.ExpiresAt.Load() != 0 {
		d.add([]byte(digestKeyExpires))
	}
}

func (d *digest) collection(value store.Value) {
	if v, ok := value.(rlocker); ok {
		v.RLock()
		defer v.RUnlock()
	}
	switch v := value.(type) {
	case *store.ListValue:
		d.appendUint32(digestList)
		v.Range(0, false, func(_ int, element []byte) bool {
			d.append(element)
			return true
		})
	case *store.SetValue:
		d.appendUint32(digestSet)
		v.Range(func(member string) bool {
			if v.MemberExpireAt(member) == 0 {
				d.add([]byte(member))
				return true
			}
			var one digest
			one.append([]byte(member))
			one.add([]byte(digestMemberExpires))
			d.add(one[:])
			return true
		})
	case *store.SortedSetValue:
		d.appendUint32(digestSortedSet)
		for member, score := range v.All() {
			var one digest
			one.append([]byte(member))
			one.append([]byte(digestScore(score)))
			d.add(one[:])
		}
	case *store.HashValue:
		d.appendUint32(digestHash)
		v.Range(func(field string, value []byte) bool {
			var one digest
			one.append([]byte(field))
			one.append(value)
			if v.FieldExpireAt(field) != 0 {
				one.add([]byte(digestFieldExpires))
			}
			d.add(one[:])
			return true
		})
	case *store.StreamValue:
		d.appendUint32(digestStream)
		for _, e := range v.EntriesLocked() {
			id := e.StreamID()
			d.append([]byte(strconv.FormatUint(id.Ms, 10) + "." + strconv.FormatUint(id.Seq, 10)))
			for _, f := range e.FieldPairs() {
				d.append([]byte(f.Name))
				d.append(f.Value)
			}
		}
	case *store.ArrayValue:
		// The empty places count too, each by itself.
		d.appendUint32(digestArray)
		array := v.Array()
		for i := range array.Len() {
			if element, ok := array.Get(i); ok {
				d.append([]byte(element))
			} else {
				d.append([]byte("(null)"))
			}
		}
	case *store.VectorSetValue:
		d.appendUint32(digestModule)
		d.vectorSet(v)
	default:
		// The other types are of Redis modules that say nothing about
		// their values.
		d.appendUint32(digestModule)
	}
}

// digestScore is score with the fewest digits, large whole numbers too.
func digestScore(score float64) string {
	if score == 0 || math.IsInf(score, 0) {
		return formatZScore(score)
	}
	return fpconvDtoa(score)
}

// vectorSet adds the size and dimension of a vector set and, in any order,
// each element's vector as it is stored, name and attributes.
func (d *digest) vectorSet(v *store.VectorSetValue) {
	var all, one digest
	one.appendInt(int64(v.Len()))
	one.appendInt(int64(v.Index.Dim()))
	all.add(one[:])
	for name, node := range v.Elems {
		one = digest{}
		one.append(v.Index.Raw(node))
		one.append([]byte(name))
		if element, ok := node.Value.(*store.VectorElem); ok && len(element.Attr) > 0 {
			one.append(element.Attr)
		}
		all.add(one[:])
	}
	d.add(all[:])
}

// keyDigest is the digest of the value at key, which its name is no part of:
// zeros for a missing key. A key whose time has come counts while it is
// still stored.
func keyDigest(ctx *Context, key string) string {
	var d digest
	if e, ok := ctx.Store.PeekStored(key); ok {
		d.entry(e)
	}
	return hex.EncodeToString(d[:])
}

// datasetDigest is the digest of the names and values of all the keys of
// every database: zeros when there is none.
func datasetDigest(ctx *Context) string {
	var all digest
	ctx.databases().ForEach(func(index int, s *store.Store) {
		if s.KeyCount() == 0 {
			return
		}
		all.appendUint32(uint32(index))
		s.ForEachLive(func(key string, e *store.Entry) error { //nolint:errcheck // the function returns none
			var one digest
			one.append([]byte(key))
			one.entry(e)
			all.add(one[:])
			return nil
		})
	})
	return hex.EncodeToString(all[:])
}
