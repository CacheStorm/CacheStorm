package cluster

import (
	"container/heap"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The simulator runs a cluster on a clock and a network of its own, so
// minutes of crashes, partitions and failovers take a moment. Messages take
// a few milliseconds and keep their order on a link; a partition swallows
// them.

type simNodeAPI interface {
	Tick()
	RoleDue() bool
	Role()
	Opened(l any, up bool) bool
	Accept() any
	Closed(l any) bool
	Close(l any)
	Take(l any) [][]byte
	Receive(l any, frame []byte)
	Meet(port int)
	AddSlots(from, to int) error
	SetEpoch(e int64) error
	Replicate(id string) error
	Failover(force, takeover bool) error
	SetSlot(slot int, action, node string) error
	TakeOver(from, to int)
	ID() string
	Config() string
	Replica() bool
	Info() string
	Known() int
	MasterID() string
	Serves(slot int) (mine, healthy bool, epoch uint64)
	View() string
}

type simStart func(conf string, port int, timeout time.Duration, setMaster func(string, int), offset func() int64,
	age func() time.Duration, pause func(time.Time), resume func(), open func(l any, cport int)) simNodeAPI

type simEvent struct {
	at, seq int64
	run     func()
}

type simQueue []simEvent

func (q simQueue) Len() int { return len(q) }
func (q simQueue) Less(i, j int) bool {
	return q[i].at < q[j].at || q[i].at == q[j].at && q[i].seq < q[j].seq
}
func (q simQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *simQueue) Push(x any)   { *q = append(*q, x.(simEvent)) }
func (q *simQueue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

type simServer struct {
	i     int
	start simStart
	node  simNodeAPI // nil while down
	life  int
	conf  string
	side  int // which side of a partition it is on

	log         []int // the writes it holds
	from        int   // the port replicated from
	lastSync    int64
	pausedUntil int64
}

// simWire is one connection: end 0 opened it, end 1 accepted it.
type simWire struct {
	srv    [2]*simServer
	life   [2]int
	link   [2]any
	last   [2]int64 // when the last frame arrives
	broken bool
	gone   bool
}

type sim struct {
	t       *testing.T
	rnd     *rand.Rand
	now     int64
	seq     int64
	queue   simQueue
	servers []*simServer
	wires   []*simWire
	timeout time.Duration
	acked   map[int]int // write -> slot
	writes  bool
	trace   []string
	wins    map[uint64]string
	// onlyElections: no operator gives slots away without a vote.
	onlyElections bool
	twice         map[int]int64 // slot -> since when two masters serve it
}

const simPort = 7000

// simRuns is how many random runs a test makes: n, a fifteenth of it under the
// slow race detector, or n times CACHESTORM_SIM, for a longer search.
func simRuns(n uint64) uint64 {
	if raceEnabled {
		n = (n + 14) / 15
	}
	if times, err := strconv.ParseUint(os.Getenv("CACHESTORM_SIM"), 10, 16); err == nil {
		n *= times
	}
	return n
}

func newSim(t *testing.T, seed uint64, n int, timeout time.Duration, start func(i int) simStart) *sim {
	s := &sim{t: t, rnd: rand.New(rand.NewPCG(seed, 1)), now: 1_000_000, timeout: timeout, acked: map[int]int{}, wins: map[uint64]string{}, twice: map[int]int64{}}
	for i := range n {
		srv := &simServer{i: i, start: start(i)}
		s.servers = append(s.servers, srv)
		s.boot(srv)
	}
	return s
}

func (s *sim) note(format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf("%7d ", s.now-1_000_000)+fmt.Sprintf(format, args...))
}

func (s *sim) after(d int64, run func()) {
	s.seq++
	heap.Push(&s.queue, simEvent{s.now + d, s.seq, run})
}

func (s *sim) delay() int64 { return 1 + int64(s.rnd.IntN(8)) }

func (s *sim) at(port int) *simServer {
	if i := port - simPort; i >= 0 && i < len(s.servers) {
		return s.servers[i]
	}
	return nil
}

func (s *sim) reach(a, b *simServer) bool { return a.node != nil && b.node != nil && a.side == b.side }

func (s *sim) boot(srv *simServer) {
	srv.life++
	life := srv.life
	srv.from, srv.lastSync, srv.pausedUntil = 0, s.now, 0
	srv.node = srv.start(srv.conf, simPort+srv.i, s.timeout,
		func(_ string, port int) { srv.from, srv.lastSync = port, s.now },
		func() int64 { return int64(len(srv.log)) + 1 },
		func() time.Duration { return time.Duration(s.now-srv.lastSync) * time.Millisecond },
		func(until time.Time) { srv.pausedUntil = until.UnixMilli() },
		func() { srv.pausedUntil = 0 },
		func(l any, cport int) { s.open(srv, life, l, s.at(cport-10000)) })
	var tick, role func()
	tick = func() {
		if srv.life == life && srv.node != nil {
			srv.node.Tick()
			s.after(100, tick)
		}
	}
	role = func() {
		if srv.life == life && srv.node != nil {
			srv.node.Role()
			s.after(1000, role)
		}
	}
	s.after(int64(s.rnd.IntN(100)), tick)
	s.after(int64(s.rnd.IntN(1000)), role)
}

func (s *sim) crash(srv *simServer) {
	srv.conf = srv.node.Config()
	srv.node = nil
	srv.life++
	for _, w := range s.wires {
		if w.srv[0] == srv || w.srv[1] == srv {
			w.gone = true
		}
	}
}

func (s *sim) open(from *simServer, life int, l any, to *simServer) {
	s.after(s.delay(), func() {
		if from.life != life {
			return
		}
		switch {
		case to != nil && s.reach(from, to):
			w := &simWire{srv: [2]*simServer{from, to}, life: [2]int{life, to.life}}
			w.link = [2]any{l, to.node.Accept()}
			if from.node.Opened(l, true) {
				s.wires = append(s.wires, w)
			}
		case to != nil && to.node != nil: // a partition: the attempt times out
			s.after(1000, func() {
				if from.life == life {
					from.node.Opened(l, false)
				}
			})
		default:
			from.node.Opened(l, false)
		}
	})
}

// carry moves what the nodes sent on to the wires, and closes the ends of a
// wire that is no more.
func (s *sim) carry() {
	kept := s.wires[:0]
	for _, w := range s.wires {
		alive := !w.gone
		for end := range 2 {
			srv := w.srv[end]
			if srv.life != w.life[end] || srv.node.Closed(w.link[end]) {
				alive = false
				continue
			}
			for _, frame := range srv.node.Take(w.link[end]) {
				s.send(w, end, frame)
			}
		}
		if alive {
			kept = append(kept, w)
			continue
		}
		wait := s.delay()
		if w.broken {
			wait = 3000
		}
		for end := range 2 {
			srv, life, l := w.srv[end], w.life[end], w.link[end]
			if srv.life == life {
				s.after(wait, func() {
					if srv.life == life {
						srv.node.Close(l)
					}
				})
			}
		}
	}
	s.wires = kept
}

func (s *sim) send(w *simWire, end int, frame []byte) {
	if w.broken = w.broken || w.srv[0].side != w.srv[1].side; w.broken {
		return
	}
	w.last[end] = max(w.last[end], s.now+s.delay())
	s.after(w.last[end]-s.now, func() {
		to := w.srv[1-end]
		if !w.broken && to.life == w.life[1-end] && !to.node.Closed(w.link[1-end]) {
			to.node.Receive(w.link[1-end], frame)
		}
	})
}

func (s *sim) run(d time.Duration) {
	until := s.now + d.Milliseconds()
	for len(s.queue) > 0 && s.queue[0].at <= until {
		e := heap.Pop(&s.queue).(simEvent)
		if e.at > s.now {
			s.serve(e.at)
		}
		s.now = e.at
		e.run()
		for _, srv := range s.servers {
			if srv.node != nil && srv.node.RoleDue() {
				srv, life := srv, srv.life
				s.after(int64(s.rnd.IntN(20)), func() {
					if srv.life == life {
						srv.node.Role()
					}
				})
			}
		}
		s.carry()
		s.check()
	}
	s.now = until
}

// serve plays the clients and the replication up to time at.
func (s *sim) serve(at int64) {
	if !s.writes || at/10 == s.now/10 {
		return
	}
	slot := s.rnd.IntN(Slots)
	for _, srv := range s.servers {
		if srv.node == nil {
			continue
		}
		if mine, healthy, _ := srv.node.Serves(slot); mine && healthy && !srv.node.Replica() && srv.pausedUntil < s.now && srv.from == 0 {
			id := len(s.acked)
			s.acked[id] = slot
			srv.log = append(srv.log, id)
			break
		}
	}
	for _, srv := range s.servers {
		if srv.node == nil || srv.from == 0 || s.rnd.IntN(3) == 0 {
			continue
		}
		if m := s.at(srv.from); m != nil && s.reach(srv, m) && m.from == 0 {
			srv.log, srv.lastSync = m.log[:len(m.log):len(m.log)], s.now
		}
	}
}

// check fails when two masters have the same epoch, and when two serve the
// same slot for longer than it takes the one that was cut off to notice.
func (s *sim) check() {
	if !s.onlyElections {
		return
	}
	for slot := Slots / 32; slot < Slots; slot += Slots / 16 {
		serving := 0
		for _, srv := range s.servers {
			if srv.node == nil || srv.node.Replica() {
				continue
			}
			mine, healthy, epoch := srv.node.Serves(slot)
			if !mine {
				continue
			}
			if healthy {
				serving++
			}
			if id := srv.node.ID(); s.wins[epoch] == "" {
				s.wins[epoch] = id
			} else if s.wins[epoch] != id {
				s.fail("two masters of epoch %d: %s and %s", epoch, s.wins[epoch], id)
			}
		}
		if serving < 2 {
			delete(s.twice, slot)
		} else if since, ok := s.twice[slot]; !ok {
			s.twice[slot] = s.now
		} else if s.now-since > 2*s.timeout.Milliseconds() {
			s.fail("two masters serve slot %d", slot)
		}
	}
}

func (s *sim) fail(format string, args ...any) {
	s.t.Helper()
	var b strings.Builder
	for _, srv := range s.servers {
		if srv.node != nil {
			fmt.Fprintf(&b, "node %d (%s) replicates %d\n%s\n", srv.i, srv.node.ID()[:8], srv.from, srv.node.View())
		}
	}
	s.t.Fatalf(format+"\n%s\n%s", append(args, strings.Join(s.trace, "\n"), b.String())...)
}

// settled reports whether every running node sees the same healthy cluster,
// each master with an epoch of its own and each replica fed by its master.
func (s *sim) settled() bool {
	view := ""
	epochs := map[uint64]bool{}
	for _, srv := range s.servers {
		if srv.node == nil {
			continue
		}
		v := srv.node.View()
		if view == "" {
			view = v
		}
		if v != view || !strings.HasSuffix(v, "ok true") || srv.node.Known() != len(s.servers) {
			return false
		}
		if srv.node.Replica() {
			if m := s.at(srv.from); m == nil || m.node == nil || m.node.ID() != srv.node.MasterID() {
				return false
			}
			continue
		}
		if srv.from != 0 {
			return false
		}
		_, _, epoch := srv.node.Serves(0)
		if epochs[epoch] {
			return false
		}
		epochs[epoch] = true
	}
	return !strings.Contains(view, "fail")
}

func (s *sim) settle(limit time.Duration, what string) time.Duration {
	s.t.Helper()
	start := s.now
	for !s.settled() {
		if s.now-start > limit.Milliseconds() {
			s.fail("%s: the cluster did not settle in %v", what, limit)
		}
		s.run(200 * time.Millisecond)
	}
	return time.Duration(s.now-start) * time.Millisecond
}

// form joins the nodes: the first masters serve the slots, the others
// replicate them in turn.
func (s *sim) form(masters int) {
	s.t.Helper()
	for i, srv := range s.servers {
		if err := srv.node.SetEpoch(int64(i + 1)); err != nil {
			s.t.Fatal(err)
		}
		if i < masters {
			if err := srv.node.AddSlots(i*Slots/masters, (i+1)*Slots/masters-1); err != nil {
				s.t.Fatal(err)
			}
		}
		if i > 0 {
			srv.node.Meet(simPort)
		}
	}
	s.settle(30*time.Second, "after MEET")
	for i := masters; i < len(s.servers); i++ {
		if err := s.servers[i].node.Replicate(s.servers[i%masters].node.ID()); err != nil {
			s.t.Fatal(err)
		}
	}
	s.settle(30*time.Second, "after REPLICATE")
	s.writes = true
	s.run(2 * time.Second)
}

func (s *sim) holds(write int) bool {
	for _, srv := range s.servers {
		if srv.node == nil || srv.node.Replica() {
			continue
		}
		if mine, _, _ := srv.node.Serves(s.acked[write]); mine {
			for _, w := range srv.log {
				if w == write {
					return true
				}
			}
		}
	}
	return false
}

// chaos lets things go wrong for a while, then checks that the cluster finds
// back together. admin adds what operators do.
func (s *sim) chaos(steps int, admin bool) {
	s.t.Helper()
	for range steps {
		srv := s.servers[s.rnd.IntN(len(s.servers))]
		switch what := s.rnd.IntN(10); {
		case what < 3 && srv.node != nil:
			s.note("crash %d", srv.i)
			s.crash(srv)
		case what < 6 && srv.node == nil:
			s.note("restart %d", srv.i)
			s.boot(srv)
		case what == 6:
			var minority []int
			for _, o := range s.servers {
				if o.side = 0; s.rnd.IntN(3) == 0 {
					o.side = 1
					minority = append(minority, o.i)
				}
			}
			s.note("partition %v", minority)
		case what == 7:
			s.note("heal")
			for _, o := range s.servers {
				o.side = 0
			}
		case what == 8 && srv.node != nil && srv.node.Replica():
			force, takeover := s.rnd.IntN(2) == 0, admin && s.rnd.IntN(3) == 0
			s.note("failover %d force=%v takeover=%v: %v", srv.i, force, takeover, srv.node.Failover(force, takeover))
		case what == 9 && admin && srv.node != nil && !srv.node.Replica():
			from := s.rnd.IntN(Slots - 100)
			s.note("%d takes over slots %d-%d", srv.i, from, from+99)
			srv.node.TakeOver(from, from+99)
		}
		s.run(time.Duration(s.rnd.IntN(4000)) * time.Millisecond)
	}
	s.note("everything comes back")
	for _, srv := range s.servers {
		srv.side = 0
		if srv.node == nil {
			s.boot(srv)
		}
	}
	s.settle(90*time.Second, "after the chaos")
}

func startSimPeer(int) simStart {
	return func(conf string, port int, timeout time.Duration, setMaster func(string, int), offset func() int64,
		age func() time.Duration, pause func(time.Time), resume func(), open func(any, int)) simNodeAPI {
		return newSimPeer(conf, Options{RequireFullCoverage: true, AllowReplicaMigration: true, MigrationBarrier: 1}, port,
			simBusOptions(timeout, setMaster, offset, age, pause, resume), open)
	}
}

func useSim(t *testing.T, s **sim) {
	clock, pick := nowMs, randN
	nowMs = func() int64 {
		if *s == nil {
			return 1_000_000
		}
		return (*s).now
	}
	t.Cleanup(func() { nowMs, randN = clock, pick })
}

func TestSimulatedChaos(t *testing.T) {
	for _, admin := range []bool{false, true} {
		for seed := range simRuns(30) {
			t.Run(fmt.Sprintf("admin=%v/%d", admin, seed), func(t *testing.T) {
				var s *sim
				useSim(t, &s)
				masters := 3 + int(seed%3)
				s = newSim(t, seed, masters+int(seed%4)+masters/2, time.Second, startSimPeer)
				s.onlyElections = !admin
				s.form(masters)
				s.chaos(25, admin)
			})
		}
	}
}

// A replica takes over a crashed master within a few seconds.
func TestSimulatedFailoverTime(t *testing.T) {
	for seed := range simRuns(20) {
		var s *sim
		useSim(t, &s)
		s = newSim(t, seed, 9, time.Second, startSimPeer)
		s.form(3)
		s.crash(s.servers[0])
		start := s.now
		for {
			s.run(50 * time.Millisecond)
			replaced := false
			for _, srv := range s.servers[3:] {
				mine, ok, _ := srv.node.Serves(0)
				replaced = replaced || mine && ok && !srv.node.Replica()
			}
			if replaced {
				break
			}
			if s.now-start > 5000 {
				s.fail("no replica took over in 5 s")
			}
		}
		s.boot(s.servers[0])
		s.settle(30*time.Second, "after the old master came back")
	}
}

// Masters that fail together are replaced in elections of the same moment,
// each in an epoch of its own.
func TestSimulatedDoubleFailure(t *testing.T) {
	for seed := range simRuns(30) {
		var s *sim
		useSim(t, &s)
		s = newSim(t, seed, 14, time.Second, startSimPeer)
		s.onlyElections = true
		s.form(7)
		for i := range 3 {
			s.crash(s.servers[i])
		}
		s.run(15 * time.Second)
		for i := range 3 {
			s.boot(s.servers[i])
		}
		s.settle(30*time.Second, "after three masters failed")
	}
}

// A manual failover loses no acknowledged write.
func TestSimulatedManualFailover(t *testing.T) {
	for seed := range simRuns(60) {
		var s *sim
		useSim(t, &s)
		s = newSim(t, seed, 6, time.Second, startSimPeer)
		s.form(3)
		for range 6 {
			for _, srv := range s.servers {
				if srv.node.Replica() && srv.node.Failover(false, false) == nil {
					s.run(time.Duration(100+s.rnd.IntN(3000)) * time.Millisecond)
					if srv.node.Replica() && s.now%2 == 0 {
						s.run(6 * time.Second)
					}
				}
			}
		}
		s.settle(30*time.Second, "after the failovers")
		for w := range s.acked {
			if !s.holds(w) {
				s.fail("write %d to slot %d was acknowledged and lost", w, s.acked[w])
			}
		}
	}
}
