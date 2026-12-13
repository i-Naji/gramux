package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
)

// target is what an operation acts on.
type target int

const (
	noTarget      target = iota // the owner, or the service itself
	accountTarget               // the account as a whole
	chatTarget                  // a chat on one of the grant's lists
	botTarget                   // a bot on the grant's list
)

// Words of --approve: each holds the operations that have it as their Class.
const (
	classSend   = "send"
	classEdit   = "edit"
	classDelete = "delete"
	classReact  = "react"
	classPress  = "press"
	classJoin   = "join"
	classAdmin  = "admin"
)

// Classes are the words that --approve takes.
var Classes = []string{classSend, classEdit, classDelete, classReact, classPress, classJoin, classAdmin}

// operation is one thing a caller or a job can do. It is a write when it has a
// Class or a Why; anything else only reads.
type operation struct {
	Scope  string
	Target target
	Class  string // the --approve word that holds it, or ""
	Why    string // for a write with no Class: why it never waits
	// Carry does it once the owner approved it. The grant of p is what the
	// access allows now, and no more than it was asked with.
	Carry func(s *Service, ctx context.Context, p Principal, r approval.Request) (any, error)

	list list // where the chat has to be
	bot  bool // a bot account can do it
	// host marks a write that changes only files on the service's host: to
	// Telegram it is a read.
	host bool
	// bare marks one that does not need the engine's chats.
	bare bool
}

func (o operation) write() bool { return o.Class != "" || o.Why != "" }

// operations is everything there is. A call or a step of a job under a name
// that is not here does nothing. It is filled in init: Carry reaches code that
// reads the table.
var operations map[string]operation

// errOperation is the refusal of a use case that is not in the table, or that
// acts without having passed the gate. Both are faults of this program.
var errOperation = errors.New("app: not an operation, or it did not pass the gate")

// carried is the Carry of an operation whose fields are a T.
func carried[T any](do func(s *Service, ctx context.Context, g Grant, r approval.Request, in T) (any, error)) func(*Service, context.Context, Principal, approval.Request) (any, error) {
	return func(s *Service, ctx context.Context, p Principal, r approval.Request) (any, error) {
		h, err := heldOf(r)
		if err != nil {
			return nil, err
		}
		var in T
		if err := json.Unmarshal(h.Fields, &in); err != nil {
			return nil, errChanged // from a build that stored something else
		}
		return do(s, ctx, p.Grant, r, in)
	}
}

func init() {
	onChat := func(scope string, l list, bot bool) operation {
		return operation{Scope: scope, Target: chatTarget, list: l, bot: bot}
	}
	account := func(scope string, bot bool) operation {
		return operation{Scope: scope, Target: accountTarget, bot: bot}
	}
	class := func(o operation, class string, carry func(*Service, context.Context, Principal, approval.Request) (any, error)) operation {
		o.Class, o.Carry = class, carry
		return o
	}
	free := func(o operation, why string) operation {
		o.Why = why
		return o
	}
	onHost := func(o operation) operation {
		o.host, o.Why = true, "it writes a file on the service's host and nothing at Telegram"
		return o
	}
	toOwner := operation{Scope: ScopeOwner, Why: "it goes to the owner, who is the one to ask"}
	organize := onChat(ScopeOrganize, readList, false)
	tidy := "it changes the person's own chat list and can be undone there"

	operations = map[string]operation{
		// Reads.
		"chat read": onChat(ScopeRead, readList, true), "chat wait": onChat(ScopeRead, readList, true), "chat list": account(ScopeChats, true),
		"inbox": account(ScopeChats, false), "pinned": onChat(ScopeRead, readList, false), "message context": onChat(ScopeRead, readList, false),
		"wait all": account(ScopeRead, false), "transcribe": onChat(ScopeRead, readList, false), "changes": account(ScopeRead, false),
		"catch up": account(ScopeRead, false), "pending replies": account(ScopeRead, false), "chat search": onChat(ScopeRead, readList, false),
		"search all": account(ScopeRead, false), "link preview": account(ScopeSend, false), "translate": onChat(ScopeRead, readList, false),
		"bot presses": onChat(ScopeRead, readList, true), "bot events": account(ScopeRead, true), "thread read": onChat(ScopeRead, readList, false),
		"topics": onChat(ScopeRead, readList, false), "chat info": onChat(ScopeRead, readList, false), "profile photos": onChat(ScopeRead, readList, false),
		"common chats": onChat(ScopeRead, readList, false), "message readers": onChat(ScopeRead, readList, false),
		"message reactions": onChat(ScopeRead, readList, false), "unseen": onChat(ScopeRead, readList, false), "post search": account(ScopeResearch, false),
		"saved chats": onChat(ScopeRead, readList, false), "saved read": onChat(ScopeRead, readList, false), "contacts": account(ScopeContacts, false),
		"find chats": account(ScopeChats, false), "resolve name": account(ScopeChats, false), "drafts": account(ScopeRead, false),
		"scheduled list": onChat(ScopeRead, readList, false), "poll voters": onChat(ScopeRead, readList, false),
		"inline query": onChat(ScopeSend, sendList, false), "bot read": {Scope: ScopeInteract, Target: botTarget}, "owner wait": {Scope: ScopeOwner},

		// Messages.
		"chat send": class(onChat(ScopeSend, sendList, true), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in ChatSendRequest) (any, error) {
			return s.ChatSend(ctx, g, r.Account, r.Chat, in)
		})),
		"chat send file": class(onChat(ScopeSend, sendList, true), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in FileSendRequest) (any, error) {
			return s.ChatSendFile(ctx, g, r.Account, r.Chat, in)
		})),
		"album send": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in AlbumRequest) (any, error) {
			return s.AlbumSend(ctx, g, r.Account, r.Chat, in)
		})),
		"poll send": class(onChat(ScopeSend, sendList, true), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in PollRequest) (any, error) {
			return s.PollSend(ctx, g, r.Account, r.Chat, in)
		})),
		"card send": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in CardRequest) (any, error) {
			return s.CardSend(ctx, g, r.Account, r.Chat, in)
		})),
		"table send": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in TablesRequest) (any, error) {
			return s.TablesSend(ctx, g, r.Account, r.Chat, in)
		})),
		"inline send": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in inlineFields) (any, error) {
			return s.InlineSend(ctx, g, r.Account, r.Chat, in.InlineSendRequest)
		})),
		"chat forward": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in forwardFields) (any, error) {
			return s.ChatForward(ctx, g, r.Account, r.Chat, in.ForwardRequest)
		})),
		"scheduled send now": class(onChat(ScopeSend, sendList, false), classSend, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in scheduledFields) (any, error) {
			return s.ScheduledChange(ctx, g, r.Account, r.Chat, in.ScheduledRequest)
		})),
		"bot send":  class(operation{Scope: ScopeInteract, Target: botTarget}, classSend, carried(carryBotSend)),
		"bot start": class(operation{Scope: ScopeInteract, Target: botTarget}, classSend, carried(carryBotSend)),
		"chat edit": class(onChat(ScopeSend, sendList, true), classEdit, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in editFields) (any, error) {
			return s.ChatEdit(ctx, g, r.Account, r.Chat, in.Message, in.EditRequest)
		})),
		"message pin": class(onChat(ScopeSend, sendList, false), classEdit, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in pinFields) (any, error) {
			return s.MessagePin(ctx, g, r.Account, r.Chat, in.Message, in.PinRequest)
		})),
		"unpin all": class(onChat(ScopeSend, sendList, false), classEdit, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, _ struct{}) (any, error) {
			return s.UnpinAll(ctx, g, r.Account, r.Chat)
		})),
		"poll close": class(onChat(ScopeSend, sendList, false), classEdit, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in messageField) (any, error) {
			return s.PollClose(ctx, g, r.Account, r.Chat, in.Message)
		})),
		"chat delete": class(onChat(ScopeDelete, sendList, true), classDelete, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in DeleteRequest) (any, error) {
			return s.ChatDelete(ctx, g, r.Account, r.Chat, in)
		})),
		"scheduled delete": class(onChat(ScopeDelete, sendList, false), classDelete, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in scheduledFields) (any, error) {
			return s.ScheduledChange(ctx, g, r.Account, r.Chat, in.ScheduledRequest)
		})),
		"chat react": class(onChat(ScopeSend, sendList, true), classReact, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in reactFields) (any, error) {
			return s.ChatReact(ctx, g, r.Account, r.Chat, in.Message, in.ReactRequest)
		})),
		"poll vote": class(onChat(ScopeSend, sendList, false), classReact, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in voteFields) (any, error) {
			return s.PollVote(ctx, g, r.Account, r.Chat, in.Message, in.VoteRequest)
		})),
		"bot press": class(operation{Scope: ScopeInteract, Target: botTarget}, classPress, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in pressFields) (any, error) {
			in.WaitSeconds = -1 // nobody waits for what the bot says to it
			return s.BotPress(ctx, g, r.Account, r.Chat, in.BotPress)
		})),
		"draft save":  free(onChat(ScopeSend, sendList, false), "nothing is sent: the person looks it over"),
		"draft clear": free(onChat(ScopeSend, sendList, false), "only the person sees drafts"),
		"show doing":  free(onChat(ScopeSend, sendList, false), "it says nothing and is gone after some seconds"),
		"chat mark":   free(onChat(ScopeMark, readList, false), "it has a scope of its own and changes no message"),
		// A menu is in no chat: it can be set for the service's own bots as well.
		"commands set":  {Scope: ScopeSend, bot: true, Why: "a menu is no message"},
		"inline answer": free(account(ScopeSend, true), "a person asked for it, and chooses whether to send it"),

		// Files on the host.
		"file download": onHost(onChat(ScopeFiles, readList, false)), "chat export": onHost(onChat(ScopeFiles, readList, false)),
		"profile photo download": onHost(onChat(ScopeFiles, readList, false)),

		// Chats and memberships.
		"join": class(operation{Scope: ScopeJoin, Target: accountTarget, bare: true}, classJoin, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in joinFields) (any, error) {
			return s.Join(ctx, g, r.Account, in.Source, in.Again)
		})),
		"join decide": class(onChat(ScopeSend, sendList, true), classJoin, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in joinDecision) (any, error) {
			return s.JoinDecide(ctx, g, r.Account, r.Chat, in.User, in.Approve)
		})),
		"chat leave": class(organize, classJoin, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, _ struct{}) (any, error) {
			return s.ChatOrganize(ctx, g, r.Account, r.Chat, OrganizeRequest{Do: engine.Leave})
		})),
		"chat archive": free(organize, tidy), "chat unarchive": free(organize, tidy), "chat mute": free(organize, tidy), "chat unmute": free(organize, tidy),
		"chat pin": free(organize, tidy), "chat unpin": free(organize, tidy),

		// The owner.
		"owner notify": toOwner, "owner ask": toOwner, "owner status": toOwner,

		// Research. The steps of a job are looked up by these names as well.
		"research start":   {Scope: ScopeResearch, Target: accountTarget, bare: true, Why: "a job reads; joining and delivering are steps of their own"},
		"research cancel":  {Scope: ScopeResearch, Target: accountTarget, bare: true, Why: "it only stops a job"},
		"research join":    {Scope: ScopeJoin, Target: accountTarget, bare: true, Why: "a job cannot wait for a person: with approve join it does not join at all"},
		"research deliver": {Scope: ScopeDeliver, Target: accountTarget, bare: true, Why: "it goes to the person's own Saved Messages, under a scope of its own"},
	}
	for name, info := range adminOps {
		op := account(ScopeAdmin, false)
		if info.chat {
			op = onChat(ScopeAdmin, sendList, false)
		}
		if info.write {
			op = class(op, classAdmin, carried(func(s *Service, ctx context.Context, g Grant, r approval.Request, in engine.AdminOp) (any, error) {
				return s.Admin(ctx, g, r.Account, in)
			}))
		}
		operations["admin "+name] = op
	}
}

// Forms of writes that are kept for the owner. What is compared before
// carrying one out is the whole form.
type (
	messageField struct{ Message int }
	editFields   struct {
		Message int
		EditRequest
	}
	pinFields struct {
		Message int
		PinRequest
	}
	reactFields struct {
		Message int
		ReactRequest
	}
	voteFields struct {
		Message int
		VoteRequest
	}
	pressFields struct {
		BotPress
		Carries string // the digest of what the button sends to the bot
	}
	inlineFields struct {
		InlineSendRequest
		Content string // the digest of the result
	}
	forwardFields struct {
		ForwardRequest
		Messages []sourceMessage `json:",omitempty"` // as they were when the owner was asked
	}
	scheduledFields struct {
		ScheduledRequest
		Messages []scheduledMessage // as they were when the owner was asked
	}
	scheduledMessage struct {
		ID      int
		Text    string
		Media   string            `json:",omitempty"`
		ReplyTo int               `json:",omitempty"`
		Links   []engine.TextLink `json:",omitempty"`
	}
	joinFields struct {
		Source string
		Again  bool `json:",omitempty"`
	}
	joinDecision struct {
		User    string
		Approve bool
	}
)

func carryBotSend(s *Service, ctx context.Context, g Grant, r approval.Request, in BotSend) (any, error) {
	in.WaitSeconds = -1
	return s.BotSend(ctx, g, r.Account, r.Chat, in)
}

// events are what the audit log has besides the writes of callers.
var events = map[string]bool{"approval requested": true, "approval approved": true, "approval denied": true, "approval expired": true,
	// They change nothing, but hand words of the caller to a bot, or an address to
	// Telegram's servers, which fetch it.
	"inline query": true, "link preview": true}

// Audited reports whether every call of a use case is audited.
func Audited(what string) bool { return operations[what].write() || events[what] }

// lookup returns an operation by its name.
func lookup(what string) (operation, error) {
	op, ok := operations[what]
	if !ok {
		return op, fmt.Errorf("%w: %q", errOperation, what)
	}
	return op, nil
}
