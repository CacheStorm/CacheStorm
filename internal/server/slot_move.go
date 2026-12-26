package server

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/logger"
)

// Moving slots between two masters in one step (CLUSTER MIGRATION).
//
// The node that is to have the slots imports them (slot_import.go) from the
// one that has them, which exports them (slot_export.go). They talk over two
// connections, with the commands of CLUSTER SYNCSLOTS as Redis defines them, so
// that nodes of different versions understand each other:
//
//	importer                          exporter
//	SYNC <task> <slots>          ->
//	                             <-   +RDBCHANNELSYNCSLOTS
//	RDBCHANNEL <task> (2nd conn) ->
//	                             <-   +SLOTSSNAPSHOT, the keys, SNAPSHOT-EOF
//	                             <-   the writes to the keys sent (1st conn)
//	ACK <state> <bytes applied>  ->
//	                             <-   STREAM-EOF, with writes on hold
//	owns the slots, tells the cluster
//	                                  hears of it, lets writes go on (they get
//	                                  MOVED), deletes the keys
//
// A slotMover keeps the moves this node takes part in. Its lock comes after the
// write gate: whoever has it must not wait for the gate.

// The states of a move, as CLUSTER MIGRATION STATUS names them.
const (
	moveNone      = "none"
	moveFailed    = "failed"
	moveCanceled  = "canceled"
	moveCompleted = "completed"

	importConnecting    = "connecting"
	importAuth          = "auth-reply"
	importHandshake     = "handshake-reply"
	importAskAgain      = "send-syncslots"
	importSync          = "syncslots-reply"
	importOpenChannel   = "init-rdbchannel"
	importSnapshot      = "accumulate-buffer"
	importCatchUp       = "streaming-buffer"
	importWaitEnd       = "wait-stream-eof"
	importTakeOver      = "takeover"
	exportWaitChannel   = "wait-rdbchannel"
	exportSnapshot      = "send-bulk-and-stream"
	exportStream        = "send-stream"
	exportPausing       = "handoff-prep"
	exportHandoff       = "handoff"
	exportStreamEnded   = "stream-eof"
	channelAsk          = "rdbchannel-reply"
	channelTransferring = "rdbchannel-transfer"
)

const (
	moveTick       = 100 * time.Millisecond
	moveRetryAfter = time.Second

	reasonSlotsChanged = "slots configuration updated"
)

// slotMove is one task. The slotMover's lock guards it, but for the counters.
type slotMove struct {
	id           string
	ranges       []cluster.SlotRange
	source, dest string
	state        string
	channel      string // the state of the connection for the snapshot
	lastError    string
	retries      int64
	retryAt      time.Time

	// Milliseconds; started and ended are -1 until then.
	created, started, ended, paused int64

	// live is set once the snapshot is through. keys counts those of the
	// snapshot, copied the ones of them that arrived, or were sent.
	live         bool
	keys, copied int64
	// The bytes of writes received and applied, or queued and acknowledged.
	streamed, applied atomic.Int64

	// The attempt under way; both are nil when there is none.
	in  *slotImport
	out *slotExport

	importing bool
}

type slotMover struct {
	s *Server

	mu     sync.Mutex
	active []*slotMove
	past   []*slotMove // newest first
	// leftovers are slots whose keys an import left behind.
	leftovers []cluster.SlotRange
	closed    bool
	busy      atomic.Bool // whether active has any

	wake chan struct{}
}

func newSlotMover(s *Server) *slotMover {
	return &slotMover{s: s, wake: make(chan struct{}, 1)}
}

func unixMilli() int64 { return time.Now().UnixMilli() }

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// peerTimeout is how long the other node may keep silent (repl-timeout).
func (m *slotMover) peerTimeout() time.Duration {
	if s := m.s.cfg.Replication.ReplTimeout; s > 0 {
		return time.Duration(s) * time.Second
	}
	return time.Minute
}

func (m *slotMover) run(stop <-chan struct{}) {
	tick := time.NewTicker(moveTick)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		case <-m.wake:
		}
		m.step(time.Now())
	}
}

// step starts the imports that are due, over slots without keys, and ends the
// exports that take too long.
func (m *slotMover) step(now time.Time) {
	var due []*slotMove
	m.mu.Lock()
	for _, mv := range slices.Clone(m.active) {
		switch {
		case mv.importing && mv.in == nil && !now.Before(mv.retryAt):
			due = append(due, mv)
			m.leftovers = append(m.leftovers, mv.ranges...)
		case mv.out != nil:
			if reason := mv.out.overdueLocked(now); reason != "" {
				m.failLocked(mv, reason)
			}
		}
	}
	leftovers := m.leftovers
	m.leftovers = nil
	m.mu.Unlock()

	if len(leftovers) > 0 {
		m.s.trimSlots(leftovers)
	}
	for _, mv := range due {
		m.startImport(mv)
	}
}

// sourceOf returns the node that serves all slots of ranges, if they can be
// imported from it.
func (m *slotMover) sourceOf(ranges []cluster.SlotRange) (string, error) {
	c := m.s.router.Cluster()
	if c.IsReplica() {
		return "", errors.New("ERR slot migration not allowed on replica.") //nolint:staticcheck,revive // Redis' text
	}
	if c.AnySlotOpen() {
		return "", errSlotsNotStable
	}
	owner := ""
	for _, r := range ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			st := c.Slot(slot)
			if !st.Assigned {
				return "", fmt.Errorf("ERR slot has no owner: %d", slot)
			}
			if owner == "" {
				owner = st.Owner.ID
			}
			if st.Owner.ID != owner {
				return "", errors.New("ERR slots belong to different source nodes")
			}
		}
	}
	if owner == c.MyID() {
		return "", errSlotsMine
	}
	return owner, nil
}

var (
	errSlotsNotStable = errors.New("ERR all slot states must be STABLE to start a slot migration task.") //nolint:staticcheck,revive // Redis' text
	errSlotsMine      = errors.New("ERR this node is already the owner of the slot range")
)

func overlap(a, b []cluster.SlotRange) bool {
	return slices.ContainsFunc(a, func(x cluster.SlotRange) bool {
		return slices.ContainsFunc(b, func(y cluster.SlotRange) bool { return x.Start <= y.End && y.Start <= x.End })
	})
}

// Import implements CLUSTER MIGRATION IMPORT.
func (m *slotMover) Import(ranges []cluster.SlotRange) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	source, err := m.sourceOf(ranges)
	if err != nil {
		return "", err
	}
	for _, mv := range m.active {
		if mv.importing {
			for _, r := range ranges {
				if overlap(mv.ranges, []cluster.SlotRange{r}) {
					return "", fmt.Errorf("ERR overlapping import exists for slot range: %d-%d", r.Start, r.End)
				}
			}
		}
	}
	if !m.makeRoomLocked("new import requested") {
		return "", errors.New("ERR another ASM task is already in progress")
	}
	mv := m.addLocked(cluster.NewID(), ranges, source, m.s.router.Cluster().MyID())
	mv.importing = true
	signal(m.wake)
	return mv.id, nil
}

// makeRoomLocked reports whether a new move may begin: there is one at a time.
// An export that failed only waits for the other node to ask again, and makes
// way.
func (m *slotMover) makeRoomLocked(reason string) bool {
	for _, mv := range m.active {
		if m.closed || mv.importing || mv.state != moveFailed {
			return false
		}
	}
	for len(m.active) > 0 {
		m.cancelLocked(m.active[0], reason)
	}
	return !m.closed
}

func (m *slotMover) addLocked(id string, ranges []cluster.SlotRange, source, dest string) *slotMove {
	mv := &slotMove{
		id: id, ranges: ranges, source: source, dest: dest,
		state: moveNone, channel: moveNone,
		created: unixMilli(), started: -1, ended: -1,
	}
	m.active = append(m.active, mv)
	m.busy.Store(true)
	logger.Info().Str("task", id).Str("slots", command.SlotRangesString(ranges)).Str("source", source).Str("dest", dest).
		Msg("slot migration: task created")
	return mv
}

// restartLocked clears what an earlier attempt left.
func (mv *slotMove) restartLocked() {
	mv.channel = moveNone
	mv.live, mv.keys, mv.copied = false, 0, 0
	mv.streamed.Store(0)
	mv.applied.Store(0)
	if mv.started < 0 {
		mv.started = unixMilli()
	} else {
		mv.retries++
	}
}

func (mv *slotMove) kind() string {
	if mv.importing {
		return "import"
	}
	return "migrate"
}

func (mv *slotMove) noteErrorLocked(reason string) {
	mv.lastError = fmt.Sprintf("%s (state: %s, rdb_channel_state: %s)", reason, mv.state, mv.channel)
}

// haltLocked ends the attempt under way.
func (m *slotMover) haltLocked(mv *slotMove) {
	if mv.in != nil {
		if !mv.live {
			mv.copied = min(m.keysIn(mv.ranges), mv.keys)
		}
		mv.in.stop()
		mv.in = nil
	}
	if mv.out != nil {
		mv.out.stopLocked()
		mv.out = nil
	}
}

func (m *slotMover) failLocked(mv *slotMove, reason string) {
	m.haltLocked(mv)
	mv.noteErrorLocked(reason)
	mv.state = moveFailed
	mv.retryAt = time.Now().Add(moveRetryAfter)
	logger.Warn().Str("task", mv.id).Str("operation", mv.kind()).Str("error", mv.lastError).Msg("slot migration: task failed")
}

func (m *slotMover) cancelLocked(mv *slotMove, reason string) {
	m.haltLocked(mv)
	mv.noteErrorLocked("Cancelled due to " + reason)
	if mv.importing {
		m.leftovers = append(m.leftovers, mv.ranges...)
		signal(m.wake)
	}
	logger.Info().Str("task", mv.id).Str("operation", mv.kind()).Str("reason", reason).Msg("slot migration: task canceled")
	m.endLocked(mv, moveCanceled)
}

// endLocked moves a task to the past ones.
func (m *slotMover) endLocked(mv *slotMove, state string) {
	mv.state = state
	mv.ended = unixMilli()
	m.active = slices.DeleteFunc(m.active, func(other *slotMove) bool { return other == mv })
	m.busy.Store(len(m.active) > 0)
	m.past = slices.Insert(m.past, 0, mv)
	if _, _, _, keep := command.SlotMigrationSettings(); int64(len(m.past)) > keep {
		m.past = slices.Clip(m.past[:max(keep, 0)])
	}
}

// cancelWhere cancels the tasks which match and returns how many did.
func (m *slotMover) cancelWhere(reason string, matches func(*slotMove) bool) int {
	if !m.busy.Load() {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, mv := range slices.Clone(m.active) {
		if matches(mv) {
			m.cancelLocked(mv, reason)
			n++
		}
	}
	return n
}

// Cancel implements CLUSTER MIGRATION CANCEL; an empty id is ALL.
func (m *slotMover) Cancel(id, reason string) int {
	return m.cancelWhere(reason, func(mv *slotMove) bool { return id == "" || mv.id == id })
}

func (m *slotMover) CancelSlots(ranges []cluster.SlotRange, reason string) {
	m.cancelWhere(reason, func(mv *slotMove) bool { return overlap(mv.ranges, ranges) })
}

func (m *slotMover) CancelNode(id, reason string) {
	m.cancelWhere(reason, func(mv *slotMove) bool { return mv.source == id || mv.dest == id })
}

// cancelSlotMigrationOnFlush ends the moves when database 0 is emptied, as
// neither node could then tell which keys the slots should have.
func (s *Server) cancelSlotMigrationOnFlush(db int, cmd string) {
	if cmd == "FLUSHALL" || cmd == "FLUSHDB" && db == 0 {
		s.slotMoves.Cancel("", "flush")
	}
}

// stop ends every move, for good.
func (m *slotMover) stop() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.Cancel("", "server shutdown")
}

func (m *slotMover) keysIn(ranges []cluster.SlotRange) int64 {
	db := m.s.dbs.DB(0)
	n := 0
	for _, r := range ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			n += db.CountKeysInSlot(slot)
		}
	}
	return int64(n)
}

// Status implements CLUSTER MIGRATION STATUS; an empty id is ALL.
func (m *slotMover) Status(id string) []command.SlotMigrationStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []command.SlotMigrationStatus
	for _, list := range [][]*slotMove{m.active, m.past} {
		for _, mv := range list {
			if id == "" || mv.id == id {
				out = append(out, m.describeLocked(mv))
			}
		}
	}
	return out
}

func (m *slotMover) describeLocked(mv *slotMove) command.SlotMigrationStatus {
	st := command.SlotMigrationStatus{
		ID: mv.id, Slots: command.SlotRangesString(mv.ranges), Source: mv.source, Dest: mv.dest,
		Operation: mv.kind(), State: mv.state, LastError: mv.lastError, Retries: mv.retries,
		CreateTime: mv.created, StartTime: mv.started, EndTime: mv.ended, WritePauseMs: mv.paused,
		Phase: "snapshot", TotalKeys: mv.keys, ProcessedKeys: mv.copied,
	}
	if mv.in != nil && !mv.live {
		st.ProcessedKeys = min(m.keysIn(mv.ranges), mv.keys)
	}
	st.SnapshotPerc = percent(st.ProcessedKeys, st.TotalKeys, 0)
	applied, streamed := mv.applied.Load(), mv.streamed.Load()
	if mv.live {
		st.Phase = "incremental"
		st.SnapshotPerc = 100
		// Until the slots change hands there may always be another write.
		st.IncrementalPerc = min(percent(applied, streamed, 100), 99.99)
	}
	st.LagBytes = max(streamed-applied, 0)
	if mv.state == moveCompleted {
		st.IncrementalPerc, st.LagBytes = 100, 0
	}
	return st
}

// percent is part of whole in percent with two digits, or none if there is no
// whole.
func percent(part, whole int64, none float64) float64 {
	if whole <= 0 {
		return none
	}
	return float64(min(part, whole)*10000/whole) / 100
}

// Info is the part of CLUSTER INFO about moves. Keys are deleted at once when a
// slot has left, so nothing is ever counted as being trimmed.
func (m *slotMover) Info() string {
	m.mu.Lock()
	n := len(m.active)
	m.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "cluster_slot_migration_active_tasks:%d\r\n", n)
	for _, name := range []string{
		"active_trim_running", "active_trim_current_job_keys", "active_trim_current_job_trimmed",
		"stats_active_trim_started", "stats_active_trim_completed", "stats_active_trim_cancelled",
	} {
		b.WriteString("cluster_slot_migration_" + name + ":0\r\n")
	}
	return b.String()
}

// slotsLost is told the slots another node took from this one. That is how the
// exporter learns that a move is done.
func (m *slotMover) slotsLost(slots []int) {
	if !m.busy.Load() {
		return
	}
	lost := make([]cluster.SlotRange, len(slots))
	for i, slot := range slots {
		lost[i] = cluster.SlotRange{Start: slot, End: slot}
	}
	var gone []cluster.SlotRange
	m.mu.Lock()
	for _, mv := range slices.Clone(m.active) {
		if !overlap(mv.ranges, lost) {
			continue
		}
		if mv.importing || mv.out == nil || !mv.out.handedOverLocked() {
			m.cancelLocked(mv, reasonSlotsChanged)
			continue
		}
		mv.paused = time.Since(mv.out.pausedAt).Milliseconds()
		m.haltLocked(mv)
		m.endLocked(mv, moveCompleted)
		gone = append(gone, mv.ranges...)
		logger.Info().Str("task", mv.id).Int64("keys", mv.copied).Int64("write_pause_ms", mv.paused).
			Msg("slot migration: the slots are the other node's")
	}
	m.mu.Unlock()
	if len(gone) > 0 {
		m.s.trimSlots(gone)
	}
}

// trimBatch is how many keys are deleted before other commands get a turn.
const trimBatch = 10000

// trimSlots deletes the keys of slots which are not this node's, and has its
// replicas and the AOF do the same. A replica leaves that to its master.
func (s *Server) trimSlots(ranges []cluster.SlotRange) {
	c, db := s.router.Cluster(), s.dbs.DB(0)
	var slots []int
	for _, r := range ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			if db.CountKeysInSlot(slot) > 0 {
				slots = append(slots, slot)
			}
		}
	}
	for len(slots) > 0 && !s.stopping.Load() {
		s.LockWrites()
		var trimmed []cluster.SlotRange
		for n := 0; len(slots) > 0 && n < trimBatch; slots = slots[1:] {
			one := cluster.SlotRange{Start: slots[0], End: slots[0]}
			if st := c.Slot(one.Start); st.Mine || st.Importing || c.IsReplica() {
				continue
			}
			n += command.TrimSlots(db, []cluster.SlotRange{one})
			if last := len(trimmed) - 1; last >= 0 && trimmed[last].End+1 == one.Start {
				trimmed[last].End = one.End
			} else {
				trimmed = append(trimmed, one)
			}
		}
		if len(trimmed) > 0 {
			cmd := command.TrimSlotsCommand(trimmed)
			if aof := s.aof(); aof != nil {
				if err := aof.AppendDB(0, cmd.Name, cmd.Args); err != nil {
					logger.Error().Err(err).Msg("AOF append failed")
				} else {
					s.syncRemoval(aof)
				}
			}
			s.repl.Feed(0, cmd.Name, cmd.Args)
		}
		s.UnlockWrites()
	}
}
