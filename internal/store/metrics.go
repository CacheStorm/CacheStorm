package store

import (
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type Metrics struct {
	TotalConnections  atomic.Int64
	ActiveConnections atomic.Int64
	TotalCommands     atomic.Int64
	TotalReads        atomic.Int64
	TotalWrites       atomic.Int64
	TotalHits         SpreadCount
	TotalMisses       SpreadCount
	TotalEvictions    atomic.Int64
	TotalExpirations  atomic.Int64
	ExpiredSubkeys    atomic.Int64
	// ExpiredKeysActive and ExpiredSubkeysActive are the part of the two
	// counters above the active expire cycle removed (INFO's
	// expired_keys_active and expired_subkeys_active).
	ExpiredKeysActive    atomic.Int64
	ExpiredSubkeysActive atomic.Int64
	// ExpireCycleTimeCap counts the active expire cycles that stopped at
	// their time budget and ExpireCycleNanos the time the cycles took.
	ExpireCycleTimeCap atomic.Int64
	ExpireCycleNanos   atomic.Int64
	TotalErrors        atomic.Int64
	TotalBytesIn       atomic.Int64
	TotalBytesOut      atomic.Int64
	// ReadEvents and WriteEvents count the socket reads and writes that
	// moved data, INFO's total_reads_processed and total_writes_processed.
	ReadEvents  atomic.Int64
	WriteEvents atomic.Int64
	StartTime   time.Time
	// commands maps a command name to its statistics. The map is never
	// modified once published: a new command copies it under mu, so the
	// per-command path reads it without a lock.
	commands atomic.Pointer[map[string]*commandStat]
	mu       sync.RWMutex
}

type commandStat struct {
	count   atomic.Int64
	latency *LatencyTracker
}

type LatencyTracker struct {
	Count   atomic.Int64
	Total   atomic.Int64
	Min     atomic.Int64
	Max     atomic.Int64
	Buckets []atomic.Int64
}

// latencyBucketNs is the width of a LatencyTracker bucket.
const latencyBucketNs = 1_000_000

func NewLatencyTracker() *LatencyTracker {
	lt := &LatencyTracker{
		Buckets: make([]atomic.Int64, 16),
	}
	lt.Min.Store(int64(^uint64(0) >> 1))
	return lt
}

func (lt *LatencyTracker) Record(latencyNs int64) {
	lt.recordN(1, latencyNs, latencyNs, latencyNs)
}

// recordN counts n latencies that all fall in one bucket.
func (lt *LatencyTracker) recordN(n, total, shortest, longest int64) {
	lt.Count.Add(n)
	lt.Total.Add(total)

	for {
		current := lt.Min.Load()
		if shortest >= current || lt.Min.CompareAndSwap(current, shortest) {
			break
		}
	}

	for {
		current := lt.Max.Load()
		if longest <= current || lt.Max.CompareAndSwap(current, longest) {
			break
		}
	}

	lt.Buckets[min(longest/latencyBucketNs, 15)].Add(n)
}

func (lt *LatencyTracker) Stats() map[string]interface{} {
	count := lt.Count.Load()
	if count == 0 {
		return map[string]interface{}{
			"count": int64(0),
			"avg":   int64(0),
			"min":   int64(0),
			"max":   int64(0),
		}
	}

	buckets := make(map[string]int64)
	bucketLabels := []string{"0-1ms", "1-2ms", "2-3ms", "3-4ms", "4-5ms", "5-6ms", "6-7ms", "7-8ms",
		"8-9ms", "9-10ms", "10-11ms", "11-12ms", "12-13ms", "13-14ms", "14-15ms", "15ms+"}
	for i, label := range bucketLabels {
		buckets[label] = lt.Buckets[i].Load()
	}

	return map[string]interface{}{
		"count":   count,
		"avg":     lt.Total.Load() / count,
		"min":     lt.Min.Load(),
		"max":     lt.Max.Load(),
		"buckets": buckets,
	}
}

func NewMetrics() *Metrics {
	m := &Metrics{StartTime: time.Now()}
	m.commands.Store(&map[string]*commandStat{})
	return m
}

func (m *Metrics) RecordConnection() {
	m.TotalConnections.Add(1)
	m.ActiveConnections.Add(1)
}

func (m *Metrics) RecordDisconnection() {
	m.ActiveConnections.Add(-1)
}

func (m *Metrics) RecordCommand(cmd string, latencyNs int64) {
	m.TotalCommands.Add(1)
	st := (*m.commands.Load())[cmd]
	if st == nil {
		st = m.addCommand(cmd)
	}
	st.count.Add(1)
	st.latency.Record(latencyNs)
}

// CommandSlot remembers one command's statistics entry for a caller that
// records the same command repeatedly, such as a connection running a
// pipeline. It is not safe for concurrent use.
type CommandSlot struct {
	name string
	all  *map[string]*commandStat
	st   *commandStat
}

// RecordCommandIn is RecordCommand, looking the command up only when it is
// not the one slot last recorded or the statistics were reset since.
func (m *Metrics) RecordCommandIn(slot *CommandSlot, cmd string, latencyNs int64) {
	st := m.statIn(slot, cmd)
	m.TotalCommands.Add(1)
	st.count.Add(1)
	st.latency.Record(latencyNs)
}

// CommandTally counts runs of one command until RecordTally adds them to the
// shared statistics. It is not safe for concurrent use.
type CommandTally struct {
	n, total, shortest, longest int64
}

// Add counts a run, or reports false when it took so long that it has to be
// recorded on its own.
func (t *CommandTally) Add(latencyNs int64) bool {
	if latencyNs < 0 || latencyNs >= latencyBucketNs {
		return false
	}
	if t.n == 0 || latencyNs < t.shortest {
		t.shortest = latencyNs
	}
	t.longest = max(t.longest, latencyNs)
	t.n++
	t.total += latencyNs
	return true
}

// RecordTally records the runs of cmd counted in t and empties it. It
// returns how many there were.
func (m *Metrics) RecordTally(slot *CommandSlot, cmd string, write bool, t *CommandTally) int64 {
	n := t.n
	if n == 0 {
		return 0
	}
	st := m.statIn(slot, cmd)
	m.TotalCommands.Add(n)
	st.count.Add(n)
	st.latency.recordN(n, t.total, t.shortest, t.longest)
	if write {
		m.TotalWrites.Add(n)
	} else {
		m.TotalReads.Add(n)
	}
	*t = CommandTally{}
	return n
}

func (m *Metrics) statIn(slot *CommandSlot, cmd string) *commandStat {
	all := m.commands.Load()
	if slot.st == nil || slot.all != all || slot.name != cmd {
		st := (*all)[cmd]
		if st == nil {
			st = m.addCommand(cmd)
		}
		*slot = CommandSlot{name: cmd, all: all, st: st}
	}
	return slot.st
}

func (m *Metrics) addCommand(cmd string) *commandStat {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := *m.commands.Load()
	if st := cur[cmd]; st != nil {
		return st
	}
	next := make(map[string]*commandStat, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	st := &commandStat{latency: NewLatencyTracker()}
	next[cmd] = st
	m.commands.Store(&next)
	return st
}

func (m *Metrics) RecordRead() {
	m.TotalReads.Add(1)
}

func (m *Metrics) RecordWrite() {
	m.TotalWrites.Add(1)
}

// RecordHit counts a lookup that found its key in shard.
func (m *Metrics) RecordHit(shard uint32) {
	m.TotalHits.Add(shard, 1)
}

// RecordMiss counts a lookup that did not find its key in shard.
func (m *Metrics) RecordMiss(shard uint32) {
	m.TotalMisses.Add(shard, 1)
}

func (m *Metrics) RecordEviction() {
	m.TotalEvictions.Add(1)
}

func (m *Metrics) RecordExpiration() {
	m.TotalExpirations.Add(1)
}

// RecordHashFieldsExpired counts hash fields removed by field expiry
// (INFO's expired_subkeys).
func (m *Metrics) RecordHashFieldsExpired(n int64) {
	m.ExpiredSubkeys.Add(n)
}

func (m *Metrics) RecordError() {
	m.TotalErrors.Add(1)
}

func (m *Metrics) RecordBytesIn(n int64) {
	m.ReadEvents.Add(1)
	m.TotalBytesIn.Add(n)
}

func (m *Metrics) RecordBytesOut(n int64) {
	m.WriteEvents.Add(1)
	m.TotalBytesOut.Add(n)
}

// Uptime returns the time since the last reset.
//
// StartTime is a plain time.Time -- a multi-word struct -- so it must be read
// under m.mu: Metrics.Reset writes it under the lock, and any caller reading the
// field directly (as cmdHEALTHCHECK did) races that write.
func (m *Metrics) Uptime() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Since(m.StartTime)
}

func (m *Metrics) Snapshot() map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	cmdStats := make(map[string]interface{})
	for cmd, st := range *m.commands.Load() {
		cmdStats[cmd] = map[string]interface{}{
			"count":   st.count.Load(),
			"latency": st.latency.Stats(),
		}
	}

	hitRate := float64(0)
	total := m.TotalHits.Load() + m.TotalMisses.Load()
	if total > 0 {
		hitRate = float64(m.TotalHits.Load()) / float64(total) * 100
	}

	uptime := time.Since(m.StartTime)

	return map[string]interface{}{
		"uptime_seconds":     int64(uptime.Seconds()),
		"total_connections":  m.TotalConnections.Load(),
		"active_connections": m.ActiveConnections.Load(),
		"total_commands":     m.TotalCommands.Load(),
		"total_reads":        m.TotalReads.Load(),
		"total_writes":       m.TotalWrites.Load(),
		"total_hits":         m.TotalHits.Load(),
		"total_misses":       m.TotalMisses.Load(),
		"hit_rate":           hitRate,
		"total_errors":       m.TotalErrors.Load(),
		"bytes_in":           m.TotalBytesIn.Load(),
		"bytes_out":          m.TotalBytesOut.Load(),
		"commands_per_sec":   float64(m.TotalCommands.Load()) / uptime.Seconds(),
		"command_stats":      cmdStats,
	}
}

func (m *Metrics) Reset() {
	m.TotalConnections.Store(0)
	m.TotalCommands.Store(0)
	m.TotalReads.Store(0)
	m.ReadEvents.Store(0)
	m.WriteEvents.Store(0)
	m.TotalWrites.Store(0)
	m.TotalHits.Reset()
	m.TotalMisses.Reset()
	m.TotalEvictions.Store(0)
	m.TotalExpirations.Store(0)
	m.ExpiredSubkeys.Store(0)
	m.ExpiredKeysActive.Store(0)
	m.ExpiredSubkeysActive.Store(0)
	m.ExpireCycleTimeCap.Store(0)
	m.ExpireCycleNanos.Store(0)
	m.TotalErrors.Store(0)
	m.TotalBytesIn.Store(0)
	m.TotalBytesOut.Store(0)

	m.mu.Lock()
	m.StartTime = time.Now()
	m.commands.Store(&map[string]*commandStat{})
	m.mu.Unlock()
}

func (m *Metrics) GetCommandStats(cmd string) map[string]interface{} {
	st := (*m.commands.Load())[cmd]
	if st == nil {
		return nil
	}
	return map[string]interface{}{
		"count":   st.count.Load(),
		"latency": st.latency.Stats(),
	}
}

type SlowLog struct {
	Entries   []SlowLogEntry
	MaxSize   int
	mu        sync.RWMutex
	sequence  atomic.Int64
	threshold time.Duration
	enabled   bool
	// from is threshold while enabled and never reached otherwise: every
	// command reads it, and only a slow one takes mu.
	from atomic.Int64
	// slowlog-entry-max-argc and slowlog-entry-max-string-len; 0 is the
	// default.
	maxArgc, maxString atomic.Int64
	// offCPUOff is off-cpu-tracking turned off.
	offCPUOff atomic.Bool
	cpu       cpuSamples
}

type SlowLogEntry struct {
	ID         int64
	Timestamp  time.Time
	Duration   time.Duration
	Command    string
	Args       [][]byte
	ClientIP   string
	ClientName string
	// Argc is how many arguments the command had, its name included,
	// before the entry kept at most slowlog-entry-max-argc of them.
	Argc int64
	// CPU is the upper bound Redis 8.10 reports on the command's CPU time,
	// 0 when it was not measured.
	CPU time.Duration
}

// defaultSlowLogThreshold matches the shipped slowlog config default and the
// historical SLOWLOG.CONFIG default.
const defaultSlowLogThreshold = 10 * time.Millisecond

func NewSlowLog(maxSize int) *SlowLog {
	if maxSize <= 0 {
		maxSize = 128
	}
	sl := &SlowLog{
		Entries:   make([]SlowLogEntry, 0, maxSize),
		MaxSize:   maxSize,
		threshold: defaultSlowLogThreshold,
		enabled:   true,
	}
	sl.setFromLocked()
	return sl
}

// Add records a slow-log entry unconditionally.
func (sl *SlowLog) Add(duration time.Duration, cmd string, args [][]byte, clientIP string) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.addLocked(duration, cmd, args, clientIP, "", 0)
}

// AddIfSlow records the command only when recording is enabled and its
// duration reached the configured threshold, and reports whether it did.
// Safe for concurrent use.
func (sl *SlowLog) AddIfSlow(duration time.Duration, cmd string, args [][]byte, clientIP, clientName string) bool {
	return sl.AddRunIfSlow(duration, cmd, args, clientIP, clientName, false)
}

// AddRunIfSlow is AddIfSlow for a command a client ran: duration is the
// time it ran, without the time it was blocked waiting for data (blocked
// says it was), as Redis times it, and its CPU time is measured unless it
// blocked.
func (sl *SlowLog) AddRunIfSlow(duration time.Duration, cmd string, args [][]byte, clientIP, clientName string, blocked bool) bool {
	if int64(duration) < sl.from.Load() {
		return false
	}
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if !sl.enabled || duration < sl.threshold {
		return false
	}
	var cpu time.Duration
	if !blocked && !sl.offCPUOff.Load() {
		cpu = sl.cpu.measure(duration)
	}
	sl.addLocked(duration, cmd, args, clientIP, clientName, cpu)
	return true
}

// SetOffCPUTracking sets off-cpu-tracking: whether slow commands' CPU
// time is measured.
func (sl *SlowLog) SetOffCPUTracking(on bool) { sl.offCPUOff.Store(!on) }

// SampleCPU takes a CPU sample a slow command's time can be measured
// against; the server calls it periodically.
func (sl *SlowLog) SampleCPU() { sl.cpu.sample() }

// OffCPUEvents is how many logged commands spent at least 10 ms off the
// CPU, as INFO's slow_command_off_cpu_events counts them.
func (sl *SlowLog) OffCPUEvents() int64 { return sl.cpu.offEvents.Load() }

// ResetOffCPUEvents zeroes OffCPUEvents, as CONFIG RESETSTAT does.
func (sl *SlowLog) ResetOffCPUEvents() { sl.cpu.offEvents.Store(0) }

// SetThreshold sets the minimum command duration AddIfSlow records.
func (sl *SlowLog) SetThreshold(threshold time.Duration) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.threshold = threshold
	sl.setFromLocked()
}

func (sl *SlowLog) setFromLocked() {
	from := int64(math.MaxInt64)
	if sl.enabled {
		from = int64(sl.threshold)
	}
	sl.from.Store(from)
}

// SetEnabled toggles slow-log recording.
func (sl *SlowLog) SetEnabled(enabled bool) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.enabled = enabled
	sl.setFromLocked()
}

// SetMaxSize changes how many entries the recorder retains, trimming the
// oldest immediately so the new cap takes effect at once. CONFIG SET
// slowlog-max-len uses this; without it the runtime cap could only be applied
// to an object the request path never read.
func (sl *SlowLog) SetMaxSize(n int) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if n <= 0 {
		n = 1
	}
	sl.MaxSize = n
	if len(sl.Entries) > n {
		sl.Entries = sl.Entries[len(sl.Entries)-n:]
	}
}

// By default Redis keeps at most 32 words of a slow command (the command
// name included) and 128 bytes of each, so one slow command with huge
// arguments cannot make the log hold copies of them; slowlog-entry-max-argc
// and slowlog-entry-max-string-len change the limits.
const (
	slowLogMaxArgc   = 32
	slowLogMaxString = 128
)

// SetEntryLimits sets slowlog-entry-max-argc and
// slowlog-entry-max-string-len for the entries logged from now on.
func (sl *SlowLog) SetEntryLimits(maxArgc, maxString int64) {
	sl.maxArgc.Store(maxArgc)
	sl.maxString.Store(maxString)
}

// slowLogArgs copies cmd and args, the arguments after the command name,
// trimmed to the entry limits: the last word kept tells how many are left
// out, and the end of a long one how many bytes.
func (sl *SlowLog) slowLogArgs(cmd string, args [][]byte) (string, [][]byte) {
	maxArgc, maxString := sl.maxArgc.Load(), sl.maxString.Load()
	if maxArgc == 0 {
		maxArgc = slowLogMaxArgc
	}
	if maxString == 0 {
		maxString = slowLogMaxString
	}
	trim := func(a []byte) []byte {
		if int64(len(a)) > maxString {
			return fmt.Appendf(slices.Clone(a[:maxString]), "... (%d more bytes)", int64(len(a))-maxString)
		}
		return slices.Clone(a)
	}
	if int64(len(cmd)) > maxString {
		cmd = string(trim([]byte(cmd)))
	}
	argc := int64(len(args)) + 1
	kept := int64(len(args))
	if argc > maxArgc {
		kept = maxArgc - 1
	}
	out := make([][]byte, kept)
	for i := range out {
		if argc > maxArgc && int64(i) == kept-1 {
			out[i] = fmt.Appendf(nil, "... (%d more arguments)", argc-maxArgc+1)
			continue
		}
		out[i] = trim(args[i])
	}
	return cmd, out
}

func (sl *SlowLog) addLocked(duration time.Duration, cmd string, args [][]byte, clientIP, clientName string, cpu time.Duration) {
	argc := int64(len(args) + 1)
	cmd, args = sl.slowLogArgs(cmd, args)
	entry := SlowLogEntry{
		Argc:       argc,
		CPU:        cpu,
		ID:         sl.sequence.Add(1),
		Timestamp:  time.Now(),
		Duration:   duration,
		Command:    cmd,
		Args:       args,
		ClientIP:   clientIP,
		ClientName: clientName,
	}

	sl.Entries = append(sl.Entries, entry)

	if len(sl.Entries) > sl.MaxSize {
		sl.Entries = sl.Entries[len(sl.Entries)-sl.MaxSize:]
	}
}

func (sl *SlowLog) Get(n int) []SlowLogEntry {
	sl.mu.RLock()
	defer sl.mu.RUnlock()

	if n <= 0 || n > len(sl.Entries) {
		n = len(sl.Entries)
	}

	result := make([]SlowLogEntry, n)
	copy(result, sl.Entries[len(sl.Entries)-n:])
	for i := range result {
		result[i].Args = slices.Clone(result[i].Args)
		for j := range result[i].Args {
			result[i].Args[j] = slices.Clone(result[i].Args[j])
		}
	}
	for i, j := 0, len(result)-1; i < j; i, j = i+1, j-1 {
		result[i], result[j] = result[j], result[i]
	}
	return result
}

func (sl *SlowLog) Clear() {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.Entries = sl.Entries[:0]
}

func (sl *SlowLog) Len() int {
	sl.mu.RLock()
	defer sl.mu.RUnlock()
	return len(sl.Entries)
}

var GlobalMetrics = NewMetrics()
var GlobalSlowLog = NewSlowLog(128)
