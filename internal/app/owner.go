package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// The owner channel: an agent with the owner scope writes to the owner
// through the owner bot, asks them questions and waits for their messages.
// Only the paired owner's messages and presses come back.

// ownerLine is the owner bot and the owner's chat with it.
func (s *Service) ownerLine(ctx context.Context, g policy.Grant, what string) (*call, string, error) {
	bot, has := s.OwnerBots[g.Tenant]
	op, err := lookup(what)
	c := &call{s: s, what: what, op: op, g: g, a: bot, began: time.Now()}
	switch {
	case err != nil:
		return c, "", err
	case !g.Can(op.Scope):
		return c, "", policy.ErrForbidden
	case len(s.OwnerBots) == 0 || s.BotWriter == nil || s.BotStore == nil:
		return c, "", fmt.Errorf("%w: no owner bot is running", ErrUnsupported)
	case !has:
		return c, "", policy.ErrForbidden // the bots there are belong to other tenants
	}
	owner, ok, err := s.BotStore.Owner(ctx, bot)
	if err != nil {
		return c, "", err
	}
	if !ok {
		return c, "", fmt.Errorf("%w: the owner bot %s has no paired owner yet; the owner runs gramux login --account %s",
			ErrUnsupported, bot.User, bot.User)
	}
	c.target = owner
	if op.write() {
		_, err = s.gate(ctx, c, nil, "")
	}
	return c, owner, err
}

// OwnerMessage is a message to the owner.
type OwnerMessage struct {
	Text           string               `json:"text"`
	Format         string               `json:"format,omitempty"`
	IdempotencyKey string               `json:"idempotency_key"`
	Buttons        [][]engine.OutButton `json:"-"`
	buttonsOnly    bool
	card           *string
}

// sendOwner sends a journaled message to the owner and returns the id of
// its first part.
func (s *Service) sendOwner(ctx context.Context, c *call, owner string, kind string, in OwnerMessage) (ActionResult, error) {
	if strings.TrimSpace(in.Text) == "" {
		return ActionResult{}, bad("text", "is required")
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	parts, err := formatted(in.Text, in.Format)
	if err != nil {
		return ActionResult{}, err
	}
	if in.card != nil {
		// Keep the buttons and the question together, including after an edit.
		last := &parts[len(parts)-1]
		*in.card = prepareQuestion(last, in, c.g.Name, c.g.AskOnly())
		if last.Length > QuestionLimit || len(last.Entities) > 100 {
			return ActionResult{}, bad("question", "leave room for the choices in one message")
		}
	}
	fields := struct {
		Text, Format string
		Buttons      [][]engine.OutButton `json:",omitempty"`
		ButtonsOnly  bool                 `json:",omitempty"`
	}{in.Text, in.Format, in.Buttons, in.buttonsOnly}
	c.entry = entry{kind, in.IdempotencyKey, fields}
	return s.journaled(ctx, c, write{texts: messages(parts, engine.SendOptions{}, in.Buttons),
		send: func(ctx context.Context, id int64, m message) (ActionResult, error) {
			msgID, err := s.BotWriter.SendTo(ctx, c.a, owner, id, m.Text, m.Options)
			return ActionResult{MessageID: msgID}, err
		}})
}

// NotifyOwner sends the owner a message through the owner bot.
func (s *Service) NotifyOwner(ctx context.Context, g policy.Grant, in OwnerMessage) (res ActionResult, err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner notify")
	defer func() { c.done(err, "chat", owner, "action", res.ActionID, "sent", res.MessageID, "state", res.State) }()
	if err != nil {
		return ActionResult{}, err
	}
	return s.sendOwner(ctx, c, owner, "owner notify", in)
}

// Ask is a question for the owner.
type Ask struct {
	ExpiresSeconds int      `json:"expires_seconds,omitempty"`
	ButtonsOnly    bool     `json:"buttons_only,omitempty"`
	Question       string   `json:"question"`
	Options        []string `json:"options,omitempty"`
	Format         string   `json:"format,omitempty"`
	IdempotencyKey string   `json:"idempotency_key"`
	WaitSeconds    int      `json:"wait_seconds,omitempty"`
}

// AskView is where a question stands.
type AskView struct {
	AskID  int    `json:"ask_id"` // the question's message id
	State  string `json:"state"`  // waiting, answered, expired, cancelled, closed or uncertain
	Choice string `json:"choice,omitempty"`
	Index  *int   `json:"option,omitempty"`
	Text   string `json:"text,omitempty"` // a typed answer
	At     string `json:"answered_at,omitempty"`
}

// maxAskOptions is how many choices a question may offer.
const maxAskOptions = 8

func question(ctx context.Context, c *call, owner, key string) botstore.Question {
	p, _ := policy.PrincipalFrom(ctx)
	return botstore.Question{Bot: c.a, Owner: owner, Caller: c.g.Name, Credential: p.Credential, Key: key}
}

func (s *Service) askCard(ctx context.Context, c *call, owner string, in Ask, buttons [][]engine.OutButton) (botstore.Question, error) {
	q := question(ctx, c, owner, in.IdempotencyKey)
	// Serialize posting with cancellation, never the wait. Keep one lock per
	// access so that the random question keys do not accumulate in memory.
	release, err := s.statuses.take(ctx, "ask:"+c.a.String()+"/"+c.g.Name)
	if err != nil {
		return q, err
	}
	defer release()
	if in.ExpiresSeconds == 0 {
		in.ExpiresSeconds = 3600
	}
	q.Expires = s.now().Add(time.Duration(in.ExpiresSeconds) * time.Second)
	var card *string
	if !in.ButtonsOnly || len(in.Options) > 0 {
		card = &q.Card
	}
	res, err := s.sendOwner(ctx, c, owner, "owner ask", OwnerMessage{card: card, Text: in.Question, Format: in.Format, IdempotencyKey: q.Key, Buttons: buttons, buttonsOnly: in.ButtonsOnly})
	if err != nil {
		return q, err
	}
	q.Message = res.MessageID
	if len(res.MessageIDs) > 0 {
		q.Message = res.MessageIDs[len(res.MessageIDs)-1]
	}
	if q.Message == 0 || res.State == ActionUncertain {
		q.Message = 0
		return q, nil
	}
	// A fallback notice has no possible answer. Leave its explanation in the chat.
	if in.ButtonsOnly && len(in.Options) == 0 {
		q.State = "closed"
		return q, nil
	}
	if !res.Repeated {
		// Finish recording a delivered card even if the client disconnected during the send.
		err = s.BotStore.OpenQuestion(context.WithoutCancel(ctx), q, in.Options, in.ButtonsOnly)
	}
	return q, err
}

// AskOwner waits for one card. The key names the same card across short polls.
func (s *Service) AskOwner(ctx context.Context, g policy.Grant, in Ask) (view AskView, err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner ask")
	defer func() { c.done(err, "chat", owner, "message", view.AskID, "state", view.State) }()
	if err != nil {
		return AskView{}, err
	}
	switch {
	case strings.TrimSpace(in.IdempotencyKey) == "":
		return AskView{}, bad("idempotency_key", "is required")
	case len(in.Options) > maxAskOptions:
		return AskView{}, bad("options", "has at most %d choices", maxAskOptions)
	case in.ExpiresSeconds < 0 || in.ExpiresSeconds > 3600:
		return AskView{}, bad("expires_seconds", "is at most 3600")
	case in.WaitSeconds < 0 || in.WaitSeconds > MaxChatWait:
		return AskView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	buttons, err := questionButtons(in.Options)
	if err != nil {
		return AskView{}, err
	}
	q, err := s.askCard(ctx, c, owner, in, buttons)
	if err != nil {
		return AskView{}, err
	}
	if q.Message == 0 {
		return AskView{State: ActionUncertain}, nil
	}
	if q.State == "closed" {
		return AskView{AskID: q.Message, State: q.State}, nil
	}
	ctx, done := s.Work.Waiting(ctx)
	defer done()
	key := botstore.Key(c.a, owner)
	seen, stop := s.BotStore.Hub.Subscribe(key)
	defer stop()
	deadline := time.Now().Add(time.Duration(in.WaitSeconds) * time.Second)
	for {
		current, err := s.BotStore.Question(ctx, q)
		if errors.Is(err, sql.ErrNoRows) {
			return AskView{State: "expired"}, nil
		}
		if err != nil {
			return AskView{}, err
		}
		if current.Message != q.Message {
			return AskView{}, policy.ErrForbidden
		}
		view = AskView{AskID: q.Message, State: current.State, Index: current.Index, Choice: current.Choice, Text: current.Text}
		if !current.At.IsZero() {
			view.At = current.At.Format(time.RFC3339)
		}
		if current.State != "waiting" {
			if err := s.stillAsked(ctx); err != nil {
				return AskView{}, err
			}
			return view, nil
		}
		wait := min(time.Until(deadline), current.Expires.Sub(s.now()))
		if wait <= 0 {
			return view, nil
		}
		if seen, err = s.BotStore.Hub.Wait(ctx, key, seen, wait); err != nil {
			return view, engine.WaitOver(ctx)
		}
	}
}

func (s *Service) CancelAsk(ctx context.Context, g policy.Grant, key string) (err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner cancel")
	defer func() { c.done(err, "chat", owner) }()
	if err != nil {
		return err
	}
	if strings.TrimSpace(key) == "" {
		return bad("idempotency_key", "is required")
	}
	if err = checkKey(key); err != nil {
		return err
	}
	release, err := s.statuses.take(ctx, "ask:"+c.a.String()+"/"+g.Name)
	if err != nil {
		return err
	}
	defer release()
	return s.BotStore.CancelQuestion(ctx, question(ctx, c, owner, key))
}

// SweepQuestions retries unfinished card edits, including after a restart.
func (s *Service) SweepQuestions(ctx context.Context) {
	if s.BotStore == nil || s.BotWriter == nil {
		return
	}
	ended, err := s.BotStore.EndedQuestions(ctx)
	if err != nil {
		s.logWarn("reading owner questions", "err", err)
		return
	}
	for _, q := range ended {
		var card ownerCard
		if json.Unmarshal([]byte(q.Card), &card) != nil {
			// Cards sent before an earlier schema have only their plain chat history.
			if page, err := s.BotStore.ChatHistory(ctx, q.Bot, q.Owner, engine.HistoryQuery{AfterID: q.Message - 1, Limit: 1}); err == nil && len(page.Messages) == 1 && page.Messages[0].ID == q.Message {
				card.Body.Text = cut(page.Messages[0].Text, 3800)
			}
		}
		done := card.ended(q)
		err := s.BotWriter.BotEdit(ctx, q.Bot, q.Owner, q.Message, done.Text, done.Entities, nil)
		if err != nil && !errors.Is(err, engine.ErrNotFound) && !strings.Contains(err.Error(), "MESSAGE_NOT_MODIFIED") {
			s.logWarn("closing owner question", "err", err)
			continue
		}
		if err = s.BotStore.QuestionEdited(ctx, q); err != nil {
			s.logWarn("recording question edit", "err", err)
		}
	}
}

// OwnerWaitView is what the owner sent since a cursor.
type OwnerWaitView struct {
	Messages []ChatMessage `json:"messages"`
	// Commands are the messages that are /commands, such as from the
	// bot's menu, taken apart.
	Commands  []OwnerCommand   `json:"commands,omitempty"`
	Presses   []botstore.Press `json:"presses"`
	NewestID  int              `json:"newest_id"`
	NextPress int              `json:"next_press"`
}

// OwnerWait returns the owner's messages to the owner bot after afterID and
// their presses after afterPress, waiting up to seconds for one. These come
// from the paired owner only.
func (s *Service) OwnerWait(ctx context.Context, g policy.Grant, afterID, afterPress, seconds int) (view OwnerWaitView, err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner wait")
	defer func() { c.done(err, "chat", owner, "messages", len(view.Messages)) }()
	if err != nil {
		return OwnerWaitView{}, err
	}
	if afterID < 0 || afterPress < 0 || seconds < 0 || seconds > MaxChatWait {
		return OwnerWaitView{}, bad("wait_seconds", "is 0 to %d, and cursors are not negative", MaxChatWait)
	}
	view = OwnerWaitView{Messages: []ChatMessage{}, Presses: []botstore.Press{}, NewestID: afterID, NextPress: afterPress}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		page, err := s.BotStore.ChatHistory(ctx, c.a, owner, engine.HistoryQuery{AfterID: afterID, Limit: 100})
		if err != nil && !errors.Is(err, engine.ErrNotFound) {
			return OwnerWaitView{}, err
		}
		for _, m := range page.Messages {
			view.NewestID = max(view.NewestID, m.ID)
			if !m.Out {
				view.Messages = append(view.Messages, m)
				if cmd, ok := parseCommand(m); ok {
					view.Commands = append(view.Commands, cmd)
				}
			}
		}
		ps, err := s.BotStore.Presses(ctx, c.a, owner, afterPress, 0)
		if err != nil {
			return OwnerWaitView{}, err
		}
		for _, p := range ps {
			view.NextPress = max(view.NextPress, p.ID)
			if p.FromID == owner {
				view.Presses = append(view.Presses, p)
			}
		}
		if len(view.Messages) > 0 || len(view.Presses) > 0 || !time.Now().Before(deadline) {
			if err := s.stillAsked(ctx); err != nil {
				return OwnerWaitView{}, err
			}
			return view, nil
		}
		afterID, afterPress = view.NewestID, view.NextPress
		select {
		case <-ctx.Done():
			return view, engine.WaitOver(ctx)
		case <-time.After(min(time.Second, time.Until(deadline))):
		}
	}
}

// OwnerCommand is a /command the owner sent the bot.
type OwnerCommand struct {
	MessageID int    `json:"message_id"`
	Command   string `json:"command"` // without the slash, in lower case
	Args      string `json:"args,omitempty"`
}

// parseCommand takes apart "/digest@my_bot last week".
func parseCommand(m ChatMessage) (OwnerCommand, bool) {
	text := strings.TrimSpace(m.Text)
	if !strings.HasPrefix(text, "/") || len(text) < 2 {
		return OwnerCommand{}, false
	}
	word, args, _ := strings.Cut(text[1:], " ")
	word, _, _ = strings.Cut(word, "@")
	for _, r := range word {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return OwnerCommand{}, false
		}
	}
	if word == "" || len(word) > 32 {
		return OwnerCommand{}, false
	}
	return OwnerCommand{MessageID: m.ID, Command: strings.ToLower(word), Args: strings.TrimSpace(args)}, true
}

// StatusRequest sets the text of a status message.
type StatusRequest struct {
	Key    string `json:"key"`
	Text   string `json:"text"`
	Format string `json:"format,omitempty"`
}

// StatusView is the status message.
type StatusView struct {
	Key       string `json:"key"`
	MessageID int    `json:"message_id"`
	State     string `json:"state"` // sent or edited
}

// OwnerStatus keeps one message per key in the owner's chat with the bot
// and edits it on each call: a live status, such as working, then done.
func (s *Service) OwnerStatus(ctx context.Context, g policy.Grant, in StatusRequest) (view StatusView, err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner status")
	defer func() { c.done(err, "chat", owner, "message", view.MessageID, "state", view.State) }()
	if err != nil {
		return StatusView{}, err
	}
	if !statusKey.MatchString(in.Key) {
		return StatusView{}, bad("key", "is 1 to 64 letters, digits, - or _")
	}
	parts, err := formatted(in.Text, in.Format)
	switch {
	case err != nil:
		return StatusView{}, err
	case strings.TrimSpace(in.Text) == "":
		return StatusView{}, bad("text", "is required")
	case len(parts) > 1:
		return StatusView{}, bad("text", "fits in one Telegram message (4096 characters)")
	}
	view = StatusView{Key: in.Key}
	// Two calls for one key would both send a message.
	release, err := s.statuses.take(ctx, g.Tenant+"/"+g.Name+"/"+in.Key)
	if err != nil {
		return StatusView{}, err
	}
	defer release()
	st, known, err := s.BotStore.Status(ctx, g.Tenant, g.Name, in.Key)
	if err != nil {
		return StatusView{}, err
	}
	msgID := st.Message
	if known && (st.Bot == "" || st.Bot == c.a.User) && (st.Owner == "" || st.Owner == owner) {
		err = s.BotWriter.BotEdit(ctx, c.a, owner, msgID, parts[0].Text, parts[0].Entities, nil)
		if err == nil || strings.Contains(err.Error(), "MESSAGE_NOT_MODIFIED") {
			view.MessageID, view.State = msgID, "edited"
			return view, s.BotStore.SetStatus(ctx, g.Tenant, g.Name, in.Key, botstore.Status{Message: msgID, Bot: c.a.User, Owner: owner})
		}
		if !errors.Is(err, engine.ErrNotFound) && !errors.Is(err, engine.ErrRejected) {
			return StatusView{}, err // it may stand, changed or not
		}
		// The message is gone or too old to edit: a new one takes its place.
	}
	msgID, err = s.BotWriter.SendTo(ctx, c.a, owner, randomID(), parts[0].Text, engine.SendOptions{Entities: parts[0].Entities})
	if err != nil {
		return StatusView{}, err
	}
	view.MessageID, view.State = msgID, "sent"
	return view, s.BotStore.SetStatus(ctx, g.Tenant, g.Name, in.Key, botstore.Status{Message: msgID, Bot: c.a.User, Owner: owner})
}

var statusKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
