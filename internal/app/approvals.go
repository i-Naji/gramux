package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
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
)

// PendingApproval is the state of a write that waits for the owner.
const PendingApproval = "pending_approval"

type approvedKey struct{}

// approved marks a call carried out after the owner approved it: its
// payload must hash as the approved one did.
type approved struct{ approval.Request }

func payloadHash(action string, a engine.Account, chat string, payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(action + "\x00" + a.String() + "\x00" + chat + "\x00" + string(raw)))
	return hex.EncodeToString(sum[:]), nil
}

// gated reports whether the grant makes a write wait for approval.
func gated(g Grant, action, chat string) bool {
	if !slices.Contains(g.Approve, action) {
		return false
	}
	// Managing the account itself (contacts, folders, profile) names no
	// chat, and always waits.
	return len(g.ApproveChats) == 0 || chat == "" || slices.Contains(g.ApproveChats, chat)
}

// Parked is what a gated write answers: its approval and until when the
// owner may decide.
type Parked struct {
	ID      string
	Expires time.Time
}

// park holds a gated write for the owner's approval and posts its card. It
// returns nil when the write may go ahead: it is not gated, or it is the
// approved write itself.
func (s *Service) park(ctx context.Context, g Grant, a engine.Account, action, chat string, payload any, preview string) (*Parked, error) {
	if !gated(g, action, chat) {
		return nil, nil
	}
	hash, err := payloadHash(action, a, chat, payload)
	if err != nil {
		return nil, err
	}
	if m, ok := ctx.Value(approvedKey{}).(approved); ok && subtle.ConstantTimeCompare([]byte(m.PayloadHash), []byte(hash)) == 1 {
		return nil, nil
	}
	// The approval belongs to the caller's credential and to all that its
	// access allows, also when this request works with less of it.
	p, _ := PrincipalFrom(ctx)
	if p.Credential == "" {
		return nil, ErrForbidden
	}
	digest := GrantDigest(p.Grant)
	saved := s.ApprovalsInSaved && !s.Bots[a]
	owner := ""
	bot, hasBot := s.ApprovalBots[a.Tenant]
	switch {
	case s.Approvals == nil:
		return nil, fmt.Errorf("%w: this write needs the owner's approval, and approvals are not set up", ErrUnsupported)
	case saved:
		if owner = s.ownChat(ctx, a); owner == "" {
			return nil, fmt.Errorf("%w: this write needs approval in Saved Messages, which cannot be reached now", engine.ErrUnavailable)
		}
	case !hasBot || s.BotWriter == nil || s.BotStore == nil:
		return nil, fmt.Errorf("%w: this write needs the owner's approval, and no approval bot is running", ErrUnsupported)
	default:
		var ok bool
		if owner, ok, err = s.BotStore.Owner(ctx, bot); err != nil {
			return nil, err
		} else if !ok {
			return nil, fmt.Errorf("%w: this write needs approval, but the approval bot %s has no paired owner", ErrUnsupported, bot.User)
		}
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	rawGrant, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	window := s.ApprovalWindow
	if window <= 0 {
		window = 10 * time.Minute
	}
	// The same write asked again while it waits waits for the same card.
	r, made, ended, err := s.Approvals.Ask(ctx, approval.Request{Tenant: a.Tenant, Account: a.User, Caller: g.Name, Action: action, Chat: chat,
		Payload: string(rawPayload), PayloadHash: hash, Grant: string(rawGrant), Expires: s.Now().Add(window).UTC().Truncate(time.Second),
		Credential: p.Credential, GrantDigest: digest})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if ended != nil {
		s.closeUnanswered(ctx, *ended)
	}
	if !made {
		return &Parked{ID: r.ID, Expires: r.Expires}, nil
	}
	cardAccount := bot
	if saved {
		cardAccount = a
	}
	if err := s.postCard(ctx, r, cardAccount, owner, approvalCard(r, preview)); err != nil {
		return nil, err
	}
	s.audit("approval requested", g, a, nil, "chat", chat, "action", r.ID)
	return &Parked{ID: r.ID, Expires: r.Expires}, nil
}

// cardTime bounds posting a card, the wait for its turn included.
const cardTime = 20 * time.Second

// postCard sends a request's card to the owner and puts on record where it is.
// Until that is done nobody knows the card, so in Saved Messages no agent's
// write gets in between. A card that cannot be put on record is taken back,
// and its request ends: the owner is never asked about it.
func (s *Service) postCard(ctx context.Context, r approval.Request, card engine.Account, owner, text string) (err error) {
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
		msgID, err = s.BotWriter.SendTo(ctx, card, owner, cardRandomID(r.ID), text, engine.SendOptions{Buttons: [][]engine.OutButton{{
			{Text: "✅ Approve", Data: engine.ApprovalPrefix + "y:" + r.ID + ":" + r.Nonce},
			{Text: "❌ Deny", Data: engine.ApprovalPrefix + "n:" + r.ID + ":" + r.Nonce},
		}}})
	} else {
		msgID, err = s.Chats.SendTo(ctx, card, owner, cardRandomID(r.ID), text+"\n\nReply to this message with ok to approve or no to deny.", engine.SendOptions{})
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

func approvalCard(r approval.Request, preview string) string {
	verb := map[string]string{"send": "send to", "edit": "edit a message in", "delete": "delete messages in", "react": "react in"}[r.Action]
	if r := []rune(preview); len(r) > 600 {
		preview = string(r[:600]) + "…"
	}
	return fmt.Sprintf("🔐 Approval needed\nAccess: %s · account %s\nAction: %s %s\n\n%s\n\nExpires %s UTC · id %s",
		r.Caller, r.Account, verb, r.Chat, preview, r.Expires.UTC().Format("15:04"), r.ID)
}

// HandlePress takes a press of a button on one of the service's own cards: an
// approval card, which the approval bot shows, or a consent card, which the
// owner bot shows. Only a press by the person paired with the bot that shows it
// counts. A wrong nonce, or a request that is decided already, changes nothing.
func (s *Service) HandlePress(ctx context.Context, bot engine.Account, p botstore.Press) {
	data, ok := strings.CutPrefix(p.Data, engine.ApprovalPrefix)
	if !ok || s.BotStore == nil || s.BotWriter == nil {
		return
	}
	parts := strings.Split(data, ":")
	approves := len(parts) == 3 && (parts[0] == "y" || parts[0] == "n")
	switch {
	case approves && s.Approvals != nil && bot == s.ApprovalBots[bot.Tenant]:
	case !approves && bot == s.OwnerBots[bot.Tenant]:
	default:
		return
	}
	owner, paired, err := s.BotStore.Owner(ctx, bot)
	if err != nil || !paired || p.FromID != owner {
		s.logWarn("press on a card ignored: not the owner", "from", p.FromID, "err", err)
		return
	}
	if !approves {
		s.consentPress(ctx, bot, owner, p, parts)
		return
	}
	r, err := s.Approvals.Get(ctx, parts[1])
	if err != nil && !errors.Is(err, approval.ErrNotFound) {
		s.answerLost(ctx, bot, owner, err)
		return
	}
	if err != nil || r.Tenant != bot.Tenant || subtle.ConstantTimeCompare([]byte(r.Nonce), []byte(parts[2])) != 1 {
		s.logWarn("approval press ignored: unknown request or nonce", "approval", parts[1])
		return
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
		return
	}
	if err := s.decide(ctx, r, parts[0] == "y"); err != nil {
		s.answerLost(ctx, bot, owner, err)
	}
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

// decide acts on the owner's answer to a request, if this call is the one that
// decides it: of several at once, and of an answer and the end of its time,
// the store lets one through. An error means that the answer was not recorded:
// the request still waits.
func (s *Service) decide(ctx context.Context, r approval.Request, yes bool) error {
	var g Grant
	if err := json.Unmarshal([]byte(r.Grant), &g); err != nil {
		return err
	}
	a := engine.Account{Tenant: r.Tenant, User: r.Account}
	if !yes {
		done, err := s.Approvals.Deny(ctx, r.ID)
		if err != nil {
			return err
		}
		if !done {
			return s.expire(ctx, r) // decided by another answer, or too late
		}
		s.audit("approval denied", g, a, ErrForbidden, "chat", r.Chat, "action", r.ID)
		s.editCard(ctx, r, "❌ Denied. Nothing was done.")
		return nil
	}
	now, done, err := s.Approvals.Approve(ctx, r.ID)
	if err != nil {
		return err
	}
	if !done {
		return s.expire(ctx, r)
	}
	if now.CardMessage == 0 {
		now.CardAccount, now.CardChat, now.CardMessage = r.CardAccount, r.CardChat, r.CardMessage
	}
	s.carryOutApproved(ctx, g, a, now)
	return nil
}

// carryOutApproved does what was approved and tells the owner what came of it.
func (s *Service) carryOutApproved(ctx context.Context, g Grant, a engine.Account, r approval.Request) {
	// Carried out within a call's time, like any agent's call: a flood
	// wait longer than that comes back as an error instead of a silent
	// wait.
	run, cancel := context.WithTimeout(context.WithValue(ctx, approvedKey{}, approved{r}), carryOutTime)
	defer cancel()
	var result any
	err := s.stillAsked(run)
	if err == nil {
		// Sending can wait for the account to connect: say so at once.
		s.editCard(ctx, r, "⏳ Approved, sending…")
		result, err = s.carryOut(run, g, r) // which looks again right before it acts
	}
	raw, _ := json.Marshal(result)
	finish := func(audited error, state, result, reason, card string) {
		s.audit("approval approved", g, a, audited, "chat", r.Chat, "action", r.ID)
		if done, err := s.Approvals.Finish(ctx, r.ID, state, result, reason); err != nil {
			s.note("approval: recording the outcome", err, "approval", r.ID)
		} else if !done {
			return // closed as interrupted meanwhile, and the card says so
		}
		s.editCard(ctx, r, card)
	}
	var part *PartlySent
	switch {
	// What the access itself stopped is told as that.
	case errors.As(err, &part):
		finish(err, approval.Failed, string(raw), ActionPartly, "⚠️ Stopped: "+part.count()+", because "+part.why()+".")
	case errors.Is(err, ErrAccessEnded):
		finish(err, approval.Failed, "", approval.AccessEnded, "🚫 Nothing was done: "+whyEnded(r.Credential)+".")
	case errors.Is(err, errUnchecked):
		finish(err, approval.Failed, "", Code(err), "⚠️ Approved, but nothing was sent: whether the access still stands could not be checked. The agent can ask again.")
	case err != nil:
		p := Explain(err)
		note := "⚠️ Approved, but it failed: " + p.Code
		if p.RetryAfter > 0 {
			note = fmt.Sprintf("⚠️ Approved, but Telegram asked to wait %d s before sending. Nothing was sent; the agent can ask again later.", p.RetryAfter)
		}
		finish(nil, approval.Failed, string(raw), p.Code, note)
	case isUncertain(result):
		finish(nil, approval.Approved, string(raw), ActionUncertain, "⚠️ Approved, but Telegram did not say whether it arrived. Look in the chat before it is asked for again.")
	default:
		finish(nil, approval.Approved, string(raw), "", "✅ Approved and done."+doneWhere(result))
	}
}

// isUncertain reports whether nobody knows if what was approved arrived.
func isUncertain(result any) bool {
	res, ok := result.(ActionResult)
	return ok && res.State == ActionUncertain
}

// stillAsked is the last look before a call acts, and before each part of one
// that acts several times. The access that asked has to stand: the one an
// approval belongs to, or the caller's own, which was let in by its token but
// may have waited since for a connection, an upload or a pause.
func (s *Service) stillAsked(ctx context.Context) (err error) {
	if r, ok := ctx.Value(approvedKey{}).(approved); ok {
		err = stands(ctx, s.Authority, r.Tenant, r.Credential, r.GrantDigest)
	} else if p, ok := PrincipalFrom(ctx); ok {
		err = stands(ctx, s.Authority, p.Tenant, p.Credential, GrantDigest(p.Grant))
	}
	if errors.Is(err, errUnchecked) {
		s.logWarn("access not checked", "err", err)
	}
	return err
}

// carryOut runs the approved request as its caller asked for it.
func (s *Service) carryOut(ctx context.Context, g Grant, r approval.Request) (any, error) {
	switch r.Action {
	case "send":
		var in ChatSendRequest
		if err := json.Unmarshal([]byte(r.Payload), &in); err != nil {
			return nil, err
		}
		return s.ChatSend(ctx, g, r.Account, r.Chat, in)
	case "edit":
		var in struct {
			Message int
			Edit    EditRequest
		}
		if err := json.Unmarshal([]byte(r.Payload), &in); err != nil {
			return nil, err
		}
		return s.ChatEdit(ctx, g, r.Account, r.Chat, in.Message, in.Edit)
	case "delete":
		var in DeleteRequest
		if err := json.Unmarshal([]byte(r.Payload), &in); err != nil {
			return nil, err
		}
		return s.ChatDelete(ctx, g, r.Account, r.Chat, in)
	case "react":
		var in struct {
			Message int
			React   ReactRequest
		}
		if err := json.Unmarshal([]byte(r.Payload), &in); err != nil {
			return nil, err
		}
		return s.ChatReact(ctx, g, r.Account, r.Chat, in.Message, in.React)
	case "admin":
		var op engine.AdminOp
		if err := json.Unmarshal([]byte(r.Payload), &op); err != nil {
			return nil, err
		}
		return s.Admin(ctx, g, r.Account, op)
	}
	return nil, fmt.Errorf("unknown approval action %q", r.Action)
}

func (s *Service) editCard(ctx context.Context, r approval.Request, outcome string) {
	if r.CardMessage == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	text := fmt.Sprintf("%s\nAccess: %s · account %s · %s %s · id %s", outcome, r.Caller, r.Account, r.Action, r.Chat, r.ID)
	card := engine.Account{Tenant: r.Tenant, User: r.CardAccount}
	var err error
	if s.botCard(r) {
		err = s.BotWriter.BotEdit(ctx, card, r.CardChat, r.CardMessage, text, nil, nil)
	} else {
		err = s.Chats.EditMessage(ctx, card, r.CardChat, r.CardMessage, text)
	}
	if err != nil {
		s.logWarn("approval card not updated", "approval", r.ID, "err", err)
	}
}

// expire ends a request whose time is over, unless another call did.
func (s *Service) expire(ctx context.Context, r approval.Request) error {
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
	var g Grant
	_ = json.Unmarshal([]byte(r.Grant), &g)
	cause := ErrForbidden
	if r.Reason == approval.AccessEnded {
		cause = ErrAccessEnded
	}
	s.audit("approval expired", g, engine.Account{Tenant: r.Tenant, User: r.Account}, cause, "chat", r.Chat, "action", r.ID)
	s.editCard(ctx, r, cardOf(r))
}

// cardOf is what the card of a request says that ended unanswered.
func cardOf(r approval.Request) string {
	switch {
	case r.State == approval.Expired:
		return "⌛ Expired. Nothing was done."
	case r.Reason == approval.AccessEnded:
		return "🚫 Nothing was done: the access changed, and it asked for the same again. The new request has a card of its own."
	case r.Reason == approval.AskedAgain:
		return "🚫 Nothing was done: the same was asked for again. The newest request has a card of its own."
	}
	return "🚫 Nothing was done: this request is not waiting any more."
}

// carryOutTime bounds carrying out an approved write.
const carryOutTime = 45 * time.Second

// SweepApprovals expires requests past their time, and closes approved ones
// that the service stopped while carrying out. Run it now and then.
func (s *Service) SweepApprovals(ctx context.Context) {
	if s.Approvals == nil {
		return
	}
	if stuck, err := s.Approvals.Unfinished(ctx, s.Now().Add(-5*time.Minute)); err == nil {
		for _, r := range stuck {
			if done, err := s.Approvals.Finish(ctx, r.ID, approval.Failed, "", "interrupted"); err != nil || !done {
				continue
			}
			var g Grant
			_ = json.Unmarshal([]byte(r.Grant), &g)
			s.audit("approval approved", g, engine.Account{Tenant: r.Tenant, User: r.Account}, nil, "chat", r.Chat, "action", r.ID)
			s.editCard(ctx, r, "⚠️ Approved, but the service stopped while sending. Check whether it arrived before asking again.")
		}
	}
	// Posting a card takes less than this, also when it has to be taken back.
	if err := s.Approvals.DropCardless(ctx, s.Now().Add(-time.Minute)); err != nil {
		s.logWarn("approvals without a card not ended", "err", err)
	}
	if s.ApprovalsInSaved {
		s.readAnswers(ctx)
	}
	late, err := s.Approvals.Overdue(ctx)
	if err != nil {
		s.logWarn("expired approvals not read", "err", err)
		return
	}
	for _, r := range late {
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

// ApprovalStatus returns one of the caller's own approvals, waiting up to
// seconds for a decision.
func (s *Service) ApprovalStatus(ctx context.Context, g Grant, id string, seconds int) (ApprovalView, error) {
	if s.Approvals == nil {
		return ApprovalView{}, ErrUnsupported
	}
	if seconds < 0 || seconds > MaxChatWait {
		return ApprovalView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		r, err := s.Approvals.Get(ctx, id)
		if errors.Is(err, approval.ErrNotFound) || err == nil && !asked(ctx, g, r) {
			return ApprovalView{}, ErrNotFound
		}
		if err != nil {
			return ApprovalView{}, err
		}
		if r.State == approval.Pending && !s.Now().Before(r.Expires) {
			if err := s.expire(ctx, r); err != nil {
				return ApprovalView{}, err
			}
			if r, err = s.Approvals.Get(ctx, id); err != nil {
				return ApprovalView{}, err
			}
		}
		if r.State != approval.Pending || !time.Now().Before(deadline) {
			v := ApprovalView{Request: r}
			if r.Result != "" {
				v.Result = json.RawMessage(r.Result)
			}
			return v, nil
		}
		select {
		case <-ctx.Done():
			return ApprovalView{}, ctx.Err()
		case <-time.After(min(500*time.Millisecond, time.Until(deadline))):
		}
	}
}

// asked reports whether the caller is the one that asked for an approval: the
// same credential, whatever its name. A request from before credentials were
// kept is nobody's.
func asked(ctx context.Context, g Grant, r approval.Request) bool {
	p, _ := PrincipalFrom(ctx)
	return r.Tenant == g.Tenant && r.Credential != "" && p.Credential == r.Credential
}

// doneWhere says where an approved send went, for the card.
func doneWhere(result any) string {
	if res, ok := result.(ActionResult); ok && res.MessageID != 0 {
		return fmt.Sprintf(" Sent to %s as message %d.", res.Chat, res.MessageID)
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
// client gets, if any.
func (s *Service) AskOAuth(ctx context.Context, client, redirect string, choices []Choice) error {
	bot, has := s.OwnerBots[s.OAuthTenant]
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
	text := fmt.Sprintf("🔌 %s asks to connect to your Telegram through Gramux.\nIt will return to %s.\n\nOnly approve if you started this yourself, just now. Choose the access it gets, or deny. The request lapses in five minutes.", client, host)
	_, err = s.BotWriter.SendTo(ctx, bot, owner, randomID(), text, engine.SendOptions{Buttons: rows})
	return err
}

// consentPress takes a press on a consent card from the owner of the bot that
// showed it.
func (s *Service) consentPress(ctx context.Context, bot engine.Account, owner string, p botstore.Press, parts []string) {
	if s.OAuth == nil || bot.Tenant != s.OAuthTenant {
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
func (s *Service) clientRequest(ctx context.Context, g Grant, id string) (approval.Request, error) {
	if !s.ApprovalsByClient || s.Approvals == nil {
		return approval.Request{}, ErrUnsupported
	}
	r, err := s.Approvals.Get(ctx, id)
	switch {
	case errors.Is(err, approval.ErrNotFound):
		return approval.Request{}, ErrNotFound
	case err != nil:
		return approval.Request{}, err
	case !asked(ctx, g, r):
		return approval.Request{}, ErrForbidden
	case r.State != approval.Pending || !s.Now().Before(r.Expires):
		return approval.Request{}, fmt.Errorf("%w: the request is no longer waiting", engine.ErrRejected)
	}
	return r, nil
}

// ApprovalPrompt is what the client shows the person for a request.
func (s *Service) ApprovalPrompt(ctx context.Context, g Grant, id string) (string, error) {
	r, err := s.clientRequest(ctx, g, id)
	if err != nil {
		return "", err
	}
	what := r.Payload
	var p struct {
		Text, Caption string
		SendAs        string `json:"send_as"`
		Buttons       [][]engine.OutButton
	}
	if json.Unmarshal([]byte(r.Payload), &p) == nil && (p.Text != "" || p.Caption != "") {
		what = messageFacts(p.SendAs, p.Buttons) + p.Text + p.Caption
	}
	if rs := []rune(what); len(rs) > 600 {
		what = string(rs[:600]) + "…"
	}
	return fmt.Sprintf("Gramux: %s wants to %s on account %s, in %s:\n\n%s\n\nApprove it?", r.Caller, r.Action, r.Account, r.Chat, what), nil
}

// DecideAsClient takes the person's answer given in the caller's own
// client, where approvals.elicit allows it. The card on Telegram follows.
func (s *Service) DecideAsClient(ctx context.Context, g Grant, id string, yes bool) (ApprovalView, error) {
	r, err := s.clientRequest(ctx, g, id)
	if err != nil {
		return ApprovalView{}, err
	}
	// What was approved is carried out also if the client goes away now.
	if err := s.decide(context.WithoutCancel(ctx), r, yes); err != nil {
		return ApprovalView{}, fmt.Errorf("%w: the answer could not be saved: %w", engine.ErrNotSent, err)
	}
	return s.ApprovalStatus(ctx, g, id, 0)
}
