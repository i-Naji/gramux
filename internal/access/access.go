// Package access turns a plain choice of what an agent may do into a
// caller entry of the configuration, within the existing policy. It never
// grants the accounts scope: that belongs to the owner.
package access

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/policy"
)

// Profiles a caller can be given.
const (
	ReadOnly = "read-only" // list chats, read and search the named chats
	Reply    = "reply"     // read-only, plus send to the named recipients
	Research = "research"  // bounded searches of named public channels
	Custom   = "custom"    // named scopes, each with its required lists
)

// Profiles are all of them, in the order they are offered.
var Profiles = []string{ReadOnly, Reply, Research, Custom}

// Request is what the owner chose.
type Request struct {
	Name     string
	Tenant   string
	Accounts []string
	Profile  string
	// ReadChats are chat ids, such as user:123, or "*" for every chat.
	ReadChats []string
	// SendTo are chat ids as well, or "*" for every chat.
	SendTo []string
	// ReadBlocks and SendBlocks are chats it never reaches, whatever else it
	// may.
	ReadBlocks, SendBlocks []string
	Sources                []string // research: @handle, t.me or invite links
	Bots                   []string // interact: @name
	Scopes                 []string // custom
	// Separate opt-ins. Owner lets the agent reach the owner through the
	// owner bot.
	Join, Deliver, Files, Owner, Admin bool
	// Approve lists the writes that wait for the owner's approval, in
	// ApproveChats only when that is set.
	Approve, ApproveChats []string
	// Caps limit the access's writes; zero is no cap of its own.
	Caps caps.Limits
	// Expires, when set, is when the access stops working.
	Expires time.Time
}

var chatID = regexp.MustCompile(`^(user|chat|channel):[1-9][0-9]{0,18}$`)

// Token builds the caller entry, with hash as its credential. The result
// is checked again with the whole configuration before it is written.
func Token(r Request, hash string) (config.Token, error) {
	t := config.Token{Name: r.Name, SHA256: hash, Tenant: r.Tenant, Accounts: slices.Clone(r.Accounts)}
	if len(r.Accounts) == 0 {
		return t, errors.New("choose at least one account")
	}
	if err := checkChats("read chats", r.ReadChats, true); err != nil {
		return t, err
	}
	if err := checkChats("send recipients", r.SendTo, true); err != nil {
		return t, err
	}
	if err := checkBlocks("read", r.ReadChats, r.ReadBlocks); err != nil {
		return t, err
	}
	if err := checkBlocks("send to", r.SendTo, r.SendBlocks); err != nil {
		return t, err
	}
	t.ReadBlocks, t.SendBlocks = slices.Clone(r.ReadBlocks), slices.Clone(r.SendBlocks)
	var scopes []string
	switch r.Profile {
	case ReadOnly, "":
		if len(r.ReadChats) == 0 {
			return t, errors.New("read-only access needs the chats it may read, such as user:123, or * for every chat")
		}
		if len(r.SendTo) > 0 {
			return t, errors.New("read-only access sends nothing; choose the reply profile to name recipients")
		}
		scopes = []string{policy.ScopeChats, policy.ScopeRead}
	case Reply:
		if len(r.ReadChats) == 0 {
			return t, errors.New("reply access needs the chats it may read")
		}
		if len(r.SendTo) == 0 {
			return t, errors.New("reply access needs its recipients, such as user:123, or * for every chat")
		}
		scopes = []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend}
	case Research:
		if len(r.Sources) == 0 {
			return t, errors.New("research access needs the channels it may search, such as @channel")
		}
		scopes = []string{policy.ScopeResearch, policy.ScopeEvidence}
	case Custom:
		if len(r.Scopes) == 0 {
			return t, errors.New("custom access needs its scopes")
		}
		for _, s := range r.Scopes {
			if s == policy.ScopeAccounts {
				return t, errors.New("the accounts scope connects accounts and stays with the owner; an agent never gets it")
			}
			if !slices.Contains(policy.Scopes, s) {
				return t, fmt.Errorf("unknown scope %q; the scopes are %s", s, strings.Join(AgentScopes(), ", "))
			}
		}
		scopes = slices.Clone(r.Scopes)
	default:
		return t, fmt.Errorf("unknown profile %q; choose %s", r.Profile, strings.Join(Profiles, ", "))
	}
	add := func(s string) {
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	if r.Join {
		if !slices.Contains(scopes, policy.ScopeResearch) {
			return t, errors.New("joining channels goes with research access")
		}
		add(policy.ScopeJoin)
	}
	if r.Deliver {
		if !slices.Contains(scopes, policy.ScopeResearch) {
			return t, errors.New("delivering results goes with research access")
		}
		add(policy.ScopeDeliver)
	}
	if r.Owner {
		add(policy.ScopeOwner)
	}
	if r.Admin {
		add(policy.ScopeAdmin)
	}
	if r.Files {
		if len(r.ReadChats) == 0 {
			return t, errors.New("downloading files goes with chats it may read")
		}
		add(policy.ScopeFiles)
	}
	t.Scopes = scopes
	for _, act := range r.Approve {
		if !slices.Contains(config.ApprovalActions, act) {
			return t, fmt.Errorf("approve %q: approval gates %s", act, strings.Join(config.ApprovalActions, ", "))
		}
	}
	if len(r.ApproveChats) > 0 && len(r.Approve) == 0 {
		return t, errors.New("approve chats go with approve")
	}
	if err := checkChats("approve chats", r.ApproveChats, false); err != nil {
		return t, err
	}
	t.Approve, t.ApproveChats = slices.Clone(r.Approve), slices.Clone(r.ApproveChats)
	if r.Caps.PerHour < 0 || r.Caps.PerDay < 0 || r.Caps.NewPerDay < 0 || r.Caps.Deletes < 0 {
		return t, errors.New("a cap is not negative")
	}
	if !r.Caps.None() {
		c := r.Caps
		t.Caps = &c
	}
	if !r.Expires.IsZero() {
		t.ExpiresAt = r.Expires.UTC().Format(time.RFC3339)
	}
	has := func(s string) bool { return slices.Contains(scopes, s) }
	if has(policy.ScopeRead) || has(policy.ScopeOrganize) || has(policy.ScopeMark) || has(policy.ScopeFiles) {
		if len(r.ReadChats) == 0 {
			return t, errors.New("these scopes need the chats they reach; name them")
		}
		t.ReadChats = slices.Clone(r.ReadChats)
		if !has(policy.ScopeRead) {
			return t, errors.New("a list of chats to read goes with the read scope")
		}
	} else if len(r.ReadChats) > 0 {
		return t, errors.New("chats to read were named but the access cannot read")
	}
	if has(policy.ScopeSend) || has(policy.ScopeDelete) {
		if len(r.SendTo) == 0 {
			return t, errors.New("sending needs its recipients, or * for every chat")
		}
		t.SendTo = slices.Clone(r.SendTo)
		if !has(policy.ScopeSend) {
			return t, errors.New("a list of recipients goes with the send scope")
		}
	} else if len(r.SendTo) > 0 {
		return t, errors.New("recipients were named but the access cannot send")
	}
	if len(r.Sources) > 0 {
		if !has(policy.ScopeResearch) {
			return t, errors.New("research sources were named but the access cannot research")
		}
		sources := slices.Clone(r.Sources)
		t.Sources = &sources
	} else if has(policy.ScopeResearch) {
		return t, errors.New("research needs the channels it may search; an empty list would allow every channel")
	}
	if has(policy.ScopeInteract) {
		if len(r.Bots) == 0 {
			return t, errors.New("talking to bots needs the bots named, as @name")
		}
		t.Bots = slices.Clone(r.Bots)
	} else if len(r.Bots) > 0 {
		return t, errors.New("bots were named but the access cannot talk to bots")
	}
	return t, nil
}

func checkChats(what string, chats []string, star bool) error {
	for _, c := range chats {
		if c == "*" && star {
			if len(chats) > 1 {
				return fmt.Errorf("%s: * already means every chat; give it alone", what)
			}
			continue
		}
		if err := checkChat(c); err != nil || c == "*" {
			if err == nil {
				err = errors.New("* does not go here; name the chats")
			}
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return nil
}

// checkChat checks how one entry of a list of chats is written. "*" passes
// where the caller lets it.
func checkChat(c string) error {
	if c == policy.Every || policy.IsAlias(c) || policy.IsFolder(c) || chatID.MatchString(c) {
		return nil
	}
	return fmt.Errorf("%q is not a chat id such as user:123, chat:123 or channel:123, me, a @username, or folder:Title", c)
}

// checkBlocks checks the chats that an access is kept from.
func checkBlocks(what string, chats, blocks []string) error {
	if err := checkChats("blocked chats", blocks, false); err != nil {
		return err
	}
	if bad := both(blocks, chats); len(bad) > 0 {
		return fmt.Errorf("%s is both a chat it may %s and a blocked one; leave it out of one", bad[0], what)
	}
	return nil
}

// AgentScopes are the scopes an agent may be given.
func AgentScopes() []string {
	var out []string
	for _, s := range policy.Scopes {
		if s != policy.ScopeAccounts {
			out = append(out, s)
		}
	}
	return out
}

// readOnlyScopes change nothing on Telegram.
var readOnlyScopes = []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeContacts, policy.ScopeEvidence}

// ReadOnlyScopes reports whether a caller with these scopes changes nothing
// on Telegram and on the service host.
func ReadOnlyScopes(scopes []string) bool {
	for _, s := range scopes {
		if !slices.Contains(readOnlyScopes, s) {
			return false
		}
	}
	return true
}

// Describe names what a caller entry allows, in a line.
func Describe(t config.Token) string {
	var parts []string
	has := func(s string) bool { return slices.Contains(t.Scopes, s) }
	switch {
	case has(policy.ScopeAccounts) && len(t.Scopes) == 1:
		parts = append(parts, "owner: connects accounts")
	case slices.Equal(t.Scopes, []string{policy.ScopeChats}):
		parts = append(parts, "chat list and public lookup (no messages)")
	case ReadOnlyScopes(t.Scopes):
		parts = append(parts, "read-only")
	case has(policy.ScopeSend) && len(t.Scopes) == 3 && has(policy.ScopeChats) && has(policy.ScopeRead):
		parts = append(parts, "read and reply")
	default:
		parts = append(parts, "scopes "+strings.Join(t.Scopes, ","))
	}
	if len(t.ReadChats) > 0 {
		parts = append(parts, "reads "+list(t.ReadChats))
	}
	if len(t.ReadBlocks) > 0 {
		parts = append(parts, "never reads "+strings.Join(t.ReadBlocks, ", "))
	}
	if len(t.SendTo) > 0 {
		parts = append(parts, "sends to "+list(t.SendTo))
	}
	if len(t.SendBlocks) > 0 {
		parts = append(parts, "never sends to "+strings.Join(t.SendBlocks, ", "))
	}
	if t.Sources != nil {
		parts = append(parts, "sources "+list(*t.Sources))
	}
	if len(t.Bots) > 0 {
		parts = append(parts, "bots "+list(t.Bots))
	}
	if slices.Contains(t.Scopes, policy.ScopeOwner) {
		parts = append(parts, "can message and ask you through your bot")
	}
	if slices.Contains(t.Scopes, policy.ScopeAdmin) {
		parts = append(parts, "can manage contacts, folders, groups, topics and the profile, and sign out your other devices")
	}
	if len(t.Approve) > 0 {
		where := ""
		if len(t.ApproveChats) > 0 {
			where = " in " + list(t.ApproveChats)
		}
		parts = append(parts, "your approval needed to "+strings.Join(t.Approve, ", ")+where)
	}
	if l := Limits(t); l != "" {
		parts = append(parts, "at most "+l)
	}
	if t.ExpiresAt != "" {
		parts = append(parts, "expires "+t.ExpiresAt)
	}
	return strings.Join(parts, "; ")
}

// Limits are the limits an access has of its own, or "".
func Limits(t config.Token) string {
	c := capsOf(t)
	var limits []string
	for _, l := range []struct {
		n    int
		what string
	}{{c.PerHour, "messages an hour"}, {c.PerDay, "messages a day"}, {c.NewPerDay, "new people a day"}, {c.Deletes, "deletions a day"}} {
		if l.n > 0 {
			limits = append(limits, fmt.Sprintf("%d %s", l.n, l.what))
		}
	}
	return strings.Join(limits, ", ")
}

func list(items []string) string {
	if slices.Contains(items, policy.Every) {
		if slices.Contains(items, policy.LoginCodes) {
			return "every chat, also login codes (" + policy.LoginCodes + ")"
		}
		return "every chat"
	}
	named := make([]string, len(items))
	for i, c := range items {
		named[i] = c
		if c == policy.Me {
			named[i] = "me (your Saved Messages, or your chat with a bot account)"
		}
	}
	items = named
	if len(items) > 6 {
		return strings.Join(items[:6], ", ") + fmt.Sprintf(" and %d more", len(items)-6)
	}
	return strings.Join(items, ", ")
}

// Tools is the tool selection a registration of this caller offers: the
// sets that its scopes can use, so that research stays available on a
// research registration and nothing the token forbids is listed.
func Tools(scopes []string) string {
	has := func(s string) bool { return slices.Contains(scopes, s) }
	var sets []string
	if has(policy.ScopeChats) || has(policy.ScopeRead) || has(policy.ScopeSend) {
		sets = append(sets, "core")
	}
	if has(policy.ScopeResearch) {
		sets = append(sets, "research")
	}
	if has(policy.ScopeInteract) {
		sets = append(sets, "bots")
	}
	if has(policy.ScopeMark) || has(policy.ScopeOrganize) || has(policy.ScopeDelete) {
		sets = append(sets, "manage")
	}
	if has(policy.ScopeSend) && has(policy.ScopeFiles) {
		sets = append(sets, "media")
	}
	if len(sets) == 0 {
		return "all"
	}
	return strings.Join(sets, ",")
}

// Account is the account a registration binds to: the caller's only one,
// or "" when it has several and every call names its account.
func Account(t config.Token) string {
	if len(t.Accounts) == 1 {
		return t.Accounts[0]
	}
	return ""
}

// Same reports whether two entries allow the same, whatever their hashes.
func Same(a, b config.Token) bool {
	norm := func(s []string) []string {
		s = slices.Clone(s)
		slices.Sort(s)
		return s
	}
	src := func(p *[]string) []string {
		if p == nil {
			return nil
		}
		return norm(*p)
	}
	return a.Name == b.Name && a.Tenant == b.Tenant &&
		slices.Equal(norm(a.Accounts), norm(b.Accounts)) && slices.Equal(norm(a.Scopes), norm(b.Scopes)) &&
		slices.Equal(src(a.Sources), src(b.Sources)) && slices.Equal(norm(a.Bots), norm(b.Bots)) &&
		slices.Equal(norm(a.ReadChats), norm(b.ReadChats)) && slices.Equal(norm(a.SendTo), norm(b.SendTo)) &&
		slices.Equal(norm(a.ReadBlocks), norm(b.ReadBlocks)) && slices.Equal(norm(a.SendBlocks), norm(b.SendBlocks)) &&
		slices.Equal(norm(a.Approve), norm(b.Approve)) && slices.Equal(norm(a.ApproveChats), norm(b.ApproveChats)) &&
		a.ExpiresAt == b.ExpiresAt && capsOf(a) == capsOf(b)
}

func capsOf(t config.Token) caps.Limits {
	if t.Caps == nil {
		return caps.Limits{}
	}
	return *t.Caps
}

// Owner is the owner's entry for a tenant: it connects the accounts and
// does nothing else.
func Owner(name, tenant string, accounts []string, hash string) config.Token {
	return config.Token{Name: name, SHA256: hash, Tenant: tenant, Accounts: slices.Clone(accounts), Scopes: []string{policy.ScopeAccounts}}
}

// IsOwner reports whether an entry can connect accounts.
func IsOwner(t config.Token) bool { return slices.Contains(t.Scopes, policy.ScopeAccounts) }

// SplitList splits a comma or space separated list, dropping empties.
func SplitList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}
