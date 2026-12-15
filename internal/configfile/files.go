package configfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/i-Naji/gramux/internal/private"
)

// WriteAtomic replaces path with data: it writes a temporary file in the
// same directory, flushes it and renames it over path, so a reader sees the
// old content or the new and never a part. A symlink or anything other
// than a regular file at path is refused rather than followed.
func WriteAtomic(path string, data []byte, perm fs.FileMode) error {
	if err := refuseUnsafe(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := temp(dir, "."+filepath.Base(path)+".", perm)
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := private.Replace(name, path); err != nil {
		return err
	}
	ok = true
	syncDir(dir)
	return nil
}

// temp is a new file with the permissions, private from its first moment if
// nobody else may read it. Windows has no such permissions and reports every
// file as open to all, so there it is always private.
func temp(dir, prefix string, perm fs.FileMode) (*os.File, error) {
	if perm&0o077 == 0 || runtime.GOOS == "windows" {
		return private.Temp(dir, prefix, ".tmp")
	}
	f, err := os.CreateTemp(dir, prefix+"*.tmp")
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// refuseUnsafe accepts a missing path or a regular file.
func refuseUnsafe(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link; refusing to write through it", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// Backup copies path to a new private file beside it, named with the time,
// and returns its name. A missing path has no backup and returns "".
func Backup(path string, now time.Time) (string, error) { return CopyAside(path, "bak-", now) }

// CopyAside is Backup under another mark: the copy is called path, a dot, the
// mark and the time. It never replaces a file.
func CopyAside(path, mark string, now time.Time) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	base := path + "." + mark + now.Format("20060102-150405")
	name := base
	for i := 2; ; i++ {
		f, err := private.Create(name)
		if errors.Is(err, fs.ErrExist) {
			name = fmt.Sprintf("%s-%d", base, i)
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			os.Remove(name)
			return "", err
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			os.Remove(name)
			return "", err
		}
		syncDir(filepath.Dir(name))
		return name, nil
	}
}

// PrivateDir makes dir, and its missing parents, readable by the owner
// only. An existing dir keeps its permissions, since it may be shared or
// chosen by the user; a symlink or a file there is refused.
func PrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return private.MkdirAll(dir)
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link; refusing to use it", dir)
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}
