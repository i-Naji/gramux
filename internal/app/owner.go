package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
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
	fields := struct {
		Text, Format string
		Buttons      [][]engine.OutButton `json:",omitempty"`
	}{in.Text, in.Format, in.Buttons}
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
	Question       string   `json:"question"`
	Options        []string `json:"options,omitempty"`
	Format         string   `json:"format,omitempty"`
	IdempotencyKey string   `json:"idempotency_key"`
	WaitSeconds    int      `json:"wait_seconds,omitempty"`
}

// AskView is where a question stands.
type AskView struct {
	AskID  int    `json:"ask_id"` // the question's message id
	State  string `json:"state"`  // answered, waiting, or uncertain: it may not have arrived
	Choice string `json:"choice,omitempty"`
	Index  *int   `json:"option,omitempty"`
	Text   string `json:"text,omitempty"` // a typed answer
	At     string `json:"answered_at,omitempty"`
}

// maxAskOptions is how many choices a question may offer.
const maxAskOptions = 8

// AskOwner asks the owner a question, with buttons for its options, and
// waits up to WaitSeconds for the answer: a press, or the owner's next
// message. Asking again with the same key does not ask twice: it waits for
// the same question.
func (s *Service) AskOwner(ctx context.Context, g policy.Grant, in Ask) (view AskView, err error) {
	c, owner, err := s.ownerLine(ctx, g, "owner ask")
	defer func() { c.done(err, "chat", owner, "message", view.AskID, "state", view.State) }()
	if err != nil {
		return AskView{}, err
	}
	switch {
	case len(in.Options) > maxAskOptions:
		return AskView{}, bad("options", "has at most %d choices", maxAskOptions)
	case in.WaitSeconds < 0 || in.WaitSeconds > MaxChatWait:
		return AskView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	var buttons [][]engine.OutButton
	for i, o := range in.Options {
		if strings.TrimSpace(o) == "" || len([]rune(o)) > maxButtonText {
			return AskView{}, bad("options", "each is 1 to %d characters", maxButtonText)
		}
		buttons = append(buttons, []engine.OutButton{{Text: o, Data: "ask:" + strconv.Itoa(i)}})
	}
	res, err := s.sendOwner(ctx, c, owner, "owner ask", OwnerMessage{Text: in.Question, Format: in.Format, IdempotencyKey: in.IdempotencyKey, Buttons: buttons})
	if err != nil {
		return AskView{}, err
	}
	asked := res.MessageID
	if len(res.MessageIDs) > 0 {
		asked = res.MessageIDs[len(res.MessageIDs)-1] // the part with the buttons
	}
	if asked == 0 {
		// It may not have arrived, or nobody knows its number. What the owner
		// wrote before must not pass for the answer.
		return AskView{State: ActionUncertain}, nil
	}
	view = AskView{AskID: asked, State: "waiting"}
	ctx, done := s.Work.Waiting(ctx)
	defer done()
	deadline := time.Now().Add(time.Duration(in.WaitSeconds) * time.Second)
	seen, stop := s.BotStore.Hub.Subscribe(botstore.Key(c.a, owner))
	defer stop()
	for {
		if found, err := s.answer(ctx, c.a, owner, asked, in.Options, &view); err != nil {
			return view, err
		} else if found {
			if err := s.stillAsked(ctx); err != nil {
				return AskView{AskID: asked, State: "waiting"}, err
			}
			return view, nil
		}
		if !time.Now().Before(deadline) {
			return view, nil
		}
		var werr error
		if seen, werr = s.BotStore.Hub.Wait(ctx, botstore.Key(c.a, owner), seen, time.Until(deadline)); werr != nil {
			return view, engine.WaitOver(ctx)
		}
	}
}

// answer looks for the owner's answer to a question: a press of one of its
// buttons, or the owner's first message after it.
func (s *Service) answer(ctx context.Context, bot engine.Account, owner string, asked int, options []string, view *AskView) (bool, error) {
	presses, err := s.BotStore.PressesOn(ctx, bot, owner, asked)
	if err != nil {
		return false, err
	}
	for _, p := range presses {
		if p.FromID != owner {
			continue
		}
		if i, err := strconv.Atoi(strings.TrimPrefix(p.Data, "ask:")); err == nil && strings.HasPrefix(p.Data, "ask:") && i >= 0 && i < len(options) {
			view.State, view.Choice, view.Index, view.At = "answered", options[i], &i, p.At.Format(time.RFC3339)
			return true, nil
		}
	}
	page, err := s.BotStore.ChatHistory(ctx, bot, owner, engine.HistoryQuery{AfterID: asked, Limit: 20})
	if err != nil && !errors.Is(err, engine.ErrNotFound) {
		return false, err
	}
	for _, m := range page.Messages {
		if !m.Out && strings.TrimSpace(m.Text) != "" {
			view.State, view.Text, view.At = "answered", m.Text, m.Date.Format(time.RFC3339)
			return true, nil
		}
	}
	return false, nil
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
