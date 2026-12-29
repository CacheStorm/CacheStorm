package server

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/hashslot"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/persistence"
)

// capaTags is what a node says in CONF CAPA when its RESTORE takes TAGS.
const capaTags = "cachestorm-tags"

var (
	errSyncSlotsArity = errors.New("ERR wrong number of arguments for 'cluster|syncslots' command")
	errMoveBusy       = errors.New("ERR Another ASM task is already in progress")
)

// SyncSlots implements CLUSTER SYNCSLOTS, which only nodes may use.
func (m *slotMover) SyncSlots(ctx *command.Context, args [][]byte) error {
	sub, rest := strings.ToLower(string(args[0])), args[1:]
	switch {
	case sub == "sync" && len(rest) >= 3 && len(rest)%2 == 1:
		return m.beginExport(ctx, string(rest[0]), rest[1:])
	case sub == "rdbchannel" && len(rest) == 1:
		return m.openChannel(ctx, string(rest[0]))
	case sub == "conf" && len(rest) >= 2:
		return m.configure(ctx, rest)
	case (sub == "stream-eof" || sub == "snapshot-eof") && len(rest) == 0:
		// These end a stream, and this connection has none.
		ctx.CloseConnection = true
		return nil
	case sub == "ack" && len(rest) == 2, sub == "fail" && len(rest) == 1:
		return nil
	}
	return ctx.WriteError(command.ErrSyntaxError)
}

// configure implements CONF, by which a node tells about itself or what it is
// about to send.
func (m *slotMover) configure(ctx *command.Context, pairs [][]byte) error {
	if len(pairs)%2 != 0 {
		return ctx.WriteError(errSyncSlotsArity)
	}
	conn := ctx.ClusterConn
	if conn == nil {
		conn = &command.ClusterConn{}
	}
	for i := 0; i < len(pairs); i += 2 {
		value := string(pairs[i+1])
		switch strings.ToLower(string(pairs[i])) {
		case "node-id":
			if len(value) != cluster.IDLen {
				return ctx.WriteError(fmt.Errorf("ERR Invalid node id length %d", len(value)))
			}
			if _, _, ok := m.s.router.Cluster().NodeAddr(value); !ok {
				return ctx.WriteError(fmt.Errorf("ERR Node %s not found in cluster", value))
			}
			conn.NodeID = value
		case "capa":
			if strings.EqualFold(value, capaTags) {
				conn.RestoreTags = true
			}
		case "slot-info":
			parts := strings.Split(value, ":")
			if len(parts) != 3 || slices.ContainsFunc(parts, func(p string) bool { _, ok := snapshotKeys(p); return !ok }) {
				return ctx.WriteError(fmt.Errorf("ERR Invalid slot info: %s", value))
			}
		case "snapshot-info":
			if _, ok := snapshotKeys(value); !ok {
				return ctx.WriteError(fmt.Errorf("ERR Invalid snapshot info: %s", value))
			}
		case "asm-task":
			if !ctx.FromMaster {
				return ctx.WriteError(errors.New("ERR CLUSTER SYNCSLOTS CONF ASM-TASK only allowed on replica"))
			}
		default:
			return ctx.WriteError(fmt.Errorf("ERR Unknown option %s", pairs[i]))
		}
	}
	return ctx.WriteOK()
}

// snapshotKeys reads the count that SNAPSHOT-INFO begins with; a later version
// may say more after a colon.
func snapshotKeys(s string) (int64, bool) {
	s, _, _ = strings.Cut(s, ":")
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0
}

// slotSet is a set of slots.
type slotSet [cluster.Slots / 64]uint64

func (s *slotSet) add(slot int)      { s[slot>>6] |= 1 << (slot & 63) }
func (s *slotSet) has(slot int) bool { return s[slot>>6]>>(slot&63)&1 != 0 }

// slotExport is one attempt of another node to import slots of this one. Its
// own lock guards what the writes touch, and is the innermost of all.
type slotExport struct {
	m    *slotMover
	mv   *slotMove
	tags bool // the importer's RESTORE takes TAGS

	mu     sync.Mutex
	sent   slotSet // the slots whose keys are in the snapshot already
	queue  []byte  // writes to them which are still to be sent
	last   bool    // no write will follow
	broken string
	ready  chan struct{}

	// Guarded by the slotMover's lock.
	main, channel net.Conn
	connected     chan struct{} // closed once main is set
	liveAt        time.Time     // when the snapshot was through
	following     bool          // whether the importer has caught up once
	ackedAt       time.Time
	paused        bool
	pausedAt      time.Time
	done          chan struct{}
}

// beginExport implements SYNC.
func (m *slotMover) beginExport(ctx *command.Context, id string, slots [][]byte) error {
	ranges, err := command.ParseSlotRanges(slots)
	if err != nil {
		return ctx.WriteError(err)
	}
	c := m.s.router.Cluster()
	if c.AnySlotOpen() {
		return ctx.WriteError(errSlotsNotStable)
	}
	for _, r := range ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			if !c.Slot(slot).Mine {
				return ctx.WriteError(errors.New("ERR This node is not the owner of the slots"))
			}
		}
	}
	var dest string
	var tags bool
	if ctx.ClusterConn != nil {
		dest, tags = ctx.ClusterConn.NodeID, ctx.ClusterConn.RestoreTags
	}
	if dest != "" {
		if _, master, ok := c.NodeAddr(dest); !ok || !master {
			return ctx.WriteError(fmt.Errorf("ERR Destination node %.40s is not a master", dest))
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	var mv *slotMove
	for _, old := range m.active {
		if !old.importing && old.state == moveFailed && old.id == id && old.dest == dest && slices.Equal(old.ranges, ranges) {
			mv = old
		}
	}
	if mv == nil {
		if !m.makeRoomLocked("new migration requested") {
			return ctx.WriteError(errMoveBusy)
		}
		mv = m.addLocked(id, ranges, c.MyID(), dest)
	}
	mv.restartLocked()
	mv.state = exportWaitChannel
	ex := &slotExport{
		m: m, mv: mv, tags: tags,
		ready: make(chan struct{}, 1), connected: make(chan struct{}), done: make(chan struct{}),
		ackedAt: time.Now(),
	}
	mv.out = ex
	if err := ctx.WriteSimpleString("RDBCHANNELSYNCSLOTS"); err != nil {
		return err
	}
	ctx.Handoff = func(conn net.Conn) command.ConnHandler {
		m.mu.Lock()
		defer m.mu.Unlock()
		ex.main = conn
		close(ex.connected)
		if mv.out == ex {
			go ex.send(conn)
		} else {
			conn.Close()
		}
		return exportMain{ex}
	}
	return nil
}

// openChannel implements RDBCHANNEL.
func (m *slotMover) openChannel(ctx *command.Context, id string) error {
	if len(id) != cluster.IDLen {
		return ctx.WriteError(errors.New("ERR Invalid task id"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var ex *slotExport
	exports := 0
	for _, mv := range m.active {
		if mv.importing {
			continue
		}
		exports++
		if mv.id == id && mv.out != nil && mv.state == exportWaitChannel {
			ex = mv.out
		}
	}
	if exports == 0 {
		return ctx.WriteError(errors.New("ERR No slot migration task in progress"))
	}
	if ex == nil {
		return ctx.WriteError(errors.New("ERR Another migration task is already in progress"))
	}
	ex.mv.state, ex.mv.channel = exportSnapshot, channelTransferring
	ctx.Handoff = func(conn net.Conn) command.ConnHandler {
		m.mu.Lock()
		defer m.mu.Unlock()
		if ex.mv.out != ex {
			conn.Close()
			return exportChannel{}
		}
		ex.channel = conn
		go ex.sendKeys(conn)
		return exportChannel{}
	}
	return nil
}

// exportChannel is the connection for the snapshot, where the importer has
// nothing to say.
type exportChannel struct{}

func (exportChannel) Command(string, [][]byte) {}
func (exportChannel) Closed()                  {}

// exportMain is the connection for the writes, where the importer tells how far
// it is.
type exportMain struct{ ex *slotExport }

func (h exportMain) Command(cmd string, args [][]byte) {
	p := peerCommand{name: cmd, args: args}
	words := p.syncSlots()
	if len(words) != 3 || !strings.EqualFold(words[0], "ACK") {
		return
	}
	if offset, err := strconv.ParseInt(words[2], 10, 64); err == nil && offset >= 0 {
		h.ex.acknowledged(strings.ToLower(words[1]), offset)
	}
}

// Closed fails the export, unless everything was sent: the importer hangs up
// once the slots are its own.
func (h exportMain) Closed() {
	ex := h.ex
	ex.m.mu.Lock()
	defer ex.m.mu.Unlock()
	if ex.mv.out != ex || ex.mv.state == exportStreamEnded {
		return
	}
	reason := mainClosed
	if ex.mv.state == exportWaitChannel {
		reason = "Main and RDB channel clients are disconnected."
	}
	ex.m.failLocked(ex.mv, reason)
}

func (ex *slotExport) fail(reason string) {
	ex.m.mu.Lock()
	defer ex.m.mu.Unlock()
	if ex.mv.out == ex {
		ex.m.failLocked(ex.mv, reason)
	}
}

func (ex *slotExport) update(change func(mv *slotMove)) bool {
	ex.m.mu.Lock()
	defer ex.m.mu.Unlock()
	if ex.mv.out != ex {
		return false
	}
	change(ex.mv)
	return true
}

// stopLocked lets go of the connections and the writes.
func (ex *slotExport) stopLocked() {
	close(ex.done)
	ex.m.s.repl.SetTap(nil)
	if ex.main != nil {
		ex.main.Close()
	}
	if ex.channel != nil {
		ex.channel.Close()
	}
	if ex.paused {
		ex.m.s.unpauseClients()
	}
}

// overdueLocked is why the export must not go on, if it must not.
func (ex *slotExport) overdueLocked(now time.Time) string {
	ex.mu.Lock()
	broken := ex.broken
	ex.mu.Unlock()
	if broken != "" {
		return broken
	}
	_, pause, drain, _ := command.SlotMigrationSettings()
	timeout := ex.m.peerTimeout()
	switch ex.mv.state {
	case exportWaitChannel:
		if now.Sub(ex.ackedAt) > timeout {
			return "RDB channel - Connection timeout"
		}
	case exportStream:
		if !ex.following && now.Sub(ex.liveAt) > time.Duration(drain)*time.Millisecond {
			return "Sync buffer drain timeout"
		}
		if ex.following && now.Sub(ex.ackedAt) > timeout {
			return mainTimeout
		}
	case exportPausing, exportHandoff, exportStreamEnded:
		if now.Sub(ex.pausedAt) > time.Duration(pause)*time.Millisecond {
			return fmt.Sprintf("Write pause timeout during slot handoff: destination did not take ownership within %d ms.", pause)
		}
	}
	return ""
}

// catchUpPatience is how long an importer may take to run out of writes before
// it is handed the slots with some left to apply.
const catchUpPatience = time.Second

// snapshotPiece is about how many bytes of the snapshot are taken at once.
const snapshotPiece = 1 << 20

// sendKeys sends the keys of the slots. Writes stop only while a few slots are
// read. From then on the writes to these are sent as well, and the importer
// runs them after the snapshot; the writes to a slot not yet read will be in it.
func (ex *slotExport) sendKeys(conn net.Conn) {
	m, mv := ex.m, ex.mv
	select {
	case <-ex.connected:
	case <-ex.done:
		return
	}
	var slots []int
	for _, r := range mv.ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			slots = append(slots, slot)
		}
	}
	keys := m.keysIn(mv.ranges)
	if !ex.update(func(mv *slotMove) {
		mv.keys = keys
		m.s.repl.SetTap(ex.observe)
	}) {
		return
	}
	out := append([]byte(nil), "+SLOTSSNAPSHOT\r\n"...)
	out = appendSyncSlots(out, "CONF", "SNAPSHOT-INFO", strconv.FormatInt(keys, 10))
	if functions := m.s.router.FunctionRegistry().DumpPayload(); functions != nil {
		out = appendCommand(out, "FUNCTION", [][]byte{[]byte("RESTORE"), functions, []byte("REPLACE")})
	}
	out = appendCommand(out, "SELECT", [][]byte{{'0'}})

	copied := int64(0)
	for {
		if len(slots) == 0 {
			if copied != keys {
				// Keys came and went meanwhile.
				out = appendSyncSlots(out, "CONF", "SNAPSHOT-INFO", strconv.FormatInt(copied, 10))
			}
			out = appendSyncSlots(out, "SNAPSHOT-EOF")
		}
		_ = conn.SetWriteDeadline(time.Now().Add(m.peerTimeout()))
		if _, err := conn.Write(out); err != nil {
			ex.fail("RDB channel - Failed to send slots snapshot")
			return
		}
		if !ex.update(func(mv *slotMove) { mv.copied = min(copied, mv.keys) }) {
			return
		}
		if len(slots) == 0 {
			break
		}
		var n int
		var err error
		out, n, slots, err = ex.readSlots(out[:0], slots)
		if err != nil {
			ex.fail("RDB channel - " + err.Error())
			return
		}
		copied += int64(n)
	}
	ex.update(func(mv *slotMove) {
		mv.state, mv.channel, mv.live = exportStream, moveCompleted, true
		mv.keys, mv.copied = copied, copied
		ex.liveAt = time.Now()
		ex.channel = nil
	})
	conn.Close()
}

// readSlots appends the keys of the first of slots to out, as many slots as
// make a piece, and returns the number of keys and the slots left.
func (ex *slotExport) readSlots(out []byte, slots []int) ([]byte, int, []int, error) {
	s := ex.m.s
	db := s.dbs.DB(0)
	s.LockWrites()
	defer s.UnlockWrites()
	n := 0
	for len(slots) > 0 && len(out) < snapshotPiece {
		slot := slots[0]
		slots = slots[1:]
		// Before the keys are read: one that expires now is sent twice, as a
		// key and as deleted, rather than not at all.
		ex.mu.Lock()
		ex.sent.add(slot)
		ex.mu.Unlock()
		count := db.CountKeysInSlot(slot)
		if count == 0 {
			continue
		}
		var body []byte
		present, expiring := 0, 0
		for _, key := range db.KeysInSlot(slot, count) {
			e, ok := db.Peek(key)
			if !ok {
				continue
			}
			payload, err := persistence.EncodeDump(e.Value())
			if err != nil {
				return nil, 0, nil, fmt.Errorf("key %.100q cannot be sent: %w", key, err)
			}
			at := e.ExpiresAt.Load()
			if at > 0 {
				expiring++
			}
			present++
			args := [][]byte{[]byte(key), strconv.AppendInt(nil, max(at, 0), 10), payload, []byte("ABSTTL")}
			if tags := e.TagList(); ex.tags && len(tags) > 0 {
				args = append(args, []byte("TAGS"))
				for _, tag := range tags {
					args = append(args, []byte(tag))
				}
			}
			body = appendCommand(body, "RESTORE", args)
		}
		if present == 0 {
			continue
		}
		out = appendSyncSlots(out, "CONF", "SLOT-INFO", fmt.Sprintf("%d:%d:%d", slot, present, expiring))
		out = append(out, body...)
		n += present
	}
	return out, n, slots, nil
}

// observe sees every write of the node and queues those to the slots sent. It
// may be called with a shard locked, so it must not touch the store.
func (ex *slotExport) observe(cmds []command.ExecutedCommand) {
	ex.mu.Lock()
	defer ex.mu.Unlock()
	before := len(ex.queue)
	for _, cmd := range cmds {
		if cmd.DB != 0 || ex.last || ex.broken != "" {
			continue
		}
		slot := command.CommandSlot(cmd.Name, cmd.Args)
		if slot >= 0 {
			if ex.sent.has(slot) {
				ex.queue = appendCommand(ex.queue, cmd.Name, cmd.Args)
			}
			continue
		}
		if slot == -1 {
			continue
		}
		if slices.ContainsFunc(command.CommandKeys(cmd.Name, cmd.Args), func(key string) bool { return ex.sent.has(hashslot.Key(key)) }) {
			// Keys of a slot that stays would go along.
			ex.broken = "propagating cross slot command"
			signal(ex.m.wake)
		}
	}
	if added := len(ex.queue) - before; added > 0 {
		ex.mv.streamed.Add(int64(added))
		signal(ex.ready)
	}
}

// send writes what observe queued to the main connection, and STREAM-EOF once
// writes are on hold and everything is sent.
func (ex *slotExport) send(conn net.Conn) {
	var spare []byte
	for {
		ex.mu.Lock()
		data, last := ex.queue, ex.last
		ex.queue = spare[:0]
		ex.mu.Unlock()
		if len(data) == 0 {
			if last {
				break
			}
			spare = data
			select {
			case <-ex.done:
				return
			case <-ex.ready:
			}
			continue
		}
		if !ex.write(conn, data) {
			return
		}
		if spare = data; cap(spare) > 4*snapshotPiece {
			spare = nil
		}
	}
	// The importer may hang up as soon as it has read this.
	if ex.update(func(mv *slotMove) { mv.state = exportStreamEnded }) {
		ex.write(conn, appendSyncSlots(nil, "STREAM-EOF"))
	}
}

func (ex *slotExport) write(conn net.Conn, data []byte) bool {
	_ = conn.SetWriteDeadline(time.Now().Add(ex.m.peerTimeout()))
	if _, err := conn.Write(data); err != nil {
		ex.fail("Main channel - Failed to send the stream: " + err.Error())
		return false
	}
	return true
}

// acknowledged takes in how far the importer is, and hands the slots over when
// little is missing.
func (ex *slotExport) acknowledged(state string, offset int64) {
	maxLag, pause, _, _ := command.SlotMigrationSettings()
	handOver := false
	ex.update(func(mv *slotMove) {
		ex.ackedAt = time.Now()
		mv.applied.Store(offset)
		if mv.state != exportStream || state != importCatchUp && state != importWaitEnd {
			return
		}
		ex.following = ex.following || state == importWaitEnd
		// An importer still busy with what came during the snapshot is soon
		// closer; if it is not, the writes come too fast to wait for that.
		if (ex.following || time.Since(ex.liveAt) > catchUpPatience) && mv.streamed.Load()-offset <= maxLag {
			handOver = true
			mv.state = exportPausing
			ex.paused, ex.pausedAt = true, time.Now()
		}
	})
	if handOver {
		go ex.handOver(time.Now().Add(time.Duration(pause) * time.Millisecond))
	}
}

// handOver holds writes off, so that the importer can get the last of them.
func (ex *slotExport) handOver(until time.Time) {
	s := ex.m.s
	logger.Info().Str("task", ex.mv.id).Msg("slot migration: writes are on hold for the handoff")
	s.pauseWritesForFailover(until)
	if !ex.update(func(mv *slotMove) { mv.state = exportHandoff }) {
		// It ended before the writes were on hold.
		s.unpauseClients()
		return
	}
	ex.mu.Lock()
	ex.last = true
	ex.mu.Unlock()
	signal(ex.ready)
}

// handedOverLocked reports whether the importer has all it needs and the slots
// are its own now.
func (ex *slotExport) handedOverLocked() bool {
	if ex.mv.state != exportStreamEnded {
		return false
	}
	c := ex.m.s.router.Cluster()
	for _, r := range ex.mv.ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			st := c.Slot(slot)
			if st.Mine || !st.Assigned || ex.mv.dest != "" && st.Owner.ID != ex.mv.dest {
				return false
			}
		}
	}
	return true
}
