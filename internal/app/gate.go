package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

type approvedKey struct{}

// approved marks the carrying out of a request: whatever runs under it has to
// be exactly what was approved.
type approved struct {
	approval.Request
	held heldWrite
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

func isCarrying(ctx context.Context) bool {
	_, carrying := approvedFrom(ctx)
	return carrying
}

// heldWrite is what an approval keeps of a write.
type heldWrite struct {
	// Fields and Files are compared when it is carried out. Shown is what the
	// owner was shown.
	Fields       json.RawMessage `json:"fields"`
	Files        []fileMark      `json:"files,omitempty"`
	Shown        string          `json:"shown"`
	OwnerContext string          `json:"owner_context,omitempty"` // never shown to the client
}

func heldOf(r approval.Request) (h heldWrite, err error) {
	if json.Unmarshal([]byte(r.Payload), &h) != nil || len(h.Fields) == 0 {
		return heldWrite{}, errChanged // kept by a build that had another form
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
	if err := c.numbers(); err != nil {
		return nil, err
	}
	bot, err := s.untouchable(ctx, c)
	if err != nil {
		return nil, err
	}
	m, carrying := approvedFrom(ctx)
	held, err := s.held(ctx, c, bot)
	if err != nil {
		return nil, err
	}
	if held {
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

// entry is how the journal knows a write: by the caller's key, and by all that
// makes it another request than the next. The files that go with it are added.
type entry struct {
	kind, key string
	fields    any
}

// held reports whether a write goes by the owner: it waits for them, or it is
// being carried out for them. A request whose key has its outcome in the
// journal does not: the journal answers it, and nothing is done again.
func (s *Service) held(ctx context.Context, c *call, bot string) (bool, error) {
	if _, carrying := approvedFrom(ctx); carrying {
		return true, nil
	}
	if !s.waits(c, bot) {
		return false, nil
	}
	if c.entry.key == "" || s.Actions == nil {
		return true, nil
	}
	over, err := s.Actions.Over(ctx, journal.New{Tenant: c.a.Tenant, Account: c.a.User, Caller: c.g.Name, Key: c.entry.key,
		Kind: c.entry.kind, Bot: c.target}, func() ([]byte, error) { return c.request(ctx) })
	switch {
	case errors.Is(err, jobs.ErrKeyReused):
		return false, err // before the owner is asked for it
	case err != nil:
		return false, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	c.onlyTold = over
	return !over, nil
}

// goesByOwner is held for a write that looks something up for the owner first.
func (s *Service) goesByOwner(ctx context.Context, c *call) (bool, error) {
	bot, err := s.untouchable(ctx, c)
	if err != nil {
		return false, err
	}
	return s.held(ctx, c, bot)
}

// request is a write in the one form that the journal compares.
func (c *call) request(ctx context.Context) ([]byte, error) {
	if len(c.files) > 0 && c.marks == nil {
		marks, err := markFiles(ctx, c.files)
		if err != nil {
			return nil, err
		}
		c.marks = marks
	}
	raw, _ := canonicalAction(c.what, c.a, c.target, struct {
		Fields any
		Files  []fileMark
	}{c.entry.fields, c.marks})
	return raw, nil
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
	p, _ := policy.PrincipalFrom(ctx)
	if p.Credential == "" {
		return nil, policy.ErrForbidden
	}
	card, owner, err := s.asks(ctx, c.a)
	if err != nil {
		return nil, err
	}
	fields, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	window := s.ApprovalWindow
	if window <= 0 {
		window = 10 * time.Minute
	}
	expires := s.Now().Add(window)
	if !c.sendAt.IsZero() {
		// Approved at the last moment, it still has to be in time.
		if last := c.sendAt.Add(-minAhead); last.Before(expires) {
			expires = last
		}
		if expires.Sub(s.Now()) < leastWindow {
			return nil, bad("send_at", "is too soon: the owner has to approve it a minute before. Give at least two minutes")
		}
	}
	// Nothing is copied for a request that cannot wait.
	if parked, err := s.room(ctx, c, p.Credential, fields, digest); err != nil || parked != nil {
		return parked, err
	}
	marks, stage, err := s.stage(ctx, c.files)
	if err != nil {
		return nil, err
	}
	defer stage.drop() // unless the request kept it
	// The owner may know what the access may not read: the question that goes
	// to its own client leaves that out.
	around, told := s.surroundings(ctx, c, s.sees(c, card, owner)), ""
	if c.readsAll() {
		told, around = around, ""
	}
	// One access posts one card at a time, so that the cards of another do not
	// stand behind many of it.
	release, err := s.posting.take(ctx, p.Credential)
	if err != nil {
		return nil, fmt.Errorf("%w: the access's other requests are still being put to the owner: %w", engine.ErrNotSent, err)
	}
	defer release()
	raw, err := json.Marshal(heldWrite{Fields: fields, Files: marks, Shown: told + preview + showFiles(marks), OwnerContext: around})
	if err != nil {
		return nil, err
	}
	grant, err := json.Marshal(p.Narrowed(c.a))
	if err != nil {
		return nil, err
	}
	if n, err := s.Approvals.CountWaiting(ctx, p.Credential); err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	} else if n >= MaxWaiting {
		if parked, err := s.room(ctx, c, p.Credential, fields, digest); err != nil || parked != nil {
			return parked, err
		}
	}
	// The same write asked again while it waits waits for the same card.
	r, made, ended, err := s.Approvals.Ask(ctx, approval.Request{Tenant: c.a.Tenant, Account: c.a.User, Caller: c.g.Name, Action: c.what, Chat: c.target,
		Payload: string(raw), PayloadHash: digest(marks), Grant: string(grant), Expires: expires.UTC().Truncate(time.Second),
		Credential: p.Credential, GrantDigest: policy.GrantDigest(p.Grant)})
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
	if err := s.postCard(ctx, r, card, owner); err != nil {
		s.unstage(r.ID)
		return nil, err
	}
	s.audit("approval requested", c.g, c.a, nil, "chat", c.target, "action", r.ID)
	return &Parked{ID: r.ID, Expires: r.Expires}, nil
}

// MaxWaiting is how many requests of one access can wait for the owner. More
// would bury what matters, and keep the files of all of them.
const MaxWaiting = 20

// maxStaged is how many bytes of files can wait at a time, for all accesses: one
// file of the largest size that Telegram takes, and some.
const maxStaged = 6 << 30

// leastWindow is the least time that the owner is given to answer.
const leastWindow = 30 * time.Second

// errWaiting means that a request cannot wait beside those that do.
var errWaiting = errors.New("app: too much waits for the owner")

// room refuses a request if too many of its access wait, or too many files,
// unless it is one that waits already, which it returns. Nothing was copied.
func (s *Service) room(ctx context.Context, c *call, credential string, fields []byte, digest func([]fileMark) string) (*Parked, error) {
	n, err := s.Approvals.CountWaiting(ctx, credential)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	var size int64
	for _, f := range c.files {
		size += f.Size
	}
	full := size > 0 && s.stagedBytes()+size > maxStaged
	if n < MaxWaiting && !full {
		return nil, nil
	}
	waiting, err := s.Approvals.Waiting(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	for _, r := range waiting {
		h, err := heldOf(r)
		if err != nil || r.Credential != credential || r.Action != c.what || r.Chat != c.target || !bytes.Equal(h.Fields, fields) || !s.Now().Before(r.Expires) {
			continue
		}
		marks, err := markFiles(ctx, c.files)
		if err != nil {
			return nil, err
		}
		if digest(marks) == r.PayloadHash {
			return &Parked{ID: r.ID, Expires: r.Expires}, nil
		}
	}
	if full {
		return nil, fmt.Errorf("%w: the files that wait for the owner's approval take %d MB, and no more than %d MB can wait", errWaiting, s.stagedBytes()>>20, int64(maxStaged)>>20)
	}
	return nil, fmt.Errorf("%w: %d requests of this access wait for the owner's approval already, the most there can be", errWaiting, n)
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
func (s *Service) carryOut(ctx context.Context, asked policy.Grant, r approval.Request) (any, error) {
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
	return op.Carry(s, ctx, policy.Principal{Tenant: r.Tenant, Access: now.Name, Credential: r.Credential, Expires: now.Expires, Grant: now}, r)
}

// How much of a request a card shows, in UTF-16 units of Telegram's 4096.
const (
	maxShown = 3000
	maxField = 1000
	// What stands where something is left out.
	cutMark  = "[shortened: "
	linkMark = "which are not shown here]"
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
	return string(runes[:kept]) + "…\n" + fmt.Sprintf(cutMark+"%d of %d characters are not shown]", len(runes)-kept, len(runes))
}

// preview is what a person sees of a request before deciding, with a warning
// when that is not all of it.
func preview(text string) string {
	text = cut(text, maxShown)
	if strings.Contains(text, cutMark) || strings.Contains(text, linkMark) {
		text += "\n\n⚠️ You do not see all of it here. Approving does all of it."
	}
	return text
}

func approvalBody(r approval.Request) format.Part {
	h, _ := heldOf(r)
	// The heading says who wants what, unless the action has no words there.
	head := "Account: " + r.Account
	if r.Chat != "" {
		head += "\nChat: " + r.Chat
	}
	if approvalActions[r.Action] == "" {
		head += "\nAction: " + r.Action
	}
	return format.Part{Text: fmt.Sprintf("%s\n\n%s\n\nUntil %s · id %s", head,
		preview(h.OwnerContext+h.Shown), r.Expires.Local().Format("15:04"), r.ID)}
}

// isChanged reports whether carrying a request out found something else than
// what was approved.
func isChanged(err error) bool { return errors.Is(err, errChanged) }
