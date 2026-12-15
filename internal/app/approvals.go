package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

// PendingApproval is the state of a write that waits for the owner.
const PendingApproval = "pending_approval"

// cardTime bounds posting a card, the wait for its turn included.
const cardTime = 20 * time.Second

var approvalActions = map[string]string{
	"chat send": "send a message", "chat edit": "edit a message",
	"chat delete": "delete messages", "chat forward": "forward messages",
	"chat send file": "send a file", "album send": "send an album",
	"poll send": "send a poll", "table send": "send a table",
	"inline send": "send an inline result", "bot start": "start a bot",
	"scheduled send now": "send scheduled messages now", "scheduled delete": "delete scheduled messages",
	"message pin": "change a pinned message", "unpin all": "unpin all messages",
	"poll close": "close a poll", "poll vote": "change a vote",
	"chat react": "change a reaction", "bot press": "press a bot button",
	"join": "join a channel", "join decide": "answer a join request", "chat leave": "leave a chat",
}

// postCard sends a request's card to the owner and puts on record where it is.
// Until that is done nobody knows the card, so in Saved Messages no agent's
// write gets in between. A card that cannot be put on record is taken back,
// and its request ends: the owner is never asked about it.
func (s *Service) postCard(ctx context.Context, r approval.Request, card engine.Account, owner string) (err error) {
	title := r.Caller + " asks for approval"
	if action := approvalActions[r.Action]; action != "" {
		title = r.Caller + " wants to " + action
	}
	pending := headed("🔐", title, "", approvalBody(r))
	// A caller that goes away does not leave a card that nobody knows.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cardTime)
	defer cancel()
	msgID := 0
	defer func() {
		if err == nil {
			return
		}
		err = fmt.Errorf("%w: the approval card could not be sent: %w", engine.ErrNotSent, err)
		// The time for the card can be over by now.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cardTime)
		defer cancel()
		if _, derr := s.Approvals.Drop(ctx, r.ID); derr != nil {
			s.note("approval: ending a request without a card", derr, "approval", r.ID)
		}
		if msgID == 0 {
			return
		}
		writer := chatWriter(s.Chats)
		if card == s.ApprovalBots[r.Tenant] {
			writer = s.BotWriter
		}
		if derr := writer.DeleteMessages(ctx, card, owner, []int{msgID}); derr != nil {
			s.note("approval: taking back a card", derr, "approval", r.ID)
		}
	}()
	user, _ := userID(owner)
	release, err := s.saved.take(ctx, user)
	if err != nil {
		return err
	}
	defer release()
	if card == s.ApprovalBots[r.Tenant] {
		msgID, err = s.BotWriter.SendTo(ctx, card, owner, cardRandomID(r.ID), pending.Text, engine.SendOptions{Entities: pending.Entities, Buttons: [][]engine.OutButton{{
			{Text: "✅ Approve", Data: engine.ApprovalPrefix + "y:" + r.ID + ":" + r.Nonce},
			{Text: "❌ Deny", Data: engine.ApprovalPrefix + "n:" + r.ID + ":" + r.Nonce},
		}}})
	} else {
		msgID, err = s.Chats.SendTo(ctx, card, owner, cardRandomID(r.ID), pending.Text+"\n\nReply to this message with ok to approve or no to deny.", engine.SendOptions{Entities: pending.Entities})
	}
	if err != nil {
		return err
	}
	now, err := s.Approvals.Card(ctx, r.ID, card.User, owner, msgID)
	if err != nil {
		return err
	}
	if now.State == approval.Failed && now.Reason == approval.AccessEnded {
		s.editCard(ctx, now, cardOf(now)) // the same was asked anew while the card went out
	}
	return nil
}

func cardRandomID(id string) int64 {
	sum := sha256.Sum256([]byte("card:" + id))
	return int64(binary.BigEndian.Uint64(sum[:8]) &^ (1 << 63))
}

// HandlePress takes a press of a button on one of the service's own cards: an
// approval card, which the approval bot shows, or a consent card, which the
// owner bot shows. Only a press by the person paired with the bot that shows it
// counts. A wrong nonce, or a request that is decided already, changes nothing. An
// error means that the press was not taken, because the service stops.
func (s *Service) HandlePress(ctx context.Context, bot engine.Account, p botstore.Press) error {
	// The owner's decision and what it starts are one write.
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return err
	}
	defer end()
	data, ok := strings.CutPrefix(p.Data, engine.ApprovalPrefix)
	if !ok || s.BotStore == nil || s.BotWriter == nil {
		return nil
	}
	parts := strings.Split(data, ":")
	approves := len(parts) == 3 && (parts[0] == "y" || parts[0] == "n")
	switch {
	case approves && s.Approvals != nil && bot == s.ApprovalBots[bot.Tenant]:
	case !approves && bot == s.OwnerBots[bot.Tenant]:
	default:
		return nil
	}
	owner, paired, err := s.BotStore.Owner(ctx, bot)
	if err != nil {
		return err
	}
	if !paired || p.FromID != owner {
		s.logWarn("press on a card ignored: not the owner", "from", p.FromID)
		return nil
	}
	if !approves {
		s.consentPress(ctx, bot, owner, p, parts)
		return nil
	}
	r, err := s.Approvals.Get(ctx, parts[1])
	if err != nil && !errors.Is(err, approval.ErrNotFound) {
		s.answerLost(ctx, bot, owner, err)
		return nil
	}
	if err != nil || r.Tenant != bot.Tenant || subtle.ConstantTimeCompare([]byte(r.Nonce), []byte(parts[2])) != 1 {
		s.logWarn("approval press ignored: unknown request or nonce", "approval", parts[1])
		return nil
	}
	noCard := r.CardMessage == 0
	if noCard {
		// The card is not on record, or not yet: this is it.
		r.CardAccount, r.CardChat, r.CardMessage = bot.User, owner, p.Message
	}
	if r.State != approval.Pending {
		if r.Reason == approval.AskedAgain || noCard && r.State == approval.Failed {
			s.editCard(ctx, r, cardOf(r)) // nobody told the owner yet
		}
		return nil
	}
	carry, err := s.decide(ctx, r, parts[0] == "y", p.At)
	if err != nil {
		s.answerLost(ctx, bot, owner, err)
		return nil
	}
	carry(ctx)
	return nil
}

// answerLost tells the owner that a press had no effect because of a fault. The
// card stays as it is, so that they can press again.
func (s *Service) answerLost(ctx context.Context, bot engine.Account, owner string, cause error) {
	s.note("a press on a card was not recorded", cause)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.BotWriter.SendTo(ctx, bot, owner, randomID(), "⚠️ Your answer could not be saved, so nothing was done. Press the button again.", engine.SendOptions{}); err != nil {
		s.logWarn("the owner was not told", "err", err)
	}
}

// lateReply is how long after the end of a request an answer is read that was
// written in time: the sweep looks for them only now and then.
const lateReply = time.Minute

// inTime is the time that counts for an answer written at at, or now without
// one.
func (s *Service) inTime(r approval.Request, at time.Time) time.Time {
	now := s.Now()
	if !at.IsZero() && at.Before(now) && now.Before(r.Expires.Add(lateReply)) {
		return at
	}
	return now
}

// decide records the owner's answer to a request, written at at if that is
// known, if this call is the one that decides it: of several at once, and of an
// answer and the end of its time, the store lets one through. An error means that
// the answer was not recorded: the request still waits. The caller runs carry,
// which does what was approved and can take long.
func (s *Service) decide(ctx context.Context, r approval.Request, yes bool, at time.Time) (carry func(ctx context.Context), err error) {
	nothing := func(context.Context) {}
	var g policy.Grant
	if err := json.Unmarshal([]byte(r.Grant), &g); err != nil {
		return nil, err
	}
	a := engine.Account{Tenant: r.Tenant, User: r.Account}
	if !yes {
		done, err := s.Approvals.DenyAt(ctx, r.ID, s.inTime(r, at))
		if err != nil {
			return nil, err
		}
		if !done {
			return nothing, s.expire(ctx, r) // decided by another answer, or too late
		}
		s.audit("approval denied", g, a, policy.ErrForbidden, "chat", r.Chat, "action", r.ID)
		s.unstage(r.ID)
		s.editCard(ctx, r, "❌ Denied\nNothing was done.")
		return nothing, nil
	}
	// The sweep leaves it alone from here on.
	if _, busy := s.atWork.LoadOrStore(r.ID, true); busy {
		return nothing, nil
	}
	now, done, err := s.Approvals.ApproveAt(ctx, r.ID, s.inTime(r, at))
	if err != nil || !done {
		s.atWork.Delete(r.ID)
		if err != nil {
			return nil, err
		}
		return nothing, s.expire(ctx, r)
	}
	if now.CardMessage == 0 {
		now.CardAccount, now.CardChat, now.CardMessage = r.CardAccount, r.CardChat, r.CardMessage
	}
	return func(ctx context.Context) {
		defer s.atWork.Delete(r.ID)
		s.carryOutApproved(ctx, g, a, now, &run{})
	}, nil
}

// besideTime is how long the sweep waits for an approved write before it goes
// on without it.
var besideTime = 5 * time.Second

// beside carries out an approved write for the sweep, which does not stand still
// for one that takes long, such as a large file.
func (s *Service) beside(ctx context.Context, carry func(ctx context.Context)) {
	s.aside(ctx, carry, besideTime)
}

// aside carries out an approved write and waits for its end, at most for wait.
// When the service stops nothing more is begun: the next one comes back to it.
func (s *Service) aside(ctx context.Context, carry func(ctx context.Context), wait time.Duration) {
	done := make(chan struct{})
	if err := s.Work.GoWrite(ctx, "approved write", func(ctx context.Context) {
		defer close(done)
		carry(ctx)
	}); err != nil {
		return
	}
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// timeFor is how long carrying out a request may take. A flood wait longer than
// that comes back as an error instead of a silent wait, like in any agent's call.
// Files need the time to be read and to go up, at the least speed that is taken
// for a connection that works.
func timeFor(h heldWrite) time.Duration {
	if len(h.Files) == 0 {
		return carryOutTime
	}
	var size int64
	for _, f := range h.Files {
		size += f.Size
	}
	return fileTime + time.Duration(size/leastSpeed)*time.Second
}

const (
	fileTime   = 5 * time.Minute
	leastSpeed = 256 << 10 // bytes a second
)

// carryOutApproved does what was approved and tells the owner what came of it.
// after says how far it had come when the service stopped.
func (s *Service) carryOutApproved(ctx context.Context, g policy.Grant, a engine.Account, r approval.Request, after *run) {
	h, unread := heldOf(r)
	now, cancel := context.WithTimeout(context.WithValue(ctx, approvedKey{}, approved{r, h, after}), timeFor(h))
	defer cancel()
	var result any
	err := s.stillAsked(now)
	if err == nil {
		err = unread
	}
	if err == nil {
		// Sending can wait for the account to connect: say so at once.
		s.editCard(ctx, r, "⏳ Approved, carrying it out…")
		result, err = s.carryOut(now, g, r) // which looks again right before it acts
	}
	if ctx.Err() != nil && (err != nil || isUncertain(result)) {
		return // the service stops. The next one comes back to it.
	}
	s.conclude(ctx, g, a, r, s.outcome(ctx, r, after, result, err))
}

// ending is how an approved request ended.
type ending struct {
	state, reason string
	result        any
	card          string
	audited       error
}

// outcome tells what came of carrying a request out. What may have happened is
// never called a failure.
func (s *Service) outcome(ctx context.Context, r approval.Request, at *run, result any, err error) ending {
	at.mu.Lock()
	begun, action := at.begun, at.action
	at.mu.Unlock()
	var part *PartlySent
	if err != nil && !errors.As(err, &part) && begun {
		if action != "" {
			// What stopped it now is not the whole story: the journal has it.
			if e, some := s.settled(ctx, action); some {
				return e
			}
		} else if !notApplied(err) {
			s.note("approval: outcome unknown", err, "approval", r.ID)
			return uncertainEnding(nil)
		}
	}
	switch {
	case part != nil:
		return partlyEnding(result, part)
	case errors.Is(err, policy.ErrAccessEnded):
		return ending{approval.Failed, approval.AccessEnded, nil, "🚫 Nothing was done\n" + whyEnded(r.Credential) + ".", err}
	case isChanged(err):
		return ending{approval.Failed, approval.Changed, nil, "🚫 Nothing was done\nThe request changed after approval. The agent can ask again.", err}
	case errors.Is(err, errUnchecked):
		return ending{approval.Failed, Code(err), nil, "⚠️ Approved, but nothing was sent\nAccess could not be checked. The agent can ask again.", err}
	case err != nil:
		p := Explain(err)
		card := "⚠️ Approved, but it failed\n" + p.Code + ". Nothing was done."
		if p.RetryAfter > 0 {
			card = fmt.Sprintf("⚠️ Nothing was sent\nYou approved it, but Telegram asked to wait %d s. The agent can ask again later.", p.RetryAfter)
		}
		return ending{approval.Failed, p.Code, nil, card, nil}
	case isUncertain(result):
		return uncertainEnding(result)
	}
	if res, ok := result.(AdminResult); ok && res.State == AdminPartly {
		return ending{approval.PartlyDone, AdminPartly, res, "⚠️ Approved, but only partly done\n" + res.Note + ".", nil}
	}
	return ending{approval.Done, "", result, "✅ Approved and done" + doneWhere(result), nil}
}

func uncertainEnding(result any) ending {
	card := "⚠️ Approved, but uncertain\nTelegram did not say whether it was done. Look before it is asked for again."
	if res, ok := result.(ActionResult); ok && len(res.MessageIDs) > 0 && res.Parts > 0 {
		card = fmt.Sprintf("⚠️ Approved, but uncertain\n%d of %d messages were sent, and Telegram did not say whether the next one was. Look in the chat before it is asked for again.", len(res.MessageIDs), res.Parts)
	}
	return ending{approval.Uncertain, ActionUncertain, result, card, nil}
}

func partlyEnding(result any, part *PartlySent) ending {
	return ending{approval.PartlySent, Code(part.Err), result, "⚠️ Approved, but only partly sent\n" + part.count() + ", because " + part.why() + ". The agent can ask for the rest with the same request.", part}
}

// settled is how the journal's action of a request stands, for a request that
// is not under way. some is false while nothing happened, also if it was
// refused.
func (s *Service) settled(ctx context.Context, action string) (e ending, some bool) {
	act, parts, err := s.Actions.Look(ctx, action)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.note("approval: reading its action", err, "action", action)
		}
		return uncertainEnding(nil), true
	}
	var res ActionResult
	_ = json.Unmarshal(act.Result, &res)
	res.ActionID = act.ID
	switch {
	case act.State == journal.Refused || act.Attempted.IsZero():
		return ending{}, false
	case act.State == journal.Done:
		return ending{approval.Done, "", res, "✅ Approved and done" + doneWhere(res), nil}, true
	}
	res.tell(parts)
	if act.State == journal.Reserved && !slices.ContainsFunc(parts, func(p journal.Part) bool { return p.State == journal.Attempted }) {
		res.State = ActionPartly
		return partlyEnding(res, &PartlySent{Sent: arrived(parts), Total: len(parts), Err: errStopped}), true
	}
	res.State = ActionUncertain
	return uncertainEnding(res), true
}

// conclude records how an approved request ended, and says it on the card. The
// first end stands.
func (s *Service) conclude(ctx context.Context, g policy.Grant, a engine.Account, r approval.Request, e ending) {
	ctx = context.WithoutCancel(ctx)
	defer s.unstage(r.ID)
	raw := []byte{}
	if e.result != nil {
		raw, _ = json.Marshal(e.result)
	}
	s.audit("approval approved", g, a, e.audited, "chat", r.Chat, "action", r.ID)
	if done, err := s.Approvals.Finish(ctx, r.ID, e.state, string(raw), e.reason); err != nil {
		s.note("approval: recording the outcome", err, "approval", r.ID)
	} else if !done {
		return // ended meanwhile, and the card says so
	}
	s.editCard(ctx, r, e.card)
}

// resume comes back to a request that was approved before the service stopped.
// What was not begun is carried out, if there is still time. A send of the
// journal goes on where it was, under its own identifiers. Of anything else
// that was begun nobody knows what came of it, so it is not done again.
func (s *Service) resume(ctx context.Context, r approval.Request) {
	if _, busy := s.atWork.LoadOrStore(r.ID, true); busy {
		return
	}
	defer s.atWork.Delete(r.ID)
	r, err := s.Approvals.Get(ctx, r.ID) // it can have ended since it was listed
	if err != nil || r.State != approval.Approved && r.State != approval.CarryingOut {
		return
	}
	var g policy.Grant
	if err := json.Unmarshal([]byte(r.Grant), &g); err != nil {
		s.note("approval: its access cannot be read", err, "approval", r.ID)
	}
	a := engine.Account{Tenant: r.Tenant, User: r.Account}
	at := &run{begun: r.State == approval.CarryingOut, action: r.ActionID}
	if at.begun {
		act, parts, err := s.Actions.Look(ctx, at.action)
		switch {
		case errors.Is(err, sql.ErrNoRows): // not a write of the journal
			s.conclude(ctx, g, a, r, uncertainEnding(nil))
			return
		case err != nil:
			s.note("approval: reading its action", err, "approval", r.ID)
			return // the next sweep looks again
		case act.State == journal.Refused:
			s.conclude(ctx, g, a, r, ending{approval.Failed, "interrupted", nil, "⚠️ Approved, but refused\nThe service stopped before it could say why. Nothing was done. The agent can ask again.", nil})
			return
		case act.State != journal.Reserved || act.Kind == "press" && !act.Attempted.IsZero():
			e, _ := s.settled(ctx, at.action)
			s.conclude(ctx, g, a, r, e)
			return
		}
		at.begun = slices.ContainsFunc(parts, func(p journal.Part) bool { return p.State != journal.Planned })
	}
	if !at.begun && !s.Now().Before(r.Expires) {
		s.conclude(ctx, g, a, r, ending{approval.Expired, "not begun in time", nil, "⌛ Expired\nYou approved it, but the service stopped before it began. Nothing was done.", nil})
		return
	}
	s.carryOutApproved(ctx, g, a, r, at)
}

// isUncertain reports whether nobody knows if what was approved was done.
func isUncertain(result any) bool {
	switch res := result.(type) {
	case ActionResult:
		return res.State == ActionUncertain
	case JoinResult:
		return res.State == JoinUncertain
	case AdminResult:
		return res.State == ActionUncertain
	}
	return false
}

// stillAsked is the last look before a call acts, and before each part of one
// that acts several times. The access that asked has to stand: the one an
// approval belongs to, or the caller's own, which was let in by its token but
// may have waited since for a connection, an upload or a pause.
func (s *Service) stillAsked(ctx context.Context) (err error) {
	// Also at the end of a wait that the caller, or the service, cut short.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if r, ok := ctx.Value(approvedKey{}).(approved); ok {
		err = stands(ctx, s.Authority, r.Tenant, r.Credential, r.GrantDigest)
	} else if p, ok := policy.PrincipalFrom(ctx); ok {
		err = stands(ctx, s.Authority, p.Tenant, p.Credential, policy.GrantDigest(p.Grant))
	}
	if errors.Is(err, errUnchecked) {
		s.logWarn("access not checked", "err", err)
	}
	return err
}

func (s *Service) editCard(ctx context.Context, r approval.Request, outcome string) {
	if r.CardMessage == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	line, detail, _ := strings.Cut(outcome, "\n")
	icon, title, _ := strings.Cut(line, " ")
	body := approvalBody(r)
	if detail != "" {
		body.Text = detail + "\n\n" + body.Text
	}
	done := headed(icon, title, " "+s.now().Local().Format("15:04"), body)
	card := engine.Account{Tenant: r.Tenant, User: r.CardAccount}
	var err error
	if s.botCard(r) {
		err = s.BotWriter.BotEdit(ctx, card, r.CardChat, r.CardMessage, done.Text, done.Entities, nil)
	} else if editor, ok := s.Chats.(formattedEditor); ok {
		err = editor.EditFormatted(ctx, card, r.CardChat, r.CardMessage, done.Text, done.Entities)
	} else {
		err = s.Chats.EditMessage(ctx, card, r.CardChat, r.CardMessage, done.Text)
	}
	if err != nil {
		s.logWarn("approval card not updated", "approval", r.ID, "err", err)
	}
}

// expire ends a request whose time is over, unless another call did.
func (s *Service) expire(ctx context.Context, r approval.Request) error {
	// With what its card says, or not at all.
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return err
	}
	defer end()
	done, err := s.Approvals.Expire(ctx, r.ID)
	if done {
		r.State = approval.Expired
		s.closeUnanswered(ctx, r)
	}
	return err
}

// closeUnanswered records that a request ended before the owner answered, and
// says so on its card.
func (s *Service) closeUnanswered(ctx context.Context, r approval.Request) {
	s.unstage(r.ID)
	var g policy.Grant
	_ = json.Unmarshal([]byte(r.Grant), &g)
	cause := policy.ErrForbidden
	if r.Reason == approval.AccessEnded {
		cause = policy.ErrAccessEnded
	}
	s.audit("approval expired", g, engine.Account{Tenant: r.Tenant, User: r.Account}, cause, "chat", r.Chat, "action", r.ID)
	s.editCard(ctx, r, cardOf(r))
}

// cardOf is what the card of a request says that ended unanswered.
func cardOf(r approval.Request) string {
	switch {
	case r.State == approval.Expired:
		return "⌛ Expired\nNothing was done."
	case r.Reason == approval.AccessEnded:
		return "🚫 Nothing was done\nThe access that asked was revoked or changed. If it asks again, that request has a card of its own."
	case r.Reason == approval.AskedAgain:
		return "🚫 Nothing was done\nThe same was asked for again. The newest request has a card of its own."
	}
	return "🚫 Nothing was done\nThis request is not waiting any more."
}

// carryOutTime bounds carrying out an approved write without files.
const carryOutTime = 45 * time.Second

// SweepApprovals expires requests past their time, and comes back to approved
// ones that the service stopped before they ended. Run it now and then.
func (s *Service) SweepApprovals(ctx context.Context) {
	if s.Approvals == nil {
		return
	}
	if open, err := s.Approvals.Unfinished(ctx); err != nil {
		s.logWarn("approved requests not read", "err", err)
	} else {
		for _, r := range open {
			s.beside(ctx, func(ctx context.Context) { s.resume(ctx, r) })
		}
	}
	// Posting a card takes less than this, also when it has to be taken back.
	if err := s.Approvals.DropCardless(ctx, s.Now().Add(-time.Minute)); err != nil {
		s.logWarn("approvals without a card not ended", "err", err)
	}
	read := !s.ApprovalsInSaved || s.readAnswers(ctx)
	defer s.sweepStaging(ctx)
	late, err := s.Approvals.Overdue(ctx)
	if err != nil {
		s.logWarn("expired approvals not read", "err", err)
		return
	}
	for _, r := range late {
		if !read && !s.botCard(r) && s.Now().Before(r.Expires.Add(lateReply)) {
			continue // an answer may stand there
		}
		if err := s.expire(ctx, r); err != nil {
			s.logWarn("approval not expired", "approval", r.ID, "err", err)
		}
	}
}

func (s *Service) logWarn(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn(msg, args...)
	}
}

// ApprovalView is where a caller's approval stands, with what carrying it
// out gave once approved.
type ApprovalView struct {
	approval.Request
	Result json.RawMessage `json:"result,omitempty"`
}

// readWithin is how soon the sweep has read an answer in Saved Messages.
const readWithin = 15 * time.Second

// ApprovalStatus returns one of the caller's own approvals, waiting up to
// seconds for its end.
func (s *Service) ApprovalStatus(ctx context.Context, g policy.Grant, id string, seconds int) (ApprovalView, error) {
	if s.Approvals == nil {
		return ApprovalView{}, ErrUnsupported
	}
	if seconds < 0 || seconds > MaxChatWait {
		return ApprovalView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	seen, stop := s.Approvals.Hub.Subscribe(approval.Key(id))
	defer stop()
	for {
		r, err := s.Approvals.Get(ctx, id)
		if errors.Is(err, approval.ErrNotFound) || err == nil && !asked(ctx, g, r) {
			return ApprovalView{}, ErrNotFound
		}
		if err != nil {
			return ApprovalView{}, err
		}
		over := r.Expires
		if r.CardMessage != 0 && !s.botCard(r) {
			over = over.Add(readWithin) // the sweep looks for an answer first
		}
		if r.State == approval.Pending && !s.Now().Before(over) {
			if err := s.expire(ctx, r); err != nil {
				return ApprovalView{}, err
			}
			if r, err = s.Approvals.Get(ctx, id); err != nil {
				return ApprovalView{}, err
			}
		}
		if !r.Open() || !time.Now().Before(deadline) {
			v := ApprovalView{Request: r}
			if r.Result != "" {
				v.Result = json.RawMessage(r.Result)
			}
			return v, nil
		}
		var werr error
		if seen, werr = s.Approvals.Hub.Wait(ctx, approval.Key(id), seen, time.Until(deadline)); werr != nil {
			if err := engine.WaitOver(ctx); err != nil {
				return ApprovalView{}, err
			}
			return ApprovalView{Request: r}, nil
		}
	}
}

// asked reports whether the caller is the one that asked for an approval: the
// same credential, whatever its name. A request from before credentials were
// kept is nobody's.
func asked(ctx context.Context, g policy.Grant, r approval.Request) bool {
	p, _ := policy.PrincipalFrom(ctx)
	return r.Tenant == g.Tenant && r.Credential != "" && p.Credential == r.Credential
}

// doneWhere says where an approved send went, for the card.
func doneWhere(result any) string {
	res, ok := result.(ActionResult)
	if ok && !res.ScheduledFor.IsZero() {
		return fmt.Sprintf("\nScheduled in %s for %s.", res.Chat, res.ScheduledFor.Local().Format("2 Jan 15:04"))
	}
	if ok && res.MessageID != 0 {
		return fmt.Sprintf("\nSent to %s as message %d.", res.Chat, res.MessageID)
	}
	return ""
}

// Answers to a card in Saved Messages.
var (
	yesWords = map[string]bool{"ok": true, "okay": true, "yes": true, "y": true, "approve": true, "approved": true, "✅": true, "👍": true, "بله": true, "باشه": true}
	noWords  = map[string]bool{"no": true, "n": true, "deny": true, "denied": true, "❌": true, "👎": true, "نه": true, "خیر": true}
)

// botCard says a request's card was sent by a bot, not to Saved Messages.
func (s *Service) botCard(r approval.Request) bool {
	card := engine.Account{Tenant: r.Tenant, User: r.CardAccount}
	return s.BotWriter != nil && (card == s.ApprovalBots[r.Tenant] || s.Bots[card])
}

// Choice is a button of a consent card: an access that a remote client may
// get, or with no access the owner's refusal. ID is random and the only thing
// the button carries.
type Choice struct{ ID, Access string }

var (
	// ErrChoiceGone means that a choice cannot be made any more: nobody knows
	// it, its time is over, or the access is not what it was.
	ErrChoiceGone = errors.New("app: the choice is no longer offered")
	// ErrChoiceMade means that the request was answered before.
	ErrChoiceMade = errors.New("app: the request was answered already")
)

// OAuthDecider records the owner's answer to a client asking to connect: a
// choice of a tenant. It returns whether the request is approved or denied, and
// the access that the client gets.
type OAuthDecider interface {
	Decide(ctx context.Context, tenant, choice string) (status, access string, err error)
}

// AskOAuth asks the owner, through the owner bot, which access a remote
// client gets, if any. tenant is whose accesses the choices are; check is on the client's page too.
func (s *Service) AskOAuth(ctx context.Context, tenant, client, redirect, check string, choices []Choice) error {
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return err
	}
	defer end()
	bot, has := s.OwnerBots[tenant]
	if !has || s.BotWriter == nil || s.BotStore == nil {
		return fmt.Errorf("%w: no owner bot is running", ErrUnsupported)
	}
	owner, ok, err := s.BotStore.Owner(ctx, bot)
	if err != nil || !ok {
		return fmt.Errorf("%w: the owner bot has no paired owner", ErrUnsupported)
	}
	host := redirect
	if u, err := url.Parse(redirect); err == nil {
		host = u.Host
	}
	var rows [][]engine.OutButton
	for _, c := range choices {
		text := "❌ Deny"
		if c.Access != "" {
			text = "🔑 Give access " + c.Access
		}
		rows = append(rows, []engine.OutButton{{Text: text, Data: engine.ApprovalPrefix + "c:" + c.ID}})
	}
	text := fmt.Sprintf("🔌 %s asks to connect to your Telegram through Gramux.\nIt will return to %s.\n\nOnly approve if you started this yourself, just now. The page in your browser shows the code %s; if it shows another one, or none, deny.\n\nChoose the access it gets, or deny. The request lapses in five minutes.", client, host, check)
	_, err = s.BotWriter.SendTo(ctx, bot, owner, randomID(), text, engine.SendOptions{Buttons: rows})
	return err
}

// consentPress takes a press on a consent card from the owner of the bot that
// showed it.
func (s *Service) consentPress(ctx context.Context, bot engine.Account, owner string, p botstore.Press, parts []string) {
	if s.OAuth == nil || s.OAuthTenant == nil || bot.Tenant != s.OAuthTenant() {
		return
	}
	var status, access string
	var err error
	switch {
	case len(parts) == 2 && parts[0] == "c":
		status, access, err = s.OAuth.Decide(ctx, bot.Tenant, parts[1])
	case parts[0] == "o":
		err = ErrChoiceGone // a card of an older build, whose buttons were numbered
	default:
		return
	}
	text := "❌ Denied. The client was not connected."
	switch {
	case errors.Is(err, ErrChoiceMade):
		return // the card says what was decided
	case errors.Is(err, ErrChoiceGone):
		text = "⚠️ Not connected: this request is over, or what it offered has changed. Start again from the client."
	case err != nil:
		s.answerLost(ctx, bot, owner, err)
		return
	case status == "approved":
		text = "✅ Connected with access " + access + ". Revoke it any time with gramux oauth revoke."
	}
	if err := s.BotWriter.BotEdit(ctx, bot, owner, p.Message, text, nil, nil); err != nil {
		s.logWarn("oauth card not updated", "err", err)
	}
	s.logInfo("oauth decided", "access", access, "status", status)
}

// randomID is an identifier for a message of the service's own, which is not
// sent again.
func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) >> 1)
}

func (s *Service) logInfo(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Info(msg, args...)
	}
}

// clientRequest is a pending request of the caller's, for its own client
// to ask the person about.
func (s *Service) clientRequest(ctx context.Context, g policy.Grant, id string) (approval.Request, error) {
	if p, _ := policy.PrincipalFrom(ctx); s.Approvals == nil || s.ApprovalsByClient == nil || !s.ApprovalsByClient(p) {
		return approval.Request{}, ErrUnsupported
	}
	r, err := s.Approvals.Get(ctx, id)
	switch {
	case errors.Is(err, approval.ErrNotFound):
		return approval.Request{}, ErrNotFound
	case err != nil:
		return approval.Request{}, err
	case !asked(ctx, g, r):
		return approval.Request{}, policy.ErrForbidden
	case r.State != approval.Pending || !s.Now().Before(r.Expires):
		return approval.Request{}, fmt.Errorf("%w: the request is no longer waiting", engine.ErrRejected)
	}
	return r, nil
}

// ApprovalPrompt is what the client shows the person for a request.
func (s *Service) ApprovalPrompt(ctx context.Context, g policy.Grant, id string) (string, error) {
	r, err := s.clientRequest(ctx, g, id)
	if err != nil {
		return "", err
	}
	h, err := heldOf(r)
	if err != nil {
		return "", err
	}
	where := ""
	if r.Chat != "" {
		where = ", in " + r.Chat
	}
	return fmt.Sprintf("Gramux: %s wants this on account %s%s: %s\n\n%s\n\nApprove it?", r.Caller, r.Account, where, r.Action, preview(h.Shown)), nil
}

// clientTime is how long the client's call waits for what was approved in it.
var clientTime = carryOutTime

// DecideAsClient takes the person's answer given in the caller's own
// client, where approvals.elicit allows it. The card on Telegram follows.
func (s *Service) DecideAsClient(ctx context.Context, g policy.Grant, id string, yes bool) (ApprovalView, error) {
	r, err := s.clientRequest(ctx, g, id)
	if err != nil {
		return ApprovalView{}, err
	}
	// What was approved is carried out also if the client goes away now, or if
	// it takes longer than the call can.
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return ApprovalView{}, err
	}
	defer end()
	carry, err := s.decide(ctx, r, yes, time.Time{})
	if err != nil {
		return ApprovalView{}, fmt.Errorf("%w: the answer could not be saved: %w", engine.ErrNotSent, err)
	}
	s.aside(ctx, carry, clientTime)
	return s.ApprovalStatus(ctx, g, id, 0)
}
