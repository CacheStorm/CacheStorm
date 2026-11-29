package persistence

import (
	"bufio"
	"encoding/binary"
	"io"
	"strconv"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Sets with member expiries (Redis 8.12). Redis saves them as
// RDB_TYPE_SET_LISTPACK_EX (34), a listpackex's listpack of (member, expiry)
// pairs in its order, and RDB_TYPE_SET_METADATA (35), a hash table's
// members each with its expiry relative to the earliest one; both start with
// the earliest expiry and need RDB version 17. A member past its expiry is
// saved too, as Redis does: it is logically expired, and the active expiry
// of the node that loads it removes it.
const (
	dumpTypeSetListpackEx = 34
	dumpTypeSetMetadata   = 35
	// rdbVersionSetTTL is the RDB version of Redis 8.12, which has them.
	rdbVersionSetTTL = 17
	// rdbTypeSetTTL is the snapshot type of a set that can hold member
	// expiries: a flag byte (1 for a listpackex, kept in its order), the
	// member count, then per member its name and its expiry as a
	// little-endian int64 of unix milliseconds (0 for none).
	rdbTypeSetTTL = 25
)

// setSnapshot is a set with expiry support: its members in their saved
// order with their expiries (0 for none).
type setSnapshot struct {
	members []string
	ats     []int64
	lpex    bool
	minAt   int64
}

// snapshotSet reads v, a set with expiry support. The caller holds its lock.
func snapshotSet(v *store.SetValue) setSnapshot {
	snap := setSnapshot{members: v.SaveOrder(), lpex: v.IsListpackEx()}
	snap.ats = make([]int64, len(snap.members))
	for i, m := range snap.members {
		at := v.MemberExpireAt(m)
		snap.ats[i] = at
		if at != 0 && (snap.minAt == 0 || at < snap.minAt) {
			snap.minAt = at
		}
	}
	return snap
}

// appendDumpSetTTL encodes a set with expiry support as Redis 8.12 saves
// it, and reports false for a hash table without any member expiry, which
// is saved as a plain set.
func appendDumpSetTTL(out []byte, v *store.SetValue) ([]byte, bool) {
	snap := snapshotSet(v)
	if snap.lpex {
		out = append(out, dumpTypeSetListpackEx)
		out = binary.LittleEndian.AppendUint64(out, uint64(snap.minAt))
		lp := newListpack()
		for i, m := range snap.members {
			if n, ok := listpackInt(m); ok {
				lp.int(n)
			} else {
				lp.str(m)
			}
			lp.int(snap.ats[i])
		}
		return appendRDBRawString(out, lp.bytes()), true
	}
	if snap.minAt == 0 {
		return out, false
	}
	out = append(out, dumpTypeSetMetadata)
	out = binary.LittleEndian.AppendUint64(out, uint64(snap.minAt))
	out = appendDumpLength(out, uint64(len(snap.members)))
	for i, m := range snap.members {
		ttl := uint64(0)
		if snap.ats[i] != 0 {
			ttl = uint64(snap.ats[i]-snap.minAt) + 1
		}
		out = appendDumpLength(out, ttl)
		out = appendRDBRawString(out, m)
	}
	return out, true
}

// listpackInt reports whether Redis' lpAppend stores s as an integer: the
// canonical decimal form of an int64.
func listpackInt(s string) (int64, bool) {
	if s == "" || len(s) > 20 {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return 0, false
	}
	return n, true
}

// setWithTTLs decodes RDB_TYPE_SET_LISTPACK_EX and RDB_TYPE_SET_METADATA.
func (d *dumpDecoder) setWithTTLs(typ byte) store.Value {
	b := d.take(8)
	if len(b) != 8 || binary.LittleEndian.Uint64(b) > uint64(store.MaxSubkeyExpireTime) {
		d.err = ErrDumpFormat
		return nil
	}
	minAt := int64(binary.LittleEndian.Uint64(b))
	var members []string
	var ats []int64
	seen := make(map[string]bool)
	add := func(m string, at int64) {
		if seen[m] || at < 0 || at > store.MaxSubkeyExpireTime {
			d.err = ErrDumpFormat
			return
		}
		seen[m] = true
		members = append(members, m)
		ats = append(ats, at)
	}
	if typ == dumpTypeSetMetadata {
		n := d.count()
		for i := 0; i < n && d.err == nil; i++ {
			ttl, enc := d.length()
			if enc || ttl > uint64(store.MaxSubkeyExpireTime) {
				d.err = ErrDumpFormat
				break
			}
			m := d.str()
			at := int64(0)
			if ttl != 0 {
				at = int64(ttl) + minAt - 1
			}
			add(m, at)
		}
		if n == 0 {
			d.err = ErrDumpFormat
		}
	} else {
		items, err := decodeDumpListpack([]byte(d.str()))
		if err != nil || len(items) == 0 || len(items)%2 != 0 {
			d.err = ErrDumpFormat
			return nil
		}
		for i := 0; i < len(items) && d.err == nil; i += 2 {
			at, err := strconv.ParseInt(items[i+1], 10, 64)
			if err != nil {
				d.err = ErrDumpFormat
				break
			}
			add(items[i], at)
		}
	}
	if d.err != nil {
		return nil
	}
	return store.NewLoadedSetWithTTLs(members, ats, typ == dumpTypeSetListpackEx)
}

// writeSetSnapshot writes a set with expiry support as rdbTypeSetTTL.
func (w *RDBWriter) writeSetSnapshot(f io.Writer, snap *setSnapshot) error {
	flag := byte(0)
	if snap.lpex {
		flag = 1
	}
	if err := w.writeByte(f, flag); err != nil {
		return err
	}
	if err := w.writeLength(f, len(snap.members)); err != nil {
		return err
	}
	for i, m := range snap.members {
		if err := w.writeString(f, m); err != nil {
			return err
		}
		if err := binary.Write(f, binary.LittleEndian, snap.ats[i]); err != nil {
			return err
		}
	}
	return nil
}

// readSetSnapshot reads what writeSetSnapshot wrote.
func (r *RDBReader) readSetSnapshot(f io.Reader) (store.Value, error) {
	flag, err := r.readByte(f)
	if err != nil {
		return nil, err
	}
	length, err := r.readLength(f)
	if err != nil {
		return nil, err
	}
	members := make([]string, 0, length)
	ats := make([]int64, 0, length)
	for i := 0; i < length; i++ {
		m, err := r.readString(f)
		if err != nil {
			return nil, err
		}
		var at int64
		if err := binary.Read(f, binary.LittleEndian, &at); err != nil {
			return nil, err
		}
		members = append(members, m)
		ats = append(ats, at)
	}
	return store.NewLoadedSetWithTTLs(members, ats, flag == 1), nil
}

// writeSetTTLs emits the SPEXPIREAT commands that give the members of v,
// just added in its order, their expiries: one per expiry time, the members
// of a time in the reverse of their order, so a listpackex comes back in
// the same order. Members past their expiry get it too; the loader keeps
// them, logically expired, as Redis does. The caller holds v's lock.
func (rw *AOFRewriter) writeSetTTLs(w *bufio.Writer, key string, ats []int64, groups [][]string) error {
	for i, at := range ats {
		members := groups[i]
		for start := 0; start < len(members); start += rewriteItemsPerCommand {
			end := min(start+rewriteItemsPerCommand, len(members))
			args := []string{key, strconv.FormatInt(at, 10), "MEMBERS", strconv.Itoa(end - start)}
			args = append(args, members[start:end]...)
			if err := rw.writeCommand(w, "SPEXPIREAT", args...); err != nil {
				return err
			}
		}
	}
	return nil
}
