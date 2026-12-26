package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/resp"
)

const (
	// importBatch bounds the commands applied before clients get a turn.
	importBatch = 128
	ackEvery    = time.Second

	mainFailed    = "Main channel - Failed to sync with source node: "
	channelFailed = "RDB channel - Failed to sync with the source node: "
	mainClosed    = "Main channel - Connection is closed"
	mainTimeout   = "Main channel - Connection timeout"
	channelClosed = "RDB channel - Connection is closed"
)

// slotImport is one attempt to import the slots of a move.
type slotImport struct {
	m    *slotMover
	mv   *slotMove
	ctx  context.Context
	stop context.CancelFunc
	tx   *command.Transaction

	// What the source sent on the main connection and is not applied yet.
	mu      sync.Mutex
	pending []peerCommand
	ended   bool
	arrived chan struct{}
	heard   atomic.Int64 // when it last sent something
}

// startImport begins an attempt, unless the slots changed hands meanwhile.
func (m *slotMover) startImport(mv *slotMove) {
	c := m.s.router.Cluster()
	m.mu.Lock()
	defer m.mu.Unlock()
	if mv.state != moveNone && mv.state != moveFailed || mv.in != nil {
		return
	}
	source, err := m.sourceOf(mv.ranges)
	if errors.Is(err, errSlotsMine) {
		m.cancelLocked(mv, "slots owned by myself now")
		return
	}
	mv.restartLocked()
	mv.state = importConnecting
	if err != nil {
		m.failLocked(mv, strings.TrimPrefix(err.Error(), "ERR "))
		return
	}
	mv.source = source
	addr, _, ok := c.NodeAddr(source)
	if !ok {
		m.failLocked(mv, fmt.Sprintf("Source node %.40s was not found", source))
		return
	}
	im := &slotImport{m: m, mv: mv, tx: command.NewTransaction(), arrived: make(chan struct{}, 1)}
	im.ctx, im.stop = context.WithCancel(context.Background())
	mv.in = im
	go func() {
		defer im.stop()
		if err := im.run(addr); err != nil {
			im.fail(err.Error())
		}
	}()
}

// fail ends the attempt, unless it has ended already.
func (im *slotImport) fail(reason string) {
	im.m.mu.Lock()
	defer im.m.mu.Unlock()
	if im.mv.in == im {
		im.m.failLocked(im.mv, reason)
	}
}

// update changes the move and reports whether the attempt still goes on.
func (im *slotImport) update(change func(mv *slotMove)) bool {
	im.m.mu.Lock()
	defer im.m.mu.Unlock()
	if im.mv.in != im {
		return false
	}
	change(im.mv)
	return true
}

func (im *slotImport) enter(state string) bool {
	return im.update(func(mv *slotMove) { mv.state = state })
}

func (im *slotImport) connect(addr cluster.Addr) (*peerConn, error) {
	conn, err := dialPeer(im.ctx, addr, im.m.s.router.MigrateTLSConfig(), im.m.peerTimeout())
	if err != nil {
		return nil, err
	}
	context.AfterFunc(im.ctx, func() { conn.Close() })
	return conn, nil
}

func (im *slotImport) login() []byte {
	secret := im.m.s.router.Cluster().InternalSecret()
	return appendCommand(nil, "AUTH", [][]byte{[]byte("internal connection"), []byte(secret)})
}

// run does the whole attempt. It returns nil also when the attempt was ended
// from elsewhere.
func (im *slotImport) run(addr cluster.Addr) error {
	main, err := im.connect(addr)
	if err != nil {
		return errors.New("Main channel - Failed to connect to source node: " + err.Error())
	}
	if ok, err := im.greet(main); !ok {
		return err
	}
	im.heard.Store(unixMilli())
	go im.listen(main)

	if !im.enter(importOpenChannel) {
		return nil
	}
	if ok, err := im.copyKeys(addr); !ok {
		return err
	}
	return im.follow(main)
}

// greet makes the source start an export. It returns false when it is over.
func (im *slotImport) greet(main *peerConn) (bool, error) {
	timeout := im.m.peerTimeout()
	conf := appendSyncSlots(nil, "CONF", "NODE-ID", im.m.s.router.Cluster().MyID(), "CAPA", capaTags)
	for _, step := range []struct {
		state, name string
		data        []byte
	}{
		{importAuth, "AUTH", im.login()},
		{importHandshake, "CLUSTER SYNCSLOTS CONF", conf},
	} {
		if !im.enter(step.state) {
			return false, nil
		}
		line, err := main.ask(step.data, timeout)
		if err != nil {
			return false, errors.New(mainFailed + err.Error())
		}
		if line != "+OK" {
			return false, errors.New(mainFailed + "Error reply to " + step.name + " from the source: " + line)
		}
	}

	words := []string{"SYNC", im.mv.id}
	for _, r := range im.mv.ranges {
		words = append(words, strconv.Itoa(r.Start), strconv.Itoa(r.End))
	}
	for im.enter(importSync) {
		line, err := main.ask(appendSyncSlots(nil, words...), timeout)
		switch {
		case err != nil:
			return false, errors.New(mainFailed + err.Error())
		case line == "+RDBCHANNELSYNCSLOTS":
			return true, nil
		case !strings.HasPrefix(line, "-NOTREADY"):
			return false, errors.New(mainFailed + "Error reply to CLUSTER SYNCSLOTS SYNC from the source: " + line)
		}
		im.enter(importAskAgain)
		select {
		case <-im.ctx.Done():
			return false, nil
		case <-time.After(moveRetryAfter):
		}
	}
	return false, nil
}

// listen queues what the source sends on the main connection.
func (im *slotImport) listen(main *peerConn) {
	for {
		_ = main.SetReadDeadline(time.Time{})
		cmd, err := main.command()
		if err != nil {
			im.fail(mainClosed)
			return
		}
		im.heard.Store(unixMilli())
		words := cmd.syncSlots()
		end := len(words) == 1 && strings.EqualFold(words[0], "STREAM-EOF")
		im.mu.Lock()
		if end {
			im.ended = true
		} else {
			im.pending = append(im.pending, cmd)
			im.mv.streamed.Add(cmd.size)
		}
		im.mu.Unlock()
		signal(im.arrived)
		if end {
			return
		}
	}
}

// copyKeys fetches the snapshot of the slots over a second connection. It
// returns false when the attempt is over.
func (im *slotImport) copyKeys(addr cluster.Addr) (bool, error) {
	timeout := im.m.peerTimeout()
	conn, err := im.connect(addr)
	if err != nil {
		return false, errors.New(channelFailed + err.Error())
	}
	defer conn.Close()
	for _, step := range []struct {
		state, want, refused string
		data                 []byte
	}{
		{importAuth, "+OK", "Error reply to AUTH from source: ", im.login()},
		{channelAsk, "+SLOTSSNAPSHOT", "Error reply to CLUSTER SYNCSLOTS RDBCHANNEL from the source: ", appendSyncSlots(nil, "RDBCHANNEL", im.mv.id)},
	} {
		if !im.update(func(mv *slotMove) { mv.channel = step.state }) {
			return false, nil
		}
		line, err := conn.ask(step.data, timeout)
		if err != nil {
			return false, errors.New(channelFailed + err.Error())
		}
		if line != step.want {
			return false, errors.New(channelFailed + step.refused + line)
		}
	}
	if !im.update(func(mv *slotMove) { mv.state, mv.channel = importSnapshot, channelTransferring }) {
		return false, nil
	}

	var batch []peerCommand
	for done := false; !done; {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
		cmd, err := conn.command()
		if err != nil {
			return false, errors.New(channelClosed)
		}
		if words := cmd.syncSlots(); words != nil {
			done = strings.EqualFold(words[0], "SNAPSHOT-EOF")
			im.noteSnapshot(words)
		} else {
			batch = append(batch, cmd)
		}
		if done || len(batch) == importBatch || conn.br.Buffered() == 0 {
			if ok, err := im.apply(batch); !ok {
				return false, err
			}
			batch = batch[:0]
		}
	}
	return im.update(func(mv *slotMove) {
		mv.state, mv.channel, mv.live = importCatchUp, moveCompleted, true
		if mv.keys == 0 {
			mv.keys = im.m.keysIn(mv.ranges)
		}
		mv.copied = mv.keys
	}), nil
}

// noteSnapshot takes the number of keys from CONF SNAPSHOT-INFO.
func (im *slotImport) noteSnapshot(words []string) {
	if len(words) < 3 || !strings.EqualFold(words[0], "CONF") {
		return
	}
	for i := 1; i+1 < len(words); i += 2 {
		if keys, ok := snapshotKeys(words[i+1]); ok && strings.EqualFold(words[i], "SNAPSHOT-INFO") {
			im.update(func(mv *slotMove) { mv.keys = keys })
		}
	}
}

// follow applies the writes the source made since the snapshot, until it says
// that there are no more, and takes the slots over.
func (im *slotImport) follow(main *peerConn) error {
	timeout := im.m.peerTimeout()
	state := importCatchUp
	acked, ackedAt := int64(-1), time.Time{}
	tick := time.NewTicker(moveTick)
	defer tick.Stop()
	for {
		im.mu.Lock()
		batch := im.pending
		ended := im.ended && len(batch) <= importBatch
		if len(batch) > importBatch {
			batch, im.pending = batch[:importBatch:importBatch], batch[importBatch:]
		} else {
			im.pending = nil
		}
		im.mu.Unlock()

		if len(batch) > 0 {
			if ok, err := im.apply(batch); !ok {
				return err
			}
			var size int64
			for i := range batch {
				size += batch[i].size
			}
			im.mv.applied.Add(size)
		} else if !ended && state == importCatchUp {
			state = importWaitEnd
			if !im.enter(state) {
				return nil
			}
			ackedAt = time.Time{}
		}
		if ended {
			return im.takeOver()
		}
		offset, since := im.mv.applied.Load(), time.Since(ackedAt)
		if since >= ackEvery || offset != acked && since >= moveTick {
			_ = main.SetWriteDeadline(time.Now().Add(timeout))
			if _, err := main.Write(appendSyncSlots(nil, "ACK", state, strconv.FormatInt(offset, 10))); err != nil {
				return errors.New("Main channel - Failed to send ACK: " + err.Error())
			}
			acked, ackedAt = offset, time.Now()
		}
		if len(batch) > 0 {
			continue
		}
		if time.Duration(unixMilli()-im.heard.Load())*time.Millisecond > timeout {
			im.fail(mainTimeout)
			return nil
		}
		select {
		case <-im.ctx.Done():
			return nil
		case <-im.arrived:
		case <-tick.C:
		}
	}
}

// apply runs commands of the source, as a replica does those of its master. The
// source only sends what worked there: were one left out that fails here, the
// slots would come over with a different value, so the attempt fails instead.
func (im *slotImport) apply(batch []peerCommand) (bool, error) {
	if len(batch) == 0 {
		return im.ctx.Err() == nil, nil
	}
	s := im.m.s
	s.LockWrites()
	defer s.UnlockWrites()
	s.dbs.BeginAuthoritativeApply()
	defer s.dbs.EndAuthoritativeApply()
	var reply bytes.Buffer
	for i := range batch {
		if im.ctx.Err() != nil {
			return false, nil
		}
		cmd := &batch[i]
		name := command.CanonicalName(cmd.name)
		if name == "SELECT" || name == "PING" || name == "CLUSTER" {
			continue
		}
		reply.Reset()
		ctx := command.NewContext(name, cmd.args, s.dbs.DB(0), resp.NewWriter(&reply))
		ctx.DBs = s.dbs
		ctx.Transaction = im.tx
		ctx.SetAuthenticated(true)
		ctx.InExec = true
		ctx.FromMaster = true
		err := s.router.Execute(ctx)
		if err == nil && ctx.Writer.Errors() > 0 {
			_ = ctx.Writer.Flush()
			text, _, _ := strings.Cut(reply.String(), "\r\n")
			err = errors.New(strings.TrimPrefix(text, "-"))
		}
		if err != nil {
			text := strings.TrimPrefix(err.Error(), "ERR ")
			return false, fmt.Errorf("Slot migration import failed, the command '%s' received from the source node was rejected: %.200s", strings.ToLower(name), text) //nolint:staticcheck,revive // Redis' text
		}
	}
	return true, nil
}

// takeOver makes the slots this node's, now that it has everything.
func (im *slotImport) takeOver() error {
	if !im.enter(importTakeOver) {
		return nil
	}
	m := im.m
	m.mu.Lock()
	defer m.mu.Unlock()
	mv := im.mv
	if mv.in != im {
		return nil
	}
	c := m.s.router.Cluster()
	for _, r := range mv.ranges {
		for slot := r.Start; slot <= r.End; slot++ {
			if st := c.Slot(slot); c.IsReplica() || !st.Assigned || st.Owner.ID != mv.source {
				m.failLocked(mv, reasonSlotsChanged)
				return nil
			}
		}
	}
	c.TakeOverSlots(mv.ranges)
	mv.in = nil
	m.endLocked(mv, moveCompleted)
	logger.Info().Str("task", mv.id).Str("slots", command.SlotRangesString(mv.ranges)).Int64("keys", mv.copied).
		Msg("slot migration: the slots are this node's")
	return nil
}
