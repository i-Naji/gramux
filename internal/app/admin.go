package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
)

// ScopeAdmin allows managing the account: contacts, folders, groups and
// channels, topics, the profile and sessions. It is never given by
// default; each write is audited and can wait for the owner's approval
// (approve "admin").
const ScopeAdmin = "admin"

// adminOp says what an admin operation touches.
type adminOp struct {
	chat   bool // acts on Chat, which must be on the send list
	person bool // Chat may be a chat with one person; otherwise it is a group or channel
	user   bool // names a person in User
	write  bool // changes something
}

var adminOps = map[string]adminOp{
	"contact_add": {write: true}, "contact_delete": {user: true, write: true}, "block": {user: true, write: true},
	"unblock": {user: true, write: true}, "blocked": {},
	"folders": {}, "folder_create": {write: true}, "folder_edit": {write: true}, "folder_delete": {write: true},
	"group_create": {write: true}, "profile_set": {write: true}, "sessions": {}, "session_end": {write: true},
	"privacy": {}, "privacy_set": {write: true},
	"stickers": {}, "stars": {}, "gifts": {}, "story_post": {write: true},
	"stories": {chat: true, person: true}, "boosts": {chat: true}, "sticker_send": {chat: true, person: true, write: true},
	"edit": {chat: true, write: true}, "members": {chat: true}, "invite_create": {chat: true, write: true},
	"invites": {chat: true}, "invite_revoke": {chat: true, write: true}, "join_requests": {chat: true},
	"join_approve": {chat: true, user: true, write: true}, "join_decline": {chat: true, user: true, write: true},
	"ban": {chat: true, user: true, write: true}, "unban": {chat: true, user: true, write: true},
	"kick": {chat: true, user: true, write: true}, "promote": {chat: true, user: true, write: true},
	"demote": {chat: true, user: true, write: true}, "slow_mode": {chat: true, write: true}, "admin_log": {chat: true},
	"topic_create": {chat: true, write: true}, "topic_edit": {chat: true, write: true},
	"topic_close": {chat: true, write: true}, "topic_reopen": {chat: true, write: true},
}

func init() {
	for name, op := range adminOps {
		if op.write {
			audited["admin "+name] = true
		}
	}
}

var sessionID = regexp.MustCompile(`^-?[0-9]{1,20}$`)

var adminPhone = regexp.MustCompile(`^\+?[0-9]{6,16}$`)

// AdminResult is what an admin operation did or found.
type AdminResult struct {
	engine.AdminResult
	State      string `json:"state,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Expires    string `json:"expires_at,omitempty"`
}

// Admin carries out one management operation.
func (s *Service) Admin(ctx context.Context, g Grant, account string, op engine.AdminOp) (res AdminResult, err error) {
	info, known := adminOps[op.Op]
	n := need{scope: ScopeAdmin, chats: true}
	if info.chat {
		n = sending(ScopeAdmin, op.Chat)
	}
	c, err := s.enter("admin "+op.Op, g, account, n)
	a := c.a
	defer func() { c.done(err, "chat", op.Chat, "state", res.State) }()
	if err != nil {
		return AdminResult{}, err
	}
	g = c.g
	if !known {
		return AdminResult{}, bad("op", "is not an operation of this tool")
	}
	if err := checkAdmin(g, op, info); err != nil {
		return AdminResult{}, err
	}
	if info.write {
		// The chat it acts in, and the person or bot it is about: blocking the
		// bot that asks, or renaming it, hides its cards.
		for _, chat := range []string{op.Chat, op.User} {
			if err := s.reserved(ctx, a, chat, nil, 0); err != nil {
				return AdminResult{}, err
			}
		}
	}
	admin, ok := s.Chats.(engine.Admin)
	if !ok {
		return AdminResult{}, ErrUnsupported
	}
	if info.write {
		preview := describeAdmin(op)
		if parked, err := s.park(ctx, g, a, "admin", op.Chat, op, preview); err != nil || parked != nil {
			if parked == nil {
				return AdminResult{}, err
			}
			return AdminResult{State: "pending_approval", ApprovalID: parked.ID, Expires: parked.Expires.UTC().Format("2006-01-02T15:04:05Z")}, err
		}
	}
	if op.Op == "story_post" {
		f, _, err := s.outFile(ctx, g, a, FileSendRequest{Path: op.Path, Data: op.Data, Name: op.Name})
		if err != nil {
			return AdminResult{}, err
		}
		op.File = &f
	}
	release := func() {}
	if op.Op == "sticker_send" || op.Op == "story_post" {
		// These send like messages, and count like them.
		var spent error
		if release, spent = s.spend(ctx, g, a, caps.Message, op.Chat, 1); spent != nil {
			return AdminResult{}, spent
		}
	}
	if err := s.stillAsked(ctx); err != nil {
		release()
		return AdminResult{}, err
	}
	out, err := admin.Admin(ctx, a, op)
	if err != nil {
		if notApplied(err) {
			release()
		}
		return AdminResult{}, err
	}
	return AdminResult{AdminResult: out, State: "done"}, nil
}

// checkAdmin checks an operation's arguments before anything is asked.
func checkAdmin(g Grant, op engine.AdminOp, info adminOp) error {
	isPerson := func(id string) bool { return strings.HasPrefix(id, "user:") && chatID.MatchString(id) }
	switch {
	case info.chat && !info.person && isPerson(op.Chat):
		return fmt.Errorf("%w: %s works in groups and channels, not in a chat with a person", engine.ErrRejected, op.Op)
	case info.user && !isPerson(op.User):
		return bad("user", "is a person, such as user:123")
	case op.Op == "contact_add" && op.Phone == "" && !isPerson(op.User):
		return bad("user", "or phone is required")
	case op.Phone != "" && !adminPhone.MatchString(op.Phone):
		return bad("phone", "is a phone number with its country code, such as +15551234567")
	case (op.Op == "group_create" || op.Op == "folder_create" || op.Op == "topic_create") && strings.TrimSpace(op.Title) == "":
		return bad("title", "is required")
	case op.Op == "group_create" && op.Kind != "group" && op.Kind != "supergroup" && op.Kind != "channel" && op.Kind != "forum":
		return bad("kind", "is group, supergroup, channel or forum")
	case (op.Op == "folder_edit" || op.Op == "folder_delete") && op.FolderID < 2:
		return bad("folder_id", "is the id of one of the account's folders, from folders")
	case strings.HasPrefix(op.Op, "topic_") && op.Op != "topic_create" && op.TopicID <= 0:
		return bad("topic_id", "is required")
	case op.Op == "invite_revoke" && !strings.HasPrefix(op.Link, "https://t.me/"):
		return bad("link", "is an invite link from invites")
	case op.Op == "slow_mode" && !(op.Seconds == 0 || op.Seconds == 10 || op.Seconds == 30 || op.Seconds == 60 || op.Seconds == 300 || op.Seconds == 900 || op.Seconds == 3600):
		return bad("seconds", "is 0, 10, 30, 60, 300, 900 or 3600")
	case op.Op == "profile_set" && op.FirstName == "" && op.LastName == "" && op.About == "":
		return bad("first_name", "or last_name or about is required")
	case op.Op == "privacy_set" && op.Key == "":
		return bad("key", "is required: last_seen, phone_number, profile_photo, bio, forwards, calls, groups, voice_messages, birthday or find_by_phone")
	case op.Op == "privacy_set" && op.Value != "" && op.Value != "everybody" && op.Value != "contacts" && op.Value != "nobody":
		return bad("value", "is everybody, contacts or nobody")
	case op.Op == "privacy_set" && op.Value == "" && len(op.Allow)+len(op.Disallow)+len(op.Clear) == 0:
		return bad("value", "or allow, disallow or clear is required")
	case op.Op == "session_end" && !sessionID.MatchString(op.Session):
		return bad("session", "is an id from sessions")
	case op.Op == "sticker_send" && strings.TrimSpace(op.Set) == "":
		return bad("set", "is a sticker set's short name, from stickers")
	case op.Op == "story_post" && (op.Path == "") == (op.Data == ""):
		return bad("path", "names a photo or video of the files folder, or data carries one")
	case op.Op == "story_post" && op.Value != "" && op.Value != "everybody" && op.Value != "contacts" && op.Value != "close_friends":
		return bad("value", "is everybody, contacts or close_friends")
	}
	for _, list := range [][]string{op.Allow, op.Disallow, op.Clear} {
		for _, id := range list {
			if !chatID.MatchString(id) {
				return bad("allow", "are people or groups by id, such as user:123 or chat:456")
			}
		}
	}
	// Whom a new group takes in is messaged by it: they are named on the
	// send list like any recipient.
	for _, u := range op.Users {
		if !isPerson(u) || !g.sendable(u) {
			return bad("users", "are people on this token's send list, such as user:123")
		}
	}
	for _, ch := range op.Chats {
		if !chatID.MatchString(ch) {
			return bad("chats", "are chat ids such as user:123")
		}
	}
	return nil
}

// describeAdmin is the line an approval card shows.
func describeAdmin(op engine.AdminOp) string {
	parts := []string{op.Op}
	for _, kv := range [][2]string{{"key", op.Key}, {"value", op.Value}, {"session", op.Session}, {"chat", op.Chat}, {"user", op.User}, {"phone", op.Phone}, {"title", op.Title}, {"about", op.About},
		{"name", strings.TrimSpace(op.FirstName + " " + op.LastName)}, {"link", op.Link}, {"kind", op.Kind}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+": "+kv[1])
		}
	}
	if len(op.Users) > 0 {
		parts = append(parts, "users: "+strings.Join(op.Users, ", "))
	}
	if len(op.Chats) > 0 {
		parts = append(parts, "chats: "+strings.Join(op.Chats, ", "))
	}
	for _, kv := range []struct {
		name string
		ids  []string
	}{{"allow", op.Allow}, {"disallow", op.Disallow}, {"clear", op.Clear}} {
		if len(kv.ids) > 0 {
			parts = append(parts, kv.name+": "+strings.Join(kv.ids, ", "))
		}
	}
	if op.Seconds > 0 {
		parts = append(parts, fmt.Sprintf("seconds: %d", op.Seconds))
	}
	return strings.Join(parts, " · ")
}
