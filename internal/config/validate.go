package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/caps"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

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

func checkCaps(what string, l caps.Limits, jitter float64) error {
	if l.PerHour < 0 || l.PerDay < 0 || l.NewPerDay < 0 || l.Deletes < 0 || jitter < 0 || jitter > 60 {
		return fmt.Errorf("%s caps: counts are not negative and jitter_seconds is 0 to 60", what)
	}
	return nil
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
		case slices.Contains(fits[0].Scopes, policy.ScopeAccounts):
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

var name = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var botName = regexp.MustCompile(`^@[a-z0-9_]{3,32}$`)

var userID = regexp.MustCompile(`^user:[1-9][0-9]{0,18}$`)

var chatID = regexp.MustCompile(`^(user|chat|channel):[1-9][0-9]{0,18}$`)

func (c *Config) check() error {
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
		if c.APIID != 0 || c.APIHashFile != "" {
			return fmt.Errorf("api_id and api_hash_file are for the gotd engine; the fixture needs none")
		}
	case EngineGotd:
		if c.Sessions == "" {
			return fmt.Errorf("sessions: a directory is required for the gotd engine")
		}
		if c.APIID < 0 {
			return fmt.Errorf("api_id must be the positive number from my.telegram.org")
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
	accounts, own := map[engine.Account]bool{}, fileNames{}
	for _, a := range c.AccountList {
		if !name.MatchString(a.Tenant) || !name.MatchString(a.ID) {
			return fmt.Errorf("account %q/%q: tenant and id are 1 to 64 letters, digits, _ or -", a.Tenant, a.ID)
		}
		if err := asFile(a.Tenant, a.ID); err != nil {
			return err
		}
		key := engine.Account{Tenant: a.Tenant, User: a.ID}
		if err := own.add(a.Tenant + "/" + a.ID); err != nil {
			return fmt.Errorf("accounts: %w", err)
		}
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
	c.grants = map[string]policy.Grant{}
	names, own := map[[2]string]bool{}, fileNames{}
	for _, t := range c.Tokens {
		g := policy.Grant{Name: t.Name, Tenant: t.Tenant, Accounts: t.Accounts, Scopes: t.Scopes}
		if t.Name == "" {
			return fmt.Errorf("a token has no name")
		}
		if err := own.add(t.Name); err != nil {
			return fmt.Errorf("tokens: %w", err)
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
			if !slices.Contains(policy.Scopes, s) {
				return fmt.Errorf("token %s: unknown scope %q", t.Name, s)
			}
		}
		if t.Sources != nil {
			// An empty list would read as "no limit" to the policy.
			if len(*t.Sources) == 0 {
				return fmt.Errorf("token %s: sources is empty; list them or leave the field out", t.Name)
			}
			for _, s := range *t.Sources {
				ref, err := policy.ParseSource(s)
				if err != nil {
					return fmt.Errorf("token %s: source %q: %w", t.Name, s, err)
				}
				g.Sources = append(g.Sources, ref)
			}
		}
		if g.Can(policy.ScopeInteract) != (len(t.Bots) > 0) {
			return fmt.Errorf("token %s: the %s scope and a bots list go together", t.Name, policy.ScopeInteract)
		}
		if g.Can(policy.ScopeRead) != (len(t.ReadChats) > 0) {
			return fmt.Errorf("token %s: the %s scope and a read_chats list go together", t.Name, policy.ScopeRead)
		}
		for _, c := range t.ReadChats {
			if c != "*" && !policy.IsAlias(c) && !policy.IsFolder(c) && !chatID.MatchString(c) {
				return fmt.Errorf("token %s: read_chats %q is not a chat id such as user:123, me, @username, or *", t.Name, c)
			}
		}
		g.ReadChats = t.ReadChats
		if g.Can(policy.ScopeSend) != (len(t.SendTo) > 0) {
			return fmt.Errorf("token %s: the %s scope and a send_to list go together", t.Name, policy.ScopeSend)
		}
		for _, c := range t.SendTo {
			if c != "*" && !policy.IsAlias(c) && !policy.IsFolder(c) && !chatID.MatchString(c) {
				return fmt.Errorf("token %s: send_to %q is not a chat id such as user:123, me, @username, or *", t.Name, c)
			}
		}
		g.SendTo = t.SendTo
		for _, l := range []struct {
			field, of  string
			list, from []string
		}{{"read_except", "read_chats", t.ReadExcept, t.ReadChats}, {"send_except", "send_to", t.SendExcept, t.SendTo}} {
			if len(l.list) > 0 && len(l.from) == 0 {
				return fmt.Errorf("token %s: %s takes chats out of %s, which is empty", t.Name, l.field, l.of)
			}
			for _, c := range l.list {
				if !policy.IsAlias(c) && !policy.IsFolder(c) && !chatID.MatchString(c) {
					return fmt.Errorf("token %s: %s %q is not a chat id such as user:123, me or @username", t.Name, l.field, c)
				}
			}
		}
		g.ReadExcept, g.SendExcept = t.ReadExcept, t.SendExcept
		for _, act := range t.Approve {
			if !slices.Contains(ApprovalActions, act) {
				return fmt.Errorf("token %s: approve %q: approval gates %s", t.Name, act, strings.Join(ApprovalActions, ", "))
			}
		}
		for _, ch := range t.ApproveChats {
			if !policy.IsAlias(ch) && !policy.IsFolder(ch) && !chatID.MatchString(ch) {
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
		if g.Can(policy.ScopeAsk) {
			if _, ok := c.OwnerBot(t.Tenant); !ok {
				return fmt.Errorf("token %s: the owner or ask scope needs owner_bot for tenant %s, a bot account paired with the owner", t.Name, t.Tenant)
			}
		}
		if g.Can(policy.ScopeDelete) && len(t.SendTo) == 0 {
			return fmt.Errorf("token %s: the %s scope deletes in the chats on send_to; list them", t.Name, policy.ScopeDelete)
		}
		if g.Can(policy.ScopeOrganize) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope organizes the chats on read_chats; list them", t.Name, policy.ScopeOrganize)
		}
		if g.Can(policy.ScopeMark) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope marks the chats on read_chats; list them", t.Name, policy.ScopeMark)
		}
		if g.Can(policy.ScopeFiles) && len(t.ReadChats) == 0 {
			return fmt.Errorf("token %s: the %s scope downloads from the chats on read_chats; list them", t.Name, policy.ScopeFiles)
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

// asFile refuses names that cannot be files: Windows keeps a few, such as CON,
// for devices.
func asFile(names ...string) error {
	for _, n := range names {
		if !filepath.IsLocal(n) {
			return fmt.Errorf("%q cannot be used as a name on this system", n)
		}
	}
	return nil
}

// fileNames finds names that differ only in capitals. They are one file on most
// systems.
type fileNames map[string]string

func (f fileNames) add(name string) error {
	low := strings.ToLower(name)
	if have, ok := f[low]; ok && have != name && runtime.GOOS != "linux" {
		return fmt.Errorf("%s and %s differ only in capitals, so their files would be the same; rename one", have, name)
	}
	f[low] = name
	return nil
}
