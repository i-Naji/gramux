package app

import (
	"fmt"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// botTools are the use cases a bot account supports so far. Reading from
// the bot's own store and writing as the bot come next.
var botTools = map[string]bool{"chat read": true, "chat list": true, "chat wait": true,
	"chat send": true, "chat edit": true, "chat delete": true, "chat react": true, "bot presses": true, "commands set": true,
	"chat send file": true, "poll send": true, "bot events": true, "inline answer": true, "join decide": true}

// list names which of a grant's chat lists a call's chat must be on.
type list int

const (
	noChat   list = iota
	readList      // ReadChats
	sendList      // SendTo
)

// need is what a call needs from its grant and from the service.
type need struct {
	scope string
	chat  string
	on    list
	// chats is true for a call that uses the engine's chats.
	chats bool
}

// reading is a call on a chat of the read list.
func reading(scope, chat string) need {
	return need{scope: scope, chat: chat, on: readList, chats: true}
}

// sending is a call on a chat of the send list.
func sending(scope, chat string) need {
	return need{scope: scope, chat: chat, on: sendList, chats: true}
}

// call is one use case under way.
type call struct {
	s     *Service
	what  string
	g     Grant
	a     engine.Account
	began time.Time
}

// enter starts a use case. It checks, in this order, the grant's scope and
// account, the chat's form and its place on the grant's list, and that the
// engine is there. The call it returns writes the log line on done,
// whatever the outcome.
func (s *Service) enter(what string, g Grant, account string, n need) (*call, error) {
	c := &call{s: s, what: what, g: g, a: engine.Account{Tenant: g.Tenant, User: account}, began: time.Now()}
	if !g.Can(n.scope) || !g.account(account) || !s.Accounts[c.a] {
		return c, ErrForbidden
	}
	if s.Bots[c.a] && (!botTools[what] || s.BotStore == nil) {
		return c, fmt.Errorf("%w: %s is a bot account, and bots cannot use %s yet", ErrUnsupported, account, what)
	}
	// Aliases on the grant's lists, "me" and "@username", stand for the chats they resolved to.
	c.g = s.withAliases(g, c.a)
	g = c.g
	if n.on != noChat {
		if !chatID.MatchString(n.chat) {
			return c, bad("chat", "is an id from the chat list, such as user:123")
		}
		if (n.on == readList && !g.readable(n.chat)) || (n.on == sendList && !g.sendable(n.chat)) {
			return c, ErrForbidden
		}
	}
	if n.chats && s.Chats == nil {
		return c, ErrUnsupported
	}
	return c, nil
}

// done writes the call's log line: its outcome, how long it took, and the
// attributes given, never the text of a message.
func (c *call) done(err error, attrs ...any) { c.s.record(c.what, c.g, c.a, c.began, err, attrs...) }
