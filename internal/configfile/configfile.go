// Package configfile finds, edits and writes an instance's configuration
// and the private files that hold its callers' tokens. Edits keep members
// they do not touch as they were, relative paths stay relative, and a file
// is replaced only after the new content passes the same checks serve
// applies.
package configfile

import (
	"errors"
	"os"
	"path/filepath"
)

// EnvConfig names a configuration file in place of the default.
const EnvConfig = "GRAMUX_CONFIG"

// DefaultPath is where the configuration lives when no --config is given:
// $GRAMUX_CONFIG, else $XDG_CONFIG_HOME/gramux/config.json, else
// ~/.config/gramux/config.json, on every platform.
func DefaultPath(getenv func(string) string) (string, error) {
	if p := getenv(EnvConfig); p != "" {
		return filepath.Abs(p)
	}
	if x := getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "gramux", "config.json"), nil
	}
	home := getenv("HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot find the home directory; pass --config FILE")
		}
		home = h
	}
	return filepath.Join(home, ".config", "gramux", "config.json"), nil
}

// Resolve is the configuration path for a --config value, which may be
// empty.
func Resolve(flag string, getenv func(string) string) (string, error) {
	if flag != "" {
		return filepath.Abs(flag)
	}
	return DefaultPath(getenv)
}
