// Package configfile finds, edits and writes an instance's configuration
// and the private files that hold its callers' tokens. Edits keep members
// they do not touch as they were, relative paths stay relative, and a file
// is replaced only after the new content passes the same checks serve
// applies.
package configfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/i-Naji/gramux/internal/config"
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

// names are what tokens, accounts and tenants may be called, which also
// keeps them safe as file names.
var names = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// CheckName reports whether s may name an account, tenant or caller.
func CheckName(what, s string) error {
	if !names.MatchString(s) {
		return fmt.Errorf("%s %q: use 1 to 64 letters, digits, _ or -", what, s)
	}
	return nil
}

// TokenDir is where the callers' tokens are kept: "tokens" beside the
// configuration, private to the owner.
func TokenDir(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "tokens")
}

// TokenPath is the file of the caller called name.
func TokenPath(configPath, name string) (string, error) {
	if err := CheckName("token", name); err != nil {
		return "", err
	}
	return filepath.Join(TokenDir(configPath), name+".token"), nil
}

// ReadToken reads a token file. A symlink, or a file others may read, is
// refused, since the token stands for its holder.
func ReadToken(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symbolic link; a token file must be a regular file", path)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by others (mode %o); run chmod 600 on it", path, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return token, nil
}

// TokenState says whether a caller's token file matches its entry.
type TokenState int

const (
	TokenMissing  TokenState = iota // no file
	TokenMatches                    // the file holds the token of the entry's hash
	TokenMismatch                   // a file whose token has another hash
	TokenUnusable                   // a file that cannot be used: unsafe or unreadable
)

// CheckToken compares the token file of name with hash.
func CheckToken(configPath, name, hash string) (TokenState, string, error) {
	path, err := TokenPath(configPath, name)
	if err != nil {
		return TokenUnusable, "", err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return TokenMissing, path, nil
	}
	token, err := ReadToken(path)
	if err != nil {
		return TokenUnusable, path, err
	}
	if config.Hash(token) != hash {
		return TokenMismatch, path, nil
	}
	return TokenMatches, path, nil
}

// Quote writes s for a POSIX shell when it needs quoting.
func Quote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:=@,%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
