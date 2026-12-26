package persistence

import (
	"encoding/binary"
	"math"
	"slices"
	"time"

	"github.com/cachestorm/cachestorm/internal/store"
)

// A series is saved as Redis 8 saves one, so that files, full syncs and DUMP
// payloads go both ways. Versions 0 to 9 of the layout are read and
// version 8, which Redis 8.2 and later load, is written.
var rdbModuleTimeSeries = rdbModuleID("TSDB-TYPE", tsEncVer)

// The versions that changed the layout.
const (
	tsEncUncompressed = 1 // the kind of chunks is saved
	tsEncSize         = 2 // chunks are saved whole, their size in bytes
	tsEncResetDupPol  = 3 // the duplicate policy; a flag with single values
	tsEncOverflow     = 4 // a flag with averages
	tsEncAlignment    = 6 // the alignment of rules
	tsEncLastAggEmpty = 7 // the flag with single values is gone, but for first
	tsEncVer          = 8 // IGNORE
	tsEncNaN          = 9 // whether a rule's open bucket has a number

	tsOptUncompressed  = 1
	tsOptCompressedGor = 2
)

// tsAggTypes are the aggregations by the number they are saved as.
var tsAggTypes = []string{"", "min", "max", "sum", "avg", "count", "first", "last", "range", "std.p", "std.s", "var.p", "var.s", "twa", "countnan", "countall"}

// tsDupPolicies are the duplicate policies by the number they are saved as.
var tsDupPolicies = []string{store.TSNoPolicy, "BLOCK", "LAST", "FIRST", "MIN", "MAX", "SUM"}

func tsAggType(agg string) uint64 { return uint64(max(slices.Index(tsAggTypes, agg), 0)) }

// maxTSRetentionMillis is the longest retention a duration holds.
const maxTSRetentionMillis = math.MaxInt64 / int64(time.Millisecond)

// appendRedisTimeSeries writes the series named key. Its source and rules
// name other keys: crossRefs is false in a DUMP payload, which has neither.
func appendRedisTimeSeries(w *moduleWriter, key string, v *store.TimeSeriesValue, crossRefs bool, encver uint64) {
	v.RLock()
	defer v.RUnlock()
	info := v.Info()
	last, _ := v.Last()
	source, rules := v.SourceKey, v.Rules
	if !crossRefs {
		source, rules = "", nil
	}

	w.text(key)
	w.sint(v.Retention.Milliseconds())
	w.sint(info.ChunkSize)
	if v.Uncompressed {
		w.uint(tsOptUncompressed)
	} else {
		w.uint(tsOptCompressedGor)
	}
	w.sint(last.Timestamp)
	w.double(store.TSCanonical(last.Value))
	w.uint(uint64(len(v.Samples)))
	policy := slices.Index(tsDupPolicies, v.DuplicatePolicy)
	if policy < 0 {
		policy = 1
	}
	w.uint(uint64(policy))
	w.uint(tsBool(source != ""))
	if source != "" {
		w.text(source)
	}
	w.sint(v.IgnoreMaxTimeDiff)
	w.double(v.IgnoreMaxValDiff)

	labels := v.LabelList()
	w.uint(uint64(len(labels)))
	for _, l := range labels {
		w.text(l[0])
		w.text(l[1])
	}

	w.uint(uint64(len(rules)))
	for i := range rules {
		r := &rules[i]
		w.text(r.Dest)
		w.sint(r.Bucket)
		w.sint(r.Align)
		w.uint(tsAggType(r.Aggregation))
		if r.Started {
			w.sint(r.Start)
		} else {
			w.uint(math.MaxUint64)
		}
		if encver >= tsEncNaN {
			w.uint(tsBool(r.Open.Count > 0))
		}
		appendTSOpenBucket(w, r)
	}
	appendTSChunks(w, v)
}

func tsBool(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// appendTSOpenBucket writes the aggregate of a rule's open bucket, in the
// fields Redis keeps for its aggregation.
func appendTSOpenBucket(w *moduleWriter, r *store.TSRule) {
	t := &r.Open
	switch r.Aggregation {
	case "min", "max", "range":
		// Each keeps the one it is after; the other stays as it began.
		low, high := t.Extremes()
		switch r.Aggregation {
		case "min":
			high = -math.MaxFloat64
		case "max":
			low = math.MaxFloat64
		}
		w.double(high)
		w.double(low)
	case "sum":
		w.double(t.Sum)
	case "count", "countnan", "countall":
		w.double(float64(t.Count))
	case "last":
		if !r.Started {
			w.double(math.NaN())
			break
		}
		w.double(t.Value)
	case "first":
		w.double(t.Value)
		w.uint(tsBool(t.Count == 0))
	case "avg":
		w.double(t.Sum)
		w.double(float64(t.Count))
		w.uint(tsBool(t.Averaged))
	case "std.p", "std.s", "var.p", "var.s":
		w.double(t.Sum)
		w.double(t.Squares)
		w.uint(t.Count)
	case "twa":
		var start, end, from, to int64
		if r.Started {
			start, end = r.Start, r.OpenEnd()
		}
		if t.Count > 0 {
			from, to = t.Line.From, t.Line.To
		}
		w.double(t.Line.Area)
		w.uint(uint64(t.Line.At))
		w.double(t.Line.Value)
		w.uint(uint64(start))
		w.uint(uint64(end))
		w.uint(uint64(from))
		w.uint(uint64(to))
		w.uint(tsBool(!t.Line.Follows))
		w.uint(t.Count)
		w.uint(0) // samples come in the order of time
	}
}

// appendTSChunks writes the samples in the chunks the series has.
func appendTSChunks(w *moduleWriter, v *store.TimeSeriesValue) {
	chunks := v.Chunks()
	w.uint(uint64(len(chunks)))
	for _, c := range chunks {
		data := make([]byte, 0, c.Size)
		if p := c.Packed; p != nil {
			w.sint(c.Size)
			w.uint(uint64(p.Count))
			w.uint(p.Bits)
			w.uint(math.Float64bits(p.First.Value))
			w.sint(p.First.Timestamp)
			w.sint(p.Last.Timestamp)
			w.sint(p.Step)
			w.uint(math.Float64bits(p.Last.Value))
			w.uint(uint64(p.Lead))
			w.uint(uint64(p.Trail))
			for _, word := range p.Words {
				data = binary.LittleEndian.AppendUint64(data, word)
			}
		} else {
			var first int64
			if len(c.Samples) > 0 {
				first = c.Samples[0].Timestamp
			}
			w.sint(first)
			w.uint(uint64(len(c.Samples)))
			w.sint(c.Size)
			for _, s := range c.Samples {
				data = binary.LittleEndian.AppendUint64(data, uint64(s.Timestamp))
				data = binary.LittleEndian.AppendUint64(data, math.Float64bits(store.TSCanonical(s.Value)))
			}
		}
		w.text(string(data[:c.Size]))
	}
}

// text writes a string as short as an RDB file can have it.
func (w *moduleWriter) text(s string) {
	w.out = appendRDBRawString(appendDumpLength(w.out, rdbModuleOpcodeStr), s)
}

// moduleString reads a module string item into a string of its own.
func (d *dumpDecoder) moduleString() string { return string(d.moduleBuffer()) }

// moduleTime reads a time or a duration, which is not negative.
func (d *dumpDecoder) moduleTime() int64 {
	n := d.moduleUint()
	if n > math.MaxInt64 {
		d.err = ErrDumpFormat
		return 0
	}
	return int64(n)
}

// timeSeries reads a series in version encver of the layout.
func (d *dumpDecoder) timeSeries(encver uint64) store.Value {
	if encver > tsEncNaN {
		d.err = ErrDumpFormat
		return nil
	}
	d.moduleBuffer() // the key it had
	v := store.NewTimeSeriesValue(time.Duration(min(d.moduleUint(), uint64(maxTSRetentionMillis))) * time.Millisecond)
	size := d.moduleUint()
	if encver < tsEncSize {
		size *= tsPlainSample // it was a number of samples
	}
	v.Uncompressed = true
	if encver >= tsEncUncompressed {
		v.Uncompressed = d.moduleUint()&tsOptUncompressed != 0
	}
	if d.err != nil || size == 0 || size%8 != 0 || size > math.MaxInt32 {
		d.err = ErrDumpFormat
		return nil
	}
	v.ChunkSize = int64(size)

	if encver >= tsEncSize {
		// The last sample and the number of samples: the chunks tell.
		d.moduleUint()
		d.moduleDouble()
		d.moduleUint()
	}
	v.DuplicatePolicy = store.TSNoPolicy
	if encver >= tsEncResetDupPol {
		policy := d.moduleUint()
		if policy >= uint64(len(tsDupPolicies)) {
			d.err = ErrDumpFormat
			return nil
		}
		v.DuplicatePolicy = tsDupPolicies[policy]
	}
	if encver >= tsEncSize && d.moduleUint() != 0 {
		v.SourceKey = d.moduleString()
	}
	if encver >= tsEncVer {
		v.IgnoreMaxTimeDiff = d.moduleTime()
		v.IgnoreMaxValDiff = d.moduleDouble()
	}

	var names, values []string
	for n := d.moduleUint(); n > 0 && d.err == nil; n-- {
		names = append(names, d.moduleString())
		values = append(values, d.moduleString())
	}
	v.SetLabels(names, values)

	for n := d.moduleUint(); n > 0 && d.err == nil; n-- {
		v.Rules = append(v.Rules, d.tsRule(encver))
	}
	// Redis puts the rule it loads before those it has.
	slices.Reverse(v.Rules)

	if encver < tsEncSize {
		for n := d.moduleUint(); n > 0 && d.err == nil; n-- {
			at := d.moduleTime()
			v.UpsertSample(at, d.moduleDouble())
		}
	} else {
		for n := d.moduleUint(); n > 0 && d.err == nil; n-- {
			d.tsChunk(v)
		}
	}
	if d.err != nil {
		return nil
	}
	return v
}

func (d *dumpDecoder) tsRule(encver uint64) store.TSRule {
	r := store.TSRule{Dest: d.moduleString(), Bucket: d.moduleTime()}
	if encver >= tsEncAlignment {
		r.Align = int64(d.moduleUint())
	}
	agg, start := d.moduleUint(), d.moduleUint()
	if agg == 0 || agg >= uint64(len(tsAggTypes)) || r.Bucket == 0 {
		d.err = ErrDumpFormat
		return r
	}
	r.Aggregation = tsAggTypes[agg]
	if start != math.MaxUint64 {
		r.Started, r.Start = true, int64(start)
	}
	filled := r.Started
	if encver >= tsEncNaN {
		filled = d.moduleUint() != 0 && filled
	}
	r.Open = d.tsOpenBucket(r.Aggregation, encver, filled)
	return r
}

const tsPlainSample = 16 // the bytes of a sample not compressed

// tsChunk reads a chunk and gives its samples to the series.
func (d *dumpDecoder) tsChunk(v *store.TimeSeriesValue) {
	if v.Uncompressed {
		d.moduleTime() // its first timestamp
		count, size := d.moduleUint(), d.moduleUint()
		data := d.moduleBuffer()
		if d.err != nil || size != uint64(len(data)) || count > size/tsPlainSample {
			d.err = ErrDumpFormat
			return
		}
		samples := make([]store.TimeSeriesSample, count)
		for i := range samples {
			at := binary.LittleEndian.Uint64(data[i*tsPlainSample:])
			if at > math.MaxInt64 {
				d.err = ErrDumpFormat
				return
			}
			samples[i] = store.TimeSeriesSample{Timestamp: int64(at),
				Value: math.Float64frombits(binary.LittleEndian.Uint64(data[i*tsPlainSample+8:]))}
		}
		v.AddChunk(samples, int64(size), count*tsPlainSample*8)
		return
	}

	size, count := d.moduleUint(), d.moduleUint()
	p := store.TSPacked{Bits: d.moduleUint()}
	p.First.Value = math.Float64frombits(d.moduleUint())
	p.First.Timestamp = d.moduleTime()
	for range 5 {
		d.moduleUint() // the last sample and window, for appending to it
	}
	data := d.moduleBuffer()
	if d.err != nil || size != uint64(len(data)) || size%8 != 0 || count > p.Bits/2+1 {
		d.err = ErrDumpFormat
		return
	}
	p.Count = int(count)
	p.Words = make([]uint64, size/8)
	for i := range p.Words {
		p.Words[i] = binary.LittleEndian.Uint64(data[i*8:])
	}
	samples, err := p.Samples()
	if err != nil {
		d.err = ErrDumpFormat
		return
	}
	v.AddChunk(samples, int64(size), p.Bits)
}

// tsOpenBucket reads the aggregate of a rule's open bucket. Most say nothing
// of the number of samples: filled tells whether there were any.
func (d *dumpDecoder) tsOpenBucket(agg string, encver uint64, filled bool) store.TSTally {
	var t store.TSTally
	if filled {
		t.Count = 1
	}
	switch agg {
	case "min", "max", "range":
		t.High, t.Low = d.moduleDouble(), d.moduleDouble()
		if encver < tsEncAlignment {
			d.moduleBuffer()
		}
		if t.High == -math.MaxFloat64 && t.Low == math.MaxFloat64 {
			t = store.TSTally{}
		}
	case "sum", "count", "last", "countnan", "countall":
		v := d.moduleDouble()
		switch agg {
		case "sum":
			t.Sum = v
		case "last":
			t.Value = v
		default:
			t.Count = tsCount(v)
		}
		if encver >= tsEncResetDupPol && encver < tsEncLastAggEmpty {
			d.moduleUint()
		}
	case "first":
		t.Value = d.moduleDouble()
		if encver >= tsEncResetDupPol && d.moduleUint() != 0 {
			t.Count = 0
		}
	case "avg":
		t.Sum, t.Count = d.moduleDouble(), tsCount(d.moduleDouble())
		if encver >= tsEncOverflow {
			t.Averaged = d.moduleUint() != 0
		}
	case "std.p", "std.s", "var.p", "var.s":
		t.Sum, t.Squares, t.Count = d.moduleDouble(), d.moduleDouble(), d.moduleUint()
	case "twa":
		t.Line.Area = d.moduleDouble()
		t.Line.At = int64(d.moduleUint())
		t.Line.Value = d.moduleDouble()
		start := int64(d.moduleUint())
		d.moduleUint() // its end
		t.Line.From, t.Line.To = int64(d.moduleUint()), int64(d.moduleUint())
		t.Line.Follows = d.moduleUint() == 0
		t.Count = d.moduleUint()
		d.moduleUint() // the direction
		if t.Count == 0 && t.Line.Follows {
			t.Line.From, t.Line.To = start, start
		}
	}
	return t
}

// tsCount is a number of samples saved as a double.
func tsCount(f float64) uint64 {
	if !(f >= 0 && f < 1<<63) {
		return 0
	}
	return uint64(f)
}

// appendTimeSeriesValue appends a series as Redis 8 saves a TSDB-TYPE
// value: the module value's type, id, data and EOF opcode.
func appendTimeSeriesValue(out []byte, key string, v *store.TimeSeriesValue, crossRefs bool) []byte {
	encver := uint64(tsEncVer)
	if crossRefs {
		v.RLock()
		for i := range v.Rules {
			r := &v.Rules[i]
			if r.Started && r.Open.Count == 0 && (r.Aggregation == "sum" || r.Aggregation == "last") {
				encver = tsEncNaN
				break
			}
		}
		v.RUnlock()
	}
	w := &moduleWriter{out: append(out, rdbTypeModule2)}
	w.out = appendDumpLength(w.out, rdbModuleID("TSDB-TYPE", encver))
	appendRedisTimeSeries(w, key, v, crossRefs, encver)
	return appendDumpLength(w.out, rdbModuleOpcodeEOF)
}

// encodeTimeSeriesRestore is a RESTORE payload of a series that keeps its
// source key and rules: the AOF rewrite restores series from it.
func encodeTimeSeriesRestore(key string, v *store.TimeSeriesValue) []byte {
	out := appendTimeSeriesValue(nil, key, v, true)
	out = binary.LittleEndian.AppendUint16(out, 11)
	return binary.LittleEndian.AppendUint64(out, rdbChecksum(0, out))
}

// legacyTimeSeries is a series as older CacheStorm versions saved it (gob,
// module type CStorm-TS): rules kept their open bucket's samples, and the
// last sample of the bucket before it.
type legacyTimeSeries struct {
	Samples           []store.TimeSeriesSample
	Labels            map[string]string
	LabelKeys         []string
	Retention         time.Duration
	DuplicatePolicy   string
	ChunkSize         int64
	Uncompressed      bool
	IgnoreMaxTimeDiff int64
	IgnoreMaxValDiff  float64
	Rules             []struct {
		Dest        string
		Aggregation string
		Bucket      int64
		Align       int64
		Open        []store.TimeSeriesSample
		Prev        *store.TimeSeriesSample
	}
	SourceKey string
}

// value converts the series, aggregating each rule's open samples.
func (l *legacyTimeSeries) value() *store.TimeSeriesValue {
	v := store.NewTimeSeriesValue(l.Retention)
	v.Samples = append(v.Samples, l.Samples...)
	if l.Labels != nil {
		v.Labels = l.Labels
	}
	v.LabelKeys = l.LabelKeys
	v.DuplicatePolicy, v.ChunkSize, v.Uncompressed = l.DuplicatePolicy, l.ChunkSize, l.Uncompressed
	v.IgnoreMaxTimeDiff, v.IgnoreMaxValDiff, v.SourceKey = l.IgnoreMaxTimeDiff, l.IgnoreMaxValDiff, l.SourceKey
	for _, lr := range l.Rules {
		r := store.TSRule{Dest: lr.Dest, Aggregation: lr.Aggregation, Bucket: lr.Bucket, Align: lr.Align}
		if len(lr.Open) > 0 && r.Bucket > 0 {
			if lr.Prev != nil {
				r.Feed(lr.Prev.Timestamp, lr.Prev.Value)
			}
			for _, s := range lr.Open {
				r.Feed(s.Timestamp, s.Value)
			}
		}
		v.Rules = append(v.Rules, r)
	}
	return v
}
