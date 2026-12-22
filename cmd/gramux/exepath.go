package main

import (
	"os"
	"path/filepath"
)

// ownPath is where this program is, for what outlives this run: the background
// service, the clients and the hooks.
func ownPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return lasting(exe), nil
}

// lasting is a path to exe that an update keeps. Homebrew installs into
// PREFIX/Cellar/NAME/VERSION/bin, deletes that folder when it updates, and keeps
// a link in PREFIX/bin. Linux reports the folder even to a program that was
// started through the link.
func lasting(exe string) string {
	bin := filepath.Dir(exe)
	cellar := filepath.Dir(filepath.Dir(filepath.Dir(bin)))
	if filepath.Base(bin) != "bin" || filepath.Base(cellar) != "Cellar" {
		return exe
	}
	link := filepath.Join(filepath.Dir(cellar), "bin", filepath.Base(exe))
	was, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	if is, err := os.Stat(link); err != nil || !os.SameFile(was, is) {
		return exe
	}
	return link
}
