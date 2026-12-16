//go:build !windows

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// noReader reports whether nobody reads from the pipe any more.
func noReader(f *os.File) bool {
	p := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLOUT}}
	_, err := unix.Poll(p, 0)
	return err == nil && p[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0
}

// watchParent tells whether the process that started this one has ended.
func watchParent() (gone func() bool, done func()) {
	parent := os.Getppid()
	return func() bool { return os.Getppid() != parent }, func() {}
}
