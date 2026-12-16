// Package filelock lets one process at a time use something on this host: a
// database, a session file, a bot's token. The kernel keeps the lock and
// drops it when its process ends, however it ends. The lock file only names
// the holder. It stays when the lock is released: if it were deleted, one
// process could hold the lock of the old file and another that of a new one.
package filelock

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// InUse is the error of a lock that someone else holds.
type InUse struct {
	File string // the lock file
	PID  int    // the holder's process id, 0 if it is not known
}

func (e *InUse) Error() string {
	holder := "another process"
	if e.PID > 0 {
		holder = "process " + strconv.Itoa(e.PID)
	}
	return fmt.Sprintf("in use by %s (lock file %s)", holder, e.File)
}

// Take takes the lock of a lock file, which it creates if needed, without
// waiting. It fails with *InUse when the lock is held, also by this process.
// Calling release more than once does nothing more.
func Take(file string) (release func(), err error) {
	f, err := open(file, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if err := tryLock(f); err != nil {
		if held(err) {
			err = &InUse{File: file, PID: holder(f)}
		} else {
			err = fmt.Errorf("lock %s: %w", file, err)
		}
		_ = f.Close()
		return nil, err
	}
	if err := name(f, strconv.Itoa(os.Getpid())+"\n"); err != nil {
		unlock(f)
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", file, err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = name(f, "")
			unlock(f)
			_ = f.Close()
		})
	}, nil
}

// open opens a lock file, or makes it. The holder writes into it, and some
// lie in a folder that others can write to, so a link to another file is
// refused: that file would be emptied.
func open(file string, flags int) (*os.File, error) {
	refused := fmt.Errorf("%s is not a plain file of its own, as a lock file must be; remove it", file)
	if info, err := os.Lstat(file); err == nil && !info.Mode().IsRegular() {
		return nil, refused
	}
	f, err := os.OpenFile(file, flags|noFollow, 0o600)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil {
		var named os.FileInfo
		if named, err = os.Lstat(file); err == nil && (!opened.Mode().IsRegular() || links(file, opened) > 1 || !os.SameFile(opened, named)) {
			err = refused
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Beside takes the lock of the file at path, which need not exist: the lock
// file is <path>.lock beside the file itself, so every path that leads to
// one file gives one lock. A file with more than one hard link is refused
// where the system tells, since each of its names would have a lock.
func Beside(path string) (release func(), err error) {
	file, err := Real(path)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() && links(file, info) > 1 {
		return nil, fmt.Errorf("%s has %d names (hard links), and each would have a lock of its own; remove the others or make them copies", file, links(file, info))
	}
	return Take(file + ".lock")
}

// Real is the absolute path of a file without symbolic links. The file need
// not exist; its folder must.
func Real(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for range 40 { // links to links, as many as a system follows
		file, err := filepath.EvalSymlinks(path)
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			return file, err
		}
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", err
		}
		path = filepath.Join(dir, filepath.Base(path))
		to, err := os.Readlink(path)
		if err != nil {
			return path, nil // no such file yet
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(dir, to)
		}
		path = to
	}
	return "", fmt.Errorf("%s: too many symbolic links", path)
}

// name writes who holds the lock.
func name(f *os.File, text string) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(text), 0)
	return err
}

// holder is the process id in a lock file. A holder writes it right after it
// took the lock, so it gets a moment to do so.
func holder(f *os.File) int {
	for range 10 {
		time.Sleep(5 * time.Millisecond)
		raw, err := io.ReadAll(io.NewSectionReader(f, 0, 32))
		if err != nil {
			return 0
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			return pid
		}
	}
	return 0
}

// CheckBeside checks for a holder without creating a lock file or writing a
// PID. A preview can use it, but a writer must still take Beside afterwards.
func CheckBeside(path string) error {
	file, err := Real(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	file += ".lock"
	f, err := open(file, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := tryLock(f); err != nil {
		if held(err) {
			return &InUse{File: file, PID: holder(f)}
		}
		return err
	}
	unlock(f)
	return nil
}
