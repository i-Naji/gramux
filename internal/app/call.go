package app

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// list names which of a grant's chat lists a call's chat must be on.
type list int

const (
	noChat   list = iota
	readList      // ReadChats
	sendList      // SendTo
)

// call is one use case under way.
type call struct {
	s    *Service
	what string
	op   operation
	g    policy.Grant // with the chats that its names stand for
	a    engine.Account
	// target is the chat or the bot's name, as it was checked.
	target string
	began  time.Time

	// What a write touches besides its target: see gate.
	touched []touched
	bot     string           // a bot that takes part, by name
	files   []engine.OutFile // what it sends
	marks   []fileMark       // what the files are, once that was read
	passed  bool             // the gate let it through
	entry   entry            // in the journal, for a write that goes there
	sendAt  time.Time        // when Telegram sends it, for one left for later
	// onlyTold: the key has its outcome, so there is nothing to do.
	onlyTold bool
}

// touched are messages of a chat that a write names or answers.
type touched struct {
	chat     string
	messages []int
	replyTo  int
}

// on says which messages of its chat a write names, and which it answers.
func (c *call) on(messages []int, replyTo int) {
	c.touched = append(c.touched, touched{c.target, messages, replyTo})
}

// numbers checks the numbers of the messages that a write names. Telegram's
// have 32 bits, and a longer one is cut to that on the way: it would name
// another message than the one that was checked.
func (c *call) numbers() error {
	for _, t := range c.touched {
		if t.replyTo < 0 || t.replyTo > math.MaxInt32 {
			return bad("reply_to", "is no message number")
		}
		for _, id := range t.messages {
			if id < 0 || id > math.MaxInt32 {
				return bad("message_id", "is no message number")
			}
		}
	}
	return nil
}

// enter starts a use case by its name in operations, on a chat or with a bot
// where it has one. It checks, in this order, that there is such an operation,
// the grant's scope and account, the target's form and its place on the
// grant's list, and that the engine is there. The call it returns writes the
// log line on done, whatever the outcome.
func (s *Service) enter(what string, g policy.Grant, account, target string) (*call, error) {
	op, err := lookup(what)
	c := &call{s: s, what: what, op: op, g: g, a: engine.Account{Tenant: g.Tenant, User: account}, target: target, began: time.Now()}
	if err != nil {
		return c, err
	}
	if !g.Can(op.Scope) || !g.Account(account) || !s.Accounts[c.a] {
		return c, policy.ErrForbidden
	}
	if s.Bots[c.a] && op.Target != botTarget && (!op.bot || s.BotStore == nil) {
		return c, fmt.Errorf("%w: %s is a bot account, and bots cannot use %s yet", ErrUnsupported, account, what)
	}
	// Aliases on the grant's lists, "me" and "@username", stand for the chats they resolved to.
	named := g
	c.g = s.withAliases(g, c.a)
	g = c.g
	switch op.Target {
	case chatTarget:
		if !chatID.MatchString(target) {
			return c, bad("chat", "is an id from the chat list, such as user:123")
		}
		if (op.list == readList && !g.Readable(target)) || (op.list == sendList && !g.Sendable(target)) {
			return c, policy.ErrForbidden
		}
	case botTarget:
		// A block can name the bot, which only the grant as written tells, or be
		// one that nobody can tell, which only the resolved one does.
		name, err := botNamed(named, target)
		if name != "" {
			c.target, c.bot = name, name
		}
		if err == nil && !g.Bot(name) {
			err = policy.ErrForbidden
		}
		if err != nil {
			return c, err
		}
	}
	if !op.bare && s.Chats == nil || op.Target == botTarget && s.Actions == nil {
		return c, ErrUnsupported
	}
	return c, nil
}

// botOpen refuses a bot that is blocked by its ID or through a folder. Its name
// was checked before.
func (s *Service) botOpen(ctx context.Context, c *call) error {
	blocks := slices.Concat(c.g.ReadBlocks, c.g.SendBlocks)
	if len(blocks) == 0 {
		return nil
	}
	info, err := s.Chats.ResolveBot(ctx, c.a, c.bot)
	if err != nil {
		return err
	}
	if slices.Contains(blocks, info.ID) {
		return policy.ErrForbidden
	}
	return nil
}

// botNamed is the name of a bot that the grant lists, as it is compared.
func botNamed(g policy.Grant, bot string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(bot))
	if !strings.HasPrefix(name, "@") {
		name = "@" + name
	}
	if !botUsername.MatchString(name) {
		return "", bad("bot", "%q is not a bot username", bot)
	}
	if !g.Bot(name) {
		return name, policy.ErrForbidden
	}
	return name, nil
}

// perform makes the request of a write to Telegram. It is refused unless the
// gate let the call through. In the person's own Saved Messages it waits for
// its turn and looks again what it touches: see inTurn. do returns the numbers
// of the messages it sent.
func (s *Service) perform(ctx context.Context, c *call, do func(ctx context.Context) (sent []int, err error)) error {
	if !c.passed {
		return fmt.Errorf("%w: %w: %s", engine.ErrNotSent, errOperation, c.what)
	}
	if err := s.carrying(ctx, ""); err != nil {
		return err
	}
	if c.op.Target != chatTarget {
		_, err := do(ctx)
		return err
	}
	return s.inTurn(ctx, c, do)
}

// done writes the call's log line: its outcome, how long it took, and the
// attributes given, never the text of a message.
func (c *call) done(err error, attrs ...any) { c.s.record(c.what, c.g, c.a, c.began, err, attrs...) }
