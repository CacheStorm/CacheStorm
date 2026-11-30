package store

import "testing"

// An XADD IDMP with an ID comes from the master or the AOF and is applied
// as the master applied it, whatever iids this node still remembers
// (Redis 8.12, #15955): an ID above the top item is a new entry, even for an
// iid remembered here; any other ID is the master's answer to a duplicate,
// even for an iid forgotten here. The master's XIDMPRECORD replaces what is
// remembered here.
func TestIDMPFollowsTheMastersIDs(t *testing.T) {
	const now = 1_000_000
	v := NewStreamValue(0)
	fields := []StreamField{{Name: "f", Value: []byte("v")}}
	req := IDMPRequest{PID: "p", IID: "i1"}
	first, _, dup, err := v.XAddIDMP(StreamAddArgs{}, fields, StreamTrimArgs{}, now, req)
	if err != nil || dup {
		t.Fatalf("first XADD: %v %v", dup, err)
	}

	// The master forgot i1 and added a new entry for it.
	second := StreamID{Ms: now + 5, Seq: 0}
	id, _, dup, err := v.XAddIDMP(StreamAddArgs{ID: second, IDGiven: true, SeqGiven: true}, fields, StreamTrimArgs{}, now+5, req)
	if err != nil || dup || id != second || v.Len() != 2 {
		t.Fatalf("master's new entry for a remembered iid: id %v dup %v err %v len %d", id, dup, err, v.Len())
	}
	if got, _ := v.idmp.lookup("p", "i1"); got != second || len(v.idmp.Producers["p"]) != 1 {
		t.Fatalf("i1 is remembered as %v, producer list %v", got, v.idmp.Producers["p"])
	}

	// The master answered a duplicate of an iid forgotten here.
	id, _, dup, err = v.XAddIDMP(StreamAddArgs{ID: first, IDGiven: true, SeqGiven: true}, fields, StreamTrimArgs{}, now+5, IDMPRequest{PID: "p", IID: "gone"})
	if err != nil || !dup || id != first || v.Len() != 2 {
		t.Fatalf("master's duplicate of a forgotten iid: id %v dup %v err %v len %d", id, dup, err, v.Len())
	}

	// A client's XADD still answers a remembered iid as a duplicate.
	id, _, dup, err = v.XAddIDMP(StreamAddArgs{}, fields, StreamTrimArgs{}, now+6, req)
	if err != nil || !dup || id != second {
		t.Fatalf("client's duplicate: id %v dup %v err %v", id, dup, err)
	}

	if _, err := v.IDMPRecord("p", "i1", first, now+6, false); err != errIDMPOtherID {
		t.Fatalf("client's XIDMPRECORD over another entry: %v", err)
	}
	if changed, err := v.IDMPRecord("p", "i1", first, now+6, true); err != nil || !changed {
		t.Fatalf("master's XIDMPRECORD over another entry: %v %v", changed, err)
	}
	if got, _ := v.idmp.lookup("p", "i1"); got != first || len(v.idmp.Producers["p"]) != 1 {
		t.Fatalf("after XIDMPRECORD i1 is remembered as %v, producer list %v", got, v.idmp.Producers["p"])
	}
}
