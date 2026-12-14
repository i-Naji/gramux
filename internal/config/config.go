// Package config loads the instance configuration. The file names accounts
// and callers; it holds no secret. Telegram's API credentials come from the
// environment, and a caller's token is stored only as its SHA-256.
package config

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	// Bot is the bot account that posts the cards, or one for each tenant.
	Bot TenantBots `json:"bot,omitempty"`
	// Elicit lists accesses, as name or tenant/name, whose client at
	// /mcp/session may ask the person to approve in the client itself,
	// besides the card. Only for clients a person answers: an agent harness
	// that accepts by itself would approve everything. A remote client that
	// connected with OAuth never may, whatever access it was given.
	Elicit Elicit `json:"elicit,omitempty"`
	// Via "saved_messages" posts the cards of user accounts to their own
	// Saved Messages, answered by replying ok or no, with no bot needed.
	Via string `json:"via,omitempty"`
	// Minutes a card waits before it counts as denied; 0 means 10.
	Minutes int `json:"minutes,omitempty"`
}

// Elicit is a list of accesses.
type Elicit []string

// UnmarshalJSON says what became of the switch that this used to be.
func (e *Elicit) UnmarshalJSON(raw []byte) error {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		return errors.New(`approvals.elicit is a list of accesses now, such as ["claude"]: name those whose client a person sits at, or leave it out`)
	}
	return json.Unmarshal(raw, (*[]string)(e))
}

// Elicits reports whether the client of a caller may ask the person to approve.
func (c *Config) Elicits(p app.Principal) bool {
	if c.Approvals == nil || !strings.HasPrefix(p.Credential, StaticCredential) {
		return false
	}
	return slices.ContainsFunc(c.Approvals.Elicit, func(name string) bool {
		return name == p.Access || name == p.Tenant+"/"+p.Access
	})
}

// checkElicit checks that each entry names one access.
func (c *Config) checkElicit() error {
	for _, name := range c.Approvals.Elicit {
		var full []string
		for _, t := range c.Tokens {
			if t.Name == name || t.Tenant+"/"+t.Name == name {
				full = append(full, strconv.Quote(t.Tenant+"/"+t.Name))
			}
		}
		switch len(full) {
		case 0:
			return fmt.Errorf("approvals.elicit: there is no access called %s", name)
		case 1:
		default:
			return fmt.Errorf("approvals.elicit: %q fits several accesses; write the one you mean: %s", name, strings.Join(full, " or "))
		}
	}
	return nil
}

// Grants are the grants of all accesses.
func (c *Config) Grants() []app.Grant {
	var out []app.Grant
	for _, t := range c.Tokens {
		if p, ok := c.holder(t.SHA256); ok {
			out = append(out, p.Grant)
		}
	}
	return out
}

// ApprovalActions are the writes approval can gate.
var ApprovalActions = app.Classes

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
	Issuer string `json:"issuer"`
	// Accesses are names, or tenant/name where a name is in several tenants.
	// All are of one tenant, whose owner bot asks.
	Accesses []string `json:"accesses"`

	offered []string // their token hashes, in the same order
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
	tenant := ""
	for _, name := range o.Accesses {
		var fits []Token
		var full []string
		for _, t := range c.Tokens {
			if t.Name == name || t.Tenant+"/"+t.Name == name {
				fits, full = append(fits, t), append(full, strconv.Quote(t.Tenant+"/"+t.Name))
			}
		}
		switch {
		case len(fits) == 0:
			return fmt.Errorf("oauth.accesses: there is no access called %s", name)
		case len(fits) > 1:
			return fmt.Errorf("oauth.accesses: %q fits several accesses; write the one you mean: %s", name, strings.Join(full, " or "))
		case slices.Contains(fits[0].Scopes, app.ScopeAccounts):
			return fmt.Errorf("oauth.accesses: %s is an owner access and is never given to a client", name)
		case tenant != "" && tenant != fits[0].Tenant:
			return fmt.Errorf("oauth.accesses: %s is in tenant %s and the ones before it in %s; list accesses of one tenant, whose owner is asked about each client", name, fits[0].Tenant, tenant)
		}
		tenant = fits[0].Tenant
		if !slices.Contains(o.offered, fits[0].SHA256) {
			o.offered = append(o.offered, fits[0].SHA256)
		}
	}
	if _, ok := c.OwnerBot(tenant); !ok {
		return fmt.Errorf("oauth needs owner_bot for tenant %s, a bot account paired with you, to ask you about each client", tenant)
	}
	return nil
}

// OAuthAccesses are the accesses that a remote client may be given, as they
// are configured, in order. One that has expired is among them.
func (c *Config) OAuthAccesses() []app.Principal {
	if c.OAuth == nil {
		return nil
	}
	var out []app.Principal
	for _, hash := range c.OAuth.offered {
		if p, ok := c.holder(hash); ok {
			out = append(out, p)
		}
	}
	return out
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
	if err := c.checkHook(Webhook{Name: "alert " + a.Name, URL: "https://localhost", SecretFile: "-", Account: a.Account, Chats: a.Chats}, map[string]bool{}); err != nil {
		return err
	}
	account, _ := c.AlertAccount(a)
	if _, ok := c.OwnerBot(account.Tenant); !ok {
		return fmt.Errorf("alert %s: alerts are sent through owner_bot, a bot account paired with you, and there is none for tenant %s", a.Name, account.Tenant)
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
	fits := c.accountsNamed(w.Account)
	if len(fits) != 1 {
		return engine.Account{}, false
	}
	return fits[0], true
}

// accountsNamed are the accounts that an id, or tenant/id, can mean.
func (c *Config) accountsNamed(name string) []engine.Account {
	var out []engine.Account
	for _, a := range c.AccountList {
		if a.ID == name || a.Tenant+"/"+a.ID == name {
			out = append(out, engine.Account{Tenant: a.Tenant, User: a.ID})
		}
	}
	return out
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
	if fits := c.accountsNamed(w.Account); len(fits) > 1 {
		return fmt.Errorf("webhook %s: account %q is in several tenants; write %s or %s", w.Name, w.Account, fits[0], fits[1])
	}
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

// TenantBots names a bot account for each tenant that has one, by its id or
// tenant/id. With one tenant, the file may hold just the bot.
type TenantBots map[string]string

// UnmarshalJSON reads a map, or a string, kept under "".
func (b *TenantBots) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*b = nil
		if one != "" {
			*b = TenantBots{"": one}
		}
		return nil
	}
	var each map[string]string
	if err := json.Unmarshal(raw, &each); err != nil {
		return errors.New("approvals.bot and owner_bot are a bot account, or a map from tenant to bot account")
	}
	*b = each
	return nil
}

// MarshalJSON writes what UnmarshalJSON reads.
func (b TenantBots) MarshalJSON() ([]byte, error) {
	if one, ok := b[""]; ok {
		return json.Marshal(one)
	}
	return json.Marshal(map[string]string(b))
}

// tenants are the tenants that have accounts, in the order of the file.
func (c *Config) tenants() []string {
	var out []string
	for _, a := range c.AccountList {
		if !slices.Contains(out, a.Tenant) {
			out = append(out, a.Tenant)
		}
	}
	return out
}

// botOf is a tenant's bot among bots.
func (c *Config) botOf(bots TenantBots, tenant string) (engine.Account, bool) {
	name := bots[tenant]
	if name == "" {
		name = bots[""]
	}
	for _, a := range c.AccountList {
		if a.IsBot() && a.Tenant == tenant && (a.ID == name || a.Tenant+"/"+a.ID == name) {
			return engine.Account{Tenant: a.Tenant, User: a.ID}, true
		}
	}
	return engine.Account{}, false
}

// checkBots checks that each bot is one of the tenant it serves.
func (c *Config) checkBots(field string, bots TenantBots) error {
	tenants := c.tenants()
	if len(tenants) == 0 {
		return nil // there are no accounts at all, which is said later
	}
	if one, ok := bots[""]; ok && len(tenants) > 1 {
		write := map[string]string{}
		for _, a := range c.AccountList {
			if a.IsBot() && (a.ID == one || a.Tenant+"/"+a.ID == one) {
				write[a.Tenant] = a.ID
			}
		}
		if len(write) == 0 {
			return fmt.Errorf("%s %q is not a bot account of this instance", field, one)
		}
		pairs := make([]string, 0, len(write))
		for _, t := range slices.Sorted(maps.Keys(write)) {
			pairs = append(pairs, fmt.Sprintf("%q: %q", t, write[t]))
		}
		return fmt.Errorf("%s %q: there are several tenants (%s), and a bot serves only its own; write which tenant it is for: {%s}",
			field, one, strings.Join(tenants, ", "), strings.Join(pairs, ", "))
	}
	for _, t := range slices.Sorted(maps.Keys(bots)) {
		of := t
		if of == "" && len(tenants) == 1 {
			of = tenants[0]
		}
		if !slices.Contains(tenants, of) {
			return fmt.Errorf("%s: %q is not a tenant of this instance; it has %s", field, t, strings.Join(tenants, ", "))
		}
		if _, ok := c.botOf(bots, of); !ok {
			return fmt.Errorf("%s: %q is not a bot account of tenant %s; write the id of a bot account there", field, bots[t], of)
		}
	}
	return nil
}

// ApprovalBot is the account that posts a tenant's approval cards, if any.
func (c *Config) ApprovalBot(tenant string) (engine.Account, bool) {
	if c.Approvals != nil {
		if bot, ok := c.botOf(c.Approvals.Bot, tenant); ok {
			return bot, true
		}
	}
	return c.botOf(c.OwnerBots, tenant)
}

// OwnerBot is the bot account through which agents reach a tenant's owner, if
// any.
func (c *Config) OwnerBot(tenant string) (engine.Account, bool) {
	if bot, ok := c.botOf(c.OwnerBots, tenant); ok {
		return bot, true
	}
	return c.ApprovalBot(tenant)
}

// BotsOf are the bots that get gives the tenants, such as c.OwnerBot.
func (c *Config) BotsOf(get func(tenant string) (engine.Account, bool)) map[string]engine.Account {
	out := map[string]engine.Account{}
	for _, t := range c.tenants() {
		if bot, ok := get(t); ok {
			out[t] = bot
		}
	}
	return out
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
	BotDays int `json:"bot_retention_days,omitempty"`
	// Retention is how long everything else is kept, and these three where it
	// names them.
	Retention *Retention `json:"retention,omitempty"`
	Listen    string     `json:"listen"`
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
	Files string `json:"files,omitempty"`
	// Mirror is a setting of older builds, of which nobody could read what it
	// kept. It is known only to say so.
	Mirror *bool `json:"mirror,omitempty"`
	// Approvals says where approval cards go: a bot account, whose paired
	// owner approves or denies.
	Approvals *Approvals `json:"approvals,omitempty"`
	// OwnerBots are the bot account through which agents reach the owner, or
	// one for each tenant: approval cards, notify_owner, ask_owner and
	// owner_wait. Where none is set it is the approvals bot.
	OwnerBots TenantBots `json:"owner_bot,omitempty"`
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
	// ResearchWorkers is how many research jobs run at once, one for each
	// account at most: 1 to 8, default 2.
	ResearchWorkers *int `json:"research_workers,omitempty"`
	// MetricsListen is a loopback address, such as 127.0.0.1:9188, that
	// serves /metrics. Not set, there are no metrics.
	MetricsListen string `json:"metrics_listen,omitempty"`

	grants map[string]app.Grant // by token hash
	file   string
}

// File is the path that the configuration was read from.
func (c *Config) File() string { return c.file }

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
	c.file = path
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

// Workers is how many research jobs run at once.
func (c *Config) Workers() int {
	if c.ResearchWorkers == nil {
		return 2
	}
	return *c.ResearchWorkers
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
	if c.Mirror != nil {
		return errors.New(`"mirror" is gone: remove it from the configuration`)
	}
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
	if err := c.checkBots("owner_bot", c.OwnerBots); err != nil {
		return err
	}
	if c.Approvals != nil {
		if err := c.checkBots("approvals.bot", c.Approvals.Bot); err != nil {
			return err
		}
		if err := c.checkElicit(); err != nil {
			return err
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
	if c.Approvals != nil && c.Approvals.Via != "" && c.Approvals.Via != "saved_messages" && c.Approvals.Via != "bot" {
		return fmt.Errorf("approvals.via is bot or saved_messages, not %q", c.Approvals.Via)
	}
	if c.Approvals != nil && len(c.Approvals.Bot) > 0 {
		if c.Approvals.Minutes < 0 || c.Approvals.Minutes > 1440 {
			return fmt.Errorf("approvals.minutes must be 0 (default, 10) or 1..1440")
		}
	}
	if err := c.checkRetention(); err != nil {
		return err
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
	if c.MetricsListen != "" {
		if err := onlyHere(c.MetricsListen); err != nil {
			return fmt.Errorf("metrics_listen: %w", err)
		}
	}
	if c.ResearchWorkers != nil && (*c.ResearchWorkers < 1 || *c.ResearchWorkers > 8) {
		return fmt.Errorf("research_workers must be 1 to 8")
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
	names := map[[2]string]bool{}
	for _, t := range c.Tokens {
		g := app.Grant{Name: t.Name, Tenant: t.Tenant, Accounts: t.Accounts, Scopes: t.Scopes}
		if t.Name == "" {
			return fmt.Errorf("a token has no name")
		}
		if key := [2]string{t.Tenant, t.Name}; names[key] {
			return fmt.Errorf("token %s: tenant %s has two accesses of this name; give each a name of its own", t.Name, t.Tenant)
		} else {
			names[key] = true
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
				return fmt.Errorf("token %s: approve %q: approval gates %s", t.Name, act, strings.Join(ApprovalActions, ", "))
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
			if _, ok := c.ApprovalBot(t.Tenant); !ok && !c.ApprovalsInSaved() {
				return fmt.Errorf("token %s: approve needs approvals.bot for tenant %s, a bot account whose paired owner approves, or approvals.via \"saved_messages\"", t.Name, t.Tenant)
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
			if _, ok := c.OwnerBot(t.Tenant); !ok {
				return fmt.Errorf("token %s: the owner scope needs owner_bot for tenant %s, a bot account paired with the owner", t.Name, t.Tenant)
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

// holder is whose token has a hash, also when the access has expired.
func (c *Config) holder(hash string) (app.Principal, bool) {
	g, ok := c.grants[hash]
	if !ok {
		return app.Principal{}, false
	}
	return app.Principal{Tenant: g.Tenant, Access: g.Name, Credential: StaticCredential + hash, Expires: g.Expires, Grant: g}, true
}

// StaticCredential starts the credential of a token in the configuration.
const StaticCredential = "t:"

// Authenticate looks a static token up by its hash. With Current it makes the
// configuration the app.Authority of an instance without OAuth.
func (c *Config) Authenticate(token string) (app.Principal, error) { return c.current(Hash(token)) }

func (c *Config) current(hash string) (app.Principal, error) {
	p, ok := c.holder(hash)
	switch {
	case !ok:
		return app.Principal{}, app.ErrUnknownToken
	case !p.Expires.IsZero() && !time.Now().Before(p.Expires):
		return app.Principal{}, &app.ExpiredError{At: p.Expires}
	}
	return p, nil
}

// Current is what the holder of a static credential may do now.
func (c *Config) Current(_ context.Context, tenant, credential string) (app.Grant, error) {
	hash, static := strings.CutPrefix(credential, StaticCredential)
	if p, ok := c.holder(hash); !static || !ok || p.Tenant != tenant {
		return app.Grant{}, app.ErrUnknownToken
	}
	p, err := c.current(hash)
	return p.Grant, err
}

// Accounts returns the accounts the instance serves.
func (c *Config) Accounts() map[engine.Account]bool {
	out := map[engine.Account]bool{}
	for _, a := range c.AccountList {
		out[engine.Account{Tenant: a.Tenant, User: a.ID}] = true
	}
	return out
}

// onlyHere accepts an address that only this machine can reach.
func onlyHere(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port", addr)
	}
	if !loopback(host) {
		return fmt.Errorf("%q is not a loopback address: use 127.0.0.1 or [::1]", addr)
	}
	return nil
}
