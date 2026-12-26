package store

import (
	"container/list"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
)

// Idempotent XADD: a stream remembers which entry each producer's idempotent
// ID (iid) became, so that a producer sending again after a lost reply adds
// nothing. An iid is remembered for a number of seconds counted from its
// entry's ID, and a producer has at most a given number of them.

// The settings of a stream created while the server's are not changed.
const (
	DefaultIDMPDuration = 100 // seconds
	DefaultIDMPMaxSize  = 100 // iids per producer
)

var newStreamDuration, newStreamMaxSize atomic.Int64

func init() {
	newStreamDuration.Store(DefaultIDMPDuration)
	newStreamMaxSize.Store(DefaultIDMPMaxSize)
}

// SetIDMPDefaultDuration and SetIDMPDefaultMaxSize set what new streams
// start with, the stream-idmp-duration and stream-idmp-maxsize configs.
func SetIDMPDefaultDuration(v int64) { newStreamDuration.Store(v) }
func SetIDMPDefaultMaxSize(v int64)  { newStreamMaxSize.Store(v) }

// IDMPDefaults returns what new streams start with.
func IDMPDefaults() (duration, maxSize int64) {
	return newStreamDuration.Load(), newStreamMaxSize.Load()
}

// IDMPEntry is an iid and the entry it became.
type IDMPEntry struct {
	IID string
	ID  StreamID
}

// IDMPProducer is a producer and its iids, the first recorded first.
type IDMPProducer struct {
	PID     string
	Entries []IDMPEntry
}

// StreamIDMP describes what a stream remembers of its producers, for saving
// and loading it.
type StreamIDMP struct {
	Duration, MaxSize int64
	Producers         []IDMPProducer
	// Added counts the iids ever recorded, Duplicates the XADDs that added
	// nothing.
	Added, Duplicates int64
}

// producerTable is a stream's memory of its producers. The stream's lock
// guards it.
//
// An iid past its time counts as forgotten from that moment, whether or not
// its record has been dropped yet. Records are dropped as the table is used:
// a producer's own when it adds one, and those of producers gone silent a
// few at a time, so no XADD pays for a walk over all producers.
type producerTable struct {
	duration, maxSize int64
	added, duplicates int64
	producers         map[string]*list.Element // of *producer
	recent            list.List                // the longest silent producer first
	bytes             int64                    // about what the records take
}

// producer holds one producer's records in the order they were made. The
// record at records[i] has the position base+i, which is what at maps its
// iid to.
type producer struct {
	pid     string
	records []idmpRecord
	base    int
	at      map[string]int
	newest  uint64 // the latest time among the entries recorded
}

type idmpRecord struct {
	IDMPEntry
	replaced bool // the iid has a later record
}

// What a record and a producer take beside their strings.
const (
	idmpRecordOverhead   = 96
	idmpProducerOverhead = 256
)

func newProducerTable(duration, maxSize int64) *producerTable {
	return &producerTable{duration: duration, maxSize: maxSize, producers: map[string]*list.Element{}}
}

// newStreamProducers is the table a new stream starts with: none while the
// server's settings are the built-in ones, which is what no table stands
// for.
func newStreamProducers() *producerTable {
	duration, maxSize := IDMPDefaults()
	if duration == DefaultIDMPDuration && maxSize == DefaultIDMPMaxSize {
		return nil
	}
	return newProducerTable(duration, maxSize)
}

// horizon is the time whose entries, and all before it, are forgotten.
func (t *producerTable) horizon(nowMS int64) uint64 {
	return uint64(max(nowMS-t.duration*1000, 0))
}

func (t *producerTable) findAny(pid, iid string) (StreamID, bool) {
	el := t.producers[pid]
	if el == nil {
		return StreamID{}, false
	}
	p := el.Value.(*producer)
	pos, ok := p.at[iid]
	if !ok {
		return StreamID{}, false
	}
	return p.records[pos-p.base].ID, true
}

// find returns the entry that pid's iid became, if it is remembered.
func (t *producerTable) find(pid, iid string, nowMS int64) (StreamID, bool) {
	id, ok := t.findAny(pid, iid)
	return id, ok && id.Ms > t.horizon(nowMS)
}

// record remembers that pid's iid became entry id, in place of the entry it
// was remembered for before. A producer with too many iids loses its first.
func (t *producerTable) record(pid, iid string, id StreamID, nowMS int64) {
	horizon := t.horizon(nowMS)
	t.dropSilent(horizon)

	el := t.producers[pid]
	if el == nil {
		// The names come from the command's buffer; the table keeps its own.
		pid = strings.Clone(pid)
		el = t.recent.PushBack(&producer{pid: pid, at: map[string]int{}})
		t.producers[pid] = el
		t.bytes += idmpProducerOverhead + int64(len(pid))
	} else {
		t.recent.MoveToBack(el)
	}
	p := el.Value.(*producer)
	if pos, ok := p.at[iid]; ok {
		t.forget(p, pos-p.base)
	}
	iid = strings.Clone(iid)
	p.at[iid] = p.base + len(p.records)
	p.records = append(p.records, idmpRecord{IDMPEntry: IDMPEntry{IID: iid, ID: id}})
	p.newest = max(p.newest, id.Ms)
	t.bytes += idmpRecordOverhead + int64(len(iid))
	t.added++

	t.dropFirst(p, func(r idmpRecord) bool { return r.ID.Ms <= horizon })
	if int64(len(p.at)) > t.maxSize {
		// XIDMPRECORD can record an old entry behind newer ones; those past
		// their time must not cost an iid that still counts its place.
		for i, r := range p.records {
			if !r.replaced && r.ID.Ms <= horizon {
				t.forget(p, i)
			}
		}
		t.dropFirst(p, func(idmpRecord) bool { return int64(len(p.at)) > t.maxSize })
	}
	if len(p.at) == 0 {
		t.recent.Remove(el)
		delete(t.producers, p.pid)
		t.bytes -= idmpProducerOverhead + int64(len(p.pid))
		return
	}
	if len(p.records) > 2*len(p.at)+16 {
		p.compact()
	}
}

// forget drops the iid of record i, whose place is reclaimed later.
func (t *producerTable) forget(p *producer, i int) {
	r := &p.records[i]
	delete(p.at, r.IID)
	t.bytes -= idmpRecordOverhead + int64(len(r.IID))
	*r = idmpRecord{replaced: true}
}

// dropFirst drops p's first records for as long as drop says so, and the
// replaced ones among them.
func (t *producerTable) dropFirst(p *producer, drop func(idmpRecord) bool) {
	n := 0
	for ; n < len(p.records); n++ {
		if p.records[n].replaced {
			continue
		}
		if !drop(p.records[n]) {
			break
		}
		t.forget(p, n)
	}
	p.records = p.records[n:]
	p.base += n
}

// compact rewrites the records without the replaced ones.
func (p *producer) compact() {
	kept := make([]idmpRecord, 0, len(p.at)+1)
	for _, r := range p.records {
		if !r.replaced {
			p.at[r.IID] = len(kept)
			kept = append(kept, r)
		}
	}
	p.records, p.base = kept, 0
}

// dropSilent drops the longest silent producers that have nothing left to
// remember. Each XADD can add one producer, so dropping up to two keeps up.
func (t *producerTable) dropSilent(horizon uint64) {
	for range 2 {
		el := t.recent.Front()
		if el == nil {
			return
		}
		p := el.Value.(*producer)
		if p.newest > horizon {
			if next := el.Next(); next != nil && p.newest > next.Value.(*producer).newest {
				t.recent.MoveToBack(el)
				continue
			}
			return
		}
		t.recent.Remove(el)
		delete(t.producers, p.pid)
		t.bytes -= idmpProducerOverhead + int64(len(p.pid))
		for iid := range p.at {
			t.bytes -= idmpRecordOverhead + int64(len(iid))
		}
	}
}

// describe lists what is remembered at nowMS, the producers by name.
func (t *producerTable) describe(nowMS int64) *StreamIDMP {
	horizon := t.horizon(nowMS)
	out := &StreamIDMP{Duration: t.duration, MaxSize: t.maxSize, Added: t.added, Duplicates: t.duplicates}
	for pid, el := range t.producers {
		var entries []IDMPEntry
		for _, r := range el.Value.(*producer).records {
			if !r.replaced && r.ID.Ms > horizon {
				entries = append(entries, r.IDMPEntry)
			}
		}
		if len(entries) > 0 {
			out.Producers = append(out.Producers, IDMPProducer{PID: pid, Entries: entries})
		}
	}
	slices.SortFunc(out.Producers, func(a, b IDMPProducer) int { return strings.Compare(a.PID, b.PID) })
	return out
}

func (t *producerTable) clone() *producerTable {
	if t == nil {
		return nil
	}
	c := newProducerTable(t.duration, t.maxSize)
	c.added, c.duplicates, c.bytes = t.added, t.duplicates, t.bytes
	for el := t.recent.Front(); el != nil; el = el.Next() {
		p := *el.Value.(*producer)
		p.records = slices.Clone(p.records)
		at := make(map[string]int, len(p.at))
		for iid, pos := range p.at {
			at[iid] = pos
		}
		p.at = at
		c.producers[p.pid] = c.recent.PushBack(&p)
	}
	return c
}

// producersLocked returns the stream's table, making one if it has none.
func (v *StreamValue) producersLocked() *producerTable {
	if v.producers == nil {
		v.producers = newProducerTable(DefaultIDMPDuration, DefaultIDMPMaxSize)
	}
	return v.producers
}

// DescribeIDMPLocked describes what the stream remembers of its producers at
// nowMS, nil for a stream that uses no IDMP. The caller holds its lock.
func (v *StreamValue) DescribeIDMPLocked(nowMS int64) *StreamIDMP {
	if v.producers == nil {
		return nil
	}
	return v.producers.describe(nowMS)
}

// DescribeIDMP is DescribeIDMPLocked for a caller without the lock.
func (v *StreamValue) DescribeIDMP(nowMS int64) *StreamIDMP {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.DescribeIDMPLocked(nowMS)
}

// LoadIDMP gives a stream being loaded the memory that d describes.
func (v *StreamValue) LoadIDMP(d *StreamIDMP, nowMS int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	t := newProducerTable(d.Duration, d.MaxSize)
	for _, p := range d.Producers {
		for _, e := range p.Entries {
			t.record(p.PID, e.IID, e.ID, nowMS)
		}
	}
	t.added, t.duplicates = d.Added, d.Duplicates
	v.producers = t
	v.producerBytes.Store(t.bytes)
}

// IDMPRequest is the producer and iid of an idempotent XADD.
type IDMPRequest struct {
	PID, IID string
}

// XAddIDMP is XAddTrim for producer req.PID, unless the producer added its
// entry req.IID before: then nothing changes and that entry's ID is returned
// as a duplicate.
//
// A client leaves the ID to the stream. An ID in args is one that the master
// or the AOF gives, and it tells what the master did, which stands whatever
// this node remembers by its own clock: an ID above the last one is a new
// entry, any other the answer to a duplicate.
func (v *StreamValue) XAddIDMP(args StreamAddArgs, pairs []StreamField, trim StreamTrimArgs, nowMS uint64, req IDMPRequest) (id StreamID, trimmed int64, duplicate bool, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if args.IDGiven {
		id, duplicate = args.ID, args.ID.Compare(v.lastIDLocked()) <= 0
		if !duplicate && v.producers != nil {
			if known, ok := v.producers.findAny(req.PID, req.IID); ok && known == args.ID {
				duplicate = true
			}
		}
	} else if v.producers != nil {
		id, duplicate = v.producers.find(req.PID, req.IID, int64(nowMS))
	}
	if duplicate {
		v.producersLocked().duplicates++
		return id, 0, true, nil
	}
	entry, err := v.addEntryLocked(args, pairs, nowMS)
	if err != nil {
		return StreamID{}, 0, false, err
	}
	id = streamIDOf(entry.ID)
	t := v.producersLocked()
	t.record(req.PID, req.IID, id, int64(nowMS))
	v.producerBytes.Store(t.bytes)
	return id, v.trimLocked(trim), false, nil
}

//nolint:staticcheck // the texts clients know
var (
	errIDMPNoEntry    = errors.New("ERR No such message in stream")
	errIDMPOtherEntry = errors.New("ERR IID already exists for this producer with a different stream ID")
)

// IDMPRecord remembers that pid's iid became entry id, and reports whether
// that was news. An iid remembered for another entry is an error, unless
// replace is set: for the master's and the AOF's word, which stands.
func (v *StreamValue) IDMPRecord(pid, iid string, id StreamID, nowMS int64, replace bool) (changed bool, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.entryLocked(id) == nil {
		return false, errIDMPNoEntry
	}
	t := v.producersLocked()
	if known, ok := t.find(pid, iid, nowMS); ok {
		if known == id {
			return false, nil
		}
		if !replace {
			return false, errIDMPOtherEntry
		}
	}
	t.record(pid, iid, id, nowMS)
	v.producerBytes.Store(t.bytes)
	return true, nil
}

// ConfigureIDMP sets how long the stream remembers iids and how many of a
// producer, each left alone when 0. It reports whether that changed
// anything, which makes the stream forget all it remembers.
func (v *StreamValue) ConfigureIDMP(duration, maxSize int64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	old := v.producers
	if old == nil {
		old = newProducerTable(DefaultIDMPDuration, DefaultIDMPMaxSize)
	}
	if duration == 0 {
		duration = old.duration
	}
	if maxSize == 0 {
		maxSize = old.maxSize
	}
	if duration == old.duration && maxSize == old.maxSize {
		return false
	}
	v.producers = newProducerTable(duration, maxSize)
	v.producers.added, v.producers.duplicates = old.added, old.duplicates
	v.producerBytes.Store(0)
	return true
}

// HasEntryLocked reports whether the stream holds entry id. The caller holds
// the stream's lock.
func (v *StreamValue) HasEntryLocked(id StreamID) bool { return v.entryLocked(id) != nil }
