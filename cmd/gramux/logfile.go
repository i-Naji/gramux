package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
)

// maxLog is how long the log of a background service gets before it is set
// aside as FILE.1, in place of the one before it.
const maxLog = 10 << 20

// logFile is a log that keeps itself to two files of a limited size. Nothing
// else rotates it: launchd and Task Scheduler do not. A crash of the program is
// written to it as well.
type logFile struct {
	path string
	max  int64

	mu   sync.Mutex
	f    *os.File
	size int64
}

func openLog(path string, most int64) (*logFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &logFile{path: path, max: most}
	return l, l.open()
}

func (l *logFile) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err == nil && st.Mode().Perm()&0o077 != 0 {
		_ = f.Chmod(0o600) // Windows has no such modes
	}
	if err == nil {
		err = debug.SetCrashOutput(f, debug.CrashOptions{})
	}
	if err != nil {
		return errors.Join(err, f.Close())
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *logFile) shut() error {
	// It has a handle of its own, and Windows moves no file that is open.
	err := errors.Join(debug.SetCrashOutput(nil, debug.CrashOptions{}), l.f.Close())
	l.f = nil
	return err
}

// Write adds a record. A record is never split between two files.
func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size > 0 && l.size+int64(len(p)) > l.max {
		_ = l.shut()
		if os.Rename(l.path, l.path+".1") != nil {
			_ = os.Truncate(l.path, 0) // better a short log than a full disk
		}
	}
	if l.f == nil {
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	return l.shut()
}
