package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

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
	if !known {
		return AdminResult{}, bad("op", "is not an operation of this tool")
	}
	target := ""
	if info.chat {
		target = op.Chat
	}
	c, err := s.enter("admin "+op.Op, g, account, target)
	a := c.a
	defer func() { c.done(err, "chat", op.Chat, "state", res.State, "note", res.Note) }()
	if err != nil {
		return AdminResult{}, err
	}
	named := g // with the folders it goes by, not the chats they stand for
	g = c.g
	if !info.chat && op.Chat != "" {
		// It would be shown to the owner, and looked at by nobody.
		return AdminResult{}, bad("chat", "does not go with %s, which is about the account", op.Op)
	}
	if err := checkAdmin(ctx, g, op, info); err != nil {
		return AdminResult{}, err
	}
	admin, ok := s.Chats.(engine.Admin)
	if !ok {
		return AdminResult{}, ErrUnsupported
	}
	if !info.write {
		out, err := admin.Admin(ctx, a, op)
		return AdminResult{AdminResult: out, State: "done"}, err
	}
	if strings.HasPrefix(op.Op, "folder_") {
		if err := s.checkFolder(ctx, named, a, op); err != nil {
			return AdminResult{}, err
		}
	}
	fields := op
	if op.Op == "story_post" {
		fs, err := s.outFiles(ctx, c, FileSendRequest{Path: op.Path, Data: op.Data, Name: op.Name})
		if err != nil {
			return AdminResult{}, err
		}
		c.files, op.File, fields.Data = fs, &fs[0], ""
	}
	// The person or bot it is about counts as touched: blocking the bot that
	// asks, or renaming it, hides its cards.
	if info.chat {
		c.on(nil, 0)
	}
	if op.User != "" {
		c.touched = append(c.touched, touched{op.User, nil, 0})
	}
	preview := shown(fields)
	if op.Op == "slow_mode" && op.Seconds == 0 {
		preview += "\nseconds: 0, which turns slow mode off"
	}
	parked, err := s.gate(ctx, c, fields, preview)
	if err != nil {
		return AdminResult{}, err
	}
	if parked != nil {
		return AdminResult{State: PendingApproval, ApprovalID: parked.ID, Expires: parked.Expires.UTC().Format("2006-01-02T15:04:05Z")}, nil
	}
	release := func() {}
	if op.Op == "sticker_send" || op.Op == "story_post" {
		// These send like messages, and count like them.
		var spent error
		if release, spent = s.spend(ctx, g, a, caps.Message, op.Chat, 1, ""); spent != nil {
			return AdminResult{}, spent
		}
	}
	if err := s.stillAsked(ctx); err != nil {
		release()
		return AdminResult{}, err
	}
	var out engine.AdminResult
	err = s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
		out, err = admin.Admin(ctx, a, op)
		return nil, err
	})
	var part *engine.PartlyDone
	unsure := !errors.As(err, &part) && err != nil && !notApplied(err)
	if op.Op == "kick" && (part != nil || unsure) {
		return s.finishKick(ctx, c, admin, op, part, err)
	}
	switch {
	case err == nil:
		return AdminResult{AdminResult: out, State: "done"}, nil
	case part != nil:
		return s.partly(c, op, part), nil
	case !unsure:
		release()
		return AdminResult{}, err
	case !creates[op.Op]:
		return AdminResult{}, err
	}
	// Once more could make a second one.
	return s.unsure(c, op, err, "Telegram did not say whether it was done: look before you ask for it again, since it would be there twice"), nil
}

func (s *Service) partly(c *call, op engine.AdminOp, part *engine.PartlyDone) AdminResult {
	s.note(c.what+": stopped half way", part)
	return AdminResult{State: AdminPartly, AdminResult: engine.AdminResult{Chat: op.Chat, Steps: part.Done,
		Note: strings.Join(part.Done, ", ") + ", " + part.Left + ", because " + why(part.Err) + ". Do not repeat the whole operation: do what is left"}}
}

func (s *Service) unsure(c *call, op engine.AdminOp, cause error, note string) AdminResult {
	s.note(c.what+": outcome unknown", cause)
	return AdminResult{AdminResult: engine.AdminResult{Chat: op.Chat, Note: note}, State: ActionUncertain}
}

// finishKick ends the ban that a kick leaves when its second step failed, and
// the one that it may have left when nobody answered the first. Removed, not
// banned: that they stay banned is nobody's wish.
func (s *Service) finishKick(ctx context.Context, c *call, admin engine.Admin, op engine.AdminOp, part *engine.PartlyDone, cause error) (AdminResult, error) {
	answered := part != nil
	if !answered {
		part = &engine.PartlyDone{Err: cause}
	}
	out, left := s.unban(ctx, c, admin, op, part)
	switch {
	case left != nil && answered:
		return s.partly(c, op, left), nil
	case left != nil:
		return s.unsure(c, op, left.Err, "Telegram did not answer, so they may be banned, and not unbanned. Look at the members, and use unban if they should be able to come back"), nil
	case out.Done == engine.StillMember:
		return AdminResult{}, fmt.Errorf("%w: the kick did not arrive, and they are still in the chat", engine.ErrNotSent)
	case out.Done == engine.NoBans:
		return s.unsure(c, op, cause, "Telegram did not say whether they were removed: look at the members before you ask again"), nil
	case !answered:
		out.Note = "Telegram did not answer the first step. Their ban is ended, if there was one: look at the members to be sure that they are out"
	}
	out.Done = op.Op
	return AdminResult{AdminResult: out, State: "done"}, nil
}

// AdminPartly is the state of an operation of several steps that stopped after
// the first ones.
const AdminPartly = "partly_done"

// creates are the operations that make something each time they are asked for.
// Without an answer they are uncertain; any other can be made again after a
// look.
var creates = map[string]bool{"group_create": true, "topic_create": true, "folder_create": true, "invite_create": true,
	"sticker_send": true, "story_post": true}

// unbanTime is how long a kick tries to end its ban.
const unbanTime = time.Minute

// unban tries the second step of a kick again, until it works, the access ends
// or the time is over. It goes on if the caller leaves, and stops with the
// service. Between tries nothing is held that other writes wait for. It returns
// what is still left, or nil.
func (s *Service) unban(ctx context.Context, c *call, admin engine.Admin, op engine.AdminOp, left *engine.PartlyDone) (engine.AdminResult, *engine.PartlyDone) {
	if !admitted(ctx) {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, unbanTime)
	defer cancel()
	pausing, done := s.Work.Calm(ctx)
	defer done()
	stop := func(err error) (engine.AdminResult, *engine.PartlyDone) {
		return engine.AdminResult{}, &engine.PartlyDone{Done: left.Done, Left: left.Left, Err: err}
	}
	last := left.Err
	pause := time.Second
	for spent := time.Duration(0); ; {
		next := max(pause, time.Duration(retryAfter(last))*time.Second)
		if spent += next; spent >= unbanTime {
			return stop(last)
		}
		if err := s.sleep(pausing, next); err != nil {
			return stop(last)
		}
		if err := s.stillAsked(ctx); err != nil {
			return stop(err)
		}
		var out engine.AdminResult
		err := s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
			// Not a ban that an admin set meanwhile.
			out, err = admin.Admin(ctx, c.a, engine.AdminOp{Op: "unban", Chat: op.Chat, User: op.User, OwnBan: true})
			return nil, err
		})
		if err == nil {
			return engine.AdminResult{Done: out.Done, Chat: op.Chat}, nil
		}
		last = err
		pause = min(2*pause, 15*time.Second)
	}
}

// checkAdmin checks an operation's arguments before anything is asked.
func checkAdmin(ctx context.Context, g Grant, op engine.AdminOp, info adminOp) error {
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
	case op.Op == "story_post" && (op.Path == "") == (op.Data == "") && !isCarrying(ctx): // then its copy waited with it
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
