package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// target is what an operation acts on.
type target int

const (
	noTarget      target = iota // the owner, or the service itself
	accountTarget               // the account as a whole
	chatTarget                  // a chat on one of the grant's lists
	botTarget                   // a bot on the grant's list
)

// operation is one thing a caller or a job can do. It is a write when it has a
// Class or a Why; anything else only reads.
type operation struct {
	Scope  string
	Target target
	Class  string // the --approve word that holds it, or ""
	Why    string // for a write with no Class: why it never waits
	// Carry does it once the owner approved it. The grant of p is what the
	// access allows now, and no more than it was asked with.
	Carry func(s *Service, ctx context.Context, p policy.Principal, r approval.Request) (any, error)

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
func carried[T any](do func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in T) (any, error)) func(*Service, context.Context, policy.Principal, approval.Request) (any, error) {
	return func(s *Service, ctx context.Context, p policy.Principal, r approval.Request) (any, error) {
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
	class := func(o operation, class string, carry func(*Service, context.Context, policy.Principal, approval.Request) (any, error)) operation {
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
	toOwner := operation{Scope: policy.ScopeOwner, Why: "it goes to the owner, who is the one to ask"}
	organize := onChat(policy.ScopeOrganize, readList, false)
	tidy := "it changes the person's own chat list and can be undone there"

	operations = map[string]operation{
		// Reads.
		"chat read": onChat(policy.ScopeRead, readList, true), "chat wait": onChat(policy.ScopeRead, readList, true), "chat list": account(policy.ScopeChats, true),
		"inbox": account(policy.ScopeChats, false), "pinned": onChat(policy.ScopeRead, readList, false), "message context": onChat(policy.ScopeRead, readList, false),
		"wait all": account(policy.ScopeRead, false), "transcribe": onChat(policy.ScopeRead, readList, false), "changes": account(policy.ScopeRead, false),
		"catch up": account(policy.ScopeRead, false), "pending replies": account(policy.ScopeRead, false), "chat search": onChat(policy.ScopeRead, readList, false),
		"search all": account(policy.ScopeRead, false), "link preview": account(policy.ScopeSend, false), "translate": onChat(policy.ScopeRead, readList, false),
		"bot presses": onChat(policy.ScopeRead, readList, true), "bot events": account(policy.ScopeRead, true), "thread read": onChat(policy.ScopeRead, readList, false),
		"topics": onChat(policy.ScopeRead, readList, false), "chat info": onChat(policy.ScopeRead, readList, false), "profile photos": onChat(policy.ScopeRead, readList, false),
		"common chats": onChat(policy.ScopeRead, readList, false), "message readers": onChat(policy.ScopeRead, readList, false),
		"message reactions": onChat(policy.ScopeRead, readList, false), "unseen": onChat(policy.ScopeRead, readList, false), "post search": account(policy.ScopeResearch, false),
		"saved chats": onChat(policy.ScopeRead, readList, false), "saved read": onChat(policy.ScopeRead, readList, false), "contacts": account(policy.ScopeContacts, false),
		"find chats": account(policy.ScopeChats, false), "resolve name": account(policy.ScopeChats, false), "drafts": account(policy.ScopeRead, false),
		"scheduled list": onChat(policy.ScopeRead, readList, false), "poll voters": onChat(policy.ScopeRead, readList, false),
		"inline query": onChat(policy.ScopeSend, sendList, false), "bot read": {Scope: policy.ScopeInteract, Target: botTarget}, "owner wait": {Scope: policy.ScopeOwner},

		// Messages.
		"chat send": class(onChat(policy.ScopeSend, sendList, true), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in ChatSendRequest) (any, error) {
			return s.ChatSend(ctx, g, r.Account, r.Chat, in)
		})),
		"chat send file": class(onChat(policy.ScopeSend, sendList, true), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in FileSendRequest) (any, error) {
			return s.ChatSendFile(ctx, g, r.Account, r.Chat, in)
		})),
		"album send": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in AlbumRequest) (any, error) {
			return s.AlbumSend(ctx, g, r.Account, r.Chat, in)
		})),
		"poll send": class(onChat(policy.ScopeSend, sendList, true), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in PollRequest) (any, error) {
			return s.PollSend(ctx, g, r.Account, r.Chat, in)
		})),
		"card send": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in CardRequest) (any, error) {
			return s.CardSend(ctx, g, r.Account, r.Chat, in)
		})),
		"table send": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in TablesRequest) (any, error) {
			return s.TablesSend(ctx, g, r.Account, r.Chat, in)
		})),
		"inline send": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in inlineFields) (any, error) {
			return s.InlineSend(ctx, g, r.Account, r.Chat, in.InlineSendRequest)
		})),
		"chat forward": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in forwardFields) (any, error) {
			return s.ChatForward(ctx, g, r.Account, r.Chat, in.ForwardRequest)
		})),
		"scheduled send now": class(onChat(policy.ScopeSend, sendList, false), policy.ClassSend, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in scheduledFields) (any, error) {
			return s.ScheduledChange(ctx, g, r.Account, r.Chat, in.ScheduledRequest)
		})),
		"bot send":  class(operation{Scope: policy.ScopeInteract, Target: botTarget}, policy.ClassSend, carried(carryBotSend)),
		"bot start": class(operation{Scope: policy.ScopeInteract, Target: botTarget}, policy.ClassSend, carried(carryBotSend)),
		"chat edit": class(onChat(policy.ScopeSend, sendList, true), policy.ClassEdit, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in editFields) (any, error) {
			return s.ChatEdit(ctx, g, r.Account, r.Chat, in.Message, in.EditRequest)
		})),
		"message pin": class(onChat(policy.ScopeSend, sendList, false), policy.ClassEdit, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in pinFields) (any, error) {
			return s.MessagePin(ctx, g, r.Account, r.Chat, in.Message, in.PinRequest)
		})),
		"unpin all": class(onChat(policy.ScopeSend, sendList, false), policy.ClassEdit, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, _ struct{}) (any, error) {
			return s.UnpinAll(ctx, g, r.Account, r.Chat)
		})),
		"poll close": class(onChat(policy.ScopeSend, sendList, false), policy.ClassEdit, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in messageField) (any, error) {
			return s.PollClose(ctx, g, r.Account, r.Chat, in.Message)
		})),
		"chat delete": class(onChat(policy.ScopeDelete, sendList, true), policy.ClassDelete, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in DeleteRequest) (any, error) {
			return s.ChatDelete(ctx, g, r.Account, r.Chat, in)
		})),
		"scheduled delete": class(onChat(policy.ScopeDelete, sendList, false), policy.ClassDelete, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in scheduledFields) (any, error) {
			return s.ScheduledChange(ctx, g, r.Account, r.Chat, in.ScheduledRequest)
		})),
		"chat react": class(onChat(policy.ScopeSend, sendList, true), policy.ClassReact, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in reactFields) (any, error) {
			return s.ChatReact(ctx, g, r.Account, r.Chat, in.Message, in.ReactRequest)
		})),
		"poll vote": class(onChat(policy.ScopeSend, sendList, false), policy.ClassReact, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in voteFields) (any, error) {
			return s.PollVote(ctx, g, r.Account, r.Chat, in.Message, in.VoteRequest)
		})),
		"bot press": class(operation{Scope: policy.ScopeInteract, Target: botTarget}, policy.ClassPress, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in pressFields) (any, error) {
			in.WaitSeconds = -1 // nobody waits for what the bot says to it
			return s.BotPress(ctx, g, r.Account, r.Chat, in.BotPress)
		})),
		"draft save":  free(onChat(policy.ScopeSend, sendList, false), "nothing is sent: the person looks it over"),
		"draft clear": free(onChat(policy.ScopeSend, sendList, false), "only the person sees drafts"),
		"show doing":  free(onChat(policy.ScopeSend, sendList, false), "it says nothing and is gone after some seconds"),
		"chat mark":   free(onChat(policy.ScopeMark, readList, false), "it has a scope of its own and changes no message"),
		// A menu is in no chat: it can be set for the service's own bots as well.
		"commands set":  {Scope: policy.ScopeSend, bot: true, Why: "a menu is no message"},
		"inline answer": free(account(policy.ScopeSend, true), "a person asked for it, and chooses whether to send it"),

		// Files on the host.
		"file download": onHost(onChat(policy.ScopeFiles, readList, false)), "chat export": onHost(onChat(policy.ScopeFiles, readList, false)),
		"profile photo download": onHost(onChat(policy.ScopeFiles, readList, false)),

		// Chats and memberships.
		"join": class(operation{Scope: policy.ScopeJoin, Target: accountTarget, bare: true}, policy.ClassJoin, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in joinFields) (any, error) {
			return s.Join(ctx, g, r.Account, in.Source, in.Again)
		})),
		"join decide": class(onChat(policy.ScopeSend, sendList, true), policy.ClassJoin, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in joinDecision) (any, error) {
			return s.JoinDecide(ctx, g, r.Account, r.Chat, in.User, in.Approve)
		})),
		"chat leave": class(organize, policy.ClassJoin, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, _ struct{}) (any, error) {
			return s.ChatOrganize(ctx, g, r.Account, r.Chat, OrganizeRequest{Do: engine.Leave})
		})),
		"chat archive": free(organize, tidy), "chat unarchive": free(organize, tidy), "chat mute": free(organize, tidy), "chat unmute": free(organize, tidy),
		"chat pin": free(organize, tidy), "chat unpin": free(organize, tidy),

		// The owner.
		"owner notify": toOwner, "owner ask": {Scope: policy.ScopeAsk, Why: toOwner.Why}, "owner cancel": {Scope: policy.ScopeAsk, Why: toOwner.Why}, "owner status": toOwner,

		// Research. The steps of a job are looked up by these names as well.
		"research start":   {Scope: policy.ScopeResearch, Target: accountTarget, bare: true, Why: "a job reads; joining and delivering are steps of their own"},
		"research cancel":  {Scope: policy.ScopeResearch, Target: accountTarget, bare: true, Why: "it only stops a job"},
		"research join":    {Scope: policy.ScopeJoin, Target: accountTarget, bare: true, Why: "a job cannot wait for a person: with approve join it does not join at all"},
		"research deliver": {Scope: policy.ScopeDeliver, Target: accountTarget, bare: true, Why: "it goes to the person's own Saved Messages, under a scope of its own"},
	}
	for name, info := range adminOps {
		op := account(policy.ScopeAdmin, false)
		if info.chat {
			op = onChat(policy.ScopeAdmin, sendList, false)
		}
		if info.write {
			op = class(op, policy.ClassAdmin, carried(func(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in engine.AdminOp) (any, error) {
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
		Due     int64
		ID      int
		Text    string
		Media   string            `json:",omitempty"`
		ReplyTo int               `json:",omitempty"`
		Links   []engine.TextLink `json:",omitempty"`
		// Digest is of what the others do not tell: which photo or file it is,
		// the formatting and the buttons.
		Digest string `json:",omitempty"`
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

func carryBotSend(s *Service, ctx context.Context, g policy.Grant, r approval.Request, in BotSend) (any, error) {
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
