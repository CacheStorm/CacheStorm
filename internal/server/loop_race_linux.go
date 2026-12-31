//go:build linux && race

package server

import "syscall"

// Under the race detector the sockets go through the syscall package, which
// tells it that what is read was written before.
func socketRead(fd int, p []byte) (int, error)  { return retried(syscall.Read, fd, p) }
func socketWrite(fd int, p []byte) (int, error) { return retried(syscall.Write, fd, p) }

func retried(call func(int, []byte) (int, error), fd int, p []byte) (int, error) {
	for {
		n, err := call(fd, p)
		if err != syscall.EINTR {
			return max(n, 0), err
		}
	}
}
