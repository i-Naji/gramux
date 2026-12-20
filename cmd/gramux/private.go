package main

import (
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/private"
)

// fileState is what checkPrivateFile found.
type fileState int

const (
	fileFine fileState = iota
	fileNotRegular
	fileShared
)

// refuseOpen refuses a file that is no plain file or that others can read. flag
// names it for the message.
func refuseOpen(flag, path string) error {
	switch checkPrivateFile(path) {
	case fileNotRegular:
		return fmt.Errorf("%s %s is not a file; a link does not count", flag, path)
	case fileShared:
		return fmt.Errorf("%s %s can be read by others; run %s first", flag, path, private.Advice(path))
	}
	return nil
}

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
