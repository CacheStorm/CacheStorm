package store

// A group's lag is the number of entries added after the last one it was
// delivered. The stream does not number its entries, but it knows how many
// were ever added and how many are left, so an entry's number is certain at
// both ends of the stream, and a group that starts from one can keep count
// from there. Deleted entries break that: nobody knows how many there were
// between two others.

// deletedSinceLocked reports whether an entry at id or later may be missing.
func (v *StreamValue) deletedSinceLocked(id StreamID) bool {
	deleted := v.maxDeletedLocked()
	return v.count > 0 && !deleted.IsZero() && !deleted.Less(id)
}

// addedUpToLocked is how many entries were ever added up to id, when that is
// certain.
func (v *StreamValue) addedUpToLocked(id StreamID) (int64, bool) {
	if v.EntriesAdded == 0 {
		return 0, true
	}
	switch order := id.Compare(v.lastIDLocked()); {
	case order == 0, order < 0 && v.count == 0:
		return v.EntriesAdded, true
	case order > 0:
		return 0, false
	}
	removed := v.EntriesAdded - int64(v.count)
	switch first := v.firstIDLocked(); {
	case id == first && !v.deletedSinceLocked(first):
		return removed + 1, true
	case id.Less(first) && !id.Less(v.maxDeletedLocked()):
		return removed, true
	}
	return 0, false
}

// groupLagLocked is the group's lag, when it is certain.
func (v *StreamValue) groupLagLocked(g *ConsumerGroup) (int64, bool) {
	if v.EntriesAdded == 0 || v.count == 0 {
		return 0, true
	}
	last, first := streamIDOf(g.LastID), v.firstIDLocked()
	if last.Less(first) && !v.deletedSinceLocked(first) {
		// All there is lies ahead of the group.
		return int64(v.count), true
	}
	if g.EntriesRead != EntriesReadInvalid && !v.deletedSinceLocked(last) {
		return v.EntriesAdded - g.EntriesRead, true
	}
	read, ok := v.addedUpToLocked(last)
	return v.EntriesAdded - read, ok
}

// advanceGroupLocked records that the group was delivered the entry id, the
// next one after its last.
func (v *StreamValue) advanceGroupLocked(g *ConsumerGroup, id StreamID) {
	last := streamIDOf(g.LastID)
	if !last.Less(id) {
		return
	}
	counting := g.EntriesRead != EntriesReadInvalid && !last.Less(v.firstIDLocked()) && !v.deletedSinceLocked(last)
	if counting {
		g.EntriesRead++
	} else if read, ok := v.addedUpToLocked(id); ok {
		g.EntriesRead = read
	} else {
		g.EntriesRead = EntriesReadInvalid
	}
	g.LastID = id.String()
}
