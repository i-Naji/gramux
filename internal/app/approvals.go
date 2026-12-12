package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
)

// PendingApproval is the state of a write that waits for the owner.
const PendingApproval = "pending_approval"

// approvalPrefix starts the data of an approval card's buttons. An agent's
// buttons may not use it.
const approvalPrefix = "apv:"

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
	// The same write asked again while it waits waits for the same card.
	if r, found, err := s.Approvals.Waiting(ctx, a.Tenant, p.Credential, digest, hash); err != nil {
		return nil, err
	} else if found {
		return &Parked{ID: r.ID, Expires: r.Expires}, nil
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
	r, err := s.Approvals.Add(ctx, approval.Request{Tenant: a.Tenant, Account: a.User, Caller: g.Name, Action: action, Chat: chat,
		Payload: string(rawPayload), PayloadHash: hash, Grant: string(rawGrant), Expires: s.Now().Add(window).UTC().Truncate(time.Second),
		Credential: p.Credential, GrantDigest: digest})
	if err != nil {
		return nil, err
	}
	card := approvalCard(r, preview)
	var msgID int
	cardAccount := bot
	if saved {
		cardAccount = a
		msgID, err = s.Chats.SendTo(ctx, a, owner, cardRandomID(r.ID), card+"\n\nReply to this message with ok to approve or no to deny.", engine.SendOptions{})
	} else {
		buttons := [][]engine.OutButton{{
			{Text: "✅ Approve", Data: approvalPrefix + "y:" + r.ID + ":" + r.Nonce},
			{Text: "❌ Deny", Data: approvalPrefix + "n:" + r.ID + ":" + r.Nonce},
		}}
		msgID, err = s.BotWriter.SendTo(ctx, bot, owner, cardRandomID(r.ID), card, engine.SendOptions{Buttons: buttons})
	}
	if err != nil {
		_, _ = s.Approvals.Decide(ctx, r.ID, approval.Failed, "the approval card could not be sent")
		return nil, fmt.Errorf("the approval card could not be sent: %w", err)
	}
	_ = s.Approvals.Card(ctx, r.ID, cardAccount.User, owner, msgID)
	s.audit("approval requested", g, a, nil, "chat", chat, "action", r.ID)
	return &Parked{ID: r.ID, Expires: r.Expires}, nil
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

// HandlePress decides an approval when its card's owner presses a button.
// Any other press is not for it. A press that is not the owner's, a wrong
// nonce, or a decided or expired request changes nothing.
func (s *Service) HandlePress(ctx context.Context, bot engine.Account, p botstore.Press) {
	data, ok := strings.CutPrefix(p.Data, approvalPrefix)
	if !ok || s.Approvals == nil || bot != s.ApprovalBots[bot.Tenant] {
		return
	}
	parts := strings.Split(data, ":")
	if len(parts) == 4 && parts[0] == "o" {
		s.oauthPress(ctx, bot, p, parts[1], parts[2], parts[3])
		return
	}
	if len(parts) != 3 || (parts[0] != "y" && parts[0] != "n") {
		return
	}
	owner, paired, err := s.BotStore.Owner(ctx, bot)
	if err != nil || !paired || p.FromID != owner {
		s.logWarn("approval press ignored: not the owner", "from", p.FromID)
		return
	}
	r, err := s.Approvals.Get(ctx, parts[1])
	if err != nil || r.Tenant != bot.Tenant || subtle.ConstantTimeCompare([]byte(r.Nonce), []byte(parts[2])) != 1 {
		s.logWarn("approval press ignored: unknown request or nonce", "approval", parts[1])
		return
	}
	if r.State != approval.Pending {
		return
	}
	if !s.Now().Before(r.Expires) {
		s.expire(ctx, r)
		return
	}
	s.decide(ctx, r, parts[0] == "y")
}

// decide carries out or drops a request the owner answered.
func (s *Service) decide(ctx context.Context, r approval.Request, yes bool) {
	var g Grant
	if err := json.Unmarshal([]byte(r.Grant), &g); err != nil {
		return
	}
	a := engine.Account{Tenant: r.Tenant, User: r.Account}
	if !yes {
		if done, _ := s.Approvals.Decide(ctx, r.ID, approval.Denied, "the owner denied it"); done {
			s.audit("approval denied", g, a, ErrForbidden, "chat", r.Chat, "action", r.ID)
			s.editCard(ctx, r, "❌ Denied. Nothing was done.")
		}
		return
	}
	if done, _ := s.Approvals.Decide(ctx, r.ID, approval.Approved, ""); !done {
		return // decided by another press
	}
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
	// What the access itself stopped is told as that.
	stopped := func(result, reason, card string) {
		s.audit("approval approved", g, a, err, "chat", r.Chat, "action", r.ID)
		_ = s.Approvals.Finish(ctx, r.ID, approval.Failed, result, reason)
		s.editCard(ctx, r, card)
	}
	var part *PartlySent
	switch {
	case errors.As(err, &part):
		stopped(string(raw), ActionPartly, "⚠️ Stopped: "+part.count()+", because "+part.why()+".")
		return
	case errors.Is(err, ErrAccessEnded):
		stopped("", "access_ended", "🚫 Nothing was done: "+whyEnded(r.Credential)+".")
		return
	case errors.Is(err, errUnchecked):
		stopped("", Code(err), "⚠️ Approved, but nothing was sent: whether the access still stands could not be checked. The agent can ask again.")
		return
	}
	s.audit("approval approved", g, a, nil, "chat", r.Chat, "action", r.ID)
	if err != nil {
		p := Explain(err)
		_ = s.Approvals.Finish(ctx, r.ID, approval.Failed, string(raw), p.Code)
		note := "⚠️ Approved, but it failed: " + p.Code
		if p.RetryAfter > 0 {
			note = fmt.Sprintf("⚠️ Approved, but Telegram asked to wait %d s before sending. Nothing was sent; the agent can ask again later.", p.RetryAfter)
		}
		s.editCard(ctx, r, note)
		return
	}
	_ = s.Approvals.Finish(ctx, r.ID, approval.Approved, string(raw), "")
	s.editCard(ctx, r, "✅ Approved and done."+doneWhere(result))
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

func (s *Service) expire(ctx context.Context, r approval.Request) {
	if done, _ := s.Approvals.Decide(ctx, r.ID, approval.Expired, "no decision in time"); done {
		var g Grant
		_ = json.Unmarshal([]byte(r.Grant), &g)
		s.audit("approval expired", g, engine.Account{Tenant: r.Tenant, User: r.Account}, ErrForbidden, "chat", r.Chat, "action", r.ID)
		s.editCard(ctx, r, "⌛ Expired. Nothing was done.")
	}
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
			_ = s.Approvals.Finish(ctx, r.ID, approval.Failed, "", "interrupted")
			var g Grant
			_ = json.Unmarshal([]byte(r.Grant), &g)
			s.audit("approval approved", g, engine.Account{Tenant: r.Tenant, User: r.Account}, nil, "chat", r.Chat, "action", r.ID)
			s.editCard(ctx, r, "⚠️ Approved, but the service stopped while sending. Check whether it arrived before asking again.")
		}
	}
	if s.ApprovalsInSaved {
		s.readSavedReplies(ctx)
	}
	ids, err := s.Approvals.Overdue(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		if r, err := s.Approvals.Get(ctx, id); err == nil {
			s.expire(ctx, r)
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
			s.expire(ctx, r)
			continue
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
// same credential, not only the same name. One from before credentials were
// kept can still be read by its name.
func asked(ctx context.Context, g Grant, r approval.Request) bool {
	if r.Tenant != g.Tenant {
		return false
	}
	if r.Credential == "" {
		return r.Caller == g.Name
	}
	p, _ := PrincipalFrom(ctx)
	return p.Credential == r.Credential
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

// readSavedReplies looks in Saved Messages for the owner's answers to
// the cards there: a reply to a card that says ok or no. A message Gramux
// itself sent there never counts, so an agent cannot answer for the owner.
func (s *Service) readSavedReplies(ctx context.Context) {
	pending, err := s.Approvals.PendingCards(ctx)
	if err != nil {
		return
	}
	byChat := map[engine.Account]map[int]approval.Request{}
	for _, r := range pending {
		a := engine.Account{Tenant: r.Tenant, User: r.CardAccount}
		if s.botCard(r) || r.CardMessage == 0 {
			continue
		}
		if byChat[a] == nil {
			byChat[a] = map[int]approval.Request{}
		}
		byChat[a][r.CardMessage] = r
	}
	for a, cards := range byChat {
		oldest := 0
		chat := ""
		for id, r := range cards {
			if oldest == 0 || id < oldest {
				oldest = id
			}
			chat = r.CardChat
		}
		ms, err := s.Chats.ChatHistory(ctx, a, chat, engine.HistoryQuery{AfterID: oldest, Limit: 100})
		if err != nil {
			s.logWarn("approval replies not read", "account", a.String(), "err", err)
			continue
		}
		for _, m := range ms {
			r, isCard := cards[m.ReplyTo]
			if !isCard || s.sentByGramux(a, m.ID) {
				continue
			}
			word := strings.ToLower(strings.Trim(strings.TrimSpace(m.Text), ".!"))
			switch {
			case yesWords[word]:
				delete(cards, m.ReplyTo)
				s.decide(ctx, r, true)
			case noWords[word]:
				delete(cards, m.ReplyTo)
				s.decide(ctx, r, false)
			}
		}
	}
}

// noteSent remembers messages Gramux sent to an account's own chat.
func (s *Service) noteSent(a engine.Account, chat string, ids ...int) {
	if chat == "" || s.Bots[a] || chat != s.ownChatQuick(a) {
		return
	}
	for _, id := range ids {
		if id > 0 {
			s.gramuxSent.Store(sentKey{a, id}, true)
		}
	}
}

func (s *Service) sentByGramux(a engine.Account, id int) bool {
	_, ok := s.gramuxSent.Load(sentKey{a, id})
	return ok
}

type sentKey struct {
	a  engine.Account
	id int
}

// ownChatQuick is the account's own chat, from what is known already.
func (s *Service) ownChatQuick(a engine.Account) string {
	if v, ok := s.aliases.Load(aliasKey{a, Me}); ok && !s.Bots[a] {
		return v.(string)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.ownChat(ctx, a)
}

// replyToCard says whether a write would answer an approval card in Saved
// Messages; only the owner may.
func (s *Service) replyToCard(ctx context.Context, a engine.Account, chat string, replyTo int) bool {
	if !s.ApprovalsInSaved || replyTo == 0 || s.Approvals == nil || chat != s.ownChat(ctx, a) {
		return false
	}
	pending, err := s.Approvals.PendingCards(ctx)
	if err != nil {
		return true // when in doubt, not
	}
	for _, r := range pending {
		if r.Tenant == a.Tenant && r.CardAccount == a.User && r.CardMessage == replyTo {
			return true
		}
	}
	return false
}

// botCard says a request's card was sent by a bot, not to Saved Messages.
func (s *Service) botCard(r approval.Request) bool {
	card := engine.Account{Tenant: r.Tenant, User: r.CardAccount}
	return s.BotWriter != nil && (card == s.ApprovalBots[r.Tenant] || s.Bots[card])
}

// OAuthDecider records the owner's answer to a client asking to connect.
type OAuthDecider interface {
	Decide(ctx context.Context, id, nonce, access string) (string, error)
}

// AskOAuth asks the owner, through the owner bot, which access a remote
// client gets, if any.
func (s *Service) AskOAuth(ctx context.Context, id, nonce, client, redirect string, choices []string) error {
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
	for i, name := range choices {
		rows = append(rows, []engine.OutButton{{Text: "🔑 Give access " + name, Data: fmt.Sprintf("%so:%d:%s:%s", approvalPrefix, i, id, nonce)}})
	}
	rows = append(rows, []engine.OutButton{{Text: "❌ Deny", Data: fmt.Sprintf("%so:-:%s:%s", approvalPrefix, id, nonce)}})
	text := fmt.Sprintf("🔌 %s asks to connect to your Telegram through Gramux.\nIt will return to %s.\n\nOnly approve if you started this yourself, just now. Choose the access it gets, or deny. The request lapses in five minutes.", client, host)
	_, err = s.BotWriter.SendTo(ctx, bot, owner, cardRandomID(id+nonce), text, engine.SendOptions{Buttons: rows})
	return err
}

func (s *Service) oauthPress(ctx context.Context, bot engine.Account, p botstore.Press, choice, id, nonce string) {
	if s.OAuth == nil || bot.Tenant != s.OAuthTenant || bot != s.OwnerBots[s.OAuthTenant] {
		return
	}
	owner, paired, err := s.BotStore.Owner(ctx, bot)
	if err != nil || !paired || p.FromID != owner {
		s.logWarn("oauth press ignored: not the owner", "from", p.FromID)
		return
	}
	access := ""
	if choice != "-" {
		i, err := strconv.Atoi(choice)
		if err != nil || i < 0 || i >= len(s.OAuthAccesses) {
			return
		}
		access = s.OAuthAccesses[i]
	}
	status, err := s.OAuth.Decide(ctx, id, nonce, access)
	text := "❌ Denied. The client was not connected."
	switch {
	case err != nil:
		text = "⚠️ Not done: " + err.Error()
	case status == "approved":
		text = "✅ Connected with access " + access + ". Revoke it any time with gramux oauth revoke."
	}
	if err := s.BotWriter.BotEdit(ctx, bot, owner, p.Message, text, nil, nil); err != nil {
		s.logWarn("oauth card not updated", "err", err)
	}
	s.logInfo("oauth decided", "request", id, "access", access, "status", status)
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
	case err != nil:
		return approval.Request{}, ErrNotFound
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
	s.decide(ctx, r, yes)
	return s.ApprovalStatus(ctx, g, id, 0)
}
