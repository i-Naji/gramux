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
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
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
	// Kind is user (the default) or bot. A bot signs in with the token in
	// bot_token_file, stays connected and is driven by its owner, paired
	// with gramux login, and the users in AllowUsers.
	Kind       string   `json:"kind,omitempty"`
	BotToken   string   `json:"bot_token_file,omitempty"`
	AllowUsers []string `json:"allow_users,omitempty"`
}

// Kinds of account.
const (
	KindUser = "user"
	KindBot  = "bot"
)

// IsBot reports whether the account is a bot.
func (a Account) IsBot() bool { return a.Kind == KindBot }

// Approvals configures approval cards.
type Approvals struct {
	// Bot is the bot account that posts the cards, as its id or tenant/id.
	Bot string `json:"bot,omitempty"`
	// Elicit lets a client connected at /mcp/session ask the person to
	// approve in the client itself, besides the card. Only for clients a
	// person answers: an agent harness that accepts by itself would
	// approve everything.
	Elicit bool `json:"elicit,omitempty"`
	// Via "saved_messages" posts the cards of user accounts to their own
	// Saved Messages, answered by replying ok or no, with no bot needed.
	Via string `json:"via,omitempty"`
	// Minutes a card waits before it counts as denied; 0 means 10.
	Minutes int `json:"minutes,omitempty"`
}

// ApprovalActions are the writes approval can gate.
var ApprovalActions = []string{"send", "edit", "delete", "react", "admin"}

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
		case a.IsBot():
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

// OAuth offers remote clients, such as claude.ai connectors, the named
// accesses: the owner picks one on Telegram for each client that asks.
type OAuth struct {
	// Issuer is the public https address the service is reached at.
	Issuer   string   `json:"issuer"`
	Accesses []string `json:"accesses"`
}

func (c *Config) checkOAuth() error {
	o := c.OAuth
	u, err := url.Parse(o.Issuer)
	if err != nil || u.Host == "" || u.Path != "" && u.Path != "/" || !(u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname())) {
		return fmt.Errorf("oauth.issuer must be the service's public https address, such as https://gramux.example.com")
	}
	if len(o.Accesses) == 0 {
		return fmt.Errorf("oauth.accesses must name the accesses a remote client may be given")
	}
	if _, ok := c.OwnerBot(); !ok {
		return fmt.Errorf("oauth needs owner_bot, a bot account paired with you, to ask you about each client")
	}
	for _, name := range o.Accesses {
		found := false
		for _, t := range c.Tokens {
			if t.Name == name {
				found = true
				if slices.Contains(t.Scopes, app.ScopeAccounts) {
					return fmt.Errorf("oauth.accesses: %s is an owner access and is never given to a client", name)
				}
			}
		}
		if !found {
			return fmt.Errorf("oauth.accesses: there is no access called %s", name)
		}
	}
	return nil
}

// GrantNamed is the grant of the access called name, unless it expired.
func (c *Config) GrantNamed(name string) (app.Grant, bool) {
	for _, g := range c.grants {
		if g.Name == name {
			if !g.Expires.IsZero() && !time.Now().Before(g.Expires) {
				return app.Grant{}, false
			}
			return g, true
		}
	}
	return app.Grant{}, false
}

// Alert is a rule of the owner's: a new message in Chats ("*" for every
// chat) from one of From, with one of Keywords, or mentioning the account,
// is pushed to the owner through the owner bot. With none of From,
// Keywords and Mentions, every new message in Chats is.
type Alert struct {
	Name     string   `json:"name"`
	Account  string   `json:"account"`
	Chats    []string `json:"chats"`
	From     []string `json:"from,omitempty"`
	Keywords []string `json:"keywords,omitempty"`
	Mentions bool     `json:"mentions,omitempty"`
}

// AlertAccount is the account an alert watches.
func (c *Config) AlertAccount(a Alert) (engine.Account, bool) {
	return c.HookAccount(Webhook{Account: a.Account})
}

func (c *Config) checkAlert(a Alert, seen map[string]bool) error {
	switch {
	case a.Name == "" || seen[a.Name]:
		return fmt.Errorf("alert %q: an alert needs a name of its own", a.Name)
	case len(a.Chats) == 0:
		return fmt.Errorf("alert %s: chats is required; \"*\" watches every chat", a.Name)
	}
	seen[a.Name] = true
	if _, ok := c.OwnerBot(); !ok {
		return fmt.Errorf("alert %s: alerts are sent through owner_bot, a bot account paired with you", a.Name)
	}
	if err := c.checkHook(Webhook{Name: "alert " + a.Name, URL: "https://localhost", SecretFile: "-", Account: a.Account, Chats: a.Chats}, map[string]bool{}); err != nil {
		return err
	}
	for _, ch := range a.Chats {
		if ch != "*" && !chatID.MatchString(ch) {
			return fmt.Errorf("alert %s: chat %q is not an id such as user:123 or \"*\"", a.Name, ch)
		}
	}
	for _, f := range a.From {
		if !strings.HasPrefix(f, "user:") || !chatID.MatchString(f) {
			return fmt.Errorf("alert %s: from %q is not a person such as user:123", a.Name, f)
		}
	}
	for _, k := range a.Keywords {
		if strings.TrimSpace(k) == "" || len([]rune(k)) > 64 {
			return fmt.Errorf("alert %s: a keyword is 1 to 64 characters", a.Name)
		}
	}
	return nil
}

// Webhook posts the changes of an account's chats to a URL, signed with
// the secret in SecretFile. Only the owner sets one, in this file.
type Webhook struct {
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	SecretFile string   `json:"secret_file"`
	Account    string   `json:"account"`
	Chats      []string `json:"chats"`
	Kinds      []string `json:"kinds,omitempty"`
}

// HookAccount is the account a webhook watches.
func (c *Config) HookAccount(w Webhook) (engine.Account, bool) {
	tenant, id, found := strings.Cut(w.Account, "/")
	for _, a := range c.AccountList {
		if found && a.Tenant == tenant && a.ID == id || !found && a.ID == w.Account {
			return engine.Account{Tenant: a.Tenant, User: a.ID}, true
		}
	}
	return engine.Account{}, false
}

// checkHook checks a webhook against the accounts.
func (c *Config) checkHook(w Webhook, seen map[string]bool) error {
	switch {
	case w.Name == "" || seen[w.Name]:
		return fmt.Errorf("webhook %q: a webhook needs a name of its own", w.Name)
	case w.SecretFile == "":
		return fmt.Errorf("webhook %s: secret_file is required", w.Name)
	case len(w.Chats) == 0:
		return fmt.Errorf("webhook %s: chats is required; \"*\" posts every chat", w.Name)
	}
	seen[w.Name] = true
	u, err := url.Parse(w.URL)
	if err != nil || u.Host == "" || !(u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname())) {
		return fmt.Errorf("webhook %s: url must be https, or http to this machine", w.Name)
	}
	a, ok := c.HookAccount(w)
	if !ok {
		return fmt.Errorf("webhook %s: account %q is not an account of this instance", w.Name, w.Account)
	}
	for _, acc := range c.AccountList {
		if acc.Tenant != a.Tenant || acc.ID != a.User {
			continue
		}
		if acc.IsBot() || acc.Mode == "light" || acc.Mode == "" && acc.Session != nil {
			return fmt.Errorf("webhook %s: account %s hears no updates (a bot, or in light mode); give it mode \"normal\" first", w.Name, w.Account)
		}
	}
	for _, k := range w.Kinds {
		if k != engine.ChangeNew && k != engine.ChangeEdit && k != engine.ChangeDelete && k != engine.ChangeGap {
			return fmt.Errorf("webhook %s: kind %q is not new, edit, delete or gap", w.Name, k)
		}
	}
	return nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ApprovalBot is the account that posts approval cards, if any.
func (c *Config) ApprovalBot() (engine.Account, bool) {
	if c.Approvals != nil && c.Approvals.Bot != "" {
		return c.botNamed(c.Approvals.Bot)
	}
	return c.botNamed(c.OwnerBotName)
}

// OwnerBot is the bot account agents reach the owner through, if any.
func (c *Config) OwnerBot() (engine.Account, bool) {
	if c.OwnerBotName != "" {
		return c.botNamed(c.OwnerBotName)
	}
	return c.ApprovalBot()
}

// botNamed finds a bot account by its id or tenant/id.
func (c *Config) botNamed(name string) (engine.Account, bool) {
	if name == "" {
		return engine.Account{}, false
	}
	tenant, id, found := strings.Cut(name, "/")
	for _, a := range c.AccountList {
		if a.IsBot() && (found && a.Tenant == tenant && a.ID == id || !found && a.ID == name) {
			return engine.Account{Tenant: a.Tenant, User: a.ID}, true
		}
	}
	return engine.Account{}, false
}

// ApprovalsInSaved says approval cards go to Saved Messages.
func (c *Config) ApprovalsInSaved() bool {
	return c.Approvals != nil && c.Approvals.Via == "saved_messages"
}

// ApprovalWindow is how long a card waits.
func (c *Config) ApprovalWindow() time.Duration {
	if c.Approvals == nil || c.Approvals.Minutes <= 0 {
		return 10 * time.Minute
	}
	return time.Duration(c.Approvals.Minutes) * time.Minute
}

// BotAccount is what the engine needs to run a bot account.
type BotAccount struct {
	TokenFile  string
	AllowUsers []int64 // besides the paired owner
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
	// Approve lists the writes that wait for the owner's approval: send,
	// edit, delete, react. ApproveChats, when set, gates only those chats.
	Approve      []string `json:"approve,omitempty"`
	ApproveChats []string `json:"approve_chats,omitempty"`
}

// Config is the content of the file.
type Config struct {
	ActionDays int `json:"action_retention_days,omitempty"`
	// AuditDays is how long the audit log keeps entries: 0 means 90 days.
	AuditDays int `json:"audit_retention_days,omitempty"`
	// BotDays is how long the messages bot accounts receive are kept: 0
	// means 90 days.
	BotDays int    `json:"bot_retention_days,omitempty"`
	Listen  string `json:"listen"`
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
	// Approvals says where approval cards go: a bot account, whose paired
	// owner approves or denies.
	Approvals *Approvals `json:"approvals,omitempty"`
	// OwnerBot is the bot account through which agents reach the owner:
	// approval cards, notify_owner, ask_owner and owner_wait. It is the
	// approvals bot when not set.
	OwnerBotName string `json:"owner_bot,omitempty"`
	// Caps limit each user account's writes, unless the account sets its
	// own. Without it DefaultCaps apply; {} caps nothing.
	Caps *Caps `json:"caps,omitempty"`
	// OAuth lets remote MCP clients connect with OAuth, approved by the
	// owner on Telegram.
	OAuth *OAuth `json:"oauth,omitempty"`
	// Alerts push matching messages to the owner through the owner bot.
	Alerts []Alert `json:"alerts,omitempty"`
	// Webhooks post an account's changes to the owner's own receivers.
	Webhooks  []Webhook `json:"webhooks,omitempty"`
	MaxFileMB int       `json:"max_file_mb,omitempty"`
	// PDFText lets view take the text out of PDFs. Not set is true on
	// Linux, where the kernel can limit the process that reads them, and
	// false elsewhere.
	PDFText *bool `json:"pdf_text,omitempty"`

	grants map[string]app.Grant // by token hash
}

var name = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var botName = regexp.MustCompile(`^@[a-z0-9_]{3,32}$`)

// Me in read_chats or send_to stands for each account's own chat: its Saved
// Messages.
const Me = app.Me

var userID = regexp.MustCompile(`^user:[1-9][0-9]{0,18}$`)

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
	for i := range c.AccountList {
		paths = append(paths, &c.AccountList[i].BotToken)
	}
	for i := range c.Webhooks {
		paths = append(paths, &c.Webhooks[i].SecretFile)
	}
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

// ReadPDFs reports whether view takes the text out of PDFs.
func (c *Config) ReadPDFs() bool {
	if c.PDFText == nil {
		return runtime.GOOS == "linux"
	}
	return *c.PDFText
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

// Bots are the bot accounts.
func (c *Config) Bots() map[engine.Account]BotAccount {
	out := map[engine.Account]BotAccount{}
	for _, a := range c.AccountList {
		if !a.IsBot() {
			continue
		}
		b := BotAccount{TokenFile: a.BotToken}
		for _, u := range a.AllowUsers {
			n, _ := strconv.ParseInt(strings.TrimPrefix(u, "user:"), 10, 64)
			b.AllowUsers = append(b.AllowUsers, n)
		}
		out[engine.Account{Tenant: a.Tenant, User: a.ID}] = b
	}
	return out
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
		if a.IsBot() {
			continue // a bot stays connected for its updates
		}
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
	if c.OAuth != nil {
		if err := c.checkOAuth(); err != nil {
			return err
		}
	}
	seenAlerts := map[string]bool{}
	for _, a := range c.Alerts {
		if err := c.checkAlert(a, seenAlerts); err != nil {
			return err
		}
	}
	seenHooks := map[string]bool{}
	for _, w := range c.Webhooks {
		if err := c.checkHook(w, seenHooks); err != nil {
			return err
		}
	}
	if c.OwnerBotName != "" {
		if _, ok := c.botNamed(c.OwnerBotName); !ok {
			return fmt.Errorf("owner_bot %q is not a bot account of this instance", c.OwnerBotName)
		}
	}
	if c.Approvals != nil && c.Approvals.Via != "" && c.Approvals.Via != "saved_messages" && c.Approvals.Via != "bot" {
		return fmt.Errorf("approvals.via is bot or saved_messages, not %q", c.Approvals.Via)
	}
	if c.Approvals != nil && c.Approvals.Bot != "" {
		if _, ok := c.ApprovalBot(); !ok {
			return fmt.Errorf("approvals.bot %q is not a bot account of this instance", c.Approvals.Bot)
		}
		if c.Approvals.Minutes < 0 || c.Approvals.Minutes > 1440 {
			return fmt.Errorf("approvals.minutes must be 0 (default, 10) or 1..1440")
		}
	}
	if c.BotDays < 0 || c.BotDays > 3650 {
		return fmt.Errorf("bot_retention_days must be 0 (default, 90 days) or 1..3650")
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
		switch a.Kind {
		case "", KindUser:
			if a.BotToken != "" || len(a.AllowUsers) > 0 {
				return fmt.Errorf("account %s: bot_token_file and allow_users go with kind bot", key)
			}
		case KindBot:
			switch {
			case c.Engine != EngineGotd:
				return fmt.Errorf("account %s: bot accounts need the gotd engine", key)
			case a.BotToken == "":
				return fmt.Errorf("account %s: a bot needs bot_token_file, the file holding the token from @BotFather", key)
			case a.Session != nil:
				return fmt.Errorf("account %s: a bot signs in with its token; leave out session", key)
			case a.Mode == "light":
				return fmt.Errorf("account %s: a bot stays connected to receive messages; leave out mode or set normal", key)
			}
			for _, u := range a.AllowUsers {
				if !userID.MatchString(u) {
					return fmt.Errorf("account %s: allow_users %q is not a person's id such as user:123", key, u)
				}
			}
		default:
			return fmt.Errorf("account %s: kind is user or bot", key)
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
		for _, act := range t.Approve {
			if !slices.Contains(ApprovalActions, act) {
				return fmt.Errorf("token %s: approve %q: approval gates send, edit, delete or react", t.Name, act)
			}
		}
		for _, ch := range t.ApproveChats {
			if !app.IsAlias(ch) && !app.IsFolder(ch) && !chatID.MatchString(ch) {
				return fmt.Errorf("token %s: approve_chats %q is not a chat id such as user:123, me or @username", t.Name, ch)
			}
		}
		if len(t.ApproveChats) > 0 && len(t.Approve) == 0 {
			return fmt.Errorf("token %s: approve_chats goes with approve", t.Name)
		}
		if len(t.Approve) > 0 {
			if _, ok := c.ApprovalBot(); !ok && !c.ApprovalsInSaved() {
				return fmt.Errorf("token %s: approve needs approvals.bot, a bot account whose paired owner approves, or approvals.via \"saved_messages\"", t.Name)
			}
		}
		g.Approve, g.ApproveChats = t.Approve, t.ApproveChats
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
		if g.Can(app.ScopeOwner) {
			bot, ok := c.OwnerBot()
			if !ok {
				return fmt.Errorf("token %s: the owner scope needs owner_bot, a bot account paired with the owner", t.Name)
			}
			if bot.Tenant != t.Tenant {
				return fmt.Errorf("token %s: the owner bot %s is in another tenant", t.Name, bot)
			}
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
