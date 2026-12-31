//go:build !linux

package server

import "net"

// eventLoops and loopConn need epoll: elsewhere every connection has a
// goroutine of its own.
type eventLoops struct{}

type loopTask struct{}

func (*loopTask) detach() {}

type loopConn struct {
	net.Conn
	task *loopTask
	calm int
}

func newEventLoops(int) *eventLoops { return nil }

func (*eventLoops) stop() {}

func (*eventLoops) adopt(*Connection, func()) bool { return false }

func (*loopConn) start()                        {}
func (*loopConn) active() bool                  { return false }
func (*loopConn) returns() bool                 { return false }
func (*loopConn) await() error                  { return nil }
func (*loopConn) awaitRest() error              { return nil }
func (*loopConn) leave() error                  { return nil }
func (*loopConn) readNow(p []byte) (int, error) { return 0, net.ErrClosed }
