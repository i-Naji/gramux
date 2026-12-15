// Package private keeps files to the user who runs the program: tokens,
// sessions, the database and what is downloaded. Where files have modes, that
// is 0600 and 0700. Windows ignores those, so there it is an access list that
// names only the user and the system.
package private

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
)

var (
	// ErrNotRegular is a link, a folder or a device where a file belongs.
	ErrNotRegular = errors.New("not a regular file")
	// ErrShared is a file that other users of the computer can read or change.
	ErrShared = errors.New("other users can read it")
)

// Check fails unless path is a regular file, and no link to one, that only
// its owner can read.
func Check(path string) error {
	f, err := open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// Read is the contents of a file that passes Check.
func Read(path string) ([]byte, error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// open opens a file and checks what it opened.
func open(path string) (*os.File, error) {
	named, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !named.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case !os.SameFile(named, info):
		err = ErrNotRegular
	default:
		err = Alone(f)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Temp makes a new private file in dir, named prefix, a random number and suffix.
func Temp(dir, prefix, suffix string) (*os.File, error) {
	for range 100 {
		f, err := Create(filepath.Join(dir, prefix+strconv.FormatUint(uint64(rand.Uint32()), 10)+suffix))
		if !errors.Is(err, fs.ErrExist) {
			return f, err
		}
	}
	return nil, fmt.Errorf("no free name for a temporary file in %s", dir)
}

// Write replaces a file as a whole: after a crash it holds the old contents or
// the new ones. A link is followed.
func Write(path string, data []byte) (err error) {
	if to, err := filepath.EvalSymlinks(path); err == nil {
		path = to
	}
	f, err := Temp(filepath.Dir(path), "."+filepath.Base(path)+".", ".tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return Replace(f.Name(), path)
}

// MkdirAll makes dir and its missing parents private. Folders that are there
// keep their permissions.
func MkdirAll(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("%s is not a folder", dir)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := MkdirAll(parent); err != nil {
			return err
		}
	}
	if err := Mkdir(dir); err != nil {
		// Someone else may have made it meanwhile.
		if info, serr := os.Stat(dir); serr != nil || !info.IsDir() {
			return err
		}
	}
	return nil
}
