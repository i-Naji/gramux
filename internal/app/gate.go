package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
)

type approvedKey struct{}

// approved marks the carrying out of a request: whatever runs under it has to
// be exactly what was approved.
type approved struct {
	approval.Request
	held held
	run  *run
}

// run is how far the carrying out of a request has come.
type run struct {
	mu     sync.Mutex
	begun  bool   // Telegram is asked from here on, or was before a restart
	action string // the journal's action that does it, or ""
}

func (r *run) actionID() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.action
}

// carrying puts on record, before the first request to Telegram for an approved
// write, that it begins, and which action of the journal does it. After a crash
// that tells what may have happened. Nothing may be asked when it fails. For a
// call that carries out no approval it does nothing.
func (s *Service) carrying(ctx context.Context, action string) error {
	m, ok := approvedFrom(ctx)
	if !ok {
		return nil
	}
	m.run.mu.Lock()
	defer m.run.mu.Unlock()
	if m.run.begun && (action == "" || action == m.run.action) {
		return nil
	}
	ok, err := s.Approvals.CarryOut(ctx, m.ID, action)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	case !ok:
		return fmt.Errorf("%w: the approval is over", engine.ErrNotSent)
	}
	m.run.begun, m.run.action = true, action
	return nil
}

func approvedFrom(ctx context.Context) (approved, bool) {
	m, ok := ctx.Value(approvedKey{}).(approved)
	return m, ok
}

// held is what an approval keeps of a write.
type held struct {
	// Fields and Files are compared when it is carried out. Shown is what the
	// owner was shown.
	Fields json.RawMessage `json:"fields"`
	Files  []fileMark      `json:"files,omitempty"`
	Shown  string          `json:"shown"`
}

func heldOf(r approval.Request) (h held, err error) {
	if json.Unmarshal([]byte(r.Payload), &h) != nil || len(h.Fields) == 0 {
		return held{}, errChanged // kept by a build that had another form
	}
	return h, nil
}

// errChanged means that what would be done now is not what the owner approved.
var errChanged = fmt.Errorf("%w: what was approved is not what would be done now", engine.ErrNotSent)

// Parked is what a write that waits answers: its approval and until when the
// owner may decide.
type Parked struct {
	ID      string
	Expires time.Time
}

// gate is what every write passes before it does anything, after its request
// was checked. It refuses one that touches the approval channel, holds one
// that the owner wants to be asked about, and makes sure that the caller's
// access still stands. c holds the operation and the checked target; payload
// is every field of the request and preview what the owner is shown besides.
// It returns the approval when the write waits, and nil when it goes ahead now.
func (s *Service) gate(ctx context.Context, c *call, payload any, preview string) (*Parked, error) {
	if !c.op.write() {
		return nil, fmt.Errorf("%w: %s", errOperation, c.what)
	}
	bot, err := s.untouchable(ctx, c)
	if err != nil {
		return nil, err
	}
	m, carrying := approvedFrom(ctx)
	if carrying || s.waits(c, bot) {
		parked, err := s.hold(ctx, c, payload, preview, m, carrying)
		if err != nil || parked != nil {
			return parked, err
		}
	}
	if err := s.stillAsked(ctx); err != nil {
		return nil, err
	}
	c.passed = true
	return nil, nil
}

// untouchable refuses a call that touches the approval channel. It returns the
// chat with the bot that takes part, if one does and it matters.
func (s *Service) untouchable(ctx context.Context, c *call) (bot string, err error) {
	if c.op.Target == noTarget || c.op.host {
		return "", nil // the owner's own line, and what only reads the chat
	}
	if c.bot != "" {
		if bot, err = s.botChat(ctx, c); err != nil {
			return "", err
		}
	}
	if c.op.Target != chatTarget || len(c.touched) == 0 {
		chat := ""
		if c.op.Target == chatTarget {
			chat = c.target
		}
		if err := s.reserved(ctx, c.a, chat, nil, 0); err != nil {
			return "", err
		}
	}
	for _, t := range c.touched {
		if err := s.reserved(ctx, c.a, t.chat, t.messages, t.replyTo); err != nil {
			return "", err
		}
	}
	return bot, nil
}

// botChat is the chat with the bot of a call, refused if it is one of the
// service's own. "" means that nobody needs to know: there are none, and the
// owner named no chats where writes wait.
func (s *Service) botChat(ctx context.Context, c *call) (string, error) {
	named := c.op.Target == botTarget && slices.Contains(c.g.Approve, c.op.Class) && len(c.g.ApproveChats) > 0
	if len(s.OwnerBots)+len(s.ApprovalBots) == 0 && !named {
		return "", nil
	}
	return s.reservedBot(ctx, c.a, c.bot)
}

// waits reports whether the owner wants to be asked about a write: its class is
// on the access's list, and its chat on the list of chats if there is one.
// What concerns the account as a whole is in no chat, and always waits.
func (s *Service) waits(c *call, bot string) bool {
	if c.op.Class == "" || !slices.Contains(c.g.Approve, c.op.Class) {
		return false
	}
	switch {
	case len(c.g.ApproveChats) == 0:
		return true
	case c.op.Target == chatTarget:
		return slices.Contains(c.g.ApproveChats, c.target)
	case c.op.Target == botTarget:
		return slices.Contains(c.g.ApproveChats, bot)
	}
	return true
}

// hold keeps a write for the owner and posts its card. For one that is being
// carried out it returns nil if it is what was approved, and errChanged if it
// is not: that never asks a second time.
func (s *Service) hold(ctx context.Context, c *call, payload any, preview string, m approved, carrying bool) (*Parked, error) {
	digest := func(marks []fileMark) string {
		_, d := canonicalAction(c.what, c.a, c.target, struct {
			Fields any
			Files  []fileMark
		}{payload, marks})
		return d
	}
	if carrying {
		marks, err := markFiles(ctx, c.files)
		if err != nil {
			return nil, err
		}
		c.marks = marks
		if digest(marks) != m.PayloadHash {
			return nil, errChanged
		}
		return nil, nil
	}
	// The approval belongs to the caller's credential and to all that its
	// access allows, also when this request works with less of it.
	p, _ := PrincipalFrom(ctx)
	if p.Credential == "" {
		return nil, ErrForbidden
	}
	card, owner, err := s.asks(ctx, c.a)
	if err != nil {
		return nil, err
	}
	marks, stage, err := s.stage(ctx, c.files)
	if err != nil {
		return nil, err
	}
	defer stage.drop() // unless the request kept it
	fields, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(held{Fields: fields, Files: marks, Shown: preview + showFiles(marks)})
	if err != nil {
		return nil, err
	}
	grant, err := json.Marshal(p.narrowed(c.a))
	if err != nil {
		return nil, err
	}
	window := s.ApprovalWindow
	if window <= 0 {
		window = 10 * time.Minute
	}
	// The same write asked again while it waits waits for the same card.
	r, made, ended, err := s.Approvals.Ask(ctx, approval.Request{Tenant: c.a.Tenant, Account: c.a.User, Caller: c.g.Name, Action: c.what, Chat: c.target,
		Payload: string(raw), PayloadHash: digest(marks), Grant: string(grant), Expires: s.Now().Add(window).UTC().Truncate(time.Second),
		Credential: p.Credential, GrantDigest: GrantDigest(p.Grant)})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if ended != nil {
		s.closeUnanswered(ctx, *ended)
	}
	if !made {
		return &Parked{ID: r.ID, Expires: r.Expires}, nil
	}
	if err := stage.keep(r.ID); err != nil {
		if _, derr := s.Approvals.Drop(context.WithoutCancel(ctx), r.ID); derr != nil {
			s.note("approval: ending a request without its files", derr, "approval", r.ID)
		}
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if err := s.postCard(ctx, r, card, owner, approvalCard(r, preview+showFiles(marks))); err != nil {
		s.unstage(r.ID)
		return nil, err
	}
	s.audit("approval requested", c.g, c.a, nil, "chat", c.target, "action", r.ID)
	return &Parked{ID: r.ID, Expires: r.Expires}, nil
}

// narrowed is the whole access with only this account, which is all that a
// write needs: how it is carried out, and no wider than it was asked.
func (p Principal) narrowed(a engine.Account) Grant {
	g := p.Grant
	g.Accounts = []string{a.User}
	return g
}

// asks is who asks the owner about an account's writes, and where: the approval
// bot of its tenant, or the account itself in its Saved Messages.
func (s *Service) asks(ctx context.Context, a engine.Account) (card engine.Account, owner string, err error) {
	bot, hasBot := s.ApprovalBots[a.Tenant]
	switch {
	case s.Approvals == nil:
		return card, "", fmt.Errorf("%w: this write needs the owner's approval, and approvals are not set up", ErrUnsupported)
	case s.ApprovalsInSaved && !s.Bots[a]:
		if owner = s.ownChat(ctx, a); owner == "" {
			return card, "", fmt.Errorf("%w: this write needs approval in Saved Messages, which cannot be reached now", engine.ErrUnavailable)
		}
		return a, owner, nil
	case !hasBot || s.BotWriter == nil || s.BotStore == nil:
		return card, "", fmt.Errorf("%w: this write needs the owner's approval, and no approval bot is running", ErrUnsupported)
	}
	owner, ok, err := s.BotStore.Owner(ctx, bot)
	if err == nil && !ok {
		err = fmt.Errorf("%w: this write needs approval, but the approval bot %s has no paired owner", ErrUnsupported, bot.User)
	}
	return bot, owner, err
}

// carryOut runs an approved request as its caller asked for it, with what the
// access allows now and no more accounts than it was asked with.
func (s *Service) carryOut(ctx context.Context, asked Grant, r approval.Request) (any, error) {
	op, err := lookup(r.Action)
	if err != nil || op.Carry == nil {
		return nil, errChanged // an operation of another build
	}
	now, err := standing(ctx, s.Authority, r.Tenant, r.Credential, r.GrantDigest)
	if err != nil {
		if errors.Is(err, errUnchecked) {
			s.logWarn("access not checked", "err", err)
		}
		return nil, err
	}
	now.Accounts = slices.DeleteFunc(slices.Clone(now.Accounts), func(a string) bool { return !slices.Contains(asked.Accounts, a) })
	// What names on its lists stand for is not known after a restart.
	s.ResolveLists(ctx, now, r.Account)
	return op.Carry(s, ctx, Principal{Tenant: r.Tenant, Access: now.Name, Credential: r.Credential, Expires: now.Expires, Grant: now}, r)
}

// How much of a request a card shows, in UTF-16 units of Telegram's 4096.
const (
	maxShown = 3000
	maxField = 1000
)

// cut shortens a text for a person, and says so.
func cut(text string, most int) string {
	if units(text) <= most {
		return text
	}
	n, kept := 0, 0
	runes := []rune(text)
	for kept < len(runes) && n+utf16.RuneLen(runes[kept]) <= most {
		n += max(1, utf16.RuneLen(runes[kept]))
		kept++
	}
	return string(runes[:kept]) + fmt.Sprintf("…\n[shortened: %d of %d characters are not shown]", len(runes)-kept, len(runes))
}

func approvalCard(r approval.Request, preview string) string {
	where := ""
	if r.Chat != "" {
		where = " in " + r.Chat
	}
	return fmt.Sprintf("🔐 Approval needed\nAccess: %s · account %s\nAction: %s%s\n\n%s\n\nExpires %s UTC · id %s",
		r.Caller, r.Account, r.Action, where, cut(preview, maxShown), r.Expires.UTC().Format("15:04"), r.ID)
}

// shown lists every field of a request that is set, one a line: the short ones
// first, so that a long one cannot push them off the card.
func shown(v any) string {
	var short, long []string
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		for i := range v.NumField() {
			f, field := v.Type().Field(i), v.Field(i)
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			_ = opts
			if !f.IsExported() && !f.Anonymous || name == "-" || field.IsZero() {
				continue
			}
			if f.Anonymous && field.Kind() == reflect.Struct {
				walk(field)
				continue
			}
			if name == "" {
				name = strings.ToLower(f.Name)
			}
			text := showValue(field.Interface())
			if text == "" {
				continue
			}
			if units(text) > 200 {
				long = append(long, name+": "+cut(text, maxField))
			} else {
				short = append(short, name+": "+text)
			}
		}
	}
	walk(reflect.ValueOf(v))
	return strings.Join(append(short, long...), "\n")
}

func showValue(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case time.Time:
		return v.UTC().Format("2006-01-02 15:04 UTC")
	case []string:
		return strings.Join(v, ", ")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "[cannot be shown]"
	}
	return string(raw)
}

// isChanged reports whether carrying a request out found something else than
// what was approved.
func isChanged(err error) bool { return errors.Is(err, errChanged) }
