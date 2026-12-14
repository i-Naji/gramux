package main

import (
	"os"
	"runtime"
)

// fileState is what checkPrivateFile found.
type fileState int

const (
	fileFine fileState = iota
	fileNotRegular
	fileShared
)

// checkPrivateFile says whether path is a regular file, not a link, that only
// its owner can read. Windows has no such modes, so it only checks the kind.
func checkPrivateFile(path string) fileState {
	fi, err := os.Lstat(path)
	switch {
	case err != nil || !fi.Mode().IsRegular():
		return fileNotRegular
	case runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0:
		return fileShared
	}
	return fileFine
}
