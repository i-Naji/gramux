//go:build !windows

package filelock

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// noFollow makes an open fail at a symbolic link.
const noFollow = unix.O_NOFOLLOW

// links is how many names a file has.
func links(_ string, info os.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Nlink)
	}
	return 1
}

func tryLock(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

func unlock(f *os.File) { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN) }

// held reports whether tryLock failed because someone else has the lock.
func held(err error) bool { return errors.Is(err, unix.EWOULDBLOCK) }
