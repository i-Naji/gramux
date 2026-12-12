package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

// accessFlags are the choices of what an agent may do.
type accessFlags struct {
	profile, chats, sendTo, sources, bots, scopes string
	allChats, join, deliver, files, owner, admin  bool
	approve, approveChats                         string
	caps                                          caps.Limits
	expires                                       string
}

func (f *accessFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.profile, "profile", "", "read-only (default), reply, research or custom")
	fs.StringVar(&f.chats, "chats", "", "chats the agent may read: ids such as user:123, public @usernames, or me for your Saved Messages")
	fs.BoolVar(&f.allChats, "all-chats", false, "let the agent read every chat (deliberate choice)")
	fs.StringVar(&f.sendTo, "send-to", "", "reply: every chat the agent may send to: ids, public @usernames, or me for your Saved Messages")
	fs.StringVar(&f.sources, "sources", "", "research: public channels it may search, such as @channel")
	fs.StringVar(&f.bots, "bots", "", "custom with interact: bots it may talk to, as @name")
	fs.StringVar(&f.scopes, "scopes", "", "custom: scopes, such as chats,read,contacts")
	fs.BoolVar(&f.join, "allow-join", false, "research: may join channels it searches (visible to their admins)")
	fs.BoolVar(&f.deliver, "allow-deliver", false, "research: may send results to Saved Messages")
	fs.BoolVar(&f.files, "allow-files", false, "may download attachments of readable chats to the service host")
	fs.BoolVar(&f.admin, "allow-admin", false, "may manage contacts, folders, groups and channels on the send list, topics and the profile; pair with --approve admin")
	fs.BoolVar(&f.owner, "allow-owner", false, "may message you, ask you and wait for your messages through your owner bot")
	fs.StringVar(&f.approve, "approve", "", "writes that wait for your approval on Telegram: send, edit, delete, react, press, join, admin")
	fs.StringVar(&f.approveChats, "approve-chats", "", "with --approve: only these chats wait; default every chat")
	fs.IntVar(&f.caps.PerHour, "max-per-hour", 0, "caps this access's messages per hour (0: no cap of its own)")
	fs.IntVar(&f.caps.PerDay, "max-per-day", 0, "caps this access's messages per day")
	fs.IntVar(&f.caps.NewPerDay, "max-new-per-day", 0, "caps the people this access messages for the first time per day")
	fs.IntVar(&f.caps.Deletes, "max-deletes-per-day", 0, "caps the messages this access deletes per day")
	fs.StringVar(&f.expires, "expires", "", "the access stops working after this long (24h, 7d) or at this time (RFC 3339)")
}

func (f accessFlags) request(name, tenant string, accounts []string) (access.Request, error) {
	r := access.Request{
		Name: name, Tenant: tenant, Accounts: accounts, Profile: f.profile,
		ReadChats: access.SplitList(f.chats), SendTo: access.SplitList(f.sendTo), Sources: access.SplitList(f.sources),
		Bots: access.SplitList(f.bots), Scopes: access.SplitList(f.scopes), Join: f.join, Deliver: f.deliver, Files: f.files, Owner: f.owner, Admin: f.admin,
		Approve: access.SplitList(f.approve), ApproveChats: access.SplitList(f.approveChats), Caps: f.caps,
	}
	if f.expires != "" {
		at, err := expiresAt(f.expires, time.Now())
		if err != nil {
			return r, err
		}
		r.Expires = at
	}
	if f.allChats {
		if len(r.ReadChats) > 0 {
			return r, errors.New("--all-chats and --chats: choose one")
		}
		r.ReadChats = []string{"*"}
	}
	if slices.Contains(r.ReadChats, "*") && !f.allChats {
		return r, errors.New("reading every chat is a deliberate choice: pass --all-chats instead of *")
	}
	return r, nil
}

// accessOutcome says what ensureAccess decided.
type accessOutcome struct {
	Token     config.Token
	TokenFile string
	State     string // "new", "unchanged", "updated", "rotated"
}

// ensureAccess adds the caller of r to the change, or reuses the one with
// its name: the same permissions and a matching token file are left as
// they are. Anything else needs replace (other permissions) or rotate (a
// new token), so neither happens by accident.
func ensureAccess(ch *configfile.Change, r access.Request, rotate, replace bool) (accessOutcome, error) {
	if err := configfile.CheckName("access", r.Name); err != nil {
		return accessOutcome{}, err
	}
	file, err := configfile.TokenPath(ch.Doc.Path, r.Name)
	if err != nil {
		return accessOutcome{}, err
	}
	existing, found, err := ch.Doc.Token(r.Tenant, r.Name)
	if err != nil {
		return accessOutcome{}, err
	}
	// The token file goes by the name alone, so it can be another tenant's.
	tokens, err := ch.Doc.Tokens()
	if err != nil {
		return accessOutcome{}, err
	}
	for _, t := range tokens {
		if t.Name != r.Name || t.Tenant == r.Tenant {
			continue
		}
		if st, _, _ := configfile.CheckToken(ch.Doc.Path, r.Name, t.SHA256); !found || rotate && st == configfile.TokenMatches {
			return accessOutcome{}, fmt.Errorf("access %s of tenant %s has the token file %s; give the access of tenant %s another name", r.Name, t.Tenant, file, r.Tenant)
		}
	}
	if found && access.IsOwner(existing) {
		return accessOutcome{}, fmt.Errorf("%s is the owner's access, which connects accounts; give the agent another name", r.Name)
	}
	if !found {
		if _, err := os.Lstat(file); err == nil {
			return accessOutcome{}, fmt.Errorf("%s exists but the configuration has no access %s; remove the file or choose another name", file, r.Name)
		}
		hash, _, err := ch.NewToken(r.Name, false)
		if err != nil {
			return accessOutcome{}, err
		}
		t, err := access.Token(r, hash)
		if err != nil {
			return accessOutcome{}, err
		}
		return accessOutcome{t, file, "new"}, ch.Doc.PutToken(t)
	}
	want, err := access.Token(r, existing.SHA256)
	if err != nil {
		return accessOutcome{}, err
	}
	st, _, terr := configfile.CheckToken(ch.Doc.Path, r.Name, existing.SHA256)
	same := access.Same(want, existing)
	if !same && !replace {
		return accessOutcome{}, fmt.Errorf("access %s already exists with other permissions (%s; asked for %s); pass --replace-access to change it",
			r.Name, access.Describe(existing), access.Describe(want))
	}
	if st != configfile.TokenMatches && !rotate {
		why := "has no token file at " + file
		switch st {
		case configfile.TokenMismatch:
			why = "has a token file that does not match it"
		case configfile.TokenUnusable:
			why = fmt.Sprintf("has an unusable token file (%v)", terr)
		}
		return accessOutcome{}, fmt.Errorf("access %s %s; pass --rotate to make a new token (clients using the old one stop working after serve restarts)", r.Name, why)
	}
	state := "unchanged"
	if rotate {
		hash, _, err := ch.NewToken(r.Name, true)
		if err != nil {
			return accessOutcome{}, err
		}
		want.SHA256, state = hash, "rotated"
	} else if !same {
		state = "updated"
	}
	if state == "unchanged" {
		return accessOutcome{existing, file, state}, nil
	}
	return accessOutcome{want, file, state}, ch.Doc.PutToken(want)
}

// Only extend an accounts-only grant when explicitly adding an account.
// Existing tokens can carry unrelated privileges such as sending messages.
func ensureOwner(ch *configfile.Change, tenant string, added *config.Account) (name, state string, err error) {
	tokens, err := ch.Doc.Tokens()
	if err != nil {
		return "", "", err
	}
	foreign := ""
	for _, t := range tokens {
		if !access.IsOwner(t) || t.Tenant != tenant {
			continue
		}
		if st, _, _ := configfile.CheckToken(ch.Doc.Path, t.Name, t.SHA256); st != configfile.TokenMatches {
			foreign = t.Name
			continue
		}
		if added == nil || added.Tenant != tenant || slices.Contains(t.Accounts, added.ID) {
			return t.Name, "unchanged", nil
		}
		if len(t.Scopes) != 1 {
			continue
		}
		t.Accounts = append(t.Accounts, added.ID)
		return t.Name, "updated", ch.Doc.PutToken(t)
	}
	if foreign != "" {
		return foreign, "elsewhere", nil
	}
	if added == nil || added.Tenant != tenant {
		return "", "absent", nil
	}
	ids := []string{added.ID}
	name = "owner"
	for _, t := range tokens {
		if t.Name == name {
			name = "owner-" + tenant
		}
	}
	if _, taken, err := ch.Doc.Token("", name); taken || err != nil {
		return "", "", fmt.Errorf("cannot name the owner of tenant %s: %s is taken", tenant, name)
	}
	if file, _ := configfile.TokenPath(ch.Doc.Path, name); file != "" {
		if _, err := os.Lstat(file); err == nil {
			return "", "", fmt.Errorf("%s exists but the configuration has no access %s; remove it first", file, name)
		}
	}
	hash, _, err := ch.NewToken(name, false)
	if err != nil {
		return "", "", err
	}
	return name, "new", ch.Doc.PutToken(access.Owner(name, tenant, ids, hash))
}

// ownerToken reads the token of an owner of account's tenant from the
// tokens directory, or returns "".
func ownerToken(path string, cfg *config.Config, account string) string {
	tenants := map[string]bool{}
	for _, a := range cfg.AccountList {
		if a.ID == account {
			tenants[a.Tenant] = true
		}
	}
	for _, t := range cfg.Tokens {
		if !access.IsOwner(t) || !tenants[t.Tenant] || !slices.Contains(t.Accounts, account) {
			continue
		}
		if st, file, _ := configfile.CheckToken(path, t.Name, t.SHA256); st == configfile.TokenMatches {
			if tok, err := configfile.ReadToken(file); err == nil {
				return tok
			}
		}
	}
	return ""
}

// executable is the absolute path a registration launches.
func (c *cli) executable() (string, error) {
	exe, err := c.exe()
	if err != nil {
		return "", fmt.Errorf("cannot find this executable: %w", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	if strings.Contains(exe, string(filepath.Separator)+"go-build") {
		return "", fmt.Errorf("%s is a temporary go run build; build gramux (go build -o DIR/gramux ./cmd/gramux) and run that", exe)
	}
	return exe, nil
}

// registration is the launcher entry for caller t.
func (c *cli) registration(path, listen string, t config.Token, name, tools, account string) (clients.Registration, error) {
	if access.IsOwner(t) {
		return clients.Registration{}, fmt.Errorf("%s is the owner's access; register an agent's own access instead", t.Name)
	}
	exe, err := c.executable()
	if err != nil {
		return clients.Registration{}, err
	}
	file, err := configfile.TokenPath(path, t.Name)
	if err != nil {
		return clients.Registration{}, err
	}
	if tools == "" {
		tools = access.Tools(t.Scopes)
	}
	if account == "" {
		account = access.Account(t)
	} else if !slices.Contains(t.Accounts, account) {
		return clients.Registration{}, fmt.Errorf("access %s cannot use account %s", t.Name, account)
	}
	if name == "" {
		name = clients.DefaultName
	}
	url := diag.BaseURL(listen) + "/mcp"
	args := []string{"mcp", "--url", url, "--token-file", file, "--tools", tools}
	if account != "" {
		args = append(args, "--account", account)
	}
	return clients.Registration{Name: name, Command: exe, Args: args, TokenFile: file, URL: url}, nil
}

// absPath makes a path from the command line absolute, so that the
// configuration does not take it from its own directory.
func absPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[2:])
	}
	return filepath.Abs(p)
}

// authFlags choose how a new account is authorized.
type authFlags struct {
	qr                bool
	tdata, sessionStr string
	passcode          string
	tdataAccount      int
	mode              string
	botToken          string
	allowUsers        string
}

func (f *authFlags) register(fs *flag.FlagSet) {
	fs.BoolVar(&f.qr, "qr", false, "managed login: scan a QR code with gramux login after serve starts")
	fs.StringVar(&f.tdata, "tdata", "", "Telegram Desktop's tdata folder, used in place")
	fs.IntVar(&f.tdataAccount, "tdata-account", 0, "which account of the tdata folder, from 0")
	fs.StringVar(&f.passcode, "passcode-file", "", "file holding Telegram Desktop's local passcode, if it has one")
	fs.StringVar(&f.sessionStr, "session-file", "", "file holding a Telethon, Pyrogram, GramJS or gogram session string, used in place")
	fs.StringVar(&f.mode, "mode", "", "light or normal; default light for --tdata and --session-file, normal for --qr")
	fs.StringVar(&f.botToken, "bot-token-file", "", "a bot account: file holding its token from @BotFather (chmod 600)")
	fs.StringVar(&f.allowUsers, "allow-users", "", "bot accounts: people besides the paired owner who may drive it, as user:123")
}

func (f authFlags) given() bool {
	return f.qr || f.tdata != "" || f.sessionStr != "" || f.botToken != ""
}

// account builds the entry. Files are checked to exist; their content is
// not read until the service connects.
func (f authFlags) account(tenant, id string) (config.Account, error) {
	a := config.Account{Tenant: tenant, ID: id, Mode: f.mode}
	if err := configfile.CheckName("tenant", tenant); err != nil {
		return a, err
	}
	if err := configfile.CheckName("account", id); err != nil {
		return a, err
	}
	n := 0
	for _, b := range []bool{f.qr, f.tdata != "", f.sessionStr != "", f.botToken != ""} {
		if b {
			n++
		}
	}
	if n != 1 {
		return a, errors.New("choose one way to authorize the account: --qr, --tdata DIR, --session-file FILE or --bot-token-file FILE")
	}
	if f.allowUsers != "" && f.botToken == "" {
		return a, errors.New("--allow-users goes with --bot-token-file")
	}
	if f.botToken != "" {
		if f.mode == "light" {
			return a, errors.New("a bot stays connected to receive messages: leave out --mode light")
		}
		file, err := absPath(f.botToken)
		if err != nil {
			return a, err
		}
		fi, err := os.Lstat(file)
		switch {
		case err != nil || !fi.Mode().IsRegular():
			return a, fmt.Errorf("--bot-token-file %s is not a file", file)
		case fi.Mode().Perm()&0o077 != 0:
			return a, fmt.Errorf("--bot-token-file %s can be read by others; run chmod 600 on it first", file)
		}
		a.Kind, a.BotToken, a.Mode = config.KindBot, file, ""
		for _, u := range access.SplitList(f.allowUsers) {
			if !strings.HasPrefix(u, "user:") {
				return a, fmt.Errorf("--allow-users %q: name each person by id, such as user:123", u)
			}
			a.AllowUsers = append(a.AllowUsers, u)
		}
		return a, nil
	}
	if f.mode != "" && f.mode != "light" && f.mode != "normal" {
		return a, fmt.Errorf("--mode %q: light or normal", f.mode)
	}
	if f.tdata == "" && (f.passcode != "" || f.tdataAccount != 0) {
		return a, errors.New("--passcode-file and --tdata-account go with --tdata")
	}
	if f.tdataAccount < 0 {
		return a, errors.New("--tdata-account counts from 0")
	}
	switch {
	case f.tdata != "":
		dir, err := absPath(f.tdata)
		if err != nil {
			return a, err
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return a, fmt.Errorf("--tdata %s is not a folder", dir)
		}
		pass, err := absPath(f.passcode)
		if err != nil {
			return a, err
		}
		if pass != "" {
			if fi, err := os.Stat(pass); err != nil || !fi.Mode().IsRegular() {
				return a, fmt.Errorf("--passcode-file %s is not a file", pass)
			}
		}
		a.Session = &config.SessionSource{TData: dir, TDataAccount: f.tdataAccount, PasscodeFile: pass}
	case f.sessionStr != "":
		file, err := absPath(f.sessionStr)
		if err != nil {
			return a, err
		}
		if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
			return a, fmt.Errorf("--session-file %s is not a file", file)
		}
		a.Session = &config.SessionSource{StringFile: file}
	}
	return a, nil
}

// describeAccount says how an account is authorized, without its secrets.
func describeAccount(a config.Account, engine string) string {
	switch {
	case engine == config.EngineFixture:
		return "fixture"
	case a.IsBot():
		who := "its paired owner"
		if len(a.AllowUsers) > 0 {
			who += " and " + strings.Join(a.AllowUsers, ", ")
		}
		return "bot, token file " + a.BotToken + "; driven by " + who + " (pair with gramux login)"
	case a.Session != nil && a.Session.TData != "":
		return fmt.Sprintf("Telegram Desktop data at %s (account %d), in place", a.Session.TData, a.Session.TDataAccount)
	case a.Session != nil:
		return "session string file " + a.Session.StringFile + ", in place"
	}
	return "managed login (gramux login)"
}

// running reports whether the service at listen answers.
func (c *cli) running(listen string) bool {
	return diag.Probe(context.Background(), diag.BaseURL(listen), "/healthz", 700*time.Millisecond).Status == diag.OK
}

// restartNote tells the person that a running service still has the old
// configuration.
func (c *cli) restartNote(listen string) {
	if c.running(listen) {
		fmt.Fprintf(c.out, "\nThe service at %s is running with the previous configuration. Restart gramux serve to use the change.\n", diag.BaseURL(listen))
	}
}

// expiresAt reads --expires: a span from now, such as 24h or 7d, or a time.
func expiresAt(v string, now time.Time) (time.Time, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 && n <= 3650 {
			return now.Add(time.Duration(n) * 24 * time.Hour).UTC().Truncate(time.Second), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.Add(d).UTC().Truncate(time.Second), nil
	}
	if at, err := time.Parse(time.RFC3339, v); err == nil && at.After(now) {
		return at.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("--expires %q: give a span such as 24h or 7d, or a future time such as 2027-01-31T18:00:00Z", v)
}
