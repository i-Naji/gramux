package main

import (
	"errors"

	"github.com/i-Naji/gramux/internal/private"
)

// fileState is what checkPrivateFile found.
type fileState int

const (
	fileFine fileState = iota
	fileNotRegular
	fileShared
)

// checkPrivateFile says whether path is a regular file, not a link, that only
// its owner can read.
func checkPrivateFile(path string) fileState {
	switch err := private.Check(path); {
	case err == nil:
		return fileFine
	case errors.Is(err, private.ErrShared):
		return fileShared
	}
	return fileNotRegular
}
