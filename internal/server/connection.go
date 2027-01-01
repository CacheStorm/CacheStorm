package server

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cachestorm/cachestorm/internal/acl"
	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/plugin"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

const (
	defaultWriteTimeout    = 5 * time.Minute
	defaultKeepAlivePeriod = 300 * time.Second
	defaultReadBufferSize  = 4096
	// defaultWriteBufferSize stages one reply value on its way into the
	// reply sink, which flushes it there per value, so it need not be big.
	defaultWriteBufferSize = 512
)

// connectionOptions are the per-connection socket settings from the server
// configuration.
type connectionOptions struct {
	keepAlive       time.Duration
	readBufferSize  int
	writeBufferSize int
}

type Connection struct {
	// dispatch is what the last command looked up by its name.
	metricSlot store.CommandSlot
	tally      *batchTally
	// lastName is the last command name traits was asked about.
	lastName   string
	lastTraits nameTraits
	// steady is set while ctx is that of a command marked ntTallied, which
	// changes nothing about the connection, and the connection is in no
	// state that makes a command special: the next such command only has to
	// replace what belongs to the call (see followCommand).
	steady bool
	// fd is the socket's file descriptor, -1 when it has none (CLIENT LIST);
	// readBufSize and writeBufSize are the sizes of its buffers.
	fd           atomic.Int64
	readBufSize  int
	writeBufSize int
	ID           int64
	// connInfo is the connection's entry in the CONNECTION.* registry.
	connInfo *command.ConnectionInfo
	// ctx is the context of the running command, reset for each one.
	ctx command.Context
	// waitHold is the gate hold a blocking command releases while it
	// waits; beforeWait and afterWait, made once, release and retake it.
	waitHold              *gateHold
	beforeWait, afterWait func()
	escalate              func()
	// sink holds replies while a command runs; see replySink.
	sink *replySink
	// draining is set when the server shuts down: the connection finishes the
	// command it is running and then closes instead of reading another.
	draining  atomic.Bool
	conn      net.Conn
	bufReader *bufio.Reader
	// wideLeft is how many more read buffers are to be wide ones.
	wideLeft  int
	reader    *resp.Reader
	writer    *resp.Writer
	store     *store.Store
	router    *command.Router
	plugins   *plugin.Manager
	namespace string
	createdAt time.Time
	lastCmd   string
	rawCmd    string
	// pend holds commands parsed ahead of the one running (see
	// nextCommand), pendHead the next to run and pendErr a read error met
	// after them.
	pend        []pendingCommand
	pendHead    int
	pendErr     error
	readTimeout time.Duration
	// blocked is set while a blocking command (BLPOP, XREAD BLOCK, ...)
	// waits, for INFO's blocked_clients.
	blocked      atomic.Bool
	writeTimeout time.Duration
	subscriber   *store.Subscriber // PubSub subscriber, persists across commands
	// authenticated belongs to the connection, not the per-command Context:
	// Handle() builds a fresh Context for every command, so auth state set
	// during AUTH would otherwise be discarded before the next command runs.
	authenticated bool
	// aclUser is the ACL user resolved by AUTH, carried the same way: it must
	// outlive the per-command Context for permissions to persist.
	aclUser *acl.User
	// clientName is set by CLIENT SETNAME and carried back onto the next
	// command's Context, the same way aclUser is.
	clientName  string
	transaction *command.Transaction
	// clusterConn is the READONLY/ASKING state of the connection.
	clusterConn command.ClusterConn

	// writeMu serialises use of writer (and pushBuf, which shares its
	// socket) between the command loop and the Pub/Sub delivery goroutine.
	writeMu      sync.Mutex
	pushBuf      *bufio.Writer
	deliveryStop chan struct{}
	deliveryDone chan struct{}
	stopOnce     sync.Once

	// dbs and db are the databases and the one this connection selected;
	// with dbs nil the connection only ever uses store.
	dbs *store.Databases
	db  int

	// srv is the server the connection belongs to; nil for a connection
	// built on its own (tests).
	srv *Server
	// replConf is what REPLCONF announced on this connection.
	replConf command.ReplicaConf
	// handler serves the connection once a command (PSYNC) took it over.
	handler command.ConnHandler
	// lastEnd is when the previous command of the running batch ended,
	// zero when the clock has to be read.
	lastEnd time.Time
	// remoteAddr caches conn.RemoteAddr().String() for the command contexts.
	remoteAddr string

	// info is what CLIENT LIST reports, readable from other goroutines.
	info clientInfo
	// handedOff, subscribing and the subscription counts mirror connection
	// state for CLIENT LIST and CLIENT KILL TYPE.
	handedOff   atomic.Bool
	subscribing atomic.Bool
	subCounts   atomic.Int64
	psubCounts  atomic.Int64
	ssubCounts  atomic.Int64
	// killed is set by CLIENT KILL of the calling client: it is closed once
	// its reply is out.
	killed atomic.Bool
	// replyOff and replySkip implement CLIENT REPLY OFF and SKIP.
	replyOff  bool
	replySkip bool
	// blockMu guards unblockCh and unblockErr, which CLIENT UNBLOCK uses to
	// end the blocking command the connection is running.
	blockMu    sync.Mutex
	unblockCh  chan struct{}
	unblockErr bool
	// heldGate is the write-gate hold kept from the previous command of a
	// pipeline, so the next command on the same stripes runs without
	// handing the gate to another connection in between; heldCount bounds
	// how many commands share one hold.
	heldGate  *gateHold
	heldCount int
	// holds are the two buffers commands plan their hold into: one may be
	// heldGate while the next command plans into the other.
	holds [2]gateHold
	// gateWaiting is set while a blocking command has handed heldGate back
	// to wait, so releaseGate does not unlock it a second time.
	gateWaiting bool
	// run is the state of the running command, and combineReq queues the
	// part of it that needs the gate on a busy stripe (see
	// writeGate.combine).
	run        commandRun
	combineReq *combineReq
	// queuedRun is how many of the commands parsed ahead the holder of the
	// stripe the running one is queued on may run after it.
	queuedRun int

	// src feeds bufReader. While the connection waits for its next command
	// it holds no read buffer: bufReader goes back to its pool and the wait
	// reads into wake, which src then hands to a fresh buffer first.
	src  readSource
	wake [128]byte
	// raw is the plain socket under conn, which awaitInput waits on.
	raw       syscall.RawConn
	keepAlive time.Duration
	// loop is the socket of a connection the event loops serve or served,
	// nil for one with a goroutine of its own.
	loop *loopConn
}

// readSource is what a connection's read buffer reads from: what the idle
// wait read, then the socket.
type readSource struct {
	conn    net.Conn
	pending []byte
	// direct makes a read go straight to the socket fd without waiting,
	// while the poller says it is readable; directErr is what it met.
	direct    bool
	fd        int
	loop      *loopConn
	directErr error
}

func (s *readSource) Read(p []byte) (int, error) {
	if len(s.pending) > 0 {
		n := copy(p, s.pending)
		s.pending = s.pending[n:]
		return n, nil
	}
	if s.direct {
		var n int
		var err error
		if s.loop != nil {
			n, err = s.loop.readNow(p)
		} else {
			n, err = readNonblocking(s.fd, p)
		}
		if n > 0 {
			store.GlobalMetrics.RecordBytesIn(int64(n))
			return n, nil
		}
		if err == nil {
			err = io.EOF
		}
		s.directErr = err
		return 0, err
	}
	return s.conn.Read(p)
}

// readerPools holds idle read buffers, one pool per size.
var readerPools sync.Map

func readerPool(size int) *sync.Pool {
	if p, ok := readerPools.Load(size); ok {
		return p.(*sync.Pool)
	}
	p, _ := readerPools.LoadOrStore(size, &sync.Pool{New: func() any { return bufio.NewReaderSize(nil, size) }})
	return p.(*sync.Pool)
}

// awaitInput waits for the client to send more when nothing is buffered,
// holding no read buffer meanwhile: an idle client then costs its
// goroutine and little else, as Redis 7.4's shared query buffer does.
func (c *Connection) awaitInput() error {
	if c.onLoop() {
		return c.loop.await()
	}
	if c.src.conn == nil || c.bufReader != nil && c.bufReader.Buffered() > 0 || len(c.src.pending) > 0 {
		// A connection built without newConnection reads its own reader.
		return nil
	}
	c.releaseReader()
	if c.loop != nil && c.loop.returns() {
		return errParked
	}
	c.src.loop = nil
	br := c.readWhenReadable()
	for br == nil {
		n, err := c.conn.Read(c.wake[:])
		if n > 0 {
			// An error that came with data is met again on the next read.
			c.src.pending = c.wake[:n]
			br = readerPool(c.readBufSize).Get().(*bufio.Reader)
			br.Reset(&c.src)
			break
		}
		if err != nil {
			return err
		}
	}
	c.bufReader = br
	c.reader.Reset(br)
	return nil
}

// errParked ends the turn of a connection the event loops serve: nothing is
// left to run until more arrives.
var errParked = errors.New("connection waits for input")

// onLoop reports whether an event loop runs the connection's commands.
func (c *Connection) onLoop() bool { return c.loop != nil && c.loop.active() }

// leaveLoop gives the connection the running goroutine for good, before a
// command that waits for as long as the client likes, or writes to the
// socket from other goroutines. The event loop goes on in a new one.
func (c *Connection) leaveLoop() {
	if c.loop == nil {
		return
	}
	c.loop.calm = 0
	if c.onLoop() {
		if err := c.loop.leave(); err != nil {
			logger.Debug().Err(err).Int64("conn_id", c.ID).Msg("connection did not leave its loop")
		}
	}
}

// detachLoop lets the event loop go on in another goroutine while the
// running command waits.
func (c *Connection) detachLoop() {
	if c.onLoop() {
		c.loop.task.detach()
		c.loop.task = nil
	}
}

// repliesWait reports whether the event loop sends the replies of this turn
// once the other connections that are ready had theirs.
func (c *Connection) repliesWait() bool {
	return c.onLoop() && c.loop.task != nil && c.subscriber == nil && !c.killed.Load() && c.sink.pending() < maxHeldReplies
}

// sendReplies sends the replies kept so far, before a command waits.
func (c *Connection) sendReplies() error {
	if err := c.writer.Flush(); err != nil {
		return err
	}
	return c.sink.release()
}

// sendRepliesNow is sendReplies between two commands. A connection it fails
// on meets the error again when it reads or writes next.
func (c *Connection) sendRepliesNow() {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.sendReplies(); err != nil {
		logger.Debug().Err(err).Int64("conn_id", c.ID).Msg("pending replies not delivered")
	}
}

const (
	// wideReadBuffer is the size of the read buffer that a connection of an
	// event loop changes to when a command or what came at once does not
	// fit its own, and wideReads how often it then takes one of that size
	// without the same happening again.
	wideReadBuffer = 64 << 10
	wideReads      = 32
)

// widenReader moves what the read buffer holds, no part of which is lent, to
// a wide one.
func (c *Connection) widenReader() error {
	old := c.bufReader
	held, err := old.Peek(old.Buffered())
	if err != nil {
		return err
	}
	c.wideLeft = wideReads
	c.src.pending = held
	c.bufReader = getReader(c)
	_, err = c.bufReader.Peek(len(held))
	c.src.pending = nil
	c.reader.Reset(c.bufReader)
	putReader(old)
	return err
}

// releaseReader gives the read buffer, which holds nothing, back.
func (c *Connection) releaseReader() {
	if c.bufReader != nil {
		putReader(c.bufReader)
		c.bufReader = nil
	}
}

// getReader takes a read buffer from its pool and has it read c's source.
func getReader(c *Connection) *bufio.Reader {
	size := c.readBufSize
	if c.wideLeft > 0 {
		c.wideLeft--
		size = max(size, wideReadBuffer)
	}
	br := readerPool(size).Get().(*bufio.Reader)
	br.Reset(&c.src)
	return br
}

func putReader(br *bufio.Reader) {
	br.Reset(nil)
	readerPool(br.Size()).Put(br)
}

// readWhenReadable reads the socket straight into a pooled buffer, and
// while it holds nothing waits on the poller with the buffer back in its
// pool: two reads per pipeline (the one that meets EAGAIN and the one that
// gets it) where the wake buffer took three, and an idle connection still
// holds no buffer. It returns nil when it cannot (TLS, a deadline, an
// error or end of input), and the wake read then meets the same condition
// and reports it.
func (c *Connection) readWhenReadable() *bufio.Reader {
	if c.raw == nil {
		return nil
	}
	pool := readerPool(c.readBufSize)
	var br *bufio.Reader
	err := c.raw.Read(func(fd uintptr) bool {
		br = pool.Get().(*bufio.Reader)
		c.src.fd, c.src.direct, c.src.directErr = int(fd), true, nil
		br.Reset(&c.src)
		_, perr := br.Peek(1)
		c.src.direct = false
		if perr == nil {
			return true
		}
		br.Reset(nil)
		pool.Put(br)
		br = nil
		return !wouldBlock(c.src.directErr)
	})
	if err != nil && br != nil {
		br.Reset(nil)
		pool.Put(br)
		br = nil
	}
	return br
}

// commandRun is what the parts of runCommand leave for one another. It is
// on the connection because the holder of a busy stripe runs the later
// commands of a queued batch, and the connection then finishes the last.
type commandRun struct {
	cmd  string
	args [][]byte
	// out is where the command replies: the connection's writer, captured
	// for a blocking command, or nowhere when CLIENT REPLY suppresses it.
	out      *resp.Writer
	captured *bytes.Buffer
	// tally counts the command for its pipeline, nil for one that is
	// counted directly.
	tally *tallyEntry
	// traits are those of cmd.
	traits nameTraits
	// followed marks a command begun by followCommand.
	followed bool
	suppress bool
	blocking bool
	// executed reports that the router saw the command, and outStart is
	// where its reply begins, for CLUSTER SLOT-STATS.
	executed, ranAfterGate bool
	// othersRan reports that queued writes of other connections ran after
	// the command, before the next one.
	othersRan            bool
	outStart             int
	stopWatch, stopMerge func()
	err                  error
	// deferredMark is set for a write whose fsync was left to the end of
	// the pipeline: its reply starts at replyStart, and is replaced by
	// MISCONF if that fsync fails.
	deferredMark int64
	replyStart   int
	// plain marks a command the stripe's holder took from a queued batch:
	// a write that changes nothing about its connection.
	plain bool
	// quit is set when a command finished by a stripe's holder ends the
	// connection.
	quit bool
}

// execGated runs the part of the command that needs the write gate. For a
// write queued on a busy stripe it runs on the goroutine holding the stripe
// while this connection's goroutine waits (see writeGate.combine).
func (c *Connection) execGated() {
	ctx := &c.ctx
	errsBefore := c.writer.Errors()
	aof := c.srv.aof()
	var appended int64
	c.run.executed = true
	if aof != nil {
		appended = aof.Appended()
		ctx.DeferSync = c.hasPending()
		if aof.SyncsAlways() {
			c.detachLoop()
		}
		c.run.replyStart = c.sink.pending() + c.writer.Buffered()
	}
	c.srv.beginTrackedRead(ctx)
	c.run.err = c.router.Execute(ctx)
	if aof != nil {
		if now := aof.Appended(); now != appended && ctx.DeferSync {
			c.run.deferredMark = now
		}
	}
	c.srv.trackCommand(ctx, c.run.err != nil || c.writer.Errors() != errsBefore)
}

// execQueued is execGated for a command queued on a busy stripe, run by the
// stripe's holder. While this connection's goroutine waits, the holder goes
// on with the rest of its parsed batch, as long as the commands write keys of
// the same stripe: their data and the connection's are then in the cache of
// one core, and one wake-up covers them all. The last command is left for
// the connection to finish. It returns how many commands it ran.
func (c *Connection) execQueued() int {
	c.execGated()
	n := 1
	for ; c.nextQueued(); n++ {
		if c.run.quit = c.finishCommand(); c.run.quit {
			break
		}
		cmd, args := c.takePending()
		c.rawCmd = cmd
		cmd = command.CanonicalName(cmd)
		c.lastCmd = cmd
		c.beginCommand(cmd, args)
		c.run.plain = true
		if c.plugins != nil {
			if err := c.plugins.RunBeforeHooks(&c.ctx); err != nil {
				logger.Warn().Err(err).Int64("conn_id", c.ID).Msg("before-command hook error")
			}
		}
		c.sink.hold()
		c.run.outStart = c.sink.pending() + c.writer.Buffered()
		if refused, err := c.router.Admit(&c.ctx); refused {
			c.run.err, c.run.executed = err, true
		} else if !c.srv.refuseOnReplica(&c.ctx) {
			c.execGated()
		}
	}
	return n
}

// countQueuedRun counts the commands parsed ahead that the holder of stripe
// may run after the one about to be queued there: writes of one key on that
// stripe, while the connection is in no state in which a command does more
// than that. The connection counts them before it queues, so the holder,
// which every writer of the stripe waits for, does not have to.
func (c *Connection) countQueuedRun(stripe int) int {
	if c.subscriber != nil || c.replyOff || c.replySkip || c.transaction.IsActive() {
		return 0
	}
	pend := c.pend[c.pendHead:]
	for i := range pend {
		cmd, args := command.CanonicalName(pend[i].cmd), pend[i].args
		if c.traits(cmd)&^ntTallied != ntWrite || globalRead(cmd, args) {
			return i
		}
		if key, ok := c.ctx.SoleFirstKeyOf(cmd, args); !ok || stripeOf(key) != stripe {
			return i
		}
	}
	return len(pend)
}

// nextQueued reports whether the holder of the stripe may finish this
// connection's command and run the next of its batch, and counts it. No
// script can be running then: it would hold the whole gate.
func (c *Connection) nextQueued() bool {
	ctx := &c.ctx
	if c.queuedRun == 0 || ctx.AfterGate != nil || ctx.Handoff != nil || ctx.CloseConnection || c.killed.Load() ||
		c.srv.pauseActive() || c.sink.pending()+c.writer.Buffered() >= maxHeldReplies {
		return false
	}
	c.queuedRun--
	return true
}

// combinable reports whether the command planned into want may be queued on
// its stripe for the holder to run: a plain write of one stripe, which
// neither blocks nor may need more of the gate than it planned.
func (c *Connection) combinable(want *gateHold, ctx *command.Context, blocking bool) bool {
	return c.srv != nil && !want.exclusive && !want.read && len(want.stripes) == 1 &&
		!blocking && ctx.KeyHeld == nil && ctx.AfterGate == nil
}

// takeOrQueue takes want, a single-stripe write hold, or has the stripe's
// holder run the command. It returns the hold now kept in heldGate, nil if
// the command ran without this connection holding the stripe, and sets ran
// when the command has run.
func (c *Connection) takeOrQueue(want *gateHold, ran *bool) *gateHold {
	g := want.g
	g.global.RLock()
	if c.srv.pauseActive() {
		// A pause has to see this write wait like any other.
		g.global.RUnlock()
		want.lock()
		c.heldGate = want
		return want
	}
	if g.stripes[want.stripes[0]].TryLock() {
		c.heldGate = want
		return want
	}
	if c.combineReq == nil {
		c.combineReq = newCombineReq(c.execQueued)
	}
	c.queuedRun = c.countQueuedRun(want.stripes[0])
	r := c.combineReq
	held, done := g.combine(want.stripes[0], r)
	*ran = done
	if p := r.panicked; p != nil {
		r.panicked = nil
		if held {
			c.heldGate = want
		} else {
			g.global.RUnlock()
		}
		panic(p)
	}
	if held {
		c.heldGate = want
		return want
	}
	g.global.RUnlock()
	return want
}

// maxGateBatch bounds how many pipelined commands run under one gate hold
// before other connections get a turn.
const maxGateBatch = 64

// releaseGate drops the gate hold kept from the previous command.
func (c *Connection) releaseGate() {
	if c.heldGate != nil {
		if !c.gateWaiting {
			c.heldGate.unlock()
		}
		c.heldGate = nil
		c.heldCount = 0
		c.gateWaiting = false
	}
}

// internalAuth reports whether the command is the AUTH another node of the
// cluster opens its connections with ("internal connection" is one
// argument, the user name). CLIENT PAUSE does not hold it: it is
// how CacheStorm's nodes reach each other, where Redis' nodes need none, so
// a pause holds their first real command as Redis would.
func internalAuth(cmd string, args [][]byte) bool {
	return cmd == "AUTH" && len(args) == 2 && string(args[0]) == "internal connection"
}

// escalateGate trades the stripes the running command holds for the whole
// gate, waiting out a pause that began meanwhile as taking it afresh would.
func (c *Connection) escalateGate(cmd string) {
	c.releaseGate()
	h := &gateHold{g: &c.srv.gate, exclusive: true}
	h.lock()
	if c.srv.pauseActive() && c.srv.pausedNow(cmd) {
		h.unlock()
		c.srv.waitWhilePaused(cmd)
		h.lock()
	}
	c.heldGate = h
	c.waitHold = h
}

// keepGate reports whether the hold of the command that just ran may be kept
// for the next one: only for a shared (non-exclusive) hold, a command that
// did not block, and a next command already complete in the read buffer, so
// the hold is never kept while waiting on the network.
func (c *Connection) keepGate(h *gateHold, ctx *command.Context, blocking bool) bool {
	if h.exclusive || blocking || c.subscriber != nil || c.heldCount+1 >= maxGateBatch || ctx.CloseConnection || ctx.Handoff != nil || c.killed.Load() {
		return false
	}
	return c.hasPending()
}

// pendingCommand is a command parsed ahead, waiting its turn in a batch.
type pendingCommand struct {
	cmd  string
	args [][]byte
}

// hasPending reports whether commands parsed ahead are waiting to run.
func (c *Connection) hasPending() bool { return c.pendHead < len(c.pend) }

// takePending returns the next command parsed ahead; there must be one.
func (c *Connection) takePending() (string, [][]byte) {
	p := c.pend[c.pendHead]
	c.pend[c.pendHead] = pendingCommand{}
	c.pendHead++
	return p.cmd, p.args
}

func (c *Connection) commandBuffered() bool {
	if c.bufReader == nil {
		return false
	}
	n := c.bufReader.Buffered()
	if n == 0 {
		return false
	}
	buf, err := c.bufReader.Peek(n)
	return err == nil && resp.HasCompleteNonEmptyCommand(buf)
}

// batchBreakers end a parsed batch: they change how the commands after them
// are read (AUTH and HELLO the unauthenticated limits, SYNC, PSYNC and
// MONITOR hand the connection over, RESET and QUIT end it), or wait.
var batchBreakers = map[string]bool{
	"AUTH": true, "HELLO": true, "SYNC": true, "PSYNC": true, "MONITOR": true,
	"RESET": true, "QUIT": true, "REPLCONF": true,
}

// nextCommand returns the next command to run. When it reads from the
// network it also parses every further complete command already buffered,
// up to a batch, so a pipeline is parsed before its batch takes the write
// gate instead of one command at a time while holding it; the gate is then
// held only while the batch runs. A read error met while parsing ahead is
// returned once the commands before it have run.
func (c *Connection) nextCommand() (string, [][]byte, error) {
	if c.hasPending() {
		cmd, args := c.takePending()
		return cmd, args, nil
	}
	c.pend, c.pendHead = c.pend[:0], 0
	c.reader.ReturnArgs()
	if err := c.pendErr; err != nil {
		c.pendErr = nil
		return "", nil, err
	}
	if err := c.awaitInput(); err != nil {
		return "", nil, err
	}
	unauth := !c.authenticated && c.router.RequirePass() != ""
	c.reader.SetUnauthenticated(unauth)
	came := 0
	if c.onLoop() {
		came = c.bufReader.Buffered()
	}
	cmd, args, whole := c.reader.ReadBufferedCommand()
	if whole && came >= c.readBufSize && came > 0 {
		// A pipeline longer than the buffer: read at once from now on.
		c.wideLeft = wideReads
	}
	for !whole && c.onLoop() {
		need := c.reader.PrefixNeeds(max(wideReadBuffer, c.bufReader.Size()))
		if need == 0 {
			break
		}
		if need > c.bufReader.Size() {
			if err := c.widenReader(); err != nil {
				return "", nil, err
			}
		}
		if err := c.loop.awaitRest(); err != nil {
			return "", nil, err
		}
		cmd, args, whole = c.reader.ReadBufferedCommand()
	}
	var err error
	if !whole {
		cmd, args, err = c.reader.ReadClientCommand()
	}
	if err != nil || unauth || c.bufReader == nil || !c.batchable(cmd) {
		return cmd, args, err
	}
	for len(c.pend) < maxGateBatch-1 {
		n := c.bufReader.Buffered()
		if n == 0 {
			break
		}
		next, nargs, whole := c.reader.ReadBufferedCommand()
		if !whole {
			buf, perr := c.bufReader.Peek(n)
			if perr != nil || !resp.HasCompleteNonEmptyCommand(buf) {
				break
			}
			var nerr error
			if next, nargs, nerr = c.reader.ReadClientCommand(); nerr != nil {
				c.pendErr = nerr
				break
			}
		}
		c.pend = append(c.pend, pendingCommand{cmd: next, args: nargs})
		if !c.batchable(next) {
			break
		}
	}
	if len(c.pend) > 0 || len(args) > 2 && c.traits(cmd).has(ntAllKeys|ntKeyPairs) {
		c.prefetch(cmd, args)
	}
	return cmd, args, nil
}

// prefetch prepares the lookups of cmd and the commands parsed ahead of it.
func (c *Connection) prefetch(cmd string, args [][]byte) {
	var keys [store.PrefetchMax][]byte
	n := 0
	add := func(cmd string, args [][]byte) {
		switch t := c.traits(cmd); {
		case t.has(ntSoleKey):
			n += copy(keys[n:], args[:min(len(args), 1)])
		case t.has(ntAllKeys):
			n += copy(keys[n:], args)
		case t.has(ntKeyPairs):
			for i := 0; i < len(args) && n < len(keys); i += 2 {
				keys[n] = args[i]
				n++
			}
		}
	}
	add(cmd, args)
	for i := range c.pend {
		add(c.pend[i].cmd, c.pend[i].args)
	}
	st := c.store
	if c.dbs != nil {
		if db := c.dbs.DB(c.db); db != nil {
			st = db
		}
	}
	st.Prefetch(keys[:n])
}

// batchable reports whether commands after cmd may be parsed before it runs.
func (c *Connection) batchable(cmd string) bool {
	return !c.traits(command.CanonicalName(cmd)).has(ntBatchBreak | ntBlocking)
}

// unblock ends the blocking command the connection is waiting in, as a
// timeout or, withError, with the UNBLOCKED error.
func (c *Connection) unblock(withError bool) bool {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	if c.unblockCh == nil {
		return false
	}
	c.unblockErr = withError
	close(c.unblockCh)
	c.unblockCh = nil
	return true
}

// beginBlocking arms CLIENT UNBLOCK for a blocking command and returns the
// channel that closes when the command is unblocked.
func (c *Connection) beginBlocking() <-chan struct{} {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	c.unblockErr = false
	c.unblockCh = make(chan struct{})
	return c.unblockCh
}

// endBlocking disarms CLIENT UNBLOCK and reports whether the command was
// unblocked with the error.
func (c *Connection) endBlocking() bool {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	c.unblockCh = nil
	c.blocked.Store(false)
	return c.unblockErr
}

// mergeDone closes the returned channel once either input closes; stop
// releases the goroutine when the command finishes first.
func mergeDone(a, b <-chan struct{}) (<-chan struct{}, func()) {
	if a == nil {
		return b, func() {}
	}
	out := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		select {
		case <-a:
			close(out)
		case <-b:
			close(out)
		case <-stop:
		}
	}()
	return out, func() { close(stop) }
}

// countingConn wraps a connection and feeds the global byte counters so the
// advertised bytes_in/bytes_out statistics reflect real traffic.
type countingConn struct {
	net.Conn
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		store.GlobalMetrics.RecordBytesIn(int64(n))
	}
	return n, err
}

func (c *countingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		store.GlobalMetrics.RecordBytesOut(int64(n))
	}
	return n, err
}

// deadlineWriterConn re-arms the socket write deadline immediately before each
// write, instead of latching one deadline for a whole command.
//
// Handle() arms a write deadline before router.Execute, but blocking commands
// (BLPOP, BRPOPLPUSH, XREAD BLOCK ...) wait inside Execute for as long as the
// client asked. A deadline armed before the block expires while the command is
// still running, so the reply of a completed, successful command was dropped and
// the client disconnected having received nothing. Refreshing per write still
// bounds each individual write against a stalled peer — it just no longer
// charges the command's own execution time against the reply's deadline.
type deadlineWriterConn struct {
	net.Conn
	// timeout points at Connection.writeTimeout rather than copying it: the
	// accept path (server.go) assigns the configured timeout after
	// NewConnection has returned, so a copy would pin the default forever.
	timeout *time.Duration
}

func (d *deadlineWriterConn) Write(b []byte) (int, error) {
	if lc, ok := d.Conn.(*loopConn); !ok || !lc.active() {
		_ = d.SetWriteDeadline(time.Now().Add(*d.timeout))
	}
	return d.Conn.Write(b)
}

// replySink sits between the connection's buffered writers and the socket.
// While held it keeps output in memory, so a command never writes to the
// socket while it holds the server's write gate: a client that reads its
// replies slowly would otherwise keep the gate, and with it every other
// client, waiting on the socket. Releasing it writes what it kept, in order;
// a write made while it is not held first drains what it kept.
type replySink struct {
	conn net.Conn
	// beforeWrite runs before output goes to the socket: it hands the AOF
	// what the replies acknowledge.
	beforeWrite func() error
	held        bool
	buf         bytes.Buffer
	// big is a buffer from bigReplyBuffers that the held output moved to
	// once it outgrew maxKeptReplyBuffer; it goes back at release.
	big *bytes.Buffer
	// deferred are the held replies of writes whose fsync, under
	// appendfsync always, is the one made before the output goes out;
	// unsynced reports whether a mark is still not fsynced.
	deferred []deferredReply
	unsynced func(mark int64) bool
}

// deferredReply is where a deferred write's reply lies in the held output,
// and how much of the AOF must be fsynced before it may go out.
type deferredReply struct {
	start, end int
	mark       int64
}

// deferWrite records that the held output from start on is the reply of a
// write appended up to mark, whose fsync is left to the release.
func (s *replySink) deferWrite(start int, mark int64) {
	if end := s.pending(); end > start {
		s.deferred = append(s.deferred, deferredReply{start: start, end: end, mark: mark})
	}
}

// failDeferred replaces the replies of deferred writes that were not
// fsynced with MISCONF, as each would have got with an fsync of its own,
// so the pipeline stays aligned and no reply acknowledges a write a crash
// can lose. Every other write's fsync was its own, before its reply.
func (s *replySink) failDeferred(b *bytes.Buffer) {
	if s.unsynced == nil || len(s.deferred) == 0 {
		return
	}
	out := b.Bytes()
	var fixed bytes.Buffer
	prev := 0
	for _, d := range s.deferred {
		if !s.unsynced(d.mark) || d.start < prev || d.end > len(out) {
			continue
		}
		fixed.Write(out[prev:d.start])
		fixed.WriteString("-" + errAOFUnavailable.Error() + "\r\n")
		prev = d.end
	}
	fixed.Write(out[prev:])
	b.Reset()
	b.Write(fixed.Bytes())
}

// maxHeldReplies bounds how much pipelined output is kept before it is
// written, so a long pipeline does not grow the buffer without limit.
const maxHeldReplies = 64 << 10

// maxKeptReplyBuffer is the most reply buffer a connection keeps between
// pipelines.
const maxKeptReplyBuffer = 16 << 10

// maxPooledReplyBuffer is the largest buffer returned to bigReplyBuffers; a
// bigger one held a single huge reply and is left to the collector.
const maxPooledReplyBuffer = 8 << 20

// bigReplyBuffers lends the buffers that pipelines of large replies need,
// so a connection neither keeps one while idle nor grows a new one from
// nothing for every pipeline.
var bigReplyBuffers = sync.Pool{New: func() any {
	return bytes.NewBuffer(make([]byte, 0, maxHeldReplies+maxHeldReplies/2))
}}

// heldBuf is the buffer the kept output is in.
func (s *replySink) heldBuf() *bytes.Buffer {
	if s.big != nil {
		return s.big
	}
	return &s.buf
}

func (s *replySink) Write(p []byte) (int, error) {
	if s.held {
		if s.big == nil && s.buf.Len()+len(p) > maxKeptReplyBuffer {
			s.big = bigReplyBuffers.Get().(*bytes.Buffer)
			s.big.Write(s.buf.Bytes())
			s.buf.Reset()
		}
		return s.heldBuf().Write(p)
	}
	if err := s.release(); err != nil {
		return 0, err
	}
	if s.beforeWrite != nil {
		// release left no deferred reply; a failure is logged and kept.
		if err := s.beforeWrite(); err != nil {
			s.deferred = s.deferred[:0]
		}
	}
	return s.conn.Write(p)
}

func (s *replySink) hold() { s.held = true }

// pending is how much output is kept.
func (s *replySink) pending() int { return s.heldBuf().Len() }

// release writes the kept output to the socket and stops holding.
func (s *replySink) release() error {
	s.held = false
	b := s.heldBuf()
	if b.Len() == 0 {
		return nil
	}
	if s.beforeWrite != nil && s.beforeWrite() != nil {
		s.failDeferred(b)
	}
	s.deferred = s.deferred[:0]
	_, err := s.conn.Write(b.Bytes())
	b.Reset()
	if s.big != nil {
		if s.big.Cap() <= maxPooledReplyBuffer {
			bigReplyBuffers.Put(s.big)
		}
		s.big = nil
	}
	return err
}

// idleTimeout is how long the connection may sit idle between commands; the
// server's live CONFIG timeout wins over the connection's own setting.
func (c *Connection) idleTimeout() time.Duration {
	if c.srv != nil {
		return time.Duration(c.srv.idleTimeout.Load())
	}
	return c.readTimeout
}

func NewConnection(id int64, conn net.Conn, s *store.Store, r *command.Router, pm *plugin.Manager) *Connection {
	return newConnection(id, conn, s, r, pm, connectionOptions{keepAlive: defaultKeepAlivePeriod})
}

func newConnection(id int64, conn net.Conn, s *store.Store, r *command.Router, pm *plugin.Manager, opts connectionOptions) *Connection {
	// Keep-alive needs the raw TCP connection: Handle()'s type assertion
	// would miss the counting wrapper installed below. A zero period turns
	// keep-alive off, as Redis' tcp-keepalive 0 does.
	setKeepAlive(conn, opts.keepAlive)
	if opts.readBufferSize <= 0 {
		opts.readBufferSize = defaultReadBufferSize
	}
	if opts.writeBufferSize <= 0 {
		opts.writeBufferSize = defaultWriteBufferSize
	}

	cc := &countingConn{Conn: conn}
	sink := &replySink{conn: cc}
	c := &Connection{
		ID:           id,
		conn:         cc,
		sink:         sink,
		writer:       resp.NewWriter(bufio.NewWriterSize(sink, opts.writeBufferSize)),
		store:        s,
		router:       r,
		plugins:      pm,
		namespace:    "default",
		createdAt:    time.Now(),
		writeTimeout: defaultWriteTimeout,
		transaction:  command.NewTransaction(),
		keepAlive:    opts.keepAlive,
		readBufSize:  opts.readBufferSize,
		writeBufSize: opts.writeBufferSize,
	}
	c.fd.Store(int64(socketFD(conn)))
	c.info.multi = -1
	c.src.conn = cc
	c.raw = rawSocket(conn)
	c.bufReader = readerPool(opts.readBufferSize).Get().(*bufio.Reader)
	c.bufReader.Reset(&c.src)
	c.reader = resp.NewReader(c.bufReader)
	// Keep-alive was set on the raw TCP connection above, before this wrapper,
	// so the deadline refresh sits between the byte counters and the socket.
	// The wrapper reads Connection.writeTimeout live, so the configured timeout
	// the accept path assigns later is honoured on every write.
	cc.Conn = &deadlineWriterConn{Conn: conn, timeout: &c.writeTimeout}

	// Track the connection so CONNECTION.INFO, CONNECTION.LIST and
	// CONNECTION.COUNT report the live connections.
	c.connInfo = command.TrackConnection(id, conn.RemoteAddr().String())

	return c
}

// setKeepAlive sets TCP keep-alive probes every period, or none for 0.
func setKeepAlive(conn net.Conn, period time.Duration) {
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	if period > 0 {
		tcpConn.SetKeepAlive(true)
		tcpConn.SetKeepAlivePeriod(period)
	} else {
		tcpConn.SetKeepAlive(false)
	}
}

// armIdleDeadline sets how long the next read may wait. Redis never times
// out a pub/sub client for idleness: it is expected to sit silently waiting
// for messages. Without a configured read_timeout no client is, as with
// Redis' timeout 0.
func (c *Connection) armIdleDeadline() {
	if idle := c.idleTimeout(); idle > 0 && !c.subscribed() {
		c.conn.SetReadDeadline(time.Now().Add(idle))
	} else {
		c.conn.SetReadDeadline(time.Time{})
	}
}

func (c *Connection) Handle() {
	defer c.Close()
	// The gate hold and the tally belong to this goroutine: they are dropped
	// here, not in Close, which shutdown may call from another goroutine.
	defer c.flushTally()
	defer c.releaseGate()
	defer c.recoverPanic()

	logger.Debug().
		Int64("conn_id", c.ID).
		Str("remote", c.conn.RemoteAddr().String()).
		Msg("client connected")
	c.serve()
}

// turn is Handle for a connection the event loops serve: it runs what the
// client sent. It reports whether the connection now waits for more, false
// when it is closed.
func (c *Connection) turn() (parked bool) {
	defer func() {
		if !parked {
			c.flushTally()
			c.Close()
		}
	}()
	defer c.releaseGate()
	defer c.recoverPanic()
	return c.serve()
}

// serve runs the client's commands until the connection has to close or,
// served by an event loop, has nothing left to run, which it reports.
func (c *Connection) serve() (parked bool) {
	for {
		if !c.hasPending() {
			// Within a parsed batch nothing is read before the next command.
			c.armIdleDeadline()
		}
		// Checked after the deadline is armed: Drain sets the flag and then
		// moves the deadline to now, so either this check sees the flag or
		// the read below is interrupted by Drain's deadline.
		if c.draining.Load() && !c.hasPending() && (c.bufReader == nil || c.bufReader.Buffered() == 0) {
			c.sendRepliesNow()
			return false
		}
		// A hold is kept only across the commands of one parsed batch, so
		// the next batch is parsed with the gate free for other clients.
		if c.heldGate != nil && !c.hasPending() {
			c.releaseGate()
		}
		cmd, args, err := c.nextCommand()
		if err == errParked {
			return true
		}
		if err != nil {
			// Replies kept for a pipeline go out before the connection
			// reports the error or closes.
			c.releaseGate()
			c.writeMu.Lock()
			if ferr := c.writer.Flush(); ferr == nil {
				if rerr := c.sink.release(); rerr != nil {
					logger.Debug().Err(rerr).Int64("conn_id", c.ID).Msg("pending replies not delivered")
				}
			}
			c.writeMu.Unlock()
			if err == io.EOF || isClosedError(err) {
				return false
			}
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				return false
			}
			if err == resp.ErrQueryBufferLimit {
				logger.Warn().Int64("conn_id", c.ID).Str("addr", c.RemoteAddr()).Msg("closing client that reached max query buffer length (client-query-buffer-limit)")
				return false
			}
			if isProtocolError(err) {
				// Redis tells the client why before it drops the connection.
				c.writeMu.Lock()
				c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
				c.writer.WriteError("ERR Protocol error: " + err.Error())
				c.writeMu.Unlock()
				logger.Debug().Err(err).Int64("conn_id", c.ID).Msg("protocol error")
				return false
			}
			logger.Error().Err(err).Int64("conn_id", c.ID).Msg("read error")
			return false
		}

		c.rawCmd = cmd
		cmd = command.CanonicalName(cmd)
		c.lastCmd = cmd

		if c.handler != nil {
			c.handler.Command(cmd, args)
			continue
		}

		if c.srv != nil && c.srv.pauseActive() && !internalAuth(cmd, args) {
			c.releaseGate()
			c.detachLoop()
			c.sendRepliesNow()
			c.srv.waitWhilePaused(cmd)
			c.lastEnd = time.Time{}
		}
		if c.runCommand(cmd, args) {
			// QUIT, a handoff or a write error ends the connection; replies
			// kept for the pipeline before it still go out.
			c.releaseGate()
			c.writeMu.Lock()
			if err := c.writer.Flush(); err == nil {
				if err := c.sink.release(); err != nil {
					logger.Debug().Err(err).Int64("conn_id", c.ID).Msg("pending replies not delivered")
				}
			}
			c.writeMu.Unlock()
			return false
		}
	}
}

// runCommand executes one command and reports whether the connection should
// close. It holds writeMu throughout, so Pub/Sub frames written by the
// delivery goroutine never interleave with a reply; the deferred unlock keeps
// a panicking command from wedging that goroutine.
// crossProtocolAttack reports whether cmd is the first word of an HTTP
// request line or header Redis refuses, POST and Host:, in any case.
func crossProtocolAttack(cmd string) bool {
	switch len(cmd) {
	case 4:
		return strings.EqualFold(cmd, "POST")
	case 5:
		return strings.EqualFold(cmd, "HOST:")
	}
	return false
}

func (c *Connection) runCommand(cmd string, args [][]byte) (quit bool) {
	if crossProtocolAttack(cmd) {
		// A browser made to send an HTTP request to this port: its body
		// could hold commands. Redis drops the connection without a reply.
		addr := c.remoteAddr
		if addr == "" && c.conn != nil {
			addr = c.conn.RemoteAddr().String()
		}
		logger.Warn().Str("addr", addr).Msg("Possible SECURITY ATTACK detected. It looks like somebody is sending POST or Host: commands to CacheStorm. This is likely due to an attacker attempting to use Cross Protocol Scripting to compromise your instance. Connection aborted.")
		return true
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	{
		// Frames queued before this command was read go out ahead of its
		// reply, as they would have in Redis's output buffer.
		for sub := c.subscriber; sub != nil; {
			if err := c.writePendingLocked(sub); err != nil {
				return true
			}
			if len(sub.Channel()) == 0 || sub.IsOverflowed() {
				break
			}
		}

		// RESP3 carries pub/sub messages out of band, so a subscribed RESP3
		// client may run any command, as in Redis.
		if c.subscribed() && !c.writer.IsRESP3() {
			if handled := c.handleSubscribedMode(cmd, args); handled {
				command.BumpConnectionCommand(c.ID)
				return false
			}
		}

		run := &c.run
		c.beginCommand(cmd, args)
		ctx, blocking := &c.ctx, run.blocking

		if cmd == "QUIT" {
			c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
			c.writer.WriteOK()
			return true
		}

		if c.plugins != nil {
			if err := c.plugins.RunBeforeHooks(ctx); err != nil {
				logger.Warn().Err(err).Int64("conn_id", c.ID).Msg("before-command hook error")
			}
		}

		if blocking {
			c.leaveLoop()
			if c.sink.pending() > 0 {
				c.releaseGate()
				if err := c.sendReplies(); err != nil {
					return true
				}
			}
			var gone <-chan struct{}
			gone, run.stopWatch = c.watchDisconnect()
			ctx.Done, run.stopMerge = mergeDone(gone, c.beginBlocking())
			c.blocked.Store(true)
			defer c.blocked.Store(false)
		}
		c.sink.hold()
		run.outStart = c.sink.pending() + c.writer.Buffered()
		if busy := c.router.ScriptBusy(cmd, args); busy != "" {
			// A script has run for busy-reply-threshold: Redis refuses
			// the other clients' commands, and a transaction they queue
			// into fails at EXEC.
			c.releaseGate()
			if c.transaction.IsActive() {
				c.transaction.Abort()
			}
			run.err = errors.New(busy)
		} else if refused, aerr := c.router.Admit(ctx); refused {
			c.releaseGate()
			run.err = aerr
			run.executed = true
		} else if c.srv != nil && c.srv.refuseOnReplica(ctx) {
			c.releaseGate()
		} else {
			// The hold is recorded in heldGate as soon as it is taken, so a
			// panicking command still has it released by Handle.
			buf := &c.holds[0]
			if c.heldGate == buf {
				buf = &c.holds[1]
			}
			want := c.srv.planGate(ctx, run.traits, buf)
			ran := false
			ctx.AtOnce = !blocking
			if want != nil {
				if !c.heldGate.covers(want) {
					c.releaseGate()
					if want.tryLock() {
						c.heldGate = want
					} else {
						ctx.AtOnce = false
						if c.combinable(want, ctx, blocking) {
							want = c.takeOrQueue(want, &ran)
						} else {
							want.lock()
							c.heldGate = want
						}
					}
				}
			}
			if ran {
				// The command ran while queued on its stripe.
			} else if want != nil {
				if c.srv.pauseActive() && !internalAuth(cmd, args) && c.srv.pausedNow(cmd) {
					// A pause that began after the check before this
					// command waits for the writes holding the gate, so a
					// write that took the gate after it must wait too.
					c.releaseGate()
					c.detachLoop()
					c.srv.waitWhilePaused(cmd)
					want.lock()
					c.heldGate = want
					ctx.AtOnce = false
				}
				c.waitHold = c.heldGate
				if c.beforeWait == nil {
					c.beforeWait = func() { c.waitHold.unlock(); c.gateWaiting = true }
					c.afterWait = func() { c.waitHold.lock(); c.gateWaiting = false }
				}
				ctx.BeforeWait, ctx.AfterWait = c.beforeWait, c.afterWait
				if ctx.KeyHeld != nil {
					if c.escalate == nil {
						c.escalate = func() { c.escalateGate(c.ctx.Command) }
					}
					ctx.Escalate = c.escalate
				}
			} else {
				c.releaseGate()
			}
			if run.quit {
				return true
			}
			if !ran {
				if h := c.heldGate; h != nil && h.exclusive && !blocking {
					thaw := c.srv.freezeCommandTime(ctx)
					c.execGated()
					thaw()
				} else {
					c.execGated()
				}
			}
			if h := c.heldGate; h != nil && !h.read && !h.exclusive && len(h.stripes) == 1 && h.g.queues[h.stripes[0]].waiting.Load() != 0 {
				// Run the writes that queued on the stripe meanwhile.
				h.g.drain(h.stripes[0], maxCombine)
				run.othersRan = true
			}
			if after := ctx.AfterGate; after != nil && run.err == nil {
				// The command's effects are recorded; the rest (asking the
				// other masters of a cluster) runs without the locks.
				ctx.AfterGate = nil
				run.ranAfterGate = true
				c.releaseGate()
				c.detachLoop()
				if aerr := after(); aerr != nil {
					logger.Debug().Err(aerr).Int64("conn_id", c.ID).Msg("reply after the gate not written")
				}
			} else if c.heldGate != nil {
				if c.keepGate(c.heldGate, ctx, run.stopMerge != nil) {
					c.heldCount++
				} else {
					c.releaseGate()
				}
			}
		}
		return c.finishCommand()
	}
}

// beginCommand sets up the connection's context and run for a command.
func (c *Connection) beginCommand(cmd string, args [][]byte) {
	traits := c.traits(cmd)
	if c.steady && traits.has(ntTallied) {
		c.followCommand(cmd, args, traits)
		return
	}
	c.steady = false
	c.run = commandRun{cmd: cmd, args: args, traits: traits}
	run := &c.run
	st := c.store
	if c.dbs != nil {
		if db := c.dbs.DB(c.db); db != nil {
			st = db
		}
	}
	// Within a batch a command starts where the one before it ended.
	now := c.lastEnd
	if now.IsZero() {
		now = time.Now()
	}
	c.noteCommand(cmd, args, now)
	c.srv.feedMonitors(c, c.db, c.rawCmd, cmd, args)
	out := c.writer
	replyCmd := cmd == "CLIENT" && len(args) > 0 && strings.EqualFold(string(args[0]), "REPLY")
	run.suppress = (c.replyOff || c.replySkip) && !replyCmd
	if run.suppress {
		out = resp.NewWriter(io.Discard)
		out.SetRESP3(c.writer.IsRESP3())
	}
	if !replyCmd {
		c.replySkip = false
	}
	run.blocking = traits.has(ntBlocking)
	if run.blocking && !run.suppress {
		run.captured = &bytes.Buffer{}
		out = resp.NewWriter(run.captured)
		out.SetRESP3(c.writer.IsRESP3())
	}
	if c.transaction == nil {
		c.transaction = command.NewTransaction()
	}
	if c.remoteAddr == "" {
		c.remoteAddr = c.conn.RemoteAddr().String()
	}
	run.out = out
	c.fillContext(&c.ctx, st, now)
	if traits.has(ntTallied) {
		run.tally = c.tallyOf(cmd, traits.has(ntWrite))
		c.ctx.Tally = &run.tally.calls
	} else {
		c.flushTally()
	}
}

// fillContext makes ctx the context of the running command.
func (c *Connection) fillContext(ctx *command.Context, st *store.Store, now time.Time) {
	command.ResetConnectionContext(ctx, c.run.cmd, c.run.args, st, c.run.out, c.ID, c.remoteAddr, c.transaction, now)
	ctx.DB = c.db
	ctx.DBs = c.dbs
	// Share the subscriber across commands so PubSub state persists
	if c.subscriber != nil {
		ctx.Subscriber = c.subscriber
	}
	// Auth state lives on the connection; the Context is per-command.
	ctx.SetAuthenticated(c.authenticated)
	ctx.ACLUser = c.aclUser
	ctx.ClientName = c.clientName
	ctx.ReplConf = &c.replConf
	ctx.ClusterConn = &c.clusterConn
	ctx.CanDefer = true
}

// followCommand is beginCommand for a command that finds the connection
// steady: everything ctx says of the connection still holds.
func (c *Connection) followCommand(cmd string, args [][]byte, traits nameTraits) {
	c.run = commandRun{cmd: cmd, args: args, out: c.writer, followed: true, traits: traits}
	st := c.store
	if c.dbs != nil {
		if db := c.dbs.DB(c.db); db != nil {
			st = db
		}
	}
	now := c.lastEnd
	if now.IsZero() {
		now = time.Now()
	}
	if !c.hasPending() {
		// CLIENT LIST shows the last command of a pipeline.
		c.noteCommand(cmd, args, now)
	}
	c.srv.feedMonitors(c, c.db, c.rawCmd, cmd, args)
	c.ctx.Follow(cmd, args, st, now)
	c.run.tally = c.tallyOf(cmd, traits.has(ntWrite))
	c.ctx.Tally = &c.run.tally.calls
	if checkFollowed != nil {
		checkFollowed(c)
	}
}

// checkFollowed, when a test sets it, looks at every context followCommand
// made.
var checkFollowed func(c *Connection)

// keepState carries what a command changed on its context, which is made
// afresh for the next one, back onto the connection. It reports whether the
// connection should close.
func (c *Connection) keepState() (quit bool) {
	ctx := &c.ctx
	if ctx.ResetConnection {
		if c.srv != nil {
			c.srv.monitor.remove(c.ID)
		}
		c.clusterConn = command.ClusterConn{}
		c.replySkip = false
		c.setClientFlags(-1, -1)
	}
	if ctx.ClientNoEvict != 0 || ctx.ClientNoTouch != 0 {
		c.setClientFlags(ctx.ClientNoEvict, ctx.ClientNoTouch)
	}
	// Capture subscriber if created during this command (e.g. SUBSCRIBE)
	if ctx.Subscriber != nil && c.subscriber == nil {
		c.leaveLoop()
		c.subscriber = ctx.Subscriber
		c.startDelivery(c.subscriber)
		if c.srv != nil && c.srv.tracker != nil {
			c.srv.tracker.register(c)
		}
	}
	// Carry auth state back onto the connection: AUTH sets the flag on
	// the Context, which is rebuilt from scratch for the next command.
	c.authenticated = ctx.IsAuthenticated()
	if c.dbs == nil && ctx.DBs != nil {
		c.dbs = ctx.DBs
	}
	c.db = ctx.DB
	c.aclUser = ctx.ACLUser
	c.clientName = ctx.ClientName
	if ctx.ClientLibName != "" || ctx.ClientLibVer != "" {
		c.setLibInfo(ctx.ClientLibName, ctx.ClientLibVer)
	}
	switch ctx.ReplyMode {
	case "on":
		c.replyOff = false
	case "off":
		c.replyOff = true
	case "skip":
		c.replySkip = true
	}
	if c.subscriber != nil {
		total := int64(c.subscriber.TotalSubscriptions())
		chans, shards := int64(c.subscriber.SubscriptionCount()), int64(c.subscriber.ShardSubscriptionCount())
		c.subCounts.Store(chans)
		c.ssubCounts.Store(shards)
		c.psubCounts.Store(total - chans - shards)
		c.subscribing.Store(total > 0)
	}
	if ctx.Handoff != nil {
		c.handedOff.Store(true)
	}
	if ctx.CloseConnection {
		c.killed.Store(true)
	}
	if ctx.Monitor && c.srv != nil && c.subscriber != nil {
		c.srv.monitor.add(c)
	}
	c.publishInfo()

	if ctx.Handoff != nil {
		c.releaseGate()
		c.leaveLoop()
		_ = c.writer.Flush()
		if err := c.sink.release(); err != nil {
			return true
		}
		c.handler = ctx.Handoff(c.conn)
	}
	return false
}

// finishCommand does what is left of a command once it ran and the gate is
// released or kept: errors, statistics, the state it changed on the
// connection, and the socket write that ends a pipeline. It reports whether
// the connection should close.
func (c *Connection) finishCommand() (quit bool) {
	run, ctx := &c.run, &c.ctx
	cmd, args := run.cmd, run.args
	if run.stopWatch != nil {
		run.stopWatch()
	}
	if run.stopMerge != nil {
		run.stopMerge()
		unblockedWithError := c.endBlocking()
		if run.captured != nil {
			if unblockedWithError {
				c.writer.WriteError("UNBLOCKED client unblocked via CLIENT UNBLOCK")
			} else if werr := c.writer.WriteCaptured(run.captured.Bytes(), ctx.Writer.Errors()); werr != nil {
				return true
			}
			ctx.Writer = c.writer
		}
	}
	if run.err != nil {
		store.GlobalMetrics.RecordError()
		// CLIENT REPLY OFF and SKIP silence errors too, as in Redis.
		ew := c.writer
		if run.suppress {
			ew = run.out
		}
		if run.err == command.ErrUnknownCommand {
			ew.WriteError(unknownCommandError(c.rawCmd, cmd, args))
		} else {
			ew.WriteError(run.err.Error())
		}
	}
	end := ctx.EndTime
	if end.IsZero() {
		end = time.Now()
	}
	// The time a blocking command waited for data is not its own, as
	// Redis times commands: its slow log entry and latency sample
	// count only the time it ran.
	c.lastEnd = time.Time{}
	if c.hasPending() && !run.ranAfterGate && !run.othersRan {
		c.lastEnd = end
	}
	waited := ctx.Waited()
	elapsed := end.Sub(ctx.StartTime) - waited
	if run.stopMerge == nil {
		command.RecordLatency("command", elapsed)
	}
	// An unknown command is refused before it runs, as in Redis: it
	// gets no command stats, slow log entry or hooks, so a client
	// sending endless made-up names cannot grow those tables.
	if !errors.Is(run.err, command.ErrUnknownCommand) {
		if run.tally == nil || !run.tally.runs.Add(elapsed.Nanoseconds()) {
			c.countRun(cmd, elapsed)
		}
		if store.GlobalSlowLog.AddRunIfSlow(elapsed, cmd, ctx.Args, ctx.RemoteAddr, ctx.ClientName, waited > 0) {
			command.RecordSlowlogEntry(cmd, ctx.Args, elapsed)
		}
		if c.plugins != nil {
			c.plugins.RunAfterHooks(ctx)
		}
	}
	if !run.plain && !run.followed {
		if c.keepState() {
			return true
		}
		c.steady = run.tally != nil && c.subscriber == nil && !c.replyOff && !c.replySkip && !run.suppress && !c.transaction.IsActive()
	}

	// Count the command against the connection so CONNECTION.INFO can
	// report it.
	if c.connInfo != nil {
		c.connInfo.Bump(end)
	}

	// Replies go out once the pipeline the client sent has been served,
	// so a pipeline of N commands costs one socket write instead of N.
	if err := c.writer.Flush(); err != nil {
		return true
	}
	if run.executed {
		ctx.RecordSlotUsage(len(c.rawCmd), c.sink.pending()-run.outStart)
		if run.stopMerge == nil {
			ctx.RecordHotkeys(len(c.rawCmd), c.sink.pending()-run.outStart)
		}
	}
	if run.deferredMark != 0 {
		c.sink.deferWrite(run.replyStart, run.deferredMark)
	}
	if (!c.hasPending() && !c.commandBuffered()) || c.sink.pending() >= maxHeldReplies || c.subscriber != nil || c.killed.Load() {
		// The gate is never held across a socket write: a client that
		// does not read its replies would keep it, and every other
		// client, waiting.
		c.releaseGate()
		c.flushTally()
		if c.repliesWait() {
			return false
		}
		if err := c.sink.release(); err != nil {
			return true
		}
		c.lastEnd = time.Time{}
	}
	if c.killed.Load() {
		return true
	}
	return false
}

// blockingCommands may wait for data for as long as the client asked, or
// forever with a zero timeout.
var blockingCommands = map[string]bool{
	"BLPOP": true, "BRPOP": true, "BLMOVE": true, "BLMOVEM": true, "BRPOPLPUSH": true, "BLMPOP": true,
	"BZPOPMIN": true, "BZPOPMAX": true, "BZMPOP": true, "BZMOVE": true,
	"XREAD": true, "XREADGROUP": true, "WAIT": true,
	"PROMISE.AWAIT": true, "FUTURE.GET": true, "RATELIMITER.WAIT": true, "BULKHEAD.ACQUIRE": true,
	"SEM.ACQUIRE": true, "LOCK.ACQUIRE": true,
}

// watchDisconnect reports the client going away while a blocking command
// waits. The handler goroutine is parked inside the command, so nothing else
// reads the socket and a closed connection would otherwise leave the command
// waiting, possibly forever. The watcher peeks for one byte: EOF or an error
// closes the returned channel, while a pipelined command just ends the watch
// with its bytes still buffered for the next read. The returned stop function
// unblocks the peek and waits for the watcher to exit, so the reader is never
// used by two goroutines at once.
func (c *Connection) watchDisconnect() (<-chan struct{}, func()) {
	if c.bufReader == nil || c.bufReader.Buffered() > 0 {
		return nil, nil
	}
	// The peek may read into the buffer earlier commands of the pipeline had
	// their arguments in. They have run, and a blocking command lends none.
	c.reader.ReturnArgs()
	gone := make(chan struct{})
	stopped := make(chan struct{})
	exited := make(chan struct{})
	_ = c.conn.SetReadDeadline(time.Time{})
	go func() {
		defer close(exited)
		if _, err := c.bufReader.Peek(1); err != nil {
			select {
			case <-stopped:
			default:
				close(gone)
			}
		}
	}()
	return gone, func() {
		close(stopped)
		_ = c.conn.SetReadDeadline(time.Now())
		<-exited
	}
}

func (c *Connection) recoverPanic() {
	if r := recover(); r != nil {
		logger.Error().
			Int64("conn_id", c.ID).
			Str("last_cmd", c.lastCmd).
			Str("remote", c.conn.RemoteAddr().String()).
			Str("panic", fmt.Sprintf("%v", r)).
			Str("stack", string(debug.Stack())).
			Msg("panic recovered in connection handler")
	}
}

func (c *Connection) Close() {
	// Stop reporting the connection: it is gone. The tracker forgets it
	// first, under its lock, so no invalidation reaches the subscriber
	// released below.
	if c.srv != nil && c.srv.tracker != nil {
		c.srv.tracker.forget(c.ID)
	}
	if c.srv != nil {
		c.srv.monitor.remove(c.ID)
	}
	command.UntrackConnection(c.ID)
	// Release the connection's WATCH registrations.
	if c.transaction != nil {
		c.transaction.ClearWatch()
	}
	// Clean up PubSub subscriber to prevent resource leak
	if c.subscriber != nil {
		if ps := c.store.GetPubSub(); ps != nil {
			ps.RemoveSubscriber(c.subscriber)
		} else {
			c.subscriber.Close()
		}
		c.subscriber = nil
	}
	c.conn.Close()
	if c.handler != nil {
		c.handler.Closed()
	}
	c.stopDelivery()
	logger.Debug().
		Int64("conn_id", c.ID).
		Msg("client disconnected")
}

// Drain asks the connection to close once its current command, and any
// command already buffered, has run. An idle connection blocked in a read is
// woken at once.
func (c *Connection) Drain() {
	c.draining.Store(true)
	_ = c.conn.SetReadDeadline(time.Now())
}

func (c *Connection) RemoteAddr() string {
	return c.conn.RemoteAddr().String()
}

// isProtocolError reports whether a read failed because the client sent
// bytes that are not a valid command, as opposed to an I/O failure.
func isProtocolError(err error) bool {
	switch err {
	case resp.ErrInvalidFormat, resp.ErrInvalidType, resp.ErrLineTooLong,
		resp.ErrUnbalancedQuote, resp.ErrBulkStringTooBig, resp.ErrArrayTooLarge,
		resp.ErrUnauthenticatedMultibulk, resp.ErrUnauthenticatedBulk,
		resp.ErrInlineTooBig, resp.ErrMultibulkCountTooBig, resp.ErrBulkCountTooBig:
		return true
	}
	var expected resp.ExpectedBulkError
	return errors.As(err, &expected)
}

func isClosedError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || err.Error() == "use of closed network connection"
}

// subscribedModeCommands are the only commands a RESP2 client may send while
// it holds any subscription.
var subscribedModeCommands = map[string]bool{
	"SUBSCRIBE": true, "PSUBSCRIBE": true, "SSUBSCRIBE": true,
	"UNSUBSCRIBE": true, "PUNSUBSCRIBE": true, "SUNSUBSCRIBE": true,
	"PING": true, "QUIT": true, "RESET": true,
}

// pushBatchLimit caps how many queued frames one delivery pass writes before
// flushing and releasing writeMu, so a busy channel cannot starve the
// command loop.
const pushBatchLimit = 256

func (c *Connection) subscribed() bool {
	return c.subscriber != nil && c.subscriber.TotalSubscriptions() > 0
}

// handleSubscribedMode applies Redis's RESP2 subscribed-state rules. It
// reports whether it answered the command itself.
func (c *Connection) handleSubscribedMode(cmd string, args [][]byte) bool {
	if cmd == "PING" {
		c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
		if len(args) > 1 {
			c.writer.WriteError("ERR wrong number of arguments for 'ping' command")
			return true
		}
		msg := []byte{}
		if len(args) == 1 {
			msg = args[0]
		}
		c.writer.WriteValue(resp.ArrayValue([]*resp.Value{
			resp.BulkString("pong"),
			resp.BulkBytes(msg),
		}))
		return true
	}
	if subscribedModeCommands[cmd] {
		return false
	}
	if _, known := c.router.Get(cmd); !known {
		return false
	}
	store.GlobalMetrics.RecordError()
	c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	// Redis checks the arguments before the subscribed context.
	if err := command.ArgumentError(cmd, args); err != nil {
		c.writer.WriteError(err.Error())
		return true
	}
	c.writer.WriteError(command.RejectedReply(cmd, "ERR Can't execute '"+command.FullName(cmd, args)+
		"': only (P|S)SUBSCRIBE / (P|S)UNSUBSCRIBE / PING / QUIT / RESET are allowed in this context"))
	return true
}

// startDelivery starts the goroutine that moves the subscriber's queued
// frames onto the socket. It runs until the connection closes or the
// subscriber is removed (which closes its queue).
func (c *Connection) startDelivery(sub *store.Subscriber) {
	if c.deliveryDone != nil {
		return
	}
	c.pushBuf = bufio.NewWriter(c.sink)
	stop := make(chan struct{})
	done := make(chan struct{})
	c.deliveryStop, c.deliveryDone = stop, done
	sub.SetOverflowHandler(func() {
		logger.Warn().
			Int64("conn_id", c.ID).
			Int64("dropped", sub.DropCount()).
			Msg("closing pub/sub client: output queue overflow (client-output-buffer-limit pubsub)")
		c.conn.Close()
	})
	go c.deliver(sub, stop, done)
}

func (c *Connection) deliver(sub *store.Subscriber, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	// Frames are taken from the queue only under writeMu, here and in the
	// command loop, so neither can write a later frame before an earlier one.
	frames := sub.Channel()
	for {
		select {
		case <-stop:
			return
		case <-sub.Overflowed():
			return
		case _, ok := <-sub.Ready():
			for {
				c.writeMu.Lock()
				err := c.writePendingLocked(sub)
				more := len(frames) > 0 && !sub.IsOverflowed()
				c.writeMu.Unlock()
				if err != nil {
					c.conn.Close()
					return
				}
				if !more {
					break
				}
			}
			if !ok {
				return
			}
		}
	}
}

// writePendingLocked writes the frames already queued, up to pushBatchLimit,
// with a single flush. Caller holds writeMu.
func (c *Connection) writePendingLocked(sub *store.Subscriber) error {
	if c.pushBuf == nil || sub.IsOverflowed() {
		return nil
	}
	var first []byte
	select {
	case f, ok := <-sub.Channel():
		if !ok {
			return nil
		}
		first = f
	default:
		return nil
	}
	// Anything the command loop left buffered goes out first.
	if err := c.writer.Flush(); err != nil {
		return err
	}
	if err := c.writePushFrame(first); err != nil {
		return err
	}
	sub.Delivered(first)
	for i := 1; i < pushBatchLimit; i++ {
		select {
		case f, ok := <-sub.Channel():
			if !ok {
				return c.pushBuf.Flush()
			}
			if err := c.writePushFrame(f); err != nil {
				return err
			}
			sub.Delivered(f)
			continue
		default:
		}
		break
	}
	return c.pushBuf.Flush()
}

// writePushFrame writes one queued out-of-band frame. Frames are encoded once
// as RESP2 arrays and shared between subscribers; a RESP3 client receives
// them as push messages, which differ only in the type byte.
func (c *Connection) writePushFrame(frame []byte) error {
	if len(frame) > 0 && frame[0] == '*' && c.writer.IsRESP3() {
		if err := c.pushBuf.WriteByte('>'); err != nil {
			return err
		}
		frame = frame[1:]
	}
	_, err := c.pushBuf.Write(frame)
	return err
}

// stopDelivery ends the delivery goroutine, if one was started, and waits for
// it so none outlives the connection.
func (c *Connection) stopDelivery() {
	c.stopOnce.Do(func() {
		if c.deliveryStop == nil {
			return
		}
		close(c.deliveryStop)
		<-c.deliveryDone
	})
}

// unknownCommandError is the Redis reply for a command the server does not
// know: the name as the client sent it and the start of its arguments.
func unknownCommandError(raw, canonical string, args [][]byte) string {
	name := raw
	if name == "" {
		name = canonical
	}
	if len(name) > 128 {
		name = name[:128]
	}
	var sb strings.Builder
	for _, a := range args {
		if sb.Len() >= 128 {
			break
		}
		room := 128 - sb.Len()
		if len(a) > room {
			a = a[:room]
		}
		sb.WriteByte('\'')
		sb.Write(a)
		sb.WriteString("' ")
	}
	msg := "ERR unknown command '" + name + "', with args beginning with: " + sb.String()
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, msg)
}
