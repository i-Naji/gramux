// Package configfile finds, edits and writes an instance's configuration
// and the private files that hold its callers' tokens. Edits keep members
// they do not touch as they were, relative paths stay relative, and a file
// is replaced only after the new content passes the same checks serve
// applies.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/private"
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
	home := Home(getenv)
	if home == "" {
		return "", errors.New("cannot find the home directory; pass --config FILE")
	}
	return filepath.Join(home, ".config", "gramux", "config.json"), nil
}

// Home is the user's home directory, or "". Git Bash on Windows can have a HOME
// of its own, which the agents' clients do not see.
func Home(getenv func(string) string) string {
	first, second := "HOME", "USERPROFILE"
	if runtime.GOOS == "windows" {
		first, second = second, first
	}
	for _, name := range []string{first, second} {
		if h := getenv(name); h != "" {
			return h
		}
	}
	h, _ := os.UserHomeDir()
	return h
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

// Doc is a configuration file being edited.
type Doc struct {
	Path   string
	Exists bool
	orig   []byte
	root   *Object
}

// Open reads the file at path. A missing file opens as an empty document
// that Exists reports as new.
func Open(path string) (*Doc, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	d := &Doc{Path: abs}
	if err := refuseUnsafe(abs); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(abs)
	if errors.Is(err, fs.ErrNotExist) {
		d.root = &Object{}
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	d.Exists, d.orig = true, raw
	if d.root, err = ParseObject(raw); err != nil {
		return nil, fmt.Errorf("config %s: %w", abs, err)
	}
	return d, nil
}

// Root is the document's top-level object.
func (d *Doc) Root() *Object { return d.root }

// Dir is the directory relative paths are taken from.
func (d *Doc) Dir() string { return filepath.Dir(d.Path) }

// Bytes is the document as it would be written. An unchanged document is
// returned as it was read, byte for byte.
func (d *Doc) Bytes() ([]byte, error) {
	if d.Exists {
		if same, err := d.sameAsRead(); err != nil || same {
			return d.orig, err
		}
	}
	return d.root.Indented()
}

func (d *Doc) sameAsRead() (bool, error) {
	now, err := d.root.MarshalJSON()
	if err != nil {
		return false, err
	}
	before, err := ParseObject(d.orig)
	if err != nil {
		return false, err
	}
	was, err := before.MarshalJSON()
	if err != nil {
		return false, err
	}
	return bytes.Equal(now, was), nil
}

// Changed reports whether saving would change the file.
func (d *Doc) Changed() (bool, error) {
	if !d.Exists {
		return true, nil
	}
	same, err := d.sameAsRead()
	return !same, err
}

// Check validates the document as serve would load it.
func (d *Doc) Check() (*config.Config, error) {
	raw, err := d.Bytes()
	if err != nil {
		return nil, err
	}
	return config.Parse(raw, d.Path)
}

// Engine is the configured engine.
func (d *Doc) Engine() string {
	var s string
	_ = d.root.Get("engine", &s)
	return s
}

// Listen is the configured listen address.
func (d *Doc) Listen() string {
	var s string
	_ = d.root.Get("listen", &s)
	return s
}

// Accounts are the configured accounts as written.
func (d *Doc) Accounts() ([]config.Account, error) {
	var out []config.Account
	return out, d.root.Get("accounts", &out)
}

// Tokens are the configured callers as written.
func (d *Doc) Tokens() ([]config.Token, error) {
	var out []config.Token
	return out, d.root.Get("tokens", &out)
}

// Token returns the caller called name in a tenant. An empty tenant is any:
// a name that several of them have is then an error.
func (d *Doc) Token(tenant, name string) (config.Token, bool, error) {
	tokens, err := d.Tokens()
	if err != nil {
		return config.Token{}, false, err
	}
	var found []config.Token
	var tenants []string
	for _, t := range tokens {
		if t.Name == name && (tenant == "" || t.Tenant == tenant) {
			found, tenants = append(found, t), append(tenants, t.Tenant)
		}
	}
	switch {
	case len(found) == 0:
		return config.Token{}, false, nil
	case len(found) > 1 && tenant == "":
		return config.Token{}, false, fmt.Errorf("access %s is in several tenants (%s); say which with --tenant, which gramux access add and gramux access revoke take", name, strings.Join(tenants, ", "))
	}
	return found[0], true, nil
}

// AddAccount appends an account; one with the same tenant and id is an
// error.
func (d *Doc) AddAccount(a config.Account) error {
	items, err := d.root.Objects("accounts")
	if err != nil {
		return err
	}
	have, err := d.Accounts()
	if err != nil {
		return err
	}
	for _, h := range have {
		if h.Tenant == a.Tenant && h.ID == a.ID {
			return fmt.Errorf("account %s/%s is already configured", a.Tenant, a.ID)
		}
	}
	obj, err := FromValue(a)
	if err != nil {
		return err
	}
	return d.root.SetObjects("accounts", append(items, obj))
}

// PutToken replaces the caller with t's tenant and name, keeping its place, or
// adds t at the end.
func (d *Doc) PutToken(t config.Token) error {
	items, err := d.root.Objects("tokens")
	if err != nil {
		return err
	}
	obj, err := FromValue(t)
	if err != nil {
		return err
	}
	for i, item := range items {
		if isToken(item, t.Tenant, t.Name) {
			items[i] = obj
			return d.root.SetObjects("tokens", items)
		}
	}
	return d.root.SetObjects("tokens", append(items, obj))
}

func isToken(item *Object, tenant, name string) bool {
	var t, n string
	_, _ = item.Get("tenant", &t), item.Get("name", &n)
	return t == tenant && n == name
}

// RemoveToken removes the caller called name of a tenant and reports whether
// it was there.
func (d *Doc) RemoveToken(tenant, name string) (bool, error) {
	items, err := d.root.Objects("tokens")
	if err != nil {
		return false, err
	}
	for i, item := range items {
		if isToken(item, tenant, name) {
			return true, d.root.SetObjects("tokens", slices.Delete(items, i, i+1))
		}
	}
	return false, nil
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
	raw, err := private.Read(path)
	switch {
	case errors.Is(err, private.ErrNotRegular):
		return "", fmt.Errorf("%s is not a regular file", path)
	case errors.Is(err, private.ErrShared):
		return "", fmt.Errorf("%s can be read by others; run %s", path, private.Advice(path))
	case err != nil:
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

// Change is a set of edits to apply together: the document and the token
// files it needs. Nothing is written until Commit, and a failed Commit
// leaves the previous configuration in force.
type Change struct {
	Doc    *Doc
	tokens []stagedToken
	Now    func() time.Time
}

type stagedToken struct {
	path, token string
	replace     bool
	secret      bool // not a caller token: another private file, such as the API hash
}

// NewToken makes a token for the caller called name, to be written with
// the change, and returns its hash for the entry. replace allows an
// existing file to be overwritten; otherwise an existing file is an error.
func (c *Change) NewToken(name string, replace bool) (hash, path string, err error) {
	path, err = TokenPath(c.Doc.Path, name)
	if err != nil {
		return "", "", err
	}
	token, hash, err := config.NewToken()
	if err != nil {
		return "", "", err
	}
	for i, t := range c.tokens {
		if t.path == path {
			c.tokens = slices.Delete(c.tokens, i, i+1)
			break
		}
	}
	c.tokens = append(c.tokens, stagedToken{path: path, token: token, replace: replace})
	return hash, path, nil
}

// PutSecret writes value to a private file at path with the change, replacing
// what is there. It is for secrets the configuration names, such as the API
// hash, that are not caller tokens.
func (c *Change) PutSecret(path, value string) {
	for i, t := range c.tokens {
		if t.path == path {
			c.tokens = slices.Delete(c.tokens, i, i+1)
			break
		}
	}
	c.tokens = append(c.tokens, stagedToken{path: path, token: value, replace: true, secret: true})
}

// Pending reports whether Commit would write anything.
func (c *Change) Pending() (bool, error) {
	if len(c.tokens) > 0 {
		return true, nil
	}
	return c.Doc.Changed()
}

// Result says what Commit wrote.
type Result struct {
	Wrote   bool   // the configuration was written
	Backup  string // the previous configuration, when there was one
	Tokens  []string
	Secrets []string // other private files written, such as the API hash
}

// Commit publishes the verified config last. A failed save restores any
// credentials already replaced during this attempt.
func (c *Change) Commit() (res Result, err error) {
	d := c.Doc
	if _, err = d.Check(); err != nil {
		return Result{}, err
	}
	raw, err := d.Bytes()
	if err != nil || (bytes.Equal(raw, d.orig) && len(c.tokens) == 0) {
		return Result{}, err
	}
	if err = private.MkdirAll(d.Dir()); err != nil {
		return Result{}, err
	}
	// Configurations in the same directory share the tokens/ namespace.
	lock := filepath.Join(d.Dir(), ".gramux.lock")
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Result{}, fmt.Errorf("setup is locked; if no other setup is running, remove %s and retry", lock)
		}
		return Result{}, err
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(lock)
		return Result{}, err
	}
	defer os.Remove(lock)
	if err = d.checkUnchanged(); err != nil {
		return Result{}, err
	}
	for _, t := range c.tokens {
		if !t.secret {
			if err = PrivateDir(TokenDir(d.Path)); err != nil {
				return Result{}, err
			}
			break
		}
	}
	for _, t := range c.tokens {
		if err = refuseUnsafe(t.path); err != nil {
			return Result{}, err
		}
		old, readErr := os.ReadFile(t.path)
		exists := readErr == nil
		if exists && !t.replace {
			return Result{}, fmt.Errorf("%s already exists; it was not written by this change", t.path)
		}
		if !exists && !errors.Is(readErr, fs.ErrNotExist) {
			return Result{}, readErr
		}
		if err = WriteAtomic(t.path, []byte(t.token+"\n"), 0600); err != nil {
			return Result{}, err
		}
		defer func() {
			if err == nil {
				return
			}
			var undo error
			if exists {
				undo = WriteAtomic(t.path, old, 0600)
			} else {
				undo = os.Remove(t.path)
			}
			if undo != nil {
				err = errors.Join(err, fmt.Errorf("restore %s: %w", t.path, undo))
			}
		}()
		if t.secret {
			res.Secrets = append(res.Secrets, t.path)
		} else {
			res.Tokens = append(res.Tokens, t.path)
		}
	}
	if !bytes.Equal(raw, d.orig) {
		now := time.Now
		if c.Now != nil {
			now = c.Now
		}
		if err = d.checkUnchanged(); err != nil {
			return Result{}, err
		}
		if res.Backup, err = Backup(d.Path, now()); err != nil {
			return Result{}, fmt.Errorf("back up %s: %w", d.Path, err)
		}
		if err = WriteAtomic(d.Path, raw, 0600); err != nil {
			return Result{Backup: res.Backup}, err
		}
		res.Wrote = true
		d.Exists, d.orig = true, raw
	}
	c.tokens = nil
	return res, nil
}

// An interactive preview may have been open for minutes.
func (d *Doc) checkUnchanged() error {
	if err := refuseUnsafe(d.Path); err != nil {
		return err
	}
	raw, err := os.ReadFile(d.Path)
	if errors.Is(err, fs.ErrNotExist) && !d.Exists || err == nil && d.Exists && bytes.Equal(raw, d.orig) {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return fmt.Errorf("%s changed during setup; review it and retry", d.Path)
}

// RemoveTokenFile deletes a caller's token file if it is a regular file.
func RemoveTokenFile(configPath, name string) (bool, error) {
	path, err := TokenPath(configPath, name)
	if err != nil {
		return false, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file; remove it yourself", path)
	}
	return true, os.Remove(path)
}

// Quote writes s for the shell when it needs quoting.
func Quote(s string) string {
	if runtime.GOOS == "windows" {
		return quoteWindows(s)
	}
	return quotePOSIX(s)
}

func plain(s, also string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(also, r))
	}) < 0
}

func quotePOSIX(s string) string {
	if plain(s, "/._-+:=@,%") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quoteWindows writes s for PowerShell, and for cmd.exe too unless it holds
// what only single quotes protect in PowerShell.
func quoteWindows(s string) string {
	switch {
	case plain(s, `\/._-+:=`):
		return s
	case !strings.ContainsAny(s, "$`\"“”„"):
		return `"` + s + `"`
	}
	return PowerShell(s)
}

// PowerShell writes s in single quotes for PowerShell, which takes the curly
// ones for the same.
func PowerShell(s string) string {
	return "'" + strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛").Replace(s) + "'"
}
