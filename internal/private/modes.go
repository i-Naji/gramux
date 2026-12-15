//go:build !windows

package private

import (
	"os"
)

// Create makes a new file. It never opens one that is there.
func Create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

// Mkdir makes one folder.
func Mkdir(dir string) error { return os.Mkdir(dir, 0o700) }

// Protect makes a file or folder that is there private.
func Protect(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.Chmod(path, 0o700)
	}
	return os.Chmod(path, 0o600)
}

// Alone fails if others can reach an open file or folder.
func Alone(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return ErrShared
	}
	return nil
}

// Folder fails if what another program makes in a folder could be read by
// others. Here that is up to the modes it gives its files.
func Folder(string) error { return nil }

// Advice is the command that makes a file private.
func Advice(path string) string { return "chmod 600 " + path }

// Replace renames a file, over another if there is one, or a folder.
func Replace(from, to string) error { return os.Rename(from, to) }
