package store

import "sync/atomic"

// ScanSnapshot is a collection's members ordered by their scan hash, kept
// between the pages of an SSCAN, HSCAN or ZSCAN so a page costs a binary
// search instead of a pass over the collection.
type ScanSnapshot struct {
	Hashes  []uint64
	Members []string
}

// collectionExtras is what few hashes, sets and sorted sets have: the order of
// the members of a set held in a table though Redis would hold it packed, the
// ScanSnapshot of one being scanned, until it changes, and the expiries of
// fields or members. The others only pay for the pointer.
type collectionExtras struct {
	extras atomic.Pointer[collectionExtra]
}

type collectionExtra struct {
	members []string
	snap    atomic.Pointer[ScanSnapshot]
	// fields holds the field expiries of a hash, nil until HEXPIRE or a kin
	// runs on it, and expiring the member expiries of a set that can hold
	// them (a listpackex or a hash table with the expiry metadata).
	fields   atomic.Pointer[hashFieldTTLs]
	expiring atomic.Pointer[setMemberTTLs]
}

func (c *collectionExtras) make() *collectionExtra {
	if x := c.extras.Load(); x != nil {
		return x
	}
	c.extras.CompareAndSwap(nil, &collectionExtra{})
	return c.extras.Load()
}

// order is the order of the members, nil when there is none. The caller holds
// the collection's lock.
func (c *collectionExtras) order() []string {
	if x := c.extras.Load(); x != nil {
		return x.members
	}
	return nil
}

// setOrder needs the collection's write lock.
func (c *collectionExtras) setOrder(members []string) {
	if members != nil {
		c.make().members = members
	} else if x := c.extras.Load(); x != nil {
		x.members = nil
	}
}

// LoadScan returns the snapshot, nil when there is none or the collection
// changed since it was taken.
func (c *collectionExtras) LoadScan() *ScanSnapshot {
	if x := c.extras.Load(); x != nil {
		return x.snap.Load()
	}
	return nil
}

// StoreScan keeps s for the next pages. The caller holds the collection's
// lock, at least for reading, and s describes its current members.
func (c *collectionExtras) StoreScan(s *ScanSnapshot) { c.make().snap.Store(s) }

func (c *collectionExtras) invalidateScan() {
	if x := c.extras.Load(); x != nil && x.snap.Load() != nil {
		x.snap.Store(nil)
	}
}

func (v *HashValue) ttls() *hashFieldTTLs {
	if x := v.extras.Load(); x != nil {
		return x.fields.Load()
	}
	return nil
}

func (v *HashValue) setTTLs(t *hashFieldTTLs) { v.make().fields.Store(t) }

func (v *SetValue) ttls() *setMemberTTLs {
	if x := v.extras.Load(); x != nil {
		return x.expiring.Load()
	}
	return nil
}

func (v *SetValue) setTTLs(t *setMemberTTLs) {
	if t != nil || v.extras.Load() != nil {
		v.make().expiring.Store(t)
	}
}
