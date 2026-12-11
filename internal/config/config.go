// Package config loads the instance configuration. The file names accounts
// and callers; it holds no secret. Telegram's API credentials come from the
// environment, and a caller's token is stored only as its SHA-256.
package config

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
)

// Engines the command can run.
const (
	EngineGotd    = "gotd"    // live Telegram accounts
	EngineFixture = "fixture" // the pinned fixture; no network
)

// Account is one Telegram account the instance serves.
type Account struct {
	Tenant string `json:"tenant"`
	ID     string `json:"id"`
	// Session, when set, is an existing authorization the account uses in
	// place of a session file of its own.
	Session *SessionSource `json:"session,omitempty"`
	// Caps, when set, replace the instance's caps for this account.
	Caps *Caps `json:"caps,omitempty"`
	// Mode defaults to light for external sessions and normal for managed logins.
	Mode string `json:"mode,omitempty"`
}

// Caps limit an account's writes. JitterSeconds, when set, waits a random
// time up to it before each message the account sends.
type Caps struct {
	caps.Limits
	JitterSeconds float64 `json:"jitter_seconds,omitempty"`
}

// DefaultCaps apply to a user account when the config sets none: generous
// for an assistant, well short of what gets an account limited.
var DefaultCaps = Caps{Limits: caps.Limits{PerHour: 60, PerDay: 300, NewPerDay: 20, Deletes: 100}}

// AccountCaps are the caps of each account. A bot has none unless it sets
// its own.
func (c *Config) AccountCaps() map[engine.Account]Caps {
	out := map[engine.Account]Caps{}
	for _, a := range c.AccountList {
		key := engine.Account{Tenant: a.Tenant, User: a.ID}
		switch {
		case a.Caps != nil:
			out[key] = *a.Caps
		case c.Caps != nil:
			out[key] = *c.Caps
		default:
			out[key] = DefaultCaps
		}
	}
	return out
}

func checkCaps(what string, l caps.Limits, jitter float64) error {
	if l.PerHour < 0 || l.PerDay < 0 || l.NewPerDay < 0 || l.Deletes < 0 || jitter < 0 || jitter > 60 {
		return fmt.Errorf("%s caps: counts are not negative and jitter_seconds is 0 to 60", what)
	}
	return nil
}

// SessionSource names an existing authorization: Telegram Desktop's tdata
// folder, or a file holding a session string of Telethon, Pyrogram, GramJS
// or gogram. It is read on every connection and never written.
type SessionSource struct {
	TData        string `json:"tdata,omitempty"`
	TDataAccount int    `json:"tdata_account,omitempty"`
	PasscodeFile string `json:"passcode_file,omitempty"`
	StringFile   string `json:"string_file,omitempty"`
}

// Connection says when accounts are connected.
type Connection struct {
	// IdleMinutes, when positive, connects an account only when it is used
	// and disconnects it after this many minutes without use. Zero keeps
	// every account connected. Absent means 20.
	IdleMinutes *int `json:"idle_minutes,omitempty"`
}

// Token is one caller.
type Token struct {
	// ExpiresAt, when set, is when the access stops working (RFC 3339).
	ExpiresAt string `json:"expires_at,omitempty"`
	// Caps limit this access's writes, over all its accounts.
	Caps     *caps.Limits `json:"caps,omitempty"`
	Name     string       `json:"name"`
	SHA256   string       `json:"sha256"`
	Tenant   string       `json:"tenant"`
	Accounts []string     `json:"accounts"`
	Scopes   []string     `json:"scopes"`
	Sources  *[]string    `json:"sources,omitempty"`
	// Bots lists the bots a caller with the interact scope may talk to,
	// as "@name"; "*" allows any bot.
	Bots []string `json:"bots,omitempty"`
	// ReadChats lists the chats a caller with the read scope may read, by
	// their id in the chat list, such as "user:123"; "*" allows any chat.
	ReadChats []string `json:"read_chats,omitempty"`
	// SendTo lists the chats a caller with the send scope may send to, by
	// id. There is no "*": every recipient is named.
	SendTo []string `json:"send_to,omitempty"`
}

// Config is the content of the file.
type Config struct {
	ActionDays int `json:"action_retention_days,omitempty"`
	// AuditDays is how long the audit log keeps entries: 0 means 90 days.
	AuditDays int    `json:"audit_retention_days,omitempty"`
	Listen    string `json:"listen"`
	// AllowRemote permits a listen address that is not loopback. The
	// service has no TLS of its own: put it behind something that does.
	AllowRemote bool        `json:"allow_remote,omitempty"`
	Database    string      `json:"database"`
	Sessions    string      `json:"sessions,omitempty"`
	Engine      string      `json:"engine"`
	AccountList []Account   `json:"accounts"`
	Tokens      []Token     `json:"tokens"`
	Connection  *Connection `json:"connection,omitempty"`
	// Files is where downloaded files go; absent means "files" next to the
	// database. MaxFileMB caps one file; absent leaves it to Telegram's
	// limit for the account.
	Files  string `json:"files,omitempty"`
	Mirror bool   `json:"mirror,omitempty"`
	// Caps limit each user account's writes, unless the account sets its
	// own. Without it DefaultCaps apply; {} caps nothing.
	Caps      *Caps `json:"caps,omitempty"`
	MaxFileMB int   `json:"max_file_mb,omitempty"`

	grants map[string]app.Grant // by token hash
}

var name = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var botName = regexp.MustCompile(`^@[a-z0-9_]{3,32}$`)

// Me in read_chats or send_to stands for each account's own chat: its Saved
// Messages.
const Me = app.Me

var chatID = regexp.MustCompile(`^(user|chat|channel):[1-9][0-9]{0,18}$`)

// Hash is the form in which a token is stored.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewToken makes a caller token and the hash to put in the file.
func NewToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = "gmx_" + base64.RawURLEncoding.EncodeToString(raw)
	return token, Hash(token), nil
}

// Load reads and checks the file. Relative paths in it are taken from the
// file's directory.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, path)
}

// Parse checks the content of a file that is, or will be, at path. Relative
// paths in it are taken from path's directory. Nothing is read from disk.
func Parse(raw []byte, path string) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	if c.Files == "" {
		c.Files = filepath.Join(filepath.Dir(c.Database), "files")
	}
	paths := []*string{&c.Database, &c.Sessions, &c.Files}
	for _, a := range c.AccountList {
		if s := a.Session; s != nil {
			paths = append(paths, &s.TData, &s.PasscodeFile, &s.StringFile)
		}
	}
	for _, p := range paths {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	return &c, nil
}

// DefaultIdle is how long an unused account stays connected unless the file
// says otherwise. It is longer than the 15 minutes after which a Telegram
// client asks for missed updates anyway, so a connection in steady use is
// never dropped between two such checks.
const DefaultIdle = 20 * time.Minute

// Idle is how long an unused account stays connected; zero keeps accounts
// connected.
func (c *Config) Idle() time.Duration {
	if c.Connection == nil || c.Connection.IdleMinutes == nil {
		return DefaultIdle
	}
	return time.Duration(*c.Connection.IdleMinutes) * time.Minute
}

// FilesDir is where downloaded files go.
func (c *Config) FilesDir() string { return c.Files }

// MaxFile is the instance's own cap on one file, in bytes; 0 leaves it to
// what Telegram allows the account.
func (c *Config) MaxFile() int64 {
	if c.MaxFileMB <= 0 {
		return 0
	}
	return int64(c.MaxFileMB) << 20
}

// SessionSources are the accounts that use an existing authorization in
// place.
func (c *Config) SessionSources() map[engine.Account]SessionSource {
	out := map[engine.Account]SessionSource{}
	for _, a := range c.AccountList {
		if a.Session != nil {
			out[engine.Account{Tenant: a.Tenant, User: a.ID}] = *a.Session
		}
	}
	return out
}

// Light are the accounts that run functions and nothing else.
func (c *Config) Light() map[engine.Account]bool {
	out := map[engine.Account]bool{}
	for _, a := range c.AccountList {
		_, imported := os.Stat(filepath.Join(c.Sessions, a.Tenant, a.ID+".session.imported"))
		if a.Mode == "light" || a.Mode == "" && (a.Session != nil || imported == nil) {
			out[engine.Account{Tenant: a.Tenant, User: a.ID}] = true
		}
	}
	return out
}

func (c *Config) check() error {
	if c.ActionDays < 0 || c.ActionDays > 3650 {
		return fmt.Errorf("action_retention_days must be 0 (default) or 1..3650")
	}
	if c.Caps != nil {
		if err := checkCaps("instance", c.Caps.Limits, c.Caps.JitterSeconds); err != nil {
			return err
		}
	}
	for _, a := range c.AccountList {
		if a.Caps != nil {
			if err := checkCaps("account "+a.ID, a.Caps.Limits, a.Caps.JitterSeconds); err != nil {
				return err
			}
		}
	}
	for _, t := range c.Tokens {
		if t.Caps != nil {
			if err := checkCaps("token "+t.Name, *t.Caps, 0); err != nil {
				return err
			}
		}
	}
	if c.AuditDays < 0 || c.AuditDays > 3650 {
		return fmt.Errorf("audit_retention_days must be 0 (default, 90 days) or 1..3650")
	}
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if ip := net.ParseIP(host); !c.AllowRemote && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("listen %s is not a loopback address; set allow_remote to serve other hosts", c.Listen)
	}
	if c.Database == "" {
		return fmt.Errorf("database: a path is required")
	}
	switch c.Engine {
	case EngineFixture:
	case EngineGotd:
		if c.Sessions == "" {
			return fmt.Errorf("sessions: a directory is required for the gotd engine")
		}
	default:
		return fmt.Errorf("engine %q: want %s or %s", c.Engine, EngineGotd, EngineFixture)
	}
	if c.Connection != nil && c.Connection.IdleMinutes != nil && *c.Connection.IdleMinutes < 0 {
		return fmt.Errorf("connection: idle_minutes must not be negative")
	}
	if len(c.AccountList) == 0 {
		return fmt.Errorf("accounts: at least one is required")
	}
	accounts := map[engine.Account]bool{}
	for _, a := range c.AccountList {
		if !name.MatchString(a.Tenant) || !name.MatchString(a.ID) {
			return fmt.Errorf("account %q/%q: tenant and id are 1 to 64 letters, digits, _ or -", a.Tenant, a.ID)
		}
		key := engine.Account{Tenant: a.Tenant, User: a.ID}
		if accounts[key] {
			return fmt.Errorf("account %s is listed twice", key)
		}
		if s := a.Session; s != nil {
			switch {
			case (s.TData == "") == (s.StringFile == ""):
				return fmt.Errorf("account %s: session names either tdata or string_file", key)
			case s.TData == "" && (s.PasscodeFile != "" || s.TDataAccount != 0):
				return fmt.Errorf("account %s: passcode_file and tdata_account go with tdata", key)
			case s.TDataAccount < 0:
				return fmt.Errorf("account %s: tdata_account counts from 0", key)
			}
		}
		accounts[key] = true
		if a.Mode != "" && a.Mode != "normal" && a.Mode != "light" {
			return fmt.Errorf("account %s: invalid mode", key)
		}
	}
	c.grants = map[string]app.Grant{}
	for _, t := range c.Tokens {
		g := app.Grant{Name: t.Name, Tenant: t.Tenant, Accounts: t.Accounts, Scopes: t.Scopes}
		if t.Name == "" {
			return fmt.Errorf("a token has no name")
		}
		if raw, err := hex.DecodeString(t.SHA256); err != nil || len(raw) != sha256.Size {
			return fmt.Errorf("token %s: sha256 must be the 64 hex digits the token command prints", t.Name)
		}
		if _, dup := c.grants[t.SHA256]; dup {
			return fmt.Errorf("token %s: another token has the same hash", t.Name)
		}
		if len(t.Accounts) == 0 {
			return fmt.Errorf("token %s: list the accounts it may use", t.Name)
		}
		for _, id := range t.Accounts {
			if !accounts[engine.Account{Tenant: t.Tenant, User: id}] {
				return fmt.Errorf("token %s: %s/%s is not an account of this instance", t.Name, t.Tenant, id)
			}
		}
		if len(t.Scopes) == 0 {
			return fmt.Errorf("token %s: list its scopes", t.Name)
		}
		for _, s := range t.Scopes {
			if !slices.Contains(app.Scopes, s) {
				return fmt.Errorf("token %s: unknown scope %q", t.Name, s)
			}
		}
		if t.Sources != nil {
			// An empty list would read as "no limit" to the policy.
			if len(*t.Sources) == 0 {
				return fmt.Errorf("token %s: sources is empty; list them or leave the field out", t.Name)
			}
			for _, s := range *t.Sources {
				ref, err := app.ParseSource(s)
				if err != nil {
					return fmt.Errorf("token %s: source %q: %w", t.Name, s, err)
				}
				g.Sources = append(g.Sources, ref)
			}
		}
		if g.Can(app.ScopeInteract) != (len(t.Bots) > 0) {
			return fmt.Errorf("token %s: the %s scope and a bots list go together", t.Name, app.ScopeInteract)
		}
		if g.Can(app.ScopeRead) != (len(t.ReadChats) > 0) {
			return fmt.Errorf("token %s: the %s scope and a read_chats list go together", t.Name, app.ScopeRead)
		}
		for _, c := range t.ReadChats {
			if c != "*" && !app.IsAlias(c) && !app.IsFolder(c) && !chatID.MatchString(c) {
				return fmt.Errorf("token %s: read_chats %q is not a chat id such as user:123, me, @username, or *", t.Name, c)
			}
		}
		g.ReadChats = t.ReadChats
		if g.Can(app.ScopeSend) != (len(t.SendTo) > 0) {
			return fmt.Errorf("token %s: the %s scope and a send_to list go together", t.Name, app.ScopeSend)
		}
		for _, c := range t.SendTo {
			if !app.IsAlias(c) && !app.IsFolder(c) && !chatID.MatchString(c) {
				return fmt.Errorf("token %s: send_to %q is not a chat id such as user:123, me or @username; every recipient is named", t.Name, c)
			}
		}
		g.SendTo = t.SendTo
		if t.Caps != nil {
			g.Caps = *t.Caps
		}
		if t.ExpiresAt != "" {
			at, err := time.Parse(time.RFC3339, t.ExpiresAt)
			if err != nil {
				return fmt.Errorf("token %s: expires_at %q is not an RFC 3339 time", t.Name, t.ExpiresAt)
			}
			g.Expires = at
		}
		if g.Can(app.ScopeDelete) && len(t.SendTo) == 0 {
			return fmt.Errorf("token %s: the %s scope deletes in the chats on send_to; list them", t.Name, app.ScopeDelete)
		}
		if g.Can(app.ScopeOrganize) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope organizes the chats on read_chats; list them", t.Name, app.ScopeOrganize)
		}
		if g.Can(app.ScopeMark) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope marks the chats on read_chats; list them", t.Name, app.ScopeMark)
		}
		if g.Can(app.ScopeFiles) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope downloads from the chats on read_chats; list them", t.Name, app.ScopeFiles)
		}
		for _, b := range t.Bots {
			if b != "*" && !botName.MatchString(b) {
				return fmt.Errorf("token %s: bot %q: write it as @name in lower case, or * for any bot", t.Name, b)
			}
			g.Bots = append(g.Bots, b)
		}
		c.grants[t.SHA256] = g
	}
	return nil
}

// Grant implements the transport's Auth: it looks the token up by its hash.
func (c *Config) Grant(token string) (app.Grant, bool) {
	if token == "" {
		return app.Grant{}, false
	}
	g, ok := c.grants[Hash(token)]
	if ok && !g.Expires.IsZero() && !time.Now().Before(g.Expires) {
		return app.Grant{}, false
	}
	return g, ok
}

// Expired says when a token's access expired, if it did.
func (c *Config) Expired(token string) (time.Time, bool) {
	g, ok := c.grants[Hash(token)]
	if !ok || g.Expires.IsZero() || time.Now().Before(g.Expires) {
		return time.Time{}, false
	}
	return g.Expires, true
}

// Accounts returns the accounts the instance serves.
func (c *Config) Accounts() map[engine.Account]bool {
	out := map[engine.Account]bool{}
	for _, a := range c.AccountList {
		out[engine.Account{Tenant: a.Tenant, User: a.ID}] = true
	}
	return out
}
