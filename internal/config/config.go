// Package config loads the instance configuration. The file names accounts
// and callers; it holds no secret. Telegram's API credentials come from the
// environment, and a caller's token is stored only as its SHA-256.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/i-Naji/gramux/internal/caps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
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

	grants map[string]policy.Grant // by token hash
	file   string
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

// holder is whose token has a hash, also when the access has expired.
func (c *Config) holder(hash string) (policy.Principal, bool) {
	g, ok := c.grants[hash]
	if !ok {
		return policy.Principal{}, false
	}
	return policy.Principal{Tenant: g.Tenant, Access: g.Name, Credential: StaticCredential + hash, Expires: g.Expires, Grant: g}, true
}

// StaticCredential starts the credential of a token in the configuration.
const StaticCredential = "t:"

// Authenticate looks a static token up by its hash. With Current it makes the
// configuration the policy.Authority of an instance without OAuth.
func (c *Config) Authenticate(token string) (policy.Principal, error) { return c.current(Hash(token)) }

func (c *Config) current(hash string) (policy.Principal, error) {
	p, ok := c.holder(hash)
	switch {
	case !ok:
		return policy.Principal{}, policy.ErrUnknownToken
	case !p.Expires.IsZero() && !time.Now().Before(p.Expires):
		return policy.Principal{}, &policy.ExpiredError{At: p.Expires}
	}
	return p, nil
}

// Current is what the holder of a static credential may do now.
func (c *Config) Current(_ context.Context, tenant, credential string) (policy.Grant, error) {
	hash, static := strings.CutPrefix(credential, StaticCredential)
	if p, ok := c.holder(hash); !static || !ok || p.Tenant != tenant {
		return policy.Grant{}, policy.ErrUnknownToken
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
