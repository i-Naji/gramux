package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/caps"
)

// Scopes a grant can carry.
const (
	// ScopeResearch allows starting, inspecting and cancelling jobs and
	// reading their results.
	ScopeResearch = "research"
	// ScopeJoin allows a job to join or ask to join its sources.
	ScopeJoin = "join"
	// ScopeDeliver allows a job to send its result to the account's Saved
	// Messages.
	ScopeDeliver = "deliver"
	// ScopeEvidence allows reading the text of the posts in a result.
	// Without it a result carries links, dates and coverage only.
	ScopeEvidence = "evidence"
	// ScopeAccounts allows connecting an account to Telegram.
	ScopeAccounts = "accounts"
	// ScopeOwner allows talking to the owner through the owner bot:
	// notify, ask and wait for their messages.
	ScopeOwner = "owner"
	ScopeAsk   = "ask"
)

// ErrForbidden means the grant does not allow the request.
var ErrForbidden = errors.New("app: not allowed by this grant")

// Grant is what one caller may do. The transport binds a request to a grant
// from its credential; nothing in a request can choose another.
type Grant struct {
	// Expires, when set, is when the grant stops working.
	Expires time.Time
	// Caps limit this caller's writes, over all its accounts.
	Caps     caps.Limits
	Name     string
	Tenant   string
	Accounts []string // accounts of the tenant this caller may use
	Scopes   []string
	// Sources, when set, lists the only sources this caller may name, in
	// the form ParseSource returns.
	Sources []string
	// Bots lists the bots this caller may talk to, as "@name", or "*" for
	// any bot. An empty list allows none.
	Bots []string
	// ReadChats lists the chats this caller may read, by their id in the
	// chat list, or "*" for any. An empty list allows none.
	ReadChats []string
	// SendTo lists the chats this caller may send to, by their id in the
	// chat list, or "*" for any. An empty list allows none.
	SendTo []string
	// ReadBlocks and SendBlocks are chats that ReadChats and SendTo do not
	// reach, whatever else those lists say.
	ReadBlocks []string `json:",omitempty"`
	SendBlocks []string `json:",omitempty"`
	// Approve lists the writes that wait for the owner's approval, and
	// ApproveChats, when set, the only chats where they wait.
	Approve      []string `json:",omitempty"`
	ApproveChats []string `json:",omitempty"`
}

// Can reports whether the grant carries a scope.
func (g Grant) Can(scope string) bool {
	for _, s := range g.Scopes {
		if s == scope || scope == ScopeAsk && s == ScopeOwner {
			return true
		}
	}
	return false
}

// AskOnly limits the hook token to its own questions, including on clients
// that request the full tool catalog.
func (g Grant) AskOnly() bool {
	return len(g.Scopes) > 0 && !slices.ContainsFunc(g.Scopes, func(v string) bool { return v != ScopeAsk })
}

func (g Grant) Account(id string) bool {
	for _, a := range g.Accounts {
		if a == id {
			return true
		}
	}
	return false
}

// Source reports whether the grant may search a channel, by its name as
// ParseSource writes it. A block of reading holds here as well.
func (g Grant) Source(ref string) bool {
	if slices.ContainsFunc(g.ReadBlocks, func(c string) bool { return AliasKey(c) == ref }) {
		return false
	}
	if len(g.Sources) == 0 {
		return true
	}
	for _, s := range g.Sources {
		if s == ref {
			return true
		}
	}
	return false
}

// Scopes are all there are.
var Scopes = []string{ScopeResearch, ScopeJoin, ScopeDeliver, ScopeEvidence, ScopeAccounts, ScopeInteract, ScopeChats, ScopeRead, ScopeFiles, ScopeSend, ScopeMark, ScopeDelete, ScopeContacts, ScopeOrganize, ScopeOwner, ScopeAsk, ScopeAdmin}

// ScopeAdmin allows managing the account: contacts, folders, groups and
// channels, topics, the profile and sessions. It is never given by
// default; each write is audited and can wait for the owner's approval
// (approve "admin").
const ScopeAdmin = "admin"

// ScopeChats allows seeing the account's chat list: the names and kinds of
// its chats and how many messages are unread in each. A chat list says much
// about a person, so it is a scope of its own.
const ScopeChats = "chats"

// AccessTo is what the grant allows in a chat beyond seeing it, or nil.
// The grant has its aliases and folders resolved.
func (g Grant) AccessTo(chat string) *engine.ChatAccess {
	a := engine.ChatAccess{Read: g.Can(ScopeRead) && g.Readable(chat), Send: g.Can(ScopeSend) && g.Sendable(chat)}
	if !a.Read && !a.Send {
		return nil
	}
	return &a
}

// ScopeContacts allows listing the account's contacts, by name and
// username. Phone numbers are never shown.
const ScopeContacts = "contacts"

// ScopeOrganize allows archiving, muting, pinning in the list and leaving
// the chats on the grant's ReadChats list, as the owner does in their app.
const ScopeOrganize = "organize"

// ScopeFiles allows downloading the files of messages in the chats on the
// grant's ReadChats list.
const ScopeFiles = "files"

// ScopeMark allows marking the chats on the grant's ReadChats list as read
// or unread. Marking as read sends read receipts.
const ScopeMark = "mark"

// ScopeInteract allows an account to talk to the bots on the grant's list:
// start them, send them text, read the chat and press callback buttons.
const ScopeInteract = "interact"

// Bot reports whether the grant may talk to a bot, by its @name in lower case.
// A block of the bot's name, for reading or sending, holds here as well.
func (g Grant) Bot(name string) bool {
	if slices.ContainsFunc(slices.Concat(g.ReadBlocks, g.SendBlocks), func(c string) bool { return AliasKey(c) == name }) {
		return false
	}
	for _, b := range g.Bots {
		if b == "*" || b == name {
			return true
		}
	}
	return false
}

// ScopeDelete allows deleting the account's own messages, for everyone, in
// the chats on the grant's SendTo list. A deletion cannot be undone.
const ScopeDelete = "delete"

// ScopeRead allows reading the messages of the chats on the grant's
// ReadChats list. It reads from Telegram when asked, keeps nothing and marks
// nothing as read.
const ScopeRead = "read"

func (g Grant) Readable(chat string) bool { return reaches(g.ReadChats, g.ReadBlocks, chat) }

// reaches reports whether a list takes a chat in and no block keeps it out.
func reaches(list, blocks []string, chat string) bool {
	return Takes(list, chat) && !slices.Contains(blocks, chat)
}

// LoginCodes is Telegram's own chat, in which it sends the codes that sign in
// to the account. Who reads one can take the account over, so nothing that
// stands for many chats takes it in: it has to be named itself.
const LoginCodes = "user:777000"

// Takes reports whether a list of chats, with its names resolved, takes one in.
func Takes(list []string, chat string) bool {
	return slices.Contains(list, chat) || chat != LoginCodes && slices.Contains(list, Every)
}

// Every, on a list of chats, stands for all of them, also later ones.
const Every = "*"

// ScopeSend allows sending text to the chats on the grant's SendTo list.
const ScopeSend = "send"

func (g Grant) Sendable(chat string) bool { return reaches(g.SendTo, g.SendBlocks, chat) }

// Shows reports whether the grant may see an event: one in a chat by the chat,
// and an inline query, which is in none, by the person who typed it.
func (g Grant) Shows(e botstore.Event) bool {
	if e.Chat == "" {
		return g.Readable(e.FromID)
	}
	return g.Readable(e.Chat)
}

// Sees reports whether a job of the grant's tenant is one the grant may
// look at: on one of its accounts and, for a grant limited to some sources,
// inside that limit, whoever started it.
func (g Grant) Sees(j jobs.Job) (bool, error) {
	if !g.Account(j.Account) {
		return false, nil
	}
	var req struct {
		Sources []string `json:"sources"`
	}
	if err := json.Unmarshal(j.Request, &req); err != nil {
		return false, err
	}
	for _, ref := range req.Sources {
		if !g.Source(ref) {
			return false, nil
		}
	}
	return true, nil
}

// Me names an account's own chat, its Saved Messages, in a request or on a
// grant's chat lists.
const Me = "me"

// chatName is a public username standing for a person, bot, group or
// channel, written with its "@".
var chatName = regexp.MustCompile(`^@[A-Za-z0-9_]{4,32}$`)

// IsAlias reports whether a chat is named by "me" or "@username" rather
// than by its id. The transport resolves aliases before a request reaches
// the service; on a grant's lists they stand for the chats they resolve to.
func IsAlias(chat string) bool { return chat == Me || chatName.MatchString(chat) }

// named is every entry of the grant's lists of chats.
func (g Grant) named() []string {
	return slices.Concat(g.ReadChats, g.SendTo, g.ReadBlocks, g.SendBlocks, g.ApproveChats)
}

// Lists reports whether an alias, in lower case, is on the grant's Lists.
func (g Grant) Lists(name string) bool {
	for _, c := range g.named() {
		if AliasKey(c) == name {
			return true
		}
	}
	return false
}

// Aliases are the aliases on the grant's chat lists.
func (g Grant) Aliases() []string {
	var out []string
	for _, c := range g.named() {
		if IsAlias(c) && !slices.Contains(out, AliasKey(c)) {
			out = append(out, AliasKey(c))
		}
	}
	return out
}

// NamesSelf reports whether the grant lists "me".
func (g Grant) NamesSelf() bool { return slices.Contains(g.Aliases(), Me) }

const FolderPrefix = "folder:"

// IsFolder reports whether a list entry names a folder by its title.
func IsFolder(c string) bool {
	name, ok := strings.CutPrefix(c, FolderPrefix)
	return ok && strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 64 && !strings.ContainsAny(name, ",\r\n\t")
}

// Folders are the folders on the grant's chat lists, in lower case.
func (g Grant) Folders() []string {
	var out []string
	for _, c := range g.named() {
		if IsFolder(c) && !slices.Contains(out, AliasKey(c)) {
			out = append(out, AliasKey(c))
		}
	}
	return out
}

var (
	handleRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
	inviteRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
)

// ParseSource turns what an owner may write for a channel into the form the
// engine takes: "@handle" in lower case, or "+invitehash". It accepts
// "@name", "+hash", and t.me links to a channel or an invite.
func ParseSource(s string) (string, error) {
	s = strings.TrimSpace(s)
	rest := s
	for _, p := range []string{"https://", "http://"} {
		rest = strings.TrimPrefix(rest, p)
	}
	linked := false
	for _, host := range []string{"t.me/", "telegram.me/"} {
		if r, ok := strings.CutPrefix(rest, host); ok {
			rest, linked = strings.TrimSuffix(r, "/"), true
		}
	}
	switch {
	case strings.HasPrefix(rest, "+"):
		if hash := rest[1:]; inviteRe.MatchString(hash) {
			return "+" + hash, nil
		}
	case linked && strings.HasPrefix(rest, "joinchat/"):
		if hash := strings.TrimPrefix(rest, "joinchat/"); inviteRe.MatchString(hash) {
			return "+" + hash, nil
		}
	case strings.HasPrefix(rest, "@") && !linked:
		if name := rest[1:]; handleRe.MatchString(name) {
			return "@" + strings.ToLower(name), nil
		}
	case linked:
		if handleRe.MatchString(rest) {
			return "@" + strings.ToLower(rest), nil
		}
	}
	return "", fmt.Errorf("%q is not a channel handle or an invite link", s)
}

// AliasKey is an entry of a chat list as it is compared: usernames and folder
// titles mean the same in capitals.
func AliasKey(alias string) string { return strings.ToLower(alias) }
