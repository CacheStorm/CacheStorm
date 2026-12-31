//go:build linux

package server

import (
	"errors"
	"io"
	"math"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/cachestorm/cachestorm/internal/logger"
)

const (
	// loopWatch is how often the watcher looks at the loops while they work.
	loopWatch = time.Millisecond
	// loopIdleTicks is how many looks without work send the watcher to sleep.
	loopIdleTicks = 50
	// loopWindow is how many looks one measurement of the load takes.
	loopWindow = 20
	// loopEvents is how many connections one wait hands a lone loop, and
	// loopSharedEvents one of several, which leaves the others some.
	loopEvents       = 128
	loopSharedEvents = 16
	// maxTurnReads bounds how often a connection reads in one turn while
	// others wait for theirs.
	maxTurnReads = 8
	// calmReads is how often in a row a connection that left the loops waits
	// for nothing but its next command before it returns to them.
	calmReads = 256

	epollEdge = 1 << 31
)

// eventLoops run the commands of plain connections on a few goroutines.
//
// A goroutine per connection makes every request wake a goroutine, usually on
// another core: the wake-up, the core's cold caches and the search for work
// cost more than the command. Here idle connections wait in one epoll set and
// a loop runs what they send itself, one connection after another, so a loop
// that stays busy wakes nobody. There is one loop until it has no idle time
// left, then as many as get more done, up to one per processor (see loopLoad).
//
// A loop never waits for a connection. Whatever may take long either leaves
// the loops for good (see Connection.leaveLoop) or gives its loop to a fresh
// goroutine and goes on beside it (loopTask.detach); a command that merely
// turns out to be slow has its loop taken from it by the watcher.
//
// The replies of a turn stay with the connection until the loop has run the
// turns of all connections that were ready, and then go out one after the
// other: a client that gets them on many connections is woken once, where a
// write after each turn finds it asleep again.
type eventLoops struct {
	ep int
	// stopR and stopW are a pipe whose closing wakes every loop.
	stopR, stopW int
	// table finds the connection of a descriptor epoll reports.
	table atomic.Pointer[[]atomic.Pointer[loopConn]]

	mu       sync.Mutex
	loops    []*eventLoop
	max      int
	stopping atomic.Bool
	// surplus is how many loops should end when they next find no work.
	surplus atomic.Int32
	count   atomic.Int32

	// load is the watcher's.
	load loopLoad

	asleep atomic.Bool
	wake   chan struct{}
	done   sync.WaitGroup
}

// eventLoop is one loop: the connections it took from epoll and the task,
// the goroutine, that serves them now.
type eventLoop struct {
	set *eventLoops

	mu    sync.Mutex
	task  *loopTask
	ready []*loopConn
	next  int
	// owing are the connections whose turn left replies to send or more to
	// run; sending is set while they are the ready ones.
	owing   []*loopConn
	sending bool
	// passes counts the ends of ready, and hurry has the replies that wait
	// sent before the next turn.
	passes uint64
	hurry  bool

	// turn counts the starts and ends of turns: odd while one runs.
	turn atomic.Uint64
	// waited is the time spent waiting for work, waiting when the wait that
	// goes on began (0 when none does).
	waited, waiting atomic.Int64
	// read is how many bytes its connections sent.
	read atomic.Int64

	// seen and seenWaited are the watcher's.
	seen       uint64
	seenPasses uint64
	seenWaited int64
	seenRead   int64
}

// loopTask is a goroutine serving a loop. It is detached once another one
// took the loop over: it then ends with its turn.
type loopTask struct {
	loop     *eventLoop
	detached bool
}

// newEventLoops starts the loops, at most limit of them: one per processor
// for 0, none for a negative one.
func newEventLoops(limit int) *eventLoops {
	s := openEventLoops(limit)
	if s != nil {
		s.done.Go(s.watch)
		s.addLoop()
	}
	return s
}

// openEventLoops is newEventLoops without a loop or the watcher.
func openEventLoops(limit int) *eventLoops {
	if limit < 0 {
		return nil
	}
	if limit == 0 {
		limit = runtime.GOMAXPROCS(0)
	}
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		logger.Warn().Err(err).Msg("no epoll: every connection gets a goroutine")
		return nil
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		_ = syscall.Close(ep)
		logger.Warn().Err(err).Msg("no pipe: every connection gets a goroutine")
		return nil
	}
	// The read end stays in the set, level triggered: closing the write end
	// wakes every loop.
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: -1, Pad: int32(p[0])}
	if err := syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, p[0], &ev); err != nil {
		_, _, _ = syscall.Close(ep), syscall.Close(p[0]), syscall.Close(p[1])
		return nil
	}
	s := &eventLoops{ep: ep, stopR: p[0], stopW: p[1], max: limit, wake: make(chan struct{}, 1)}
	table := make([]atomic.Pointer[loopConn], 1024)
	s.table.Store(&table)
	return s
}

// stop ends the loops. The connections must be gone.
func (s *eventLoops) stop() {
	if s == nil || s.stopping.Swap(true) {
		return
	}
	_ = syscall.Close(s.stopW)
	s.wakeWatcher()
	s.done.Wait()
	_ = syscall.Close(s.stopR)
	_ = syscall.Close(s.ep)
}

func (s *eventLoops) addLoop() {
	l := &eventLoop{set: s}
	l.task = &loopTask{loop: l}
	s.mu.Lock()
	s.loops = append(s.loops, l)
	s.count.Store(int32(len(s.loops)))
	s.mu.Unlock()
	task := l.task
	s.done.Go(task.run)
}

// removeLoop ends l unless it is the last one.
func (s *eventLoops) removeLoop(l *eventLoop) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.loops) < 2 {
		return false
	}
	for i := range s.loops {
		if s.loops[i] == l {
			s.loops = append(s.loops[:i:i], s.loops[i+1:]...)
			break
		}
	}
	s.count.Store(int32(len(s.loops)))
	return true
}

func (s *eventLoops) wakeWatcher() {
	if s.asleep.Load() {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// watch takes the loop from a turn that lasts, and fits the number of loops
// to the load.
func (s *eventLoops) watch() {
	idle, ticks := 0, 0
	start := time.Now()
	last := start
	for !s.stopping.Load() {
		if idle >= loopIdleTicks {
			s.asleep.Store(true)
			if s.quiet() && !s.stopping.Load() {
				<-s.wake
			}
			s.asleep.Store(false)
			idle, ticks, last = 0, 0, time.Now()
			s.measure(last, 0)
		}
		time.Sleep(loopWatch)
		if s.lookForSlowTurns() {
			idle = 0
		} else {
			idle++
		}
		if ticks++; ticks == loopWindow {
			now := time.Now()
			s.measure(now, now.Sub(last))
			ticks, last = 0, now
		}
	}
}

// quiet reports whether every loop waits.
func (s *eventLoops) quiet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.loops {
		if l.waiting.Load() == 0 {
			return false
		}
	}
	return true
}

// lookForSlowTurns gives the loop of a turn that already ran at the last
// look to a fresh goroutine, and reports whether any turn ran since.
func (s *eventLoops) lookForSlowTurns() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	worked := false
	for _, l := range s.loops {
		turn := l.turn.Load()
		if turn != l.seen {
			worked = true
		} else if turn&1 == 1 {
			worked = true
			l.takeOver(turn)
		}
		l.seen = turn
		l.mu.Lock()
		l.hurry = l.passes == l.seenPasses && len(l.owing) > 0
		l.seenPasses = l.passes
		l.mu.Unlock()
	}
	return worked
}

// measure fits the number of loops to what they did in the last window. A
// zero window only starts the next one.
func (s *eventLoops) measure(now time.Time, window time.Duration) {
	s.mu.Lock()
	busy, least, work := 0.0, 1.0, int64(0)
	for _, l := range s.loops {
		waited := l.waited.Load()
		if since := l.waiting.Load(); since != 0 {
			waited += max(now.UnixNano()-since, 0)
		}
		if window > 0 {
			b := 1 - min(max(float64(waited-l.seenWaited)/float64(window), 0), 1)
			busy += b
			least = min(least, b)
		}
		read := l.read.Load()
		work += read - l.seenRead
		l.seenWaited, l.seenRead = waited, read
	}
	n := len(s.loops)
	s.mu.Unlock()
	if window <= 0 {
		return
	}
	if s.surplus.Load() > 0 {
		return
	}
	switch s.load.next(n, s.max, work, least, busy) {
	case 1:
		s.addLoop()
	case -1:
		s.surplus.Store(1)
	}
}

// takeOver starts a new task for the loop if its turn is still the given
// one. The old task finishes its turn on the side.
func (l *eventLoop) takeOver(turn uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turn.Load() != turn || l.set.stopping.Load() {
		return
	}
	l.replaceTask()
}

// replaceTask does it; the caller holds l.mu.
func (l *eventLoop) replaceTask() {
	l.task.detached = true
	l.task = &loopTask{loop: l}
	l.turn.Add(1)
	task := l.task
	l.set.done.Go(task.run)
}

// detach frees the loop from the turn t runs, which is about to wait.
func (t *loopTask) detach() {
	if t == nil {
		return
	}
	l := t.loop
	l.mu.Lock()
	defer l.mu.Unlock()
	if !t.detached {
		l.replaceTask()
	}
}

// take returns the next connection to serve and starts its turn, nil when
// the loop holds none. ok is false once the loop is no longer t's.
func (t *loopTask) take() (lc *loopConn, ok bool) {
	l := t.loop
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.detached {
		return nil, false
	}
	if l.hurry {
		l.hurry = false
		first := append(l.owing, l.ready[l.next:]...) //nolint:gocritic // owing becomes ready
		l.ready, l.owing, l.next = first, nil, 0
	}
	if l.next == len(l.ready) {
		if l.sending || len(l.owing) == 0 {
			l.sending = false
			l.turnOver()
			return nil, true
		}
		l.sending = true
		l.turnOver()
	}
	lc = l.ready[l.next]
	l.ready[l.next] = nil
	l.next++
	l.turn.Add(1)
	return lc, true
}

// turnOver makes the connections that owe the ready ones; the caller holds
// l.mu, and none is ready.
func (l *eventLoop) turnOver() {
	clear(l.ready)
	l.ready, l.owing, l.next = l.owing, l.ready[:0], 0
	l.passes++
}

// finish ends a turn and puts a connection with more to do behind the
// others. It reports whether the loop is still t's.
func (t *loopTask) finish(again *loopConn) bool {
	l := t.loop
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.detached {
		return false
	}
	l.turn.Add(1)
	if again != nil {
		l.owing = append(l.owing, again)
	}
	return true
}

func (t *loopTask) run() {
	l, s := t.loop, t.loop.set
	var events [loopEvents]syscall.EpollEvent
	for {
		lc, ok := t.take()
		if !ok {
			return
		}
		if lc != nil {
			more := lc.serve(t)
			if !more {
				lc = nil
			}
			if !t.finish(lc) {
				for lc != nil && lc.serve(nil) {
				}
				return
			}
			continue
		}
		if s.stopping.Load() {
			return
		}
		room := events[:]
		if s.count.Load() > 1 {
			room = events[:loopSharedEvents]
		}
		n := epollPoll(s.ep, room)
		if n == 0 && !l.holds() {
			if s.surplus.Load() > 0 && s.surplus.CompareAndSwap(1, 0) && s.removeLoop(l) {
				return
			}
			from := time.Now()
			l.waiting.Store(from.UnixNano())
			var err error
			n, err = syscall.EpollWait(s.ep, room, -1)
			waited := l.waited.Load() + int64(time.Since(from))
			l.waiting.Store(0)
			l.waited.Store(waited)
			if err != nil && err != syscall.EINTR {
				logger.Error().Err(err).Msg("epoll wait failed")
				time.Sleep(loopWatch)
			}
			if n > 0 {
				s.wakeWatcher()
			}
		}
		t.accept(room[:max(n, 0)])
	}
}

// holds reports whether connections are ready. Only the loop's task adds any.
func (l *eventLoop) holds() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ready) > 0
}

// accept queues the connections epoll reported that nobody serves yet.
func (t *loopTask) accept(events []syscall.EpollEvent) {
	l := t.loop
	table := *l.set.table.Load()
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range events {
		ev := &events[i]
		if ev.Fd < 0 || int(ev.Fd) >= len(table) {
			continue
		}
		lc := table[ev.Fd].Load()
		if lc == nil {
			continue
		}
		if ev.Events&(syscall.EPOLLRDHUP|syscall.EPOLLHUP|syscall.EPOLLERR) != 0 {
			lc.ended.Store(true)
		}
		if lc.claim() {
			l.ready = append(l.ready, lc)
		}
	}
}

// epollPoll is what epoll has ready now. It does not tell the scheduler of
// the system call: the call never waits.
func epollPoll(ep int, events []syscall.EpollEvent) int {
	n, _, errno := syscall.RawSyscall6(syscall.SYS_EPOLL_PWAIT, uintptr(ep), uintptr(unsafe.Pointer(&events[0])), uintptr(len(events)), 0, 0, 0)
	if errno != 0 {
		return 0
	}
	return int(n)
}

const (
	loopParked int32 = iota
	loopServed
	// loopServedMore is a connection being served that has news.
	loopServedMore
)

// loopConn is the socket of a connection the loops serve: a descriptor that
// is ours alone, unknown to the runtime's poller. Once the connection leaves
// the loops, up is an ordinary net.Conn of the same socket and does the work.
// Only the goroutine serving the connection changes up and fd, under mu.
type loopConn struct {
	set           *eventLoops
	c             *Connection
	fd            int
	local, remote net.Addr
	// onEnd runs once the connection is closed and gone.
	onEnd func()

	state atomic.Int32
	// ended is set when epoll saw the end of the input or an error, which a
	// short read must not hide; expired when the read deadline passed.
	ended, expired atomic.Bool
	readBy         atomic.Int64
	timer          *time.Timer

	// task is what serves the connection, nil once it is detached from its
	// loop, and reads the reads of the turn; both belong to the turn.
	task  *loopTask
	reads int
	// drained is set by a read that took all there was: what comes later
	// is a new event.
	drained bool
	// owes is set while the replies of the last turn are still to be sent.
	owes bool
	// calm counts the waits for a next command since the connection last
	// needed a goroutine of its own.
	calm int

	mu     sync.Mutex
	closed bool
	gone   bool
	up     atomic.Pointer[net.Conn]
}

// claim reports whether the caller now is the one to serve lc; if another
// one does, it learns that there is news.
func (lc *loopConn) claim() bool {
	for {
		switch lc.state.Load() {
		case loopParked:
			if lc.state.CompareAndSwap(loopParked, loopServed) {
				return true
			}
		case loopServed:
			if lc.state.CompareAndSwap(loopServed, loopServedMore) {
				return false
			}
		default:
			return false
		}
	}
}

// kick has the connection look at its state without an event.
func (lc *loopConn) kick() {
	if lc.claim() {
		lc.start()
	}
}

// serve runs one turn of a claimed connection. It reports whether the
// connection has more to do and stays claimed.
func (lc *loopConn) serve(t *loopTask) (more bool) {
	c := lc.c
	lc.task = t
	if lc.owes {
		lc.owes = false
		c.writeMu.Lock()
		err := c.sink.release()
		c.writeMu.Unlock()
		if err != nil {
			lc.ended.Store(true)
			_ = lc.Close()
		}
		lc.task = nil
		if err != nil || !lc.drained || lc.up.Load() != nil {
			return true
		}
		return !lc.state.CompareAndSwap(loopServed, loopParked)
	}
	lc.state.Store(loopServed)
	lc.reads, lc.drained = 0, false
	if !lc.c.turn() {
		lc.finish()
		return false
	}
	lc.task = nil
	if up := lc.up.Load(); up != nil {
		// awaitInput ends a turn outside the loops only to return to them.
		if !lc.enlist(*up) {
			lc.calm = math.MinInt
		}
		return true
	}
	if c.sink.pending() > 0 {
		lc.owes = true
		return true
	}
	if lc.reads > maxTurnReads {
		return true
	}
	return !lc.state.CompareAndSwap(loopServed, loopParked)
}

// finish gives the descriptor back once the connection is closed.
func (lc *loopConn) finish() {
	lc.mu.Lock()
	lc.closed = true
	if !lc.gone {
		lc.gone = true
		if lc.up.Load() == nil {
			lc.set.forget(lc)
			_ = syscall.Close(lc.fd)
		}
	}
	if lc.timer != nil {
		lc.timer.Stop()
	}
	lc.mu.Unlock()
	if lc.onEnd != nil {
		lc.onEnd()
	}
}

func (s *eventLoops) forget(lc *loopConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if table := *s.table.Load(); lc.fd < len(table) {
		table[lc.fd].Store(nil)
	}
}

func (s *eventLoops) enter(lc *loopConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := *s.table.Load()
	if lc.fd >= len(table) {
		grown := make([]atomic.Pointer[loopConn], max(2*len(table), lc.fd+1))
		for i := range table {
			grown[i].Store(table[i].Load())
		}
		s.table.Store(&grown)
		table = grown
	}
	table[lc.fd].Store(lc)
}

// adopt makes the loops serve a connection nobody else knows yet, from its
// start. It reports false, and changes nothing, when they cannot serve it.
func (s *eventLoops) adopt(c *Connection, onEnd func()) bool {
	if s == nil || c.raw == nil {
		return false
	}
	cc, _ := c.conn.(*countingConn)
	if cc == nil {
		return false
	}
	dw, _ := cc.Conn.(*deadlineWriterConn)
	if dw == nil {
		return false
	}
	conn := dw.Conn
	lc := &loopConn{set: s, c: c, fd: -1, local: conn.LocalAddr(), remote: conn.RemoteAddr(), onEnd: onEnd}
	lc.up.Store(&conn)
	lc.state.Store(loopServed)
	dw.Conn, c.loop = lc, lc
	if !lc.enlist(conn) {
		dw.Conn, c.loop = conn, nil
		return false
	}
	c.releaseReader()
	return true
}

// start serves an adopted connection.
func (lc *loopConn) start() {
	go func() {
		for lc.serve(nil) {
		}
	}()
}

// enlist has the loops serve the connection, whose socket conn was until
// now. The descriptor the runtime's poller knows goes away, or the poller
// would wake for every request as well. It reports false when conn stays.
func (lc *loopConn) enlist(conn net.Conn) bool {
	c := lc.c
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.closed || c.raw == nil {
		return false
	}
	fd := -1
	if err := c.raw.Control(func(old uintptr) {
		if n, _, errno := syscall.Syscall(syscall.SYS_FCNTL, old, syscall.F_DUPFD_CLOEXEC, 0); errno == 0 {
			fd = int(n)
		}
	}); err != nil || fd < 0 {
		return false
	}
	lc.fd = fd
	lc.set.enter(lc)
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLRDHUP | epollEdge, Fd: int32(fd)}
	if err := syscall.EpollCtl(lc.set.ep, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		lc.set.forget(lc)
		_ = syscall.Close(fd)
		return false
	}
	c.raw, c.src.loop = nil, lc
	c.fd.Store(int64(fd))
	lc.readBy.Store(0)
	lc.up.Store(nil)
	_ = conn.Close()
	return true
}

// returns reports whether a connection outside the loops, about to wait for
// its next command, should go back to them.
func (lc *loopConn) returns() bool {
	lc.calm++
	return lc.calm >= calmReads && lc.c.subscriber == nil && lc.c.handler == nil
}

// active reports whether the loops serve the connection.
func (lc *loopConn) active() bool { return lc.up.Load() == nil }

// leave turns the socket into an ordinary connection served by the calling
// goroutine alone, for good.
func (lc *loopConn) leave() error {
	if lc.up.Load() != nil {
		return nil
	}
	lc.task.detach()
	lc.task = nil
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.closed {
		return net.ErrClosed
	}
	if err := syscall.EpollCtl(lc.set.ep, syscall.EPOLL_CTL_DEL, lc.fd, nil); err != nil {
		logger.Debug().Err(err).Int64("conn_id", lc.c.ID).Msg("connection still watched by epoll")
	}
	lc.set.forget(lc)
	f := os.NewFile(uintptr(lc.fd), "client")
	conn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		lc.closed, lc.gone, lc.fd = true, true, -1
		return err
	}
	c := lc.c
	lc.calm = 0
	setKeepAlive(conn, c.keepAlive)
	c.raw = rawSocket(conn)
	c.fd.Store(int64(socketFD(conn)))
	if at := lc.readBy.Load(); at != 0 {
		_ = conn.SetReadDeadline(time.Unix(0, at))
	}
	_ = conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	lc.up.Store(&conn)
	return nil
}

func (lc *loopConn) readNow(p []byte) (int, error) {
	n, err := socketRead(lc.fd, p)
	lc.reads++
	if n > 0 && lc.task != nil {
		lc.task.loop.read.Add(int64(n))
	}
	lc.drained = n < len(p) && !lc.ended.Load()
	return n, err
}

// Read reads the rest of a command: a connection that has to wait for it
// leaves the loops.
func (lc *loopConn) Read(p []byte) (int, error) {
	if up := lc.up.Load(); up != nil {
		if lc.calm > 0 {
			lc.calm = 0
		}
		return (*up).Read(p)
	}
	n, err := lc.readNow(p)
	if err == syscall.EAGAIN {
		// The client may wait for the replies before it goes on.
		lc.c.writeMu.Lock()
		err := lc.c.sink.release()
		lc.c.writeMu.Unlock()
		if err == nil {
			err = lc.leave()
		}
		if err != nil {
			return 0, err
		}
		return (*lc.up.Load()).Read(p)
	}
	if err == nil && n == 0 && len(p) > 0 {
		err = io.EOF
	}
	return n, err
}

// Write writes p; a client that does not take it at once is waited for
// outside the loops.
func (lc *loopConn) Write(p []byte) (int, error) {
	done := 0
	for lc.up.Load() == nil {
		n, err := socketWrite(lc.fd, p[done:])
		done += n
		if done == len(p) {
			return done, nil
		}
		if err != nil && err != syscall.EAGAIN {
			return done, &net.OpError{Op: "write", Net: "tcp", Source: lc.local, Addr: lc.remote, Err: err}
		}
		if err != nil {
			if err := lc.leave(); err != nil {
				return done, err
			}
		}
	}
	n, err := (*lc.up.Load()).Write(p[done:])
	return done + n, err
}

// Close ends the connection from any goroutine. The one serving it, which
// the shutdown wakes, gives the descriptor back.
func (lc *loopConn) Close() error {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.closed {
		return net.ErrClosed
	}
	lc.closed = true
	if up := lc.up.Load(); up != nil {
		return (*up).Close()
	}
	if err := syscall.Shutdown(lc.fd, syscall.SHUT_RDWR); err != nil && !errors.Is(err, syscall.ENOTCONN) {
		return err
	}
	return nil
}

func (lc *loopConn) LocalAddr() net.Addr  { return lc.local }
func (lc *loopConn) RemoteAddr() net.Addr { return lc.remote }

func (lc *loopConn) SetDeadline(t time.Time) error {
	return errors.Join(lc.SetReadDeadline(t), lc.SetWriteDeadline(t))
}

func (lc *loopConn) SetReadDeadline(t time.Time) error {
	if t.IsZero() {
		if up := lc.up.Load(); up != nil {
			return (*up).SetReadDeadline(t)
		}
		if lc.readBy.Load() != 0 {
			lc.readBy.Store(0)
			lc.expired.Store(false)
		}
		return nil
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if up := lc.up.Load(); up != nil {
		return (*up).SetReadDeadline(t)
	}
	if lc.gone {
		return net.ErrClosed
	}
	lc.readBy.Store(t.UnixNano())
	wait := time.Until(t)
	if wait <= 0 {
		lc.kick()
		return nil
	}
	if lc.timer == nil {
		lc.timer = time.AfterFunc(wait, lc.expire)
	} else {
		lc.timer.Reset(wait)
	}
	return nil
}

// expire ends the wait of a connection whose read deadline passed.
func (lc *loopConn) expire() {
	if by := lc.readBy.Load(); by != 0 && by <= time.Now().UnixNano() && lc.up.Load() == nil {
		lc.expired.Store(true)
		lc.kick()
	}
}

// SetWriteDeadline does nothing on the loops, where no write waits: leaving
// them sets the deadline.
func (lc *loopConn) SetWriteDeadline(t time.Time) error {
	if up := lc.up.Load(); up != nil {
		return (*up).SetWriteDeadline(t)
	}
	return nil
}

// await gets the connection's next input into its read buffer, or reports
// errParked when there is none and the turn is over.
func (lc *loopConn) await() error {
	c := lc.c
	if c.bufReader != nil && c.bufReader.Buffered() > 0 {
		return nil
	}
	c.releaseReader()
	if lc.drained || lc.reads > maxTurnReads {
		return errParked
	}
	br := getReader(c)
	c.src.direct = true
	_, err := br.Peek(1)
	c.src.direct = false
	if err == nil {
		lc.expired.Store(false)
		c.bufReader = br
		c.reader.Reset(br)
		return nil
	}
	br.Reset(nil)
	readerPool(c.readBufSize).Put(br)
	if err == syscall.EAGAIN {
		if lc.expired.Swap(false) {
			return os.ErrDeadlineExceeded
		}
		return errParked
	}
	return err
}

// awaitRest gets more of a command whose beginning is in the read buffer.
func (lc *loopConn) awaitRest() error {
	c := lc.c
	if lc.drained || lc.reads > maxTurnReads {
		return errParked
	}
	c.src.direct = true
	_, err := c.bufReader.Peek(c.bufReader.Buffered() + 1)
	c.src.direct = false
	if err == syscall.EAGAIN {
		if lc.expired.Swap(false) {
			return os.ErrDeadlineExceeded
		}
		return errParked
	}
	return err
}
