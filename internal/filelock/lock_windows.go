//go:build windows

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// noFollow has no counterpart here; open looks for links itself.
const noFollow = 0

// links is how many names a file has, which a FileInfo does not tell here. A
// file that cannot be asked counts as one with several.
func links(file string, _ os.FileInfo) int {
	f, err := os.Open(file)
	if err != nil {
		return 2
	}
	defer func() { _ = f.Close() }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 2
	}
	return int(info.NumberOfLinks)
}

// span is the locked byte. Windows keeps others from reading what is locked,
// so it lies far behind the holder's process id.
func span() *windows.Overlapped { return &windows.Overlapped{OffsetHigh: 1} }

func tryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, span())
}

func unlock(f *os.File) { _ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, span()) }

// held reports whether tryLock failed because someone else has the lock.
func held(err error) bool {
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING)
}
