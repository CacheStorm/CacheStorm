//go:build linux && !race

package server

import (
	"syscall"
	"unsafe"
)

// socketRead and socketWrite do not tell the scheduler of the system call:
// on a non-blocking socket it never waits.
func socketRead(fd int, p []byte) (int, error)  { return socketCall(syscall.SYS_READ, fd, p) }
func socketWrite(fd int, p []byte) (int, error) { return socketCall(syscall.SYS_WRITE, fd, p) }

func socketCall(call uintptr, fd int, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		n, _, errno := syscall.RawSyscall(call, uintptr(fd), uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)))
		if errno == 0 {
			return int(n), nil
		}
		if errno != syscall.EINTR {
			return 0, errno
		}
	}
}
