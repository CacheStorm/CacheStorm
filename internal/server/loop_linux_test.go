//go:build linux

package server

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
)

func loopServer(t *testing.T, loops int, timeout string) *Server {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.Bind = "127.0.0.1"
	cfg.Server.EventLoops = loops
	cfg.Server.ReadTimeout = timeout
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return srv
}

type loopClient struct {
	t  *testing.T
	nc net.Conn
	br *bufio.Reader
}

func loopDial(t *testing.T, srv *Server) *loopClient {
	t.Helper()
	nc, err := net.Dial("tcp", srv.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	return &loopClient{t: t, nc: nc, br: bufio.NewReader(nc)}
}

func (c *loopClient) send(b []byte) {
	c.t.Helper()
	if _, err := c.nc.Write(b); err != nil {
		c.t.Fatal(err)
	}
}

func (c *loopClient) want(reply string) {
	c.t.Helper()
	_ = c.nc.SetReadDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, len(reply))
	if _, err := io.ReadFull(c.br, got); err != nil || string(got) != reply {
		c.t.Fatalf("got %.80q (%v), want %.80q", got, err, reply)
	}
}

func (c *loopClient) do(reply string, args ...string) {
	c.t.Helper()
	c.send(encodeArgs(args...))
	c.want(reply)
}

func (c *loopClient) conn(srv *Server) *Connection {
	c.t.Helper()
	var found *Connection
	eventually(c.t, 10*time.Second, "the server knows the connection", func() bool {
		srv.conns.Range(func(_, v any) bool {
			if conn := v.(*Connection); conn.RemoteAddr() == c.nc.LocalAddr().String() {
				found = conn
			}
			return found == nil
		})
		return found != nil
	})
	return found
}

func TestLoopServesPlainConnections(t *testing.T) {
	srv := loopServer(t, 1, "")
	c := loopDial(t, srv)
	c.do("+PONG\r\n", "PING")
	if !c.conn(srv).onLoop() {
		t.Fatal("a plain connection is not served by the loops")
	}
	off := loopServer(t, -1, "")
	d := loopDial(t, off)
	d.do("+PONG\r\n", "PING")
	if off.loops != nil || d.conn(off).onLoop() {
		t.Fatal("event_loops -1 still has loops")
	}
}

func TestLoopGoesOnBesideASlowCommand(t *testing.T) {
	srv := loopServer(t, 1, "")
	slow, other := loopDial(t, srv), loopDial(t, srv)
	other.do("+PONG\r\n", "PING")
	slow.send(encodeArgs("DEBUG", "SLEEP", "1.5"))
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	other.do("+PONG\r\n", "PING")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("PING waited %v for another client's command", took)
	}
	slow.want("+OK\r\n")
	slow.do("+PONG\r\n", "PING")
}

func TestLoopReadsCommandsThatArriveInPieces(t *testing.T) {
	srv := loopServer(t, 1, "")
	c, other := loopDial(t, srv), loopDial(t, srv)
	whole := append(encodeArgs("SET", "k", "0123456789\r\n$3"), encodeArgs("GET", "k")...)
	for i := range whole {
		c.send(whole[i : i+1])
		if i%8 == 0 {
			other.do("+PONG\r\n", "PING")
		}
	}
	c.want("+OK\r\n$14\r\n0123456789\r\n$3\r\n")
	if !c.conn(srv).onLoop() {
		t.Error("a short command in pieces took the connection off the loops")
	}
	big := strings.Repeat("v", 300_000)
	msg := encodeArgs("SET", "k", big)
	for len(msg) > 0 {
		n := min(len(msg), 70_001)
		c.send(msg[:n])
		msg = msg[n:]
		time.Sleep(2 * time.Millisecond)
	}
	c.want("+OK\r\n")
	c.do(fmt.Sprintf("$%d\r\n%s\r\n", len(big), big), "GET", "k")
	c.send([]byte("PI"))
	time.Sleep(5 * time.Millisecond)
	c.send([]byte("NG\r\n"))
	c.want("+PONG\r\n")
	c.send([]byte("*2\r\n$3\r\nGET\r\n:1\r\n"))
	c.want("-ERR Protocol error: expected '$', got ':'\r\n")
	if _, err := c.br.ReadByte(); err != io.EOF {
		t.Fatalf("after a protocol error: %v", err)
	}
}

func TestLoopKeepsAConnectionWithLargeCommands(t *testing.T) {
	srv := loopServer(t, 1, "")
	c := loopDial(t, srv)
	c.do("+PONG\r\n", "PING")
	conn := c.conn(srv)
	left := func() bool {
		conn.writeMu.Lock()
		defer conn.writeMu.Unlock()
		return !conn.onLoop()
	}
	for i, size := range []int{3000, 5000, 20000, 60000, 20000, 4060} {
		value := strings.Repeat(string(rune('a'+i)), size)
		set, get := encodeArgs("SET", "k", value), encodeArgs("GET", "k")
		reply := fmt.Sprintf("$%d\r\n%s\r\n", size, value)
		for at := 0; at < len(set); at += 7001 {
			c.send(set[at:min(at+7001, len(set))])
			time.Sleep(5 * time.Millisecond)
		}
		c.want("+OK\r\n")
		c.send(bytes.Repeat(append(append([]byte{}, set...), get...), 5))
		for range 5 {
			c.want("+OK\r\n" + reply)
		}
		if left() {
			t.Fatalf("a command of %d bytes took the connection off its loop", size)
		}
	}
	for range wideReads + 1 {
		c.do("+PONG\r\n", "PING")
	}
	c.do("+OK\r\n", "SET", "k", strings.Repeat("z", 300000))
	c.do(":300000\r\n", "STRLEN", "k")
	if err := srv.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if conn.wideLeft != 0 || conn.bufReader != nil && conn.bufReader.Size() >= wideReadBuffer {
		t.Fatalf("small commands left the connection %d wide reads", conn.wideLeft)
	}
}

// A pipeline of more than the read buffer is soon read at once, and answered
// at once, though each of its commands would fit the buffer.
func TestLoopReadsALongPipelineAtOnce(t *testing.T) {
	srv := loopServer(t, 1, "")
	c := loopDial(t, srv)
	c.do("+PONG\r\n", "PING")
	conn := c.conn(srv)
	batch := bytes.Repeat(encodeArgs("SET", "k", strings.Repeat("v", 1000)), 20)
	for range 20 {
		c.send(batch)
		c.want(strings.Repeat("+OK\r\n", 20))
	}
	for range wideReads + 1 {
		c.do("+PONG\r\n", "PING")
	}
	if err := srv.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if most := cap(conn.pend); most < 10 {
		t.Errorf("at most %d commands were parsed at once", most)
	}
	if conn.wideLeft != 0 {
		t.Errorf("small commands left the connection %d wide reads", conn.wideLeft)
	}
}

func TestLoopDoesNotWaitForAClientThatDoesNotRead(t *testing.T) {
	srv := loopServer(t, 1, "")
	stuck, other := loopDial(t, srv), loopDial(t, srv)
	val := strings.Repeat("v", 1<<20)
	other.do("+OK\r\n", "SET", "k", val)
	const n = 20
	stuck.send(bytes.Repeat(encodeArgs("GET", "k"), n))
	conn := stuck.conn(srv)
	eventually(t, 10*time.Second, "the connection leaves the loops", func() bool { return !conn.onLoop() })
	other.do("+PONG\r\n", "PING")
	for range n {
		stuck.want("$1048576\r\n" + val + "\r\n")
	}
}

func TestLoopConnectionLeavesToWaitAndReturns(t *testing.T) {
	srv := loopServer(t, 1, "")
	c, other := loopDial(t, srv), loopDial(t, srv)
	for range 3 {
		c.send(encodeArgs("BLPOP", "l", "0"))
		conn := c.conn(srv)
		eventually(t, 10*time.Second, "BLPOP waits", conn.blocked.Load)
		other.do(":1\r\n", "RPUSH", "l", "x")
		c.want("*2\r\n$1\r\nl\r\n$1\r\nx\r\n")
		if conn.onLoop() {
			t.Fatal("a connection that waited is on the loops")
		}
		for range calmReads + 1 {
			c.do("+PONG\r\n", "PING")
		}
		if !conn.onLoop() {
			t.Fatal("the connection did not return to the loops")
		}
	}
	c.do("*3\r\n$9\r\nsubscribe\r\n$2\r\nch\r\n:1\r\n", "SUBSCRIBE", "ch")
	for range calmReads + 1 {
		c.do("*2\r\n$4\r\npong\r\n$0\r\n\r\n", "PING")
	}
	other.do(":1\r\n", "PUBLISH", "ch", "m")
	c.want("*3\r\n$7\r\nmessage\r\n$2\r\nch\r\n$1\r\nm\r\n")
}

func TestLoopClosesConnections(t *testing.T) {
	srv := loopServer(t, 2, "")
	watch := loopDial(t, srv)
	watch.do("+PONG\r\n", "PING")
	var wg sync.WaitGroup
	for i := range 60 {
		c := loopDial(t, srv)
		wg.Go(func() {
			c.send(encodeArgs("PING"))
			_, _ = c.br.ReadString('\n')
			switch i % 3 {
			case 0:
				c.nc.Close()
			case 1:
				_ = c.nc.(*net.TCPConn).CloseWrite()
				if _, err := c.br.ReadByte(); err != io.EOF {
					t.Errorf("after the end of input: %v", err)
				}
			case 2:
				_ = c.nc.(*net.TCPConn).SetLinger(0)
				c.nc.Close()
			}
		})
	}
	wg.Wait()
	eventually(t, 10*time.Second, "only one connection is left", func() bool { return srv.connCount.Load() == 1 })
	victim := loopDial(t, srv)
	victim.do("+PONG\r\n", "PING")
	watch.do(":1\r\n", "CLIENT", "KILL", "ADDR", victim.nc.LocalAddr().String())
	if _, err := victim.br.ReadByte(); err == nil {
		t.Fatal("a killed client got a byte")
	}
	eventually(t, 10*time.Second, "the killed connection is gone", func() bool { return srv.connCount.Load() == 1 })
	left := 0
	table := *srv.loops.table.Load()
	for i := range table {
		if table[i].Load() != nil {
			left++
		}
	}
	if left != 1 {
		t.Fatalf("%d descriptors are still known, want 1", left)
	}
}

func TestLoopClosesIdleConnections(t *testing.T) {
	srv := loopServer(t, 1, "200ms")
	c := loopDial(t, srv)
	for range 6 {
		c.do("+PONG\r\n", "PING")
		time.Sleep(60 * time.Millisecond)
	}
	start := time.Now()
	_ = c.nc.SetReadDeadline(start.Add(5 * time.Second))
	if _, err := c.br.ReadByte(); err != io.EOF {
		t.Fatalf("idle connection: %v", err)
	}
	if took := time.Since(start); took < 100*time.Millisecond {
		t.Fatalf("closed after %v", took)
	}
}

func TestLoopsFollowTheLoad(t *testing.T) {
	s := openEventLoops(2)
	defer s.stop()
	s.addLoop()
	now := time.Now()
	window := 20 * time.Millisecond
	l := s.loops[0]
	eventually(t, 10*time.Second, "the loop waits", func() bool { return l.waiting.Load() != 0 })
	at := l.waiting.Swap(0)
	for range loadFullWindows {
		l.read.Add(1000)
		s.measure(now, window)
	}
	if n := s.count.Load(); n != 2 {
		t.Fatalf("a busy loop, at most 2: %d loops", n)
	}
	l.waiting.Store(at)
	eventually(t, 10*time.Second, "both loops wait", s.quiet)
	s.measure(time.Now(), 0)
	for range loadSettleWindows + loadTrialWindows {
		s.measure(time.Now().Add(window), window)
	}
	if s.surplus.Load() != 1 {
		t.Fatal("two idle loops, and none is surplus")
	}
	if !s.removeLoop(s.loops[1]) || s.removeLoop(l) {
		t.Fatal("one loop, and only the last one, must stay")
	}
}

func TestRepliesDoNotWaitForABlockingCommandBehindThem(t *testing.T) {
	for _, loops := range []int{1, -1} {
		srv := loopServer(t, loops, "")
		c, other := loopDial(t, srv), loopDial(t, srv)
		c.send(append(append(encodeArgs("SET", "k", "v"), encodeArgs("GET", "k")...), encodeArgs("BLPOP", "l", "0")...))
		c.want("+OK\r\n$1\r\nv\r\n")
		other.do(":1\r\n", "RPUSH", "l", "x")
		c.want("*2\r\n$1\r\nl\r\n$1\r\nx\r\n")
	}
}

func TestLoopSendsRepliesOfAPartialPipeline(t *testing.T) {
	srv := loopServer(t, 1, "")
	c := loopDial(t, srv)
	big := strings.Repeat("v", 100_000)
	msg := encodeArgs("SET", "k", big)
	c.send(append(encodeArgs("PING"), msg[:50_000]...))
	c.want("+PONG\r\n")
	c.send(msg[50_000:])
	c.want("+OK\r\n")
	c.send(append(encodeArgs("PING"), encodeArgs("PING")[:5]...))
	c.want("+PONG\r\n")
	c.send(encodeArgs("PING")[5:])
	c.want("+PONG\r\n")
}
