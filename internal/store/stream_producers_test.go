package store

import (
	"fmt"
	"testing"
)

// remembered lists the producers and iids v remembers at now.
func remembered(v *StreamValue, now int64) string {
	out := ""
	for _, p := range v.DescribeIDMP(now).Producers {
		out += p.PID + ":"
		for _, e := range p.Entries {
			out += e.IID
		}
	}
	return out
}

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
	if got, _ := v.producers.find("p", "i1", now+5); got != second || remembered(v, now+5) != "p:i1" {
		t.Fatalf("i1 is remembered as %v, all: %s", got, remembered(v, now+5))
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

	if _, err := v.IDMPRecord("p", "i1", first, now+6, false); err != errIDMPOtherEntry {
		t.Fatalf("client's XIDMPRECORD over another entry: %v", err)
	}
	if changed, err := v.IDMPRecord("p", "i1", first, now+6, true); err != nil || !changed {
		t.Fatalf("master's XIDMPRECORD over another entry: %v %v", changed, err)
	}
	if got, _ := v.producers.find("p", "i1", now+6); got != first || remembered(v, now+6) != "p:i1" {
		t.Fatalf("after XIDMPRECORD i1 is remembered as %v, all: %s", got, remembered(v, now+6))
	}
}

// countedBytes counts anew what the table takes and checks that its parts
// agree with each other.
func countedBytes(t *testing.T, table *producerTable) int64 {
	t.Helper()
	if len(table.producers) != table.recent.Len() {
		t.Fatalf("%d producers, %d in order of use", len(table.producers), table.recent.Len())
	}
	var n int64
	for el := table.recent.Front(); el != nil; el = el.Next() {
		p := el.Value.(*producer)
		n += idmpProducerOverhead + int64(len(p.pid))
		live := 0
		for i, r := range p.records {
			if r.replaced {
				continue
			}
			live++
			n += idmpRecordOverhead + int64(len(r.IID))
			if p.at[r.IID] != p.base+i {
				t.Fatalf("%s is at %d, not %d", r.IID, p.at[r.IID], p.base+i)
			}
		}
		if live != len(p.at) || int64(live) > table.maxSize {
			t.Fatalf("%s: %d records, %d iids, at most %d", p.pid, live, len(p.at), table.maxSize)
		}
	}
	return n
}

// The table agrees with a plain model of it through a long mix of records,
// old ones among them, and drops what is past its time.
func TestProducerTableAgainstModel(t *testing.T) {
	const duration, maxSize = 2, 5
	table := newProducerTable(duration, maxSize)
	model := map[string][]IDMPEntry{}
	seed := uint32(1)
	random := func(n uint32) uint32 {
		seed = seed*1664525 + 1013904223
		return seed >> 16 % n
	}
	now := int64(1_000_000)
	for step := range 20000 {
		now += int64(random(200))
		if random(500) == 0 {
			now += 3000
		}
		pid, iid := fmt.Sprint("p", random(6)), fmt.Sprint("i", random(9))
		id := StreamID{Ms: uint64(now), Seq: uint64(step)}
		if random(4) == 0 {
			id.Ms -= uint64(random(3000))
		}
		for p, entries := range model {
			kept := entries[:0]
			for _, e := range entries {
				if int64(e.ID.Ms) > now-duration*1000 {
					kept = append(kept, e)
				}
			}
			model[p] = kept
		}
		at := -1
		for i, e := range model[pid] {
			if e.IID == iid {
				at = i
			}
		}
		got, ok := table.find(pid, iid, now)
		if ok != (at >= 0) || ok && got != model[pid][at].ID {
			t.Fatalf("step %d: %s %s is %v %v, model %v", step, pid, iid, got, ok, model[pid])
		}
		if ok && random(3) != 0 {
			continue
		}
		if at >= 0 {
			model[pid] = append(model[pid][:at:at], model[pid][at+1:]...)
		}
		table.record(pid, iid, id, now)
		if int64(id.Ms) > now-duration*1000 {
			model[pid] = append(model[pid], IDMPEntry{IID: iid, ID: id})
		}
		if len(model[pid]) > maxSize {
			model[pid] = model[pid][1:]
		}
		if n := countedBytes(t, table); n != table.bytes {
			t.Fatalf("step %d: counts %d bytes, takes %d", step, table.bytes, n)
		}
	}
	c := table.clone()
	if countedBytes(t, c) != table.bytes || c.bytes != table.bytes {
		t.Fatal("the clone differs")
	}
	table.record("fresh", "i", StreamID{Ms: uint64(now)}, now)
	if len(c.producers) == len(table.producers) && c.producers["fresh"] != nil {
		t.Fatal("the clone shares the table")
	}
}

// Producers that fell silent do not pile up, and a producer whose iids are
// recorded over and over keeps no trace of the earlier records.
func TestProducerTableStaysSmall(t *testing.T) {
	v := NewStreamValue(0)
	empty := v.SizeOf()
	fields := []StreamField{{Name: "f", Value: []byte("v")}}
	for i := range 5000 {
		now := uint64(1_000_000 + i*1000)
		if _, _, dup, err := v.XAddIDMP(StreamAddArgs{}, fields, StreamTrimArgs{Strategy: StreamTrimMaxLen, MaxLen: 1}, now, IDMPRequest{PID: fmt.Sprint("p", i), IID: "i"}); dup || err != nil {
			t.Fatal(dup, err)
		}
	}
	if n := len(v.producers.producers); n > DefaultIDMPDuration+1 {
		t.Fatalf("%d producers are kept", n)
	}
	if v.SizeOf() <= empty+100*idmpProducerOverhead || v.SizeOf() != v.RecountSize() {
		t.Fatalf("size %d, recounted %d, empty %d", v.SizeOf(), v.RecountSize(), empty)
	}

	table := newProducerTable(100, 100)
	table.record("p", "first", StreamID{Ms: 1_000_000}, 1_000_000)
	for i := range 5000 {
		table.record("p", "again", StreamID{Ms: 1_000_000, Seq: uint64(i)}, 1_000_000)
	}
	if n := len(table.producers["p"].Value.(*producer).records); n > 32 {
		t.Fatalf("%d records are kept for 2 iids", n)
	}
	if id, ok := table.find("p", "again", 1_000_000); !ok || id.Seq != 4999 {
		t.Fatalf("again is %v %v", id, ok)
	}
}

func TestIDMPDuplicateAfterXSetIDLoweredLastID(t *testing.T) {
	const now = 1_000_000
	v := NewStreamValue(0)
	fields := []StreamField{{Name: "f", Value: []byte("v")}}
	req := IDMPRequest{PID: "p", IID: "i1"}
	first, _, dup, err := v.XAddIDMP(StreamAddArgs{}, fields, StreamTrimArgs{Strategy: StreamTrimMaxLen, MaxLen: 0}, now, req)
	if err != nil || dup || v.Len() != 0 {
		t.Fatalf("first XADD: id=%v dup=%v err=%v len=%d", first, dup, err, v.Len())
	}
	if err := v.SetID(StreamID{Ms: 1}, -1, StreamID{}); err != nil {
		t.Fatal(err)
	}
	got, _, dup, err := v.XAddIDMP(StreamAddArgs{ID: first, IDGiven: true, SeqGiven: true}, fields, StreamTrimArgs{}, now+1, req)
	if err != nil || !dup || got != first || v.Len() != 0 {
		t.Fatalf("replicated duplicate after XSETID: id=%v dup=%v err=%v len=%d", got, dup, err, v.Len())
	}
}

func TestProducerTableNoHeadOfLineLeak(t *testing.T) {
	v := NewStreamValue(0)
	fields := []StreamField{{Name: "f", Value: []byte("v")}}
	future := StreamID{Ms: 9_000_000_000_000, Seq: 0}
	if _, _, err := v.XAddTrim(StreamAddArgs{ID: future, IDGiven: true, SeqGiven: true}, fields, StreamTrimArgs{}, 1_000_000); err != nil {
		t.Fatal(err)
	}
	if _, err := v.IDMPRecord("blocker", "i1", future, 1_000_000, false); err != nil {
		t.Fatal(err)
	}
	v.TrimStream(StreamTrimArgs{Strategy: StreamTrimMaxLen, MaxLen: 0})
	if err := v.SetID(StreamID{Ms: 1}, -1, StreamID{}); err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		now := uint64(1_000_000 + i*1000)
		if _, _, _, err := v.XAddIDMP(StreamAddArgs{}, fields, StreamTrimArgs{Strategy: StreamTrimMaxLen, MaxLen: 1}, now, IDMPRequest{PID: fmt.Sprint("p", i), IID: "i"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(v.producers.producers); n > DefaultIDMPDuration+2 {
		t.Fatalf("%d producers retained behind future blocker", n)
	}
	if v.SizeOf() != v.RecountSize() {
		t.Fatalf("size %d != recounted %d", v.SizeOf(), v.RecountSize())
	}
}
