package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/policy"
)

// accessFlags are the choices of what an agent may do.
type accessFlags struct {
	profile, chats, sendTo, sources, bots, scopes string
	allChats, join, deliver, files, owner, admin  bool
	sendToAll                                     bool
	block, blockRead, blockSend                   string
	approve, approveChats                         string
	caps                                          caps.Limits
	expires                                       string
}

func (f *accessFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.profile, "profile", "", "read-only (default), reply, research or custom")
	fs.StringVar(&f.chats, "chats", "", "chats the agent may read: ids such as user:123, public @usernames, or me for your Saved Messages")
	fs.BoolVar(&f.allChats, "all-chats", false, "let the agent read every chat (deliberate choice)")
	fs.StringVar(&f.sendTo, "send-to", "", "reply: every chat the agent may send to: ids, public @usernames, or me for your Saved Messages")
	fs.BoolVar(&f.sendToAll, "send-to-all", false, "reply: let the agent send to every chat and person (deliberate choice; consider --approve send)")
	fs.StringVar(&f.block, "block", "", "chats it may never read nor send to, whatever else it may: ids, @usernames or folder:Title")
	fs.StringVar(&f.blockRead, "block-read", "", "chats it may never read")
	fs.StringVar(&f.blockSend, "block-send", "", "chats it may never send to")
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

// everyChat takes the choice of every chat from its own flag and refuses a "*"
// among the names: that is easy to write without meaning it.
func everyChat(all bool, allFlag, names, namesFlag, doing string) ([]string, error) {
	list := access.SplitList(names)
	switch {
	case all && len(list) > 0:
		return nil, fmt.Errorf("--%s and --%s: choose one", allFlag, namesFlag)
	case all:
		return []string{policy.Every}, nil
	case slices.Contains(list, policy.Every):
		return nil, fmt.Errorf("%s every chat is a deliberate choice: pass --%s instead of *", doing, allFlag)
	}
	return list, nil
}

func (f accessFlags) request(name, tenant string, accounts []string) (access.Request, error) {
	r := access.Request{
		Name: name, Tenant: tenant, Accounts: accounts, Profile: f.profile,
		Sources: access.SplitList(f.sources),
		Bots:    access.SplitList(f.bots), Scopes: access.SplitList(f.scopes), Join: f.join, Deliver: f.deliver, Files: f.files, Owner: f.owner, Admin: f.admin,
		Approve: access.SplitList(f.approve), ApproveChats: access.SplitList(f.approveChats), Caps: f.caps,
	}
	if f.expires != "" {
		at, err := expiresAt(f.expires, time.Now())
		if err != nil {
			return r, err
		}
		r.Expires = at
	}
	var err error
	if r.ReadChats, err = everyChat(f.allChats, "all-chats", f.chats, "chats", "reading"); err != nil {
		return r, err
	}
	if r.SendTo, err = everyChat(f.sendToAll, "send-to-all", f.sendTo, "send-to", "sending to"); err != nil {
		return r, err
	}
	r.ReadBlocks, r.SendBlocks = access.SplitList(f.block+","+f.blockRead), access.SplitList(f.block+","+f.blockSend)
	return r, nil
}

// accessOutcome says what ensureAccess decided.
type accessOutcome struct {
	Token     config.Token
	TokenFile string
	State     string   // "new", "unchanged", "updated", "rotated"
	Unblocked []string // what is said of blocks that the access had and has no more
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
			return accessOutcome{}, tokenInUse(ch.Doc.Path, file, r.Name)
		}
		hash, _, err := ch.NewToken(r.Name, false)
		if err != nil {
			return accessOutcome{}, err
		}
		t, err := access.Token(r, hash)
		if err != nil {
			return accessOutcome{}, err
		}
		return accessOutcome{Token: t, TokenFile: file, State: "new"}, ch.Doc.PutToken(t)
	}
	want, err := access.Token(r, existing.SHA256)
	if err != nil {
		return accessOutcome{}, err
	}
	st, _, terr := configfile.CheckToken(ch.Doc.Path, r.Name, existing.SHA256)
	same := access.Same(want, existing)
	if !same && !replace {
		return accessOutcome{}, fmt.Errorf("access %s already exists with other permissions (%s; asked for %s); change one thing with gramux access allow, remove or block, or pass --replace-access to set all of it",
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
		return accessOutcome{}, fmt.Errorf("access %s %s; pass --rotate to make a new token (clients using the old one stop working)", r.Name, why)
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
		return accessOutcome{Token: existing, TokenFile: file, State: state}, nil
	}
	out := accessOutcome{Token: want, TokenFile: file, State: state}
	if gone := access.Missing(existing.ReadBlocks, want.ReadBlocks); len(gone) > 0 {
		out.Unblocked = append(out.Unblocked, "No longer blocked to read: "+strings.Join(gone, ", ")+". Name them in --block-read to keep them out.")
	}
	if gone := access.Missing(existing.SendBlocks, want.SendBlocks); len(gone) > 0 {
		out.Unblocked = append(out.Unblocked, "No longer blocked to send: "+strings.Join(gone, ", ")+". Name them in --block-send to keep them out.")
	}
	return out, ch.Doc.PutToken(want)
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
			return "", "", tokenInUse(ch.Doc.Path, file, name)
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
	_, tok := diag.OwnerToken(path, cfg.Tokens, func(t config.Token) bool {
		return tenants[t.Tenant] && slices.Contains(t.Accounts, account)
	})
	return tok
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
	if strings.HasPrefix(p, "~/") || runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[2:])
	}
	return filepath.Abs(p)
}

// running reports whether the service at listen answers.
func (c *cli) running(listen string) bool {
	return diag.Probe(context.Background(), diag.BaseURL(listen), "/healthz", 700*time.Millisecond).Status == diag.OK
}

// restartNote tells the person that a running service still has the old
// configuration.
func (c *cli) restartNote(file, listen string) {
	if c.running(listen) {
		fmt.Fprintf(c.out, "\nThe service at %s is running with the previous configuration. %s to use the change.\n", diag.BaseURL(listen), c.restartHow(file))
	}
}

// restartHow says how to restart the service of a configuration: through the
// service manager when gramux service install set it up for that one, else by
// hand.
func (c *cli) restartHow(file string) string {
	if c.isInstalled(file) {
		return "Run gramux service restart"
	}
	return "Restart gramux serve"
}

// tokenInUse explains a token file in the way of a new access. Configurations
// in one folder share its tokens/, so the file usually belongs to another of
// them, which is then the one to use; deleting it would lock that one out.
func tokenInUse(configPath, file, name string) error {
	for _, o := range configfile.Others(configPath) {
		doc, err := configfile.Open(o.Path)
		if err != nil {
			continue
		}
		t, ok, err := doc.Token("", name)
		if err != nil || !ok {
			continue
		}
		if st, _, _ := configfile.CheckToken(o.Path, name, t.SHA256); st == configfile.TokenMatches {
			return fmt.Errorf("%s is the token of access %s in %s, beside this configuration, and configurations in one folder share their tokens. "+
				"Use that configuration (--config %s), or put a new one in a folder of its own", file, name, filepath.Base(o.Path), configfile.Quote(o.Path))
		}
	}
	return fmt.Errorf("%s exists, but no configuration in this folder has an access %s that it matches. It may be left from an earlier setup: move it aside, not into the trash, and retry", file, name)
}
