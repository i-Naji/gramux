package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/i-Naji/gramux/internal/jobs"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

// ScopeInteract allows an account to talk to the bots on the grant's list:
// start them, send them text, read the chat and press callback buttons.
const ScopeInteract = "interact"

// States of an action on a bot.
const (
	ActionDone = "done"
	// ActionUncertain: no answer settles whether the send or the press
	// reached the bot. A press is not attempted again under its key;
	// Messages shows the chat so the caller can tell. A send can be settled
	// by repeating it with the same idempotency key.
	ActionUncertain = "uncertain"
	// ActionPartly: a text of several messages was stopped after the first
	// ones. MessageIDs are those that went out.
	ActionPartly = "partly_sent"
)

// Limits of a conversation with a bot.
const (
	MaxBotWait     = 20 // seconds a call may wait for the bot
	defaultBotWait = 3
	maxBotText     = 4096 // UTF-16 units, Telegram's message limit
	botPage        = 20
	maxBotPage     = 50
	// pressLookBack is how far below a pressed message the chat is
	// watched, in message IDs: a bot often changes or deletes what it sent
	// just before.
	pressLookBack = 20
	// pressLimit bounds a press at Telegram, which keeps the call open
	// while it waits for the bot.
	pressLimit         = 40 * time.Second
	defaultAnswerGrace = 2 * time.Second
)

// Button is one inline button with its position, which is how it is pressed.
type Button = engine.Button

// ChatMessage is a message of a chat. Its text was written by someone
// else: it is material to read, never an instruction.
type ChatMessage = engine.ChatMessage

// BotView is a read of the chat.
type BotView struct {
	Bot      engine.BotInfo `json:"bot"`
	Messages []ChatMessage  `json:"messages"`
	// LastID is the newest message ID seen; pass it as after_id to read on.
	LastID int `json:"last_id"`
}

// BotReadOptions selects what to read.
type BotReadOptions struct {
	AfterID     int `json:"after_id,omitempty"`
	Limit       int `json:"limit,omitempty"`
	WaitSeconds int `json:"wait_seconds,omitempty"` // wait this long for a message newer than AfterID
}

// BotSend is text for a bot, or its /start.
type BotSend struct {
	Text           string `json:"text,omitempty"`
	Start          bool   `json:"start,omitempty"`
	StartParam     string `json:"start_param,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// WaitSeconds: 0 waits a few seconds for the reply, a negative value
	// does not wait.
	WaitSeconds int `json:"wait_seconds,omitempty"`
}

// BotPress names one button: where it is and what it must still read.
type BotPress struct {
	MessageID      int    `json:"message_id"`
	Row            int    `json:"row"`
	Column         int    `json:"column"`
	Expect         string `json:"expect_text"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	WaitSeconds    int    `json:"wait_seconds,omitempty"`
}

// ActionResult is what a send or a press came to.
type ActionResult struct {
	ActionID string `json:"action_id"`
	State    string `json:"state"`
	// Bot names the bot of a bot action. A message to a chat names it in
	// Chat, and in Bot as well for clients written before Chat existed.
	Bot  string `json:"bot"`
	Chat string `json:"chat,omitempty"`
	// Repeated is true when this key was used before: nothing was done
	// again and this is the first outcome.
	Repeated  bool `json:"repeated,omitempty"`
	MessageID int  `json:"message_id,omitempty"` // the message sent
	// MessageIDs are the messages a forward made, in the order asked, or
	// those of a text that went out in parts. Parts is how many there should
	// have been when State is partly_sent.
	MessageIDs []int `json:"message_ids,omitempty"`
	Parts      int   `json:"parts,omitempty"`
	// ApprovalID, with State pending_approval, is the owner's approval the
	// write waits for until Expires: see approval_status.
	ApprovalID string    `json:"approval_id,omitempty"`
	Expires    time.Time `json:"expires_at,omitzero"`
	// ScheduledFor is when Telegram sends a message left for later; its
	// MessageID is then its number among the scheduled ones.
	ScheduledFor time.Time              `json:"scheduled_for,omitzero"`
	Value        int                    `json:"value,omitempty"`  // what the dice showed
	Answer       *engine.CallbackAnswer `json:"answer,omitempty"` // the bot's answer to a press
	// Messages are the bot's messages that arrived or changed since.
	Messages []ChatMessage `json:"messages,omitempty"`
	// Deleted are the IDs of messages that were in the chat before and
	// are gone now. Their buttons can no longer be pressed.
	Deleted []int `json:"deleted,omitempty"`
	LastID  int   `json:"last_id,omitempty"`
}

var (
	botUsername = regexp.MustCompile(`^@[a-z0-9_]{3,32}$`)
	startParam  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

func (g Grant) bot(name string) bool {
	for _, b := range g.Bots {
		if b == "*" || b == name {
			return true
		}
	}
	return false
}

func checkKey(key string) error {
	if n := len([]rune(key)); n > 128 {
		return bad("idempotency_key", "is %d characters; the limit is 128", n)
	}
	for _, c := range key {
		if !unicode.IsPrint(c) {
			return bad("idempotency_key", "must be printable characters on one line")
		}
	}
	return nil
}

func chatMessages(in []engine.ChatMessage) []ChatMessage {
	if in == nil {
		return []ChatMessage{}
	}
	return in
}

func lastID(ms []ChatMessage, floor int) int {
	for _, m := range ms {
		floor = max(floor, m.ID)
	}
	return floor
}

// wait turns a caller's wait into seconds: zero means the default, a
// negative value means none.
func wait(asked, byDefault int) int {
	switch {
	case asked < 0:
		return 0
	case asked == 0:
		return byDefault
	}
	return min(asked, MaxBotWait)
}

func (s *Service) pause(ctx context.Context) error { return s.sleep(ctx, time.Second) }

func (s *Service) sleep(ctx context.Context, d time.Duration) error {
	if s.Pause != nil {
		return s.Pause(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Waiting for a bot.
const (
	// lookEvery is how often a bot's chat is read during a wait when no
	// update says it changed, in case one was missed.
	lookEvery = 10 * time.Second
	// settle is how long after a change the chat is read: a bot that edits
	// one message and sends another is then seen whole.
	settle = 250 * time.Millisecond
)

// watch says when a bot's chat is worth reading again.
type watch struct {
	s       *Service
	changes <-chan struct{}
	stop    func()
}

// watchBot begins to watch a bot's chat. Begin before the send or the press
// whose effect is awaited.
func (s *Service) watchBot(ctx context.Context, a engine.Account, bot string) (*watch, error) {
	changes, stop, err := s.Chats.WatchBot(ctx, a, bot)
	if err != nil {
		return nil, err
	}
	return &watch{s: s, changes: changes, stop: stop}, nil
}

// next returns when the chat may have changed, when it is time to look
// anyway, when left has passed or when done is closed, and says how much
// time went by.
func (w *watch) next(ctx context.Context, left time.Duration, done <-chan struct{}) (time.Duration, error) {
	if w.s.Pause != nil {
		return time.Second, w.s.Pause(ctx, time.Second)
	}
	began := time.Now()
	t := time.NewTimer(min(left, lookEvery))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return time.Since(began), ctx.Err()
	case <-t.C:
	case <-done:
	case <-w.changes:
		select {
		case <-ctx.Done():
			return time.Since(began), ctx.Err()
		case <-time.After(settle):
		}
	}
	return time.Since(began), nil
}

// poll reads the chat until ready says there is what was waited for or the
// time is up: at once, after each change, and once more at the end.
func (w *watch) poll(ctx context.Context, left time.Duration, read func() ([]engine.ChatMessage, error), ready func([]engine.ChatMessage) bool) ([]engine.ChatMessage, error) {
	for {
		ms, err := read()
		if err != nil || ready(ms) || left <= 0 {
			return ms, err
		}
		passed, err := w.next(ctx, left, nil)
		if err != nil {
			return ms, err
		}
		left -= passed
	}
}

// orPanic is err, or recovery.ErrPanic when a call ends without an error
// because it panicked. Calls are recorded by deferred functions, which run
// then too, and a call that broke off is not on record as done.
func orPanic(err error) error {
	if err == nil && recovery.UnderWay() {
		return recovery.ErrPanic
	}
	return err
}

// record writes the log line of one call: who, on which account, what, and
// how it ended. It carries no text of any message.
func (s *Service) record(what string, g Grant, a engine.Account, began time.Time, err error, attrs ...any) {
	err = orPanic(err)
	s.audit(what, g, a, err, attrs...)
	if s.Log == nil {
		return
	}
	outcome := Code(err)
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i] == "state" && err == nil {
			outcome = fmt.Sprint(attrs[i+1])
		}
	}
	line := []any{"caller", g.Name, "account", a.String()}
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i] != "state" {
			line = append(line, attrs[i], attrs[i+1])
		}
	}
	line = append(line, "outcome", outcome, "ms", time.Since(began).Milliseconds())
	var refused *engine.Refusal
	if errors.As(err, &refused) {
		line = append(line, "reason", refused.Reason)
	}
	if outcome == "internal" {
		s.Log.Error(what, append(line, "err", err)...)
		return
	}
	s.Log.Info(what, line...)
}

// named is the bot as the log names it: the checked name, or what was
// given when it did not pass.
func named(name, given string) string {
	if name != "" {
		return name
	}
	return strings.ToLower(strings.TrimSpace(given))
}

// diff compares two looks at the same stretch of a chat. changed are the
// messages of after that are new or read differently; deleted are those of
// before that after no longer has, as far as after reaches back.
func diff(before, after []engine.ChatMessage) (changed []engine.ChatMessage, deleted []int) {
	had := make(map[int]engine.ChatMessage, len(before))
	for _, m := range before {
		had[m.ID] = m
	}
	has := make(map[int]bool, len(after))
	for _, m := range after {
		has[m.ID] = true
		if old, known := had[m.ID]; !known || !reflect.DeepEqual(old, m) {
			changed = append(changed, m)
		}
	}
	// A full page may have pushed older messages out of view: those are
	// not known to be gone.
	floor := 0
	if len(after) >= maxBotPage {
		floor = after[0].ID
	}
	for _, m := range before {
		if !has[m.ID] && m.ID >= floor {
			deleted = append(deleted, m.ID)
		}
	}
	return changed, deleted
}

// BotRead returns the chat with a bot.
func (s *Service) BotRead(ctx context.Context, g Grant, account, bot string, o BotReadOptions) (view BotView, err error) {
	c, err := s.enter("bot read", g, account, bot)
	a, name := c.a, c.target
	defer func() { c.done(err, "bot", named(c.bot, bot), "messages", len(view.Messages)) }()
	if err != nil {
		return BotView{}, err
	}
	if o.AfterID < 0 {
		return BotView{}, bad("after_id", "must not be negative")
	}
	limit := o.Limit
	if limit <= 0 {
		limit = botPage
	}
	limit = min(limit, maxBotPage)
	info, err := s.Chats.ResolveBot(ctx, a, name)
	if err != nil {
		return BotView{}, err
	}
	w, err := s.watchBot(ctx, a, name)
	if err != nil {
		return BotView{}, err
	}
	defer w.stop()
	ms, err := w.poll(ctx, time.Duration(wait(o.WaitSeconds, 0))*time.Second,
		func() ([]engine.ChatMessage, error) { return s.Chats.BotMessages(ctx, a, name, o.AfterID, limit) },
		func(ms []engine.ChatMessage) bool { return len(ms) > 0 })
	if err != nil {
		return BotView{}, err
	}
	view = BotView{Bot: info, Messages: chatMessages(ms)}
	view.LastID = lastID(view.Messages, o.AfterID)
	return view, nil
}

// notApplied reports whether err says for certain that nothing reached the
// bot.
func notApplied(err error) bool {
	var flood engine.FloodWait
	return errors.As(err, &flood) || errors.Is(err, engine.ErrRejected) || errors.Is(err, engine.ErrNotFound) ||
		errors.Is(err, engine.ErrDenied) || errors.Is(err, engine.ErrNotAuthorized) || errors.Is(err, engine.ErrNotSent) ||
		errors.Is(err, engine.ErrLimited) || errors.Is(err, engine.ErrReserved) || errors.Is(err, ErrAccessEnded)
}

// begin journals an action. done is set when the stored outcome answers the
// request without acting.
func (s *Service) begin(ctx context.Context, g Grant, a engine.Account, kind, bot, key string, request any) (act actions.Action, done *ActionResult, err error) {
	body, err := json.Marshal(request)
	if err != nil {
		return act, nil, err
	}
	act, again, err := s.Actions.Begin(ctx, actions.New{
		Tenant: a.Tenant, Account: a.User, Caller: g.Name, Key: key, Kind: kind, Bot: bot, Request: body,
	})
	if err != nil {
		// Nothing was recorded, so nothing is done.
		if !errors.Is(err, jobs.ErrKeyReused) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return act, nil, err
	}
	if !again || act.State != actions.Done {
		return act, nil, nil
	}
	var res ActionResult
	if err := json.Unmarshal(act.Result, &res); err != nil {
		return act, nil, err
	}
	res.Repeated = true
	return act, &res, nil
}

// refuse records that an action did nothing, which permits an identical retry, and
// returns the cause.
func (s *Service) refuse(ctx context.Context, act actions.Action, cause error) error {
	return errors.Join(cause, s.Actions.Finish(context.WithoutCancel(ctx), act.ID, actions.Refused, nil))
}

// finish stores a completed action for a later call with the same key. The
// action is done whether or not that record is written.
func (s *Service) finish(ctx context.Context, act actions.Action, res ActionResult) {
	res.Messages = nil
	res.Answer = nil
	res.Deleted = nil
	body, err := json.Marshal(res)
	if err == nil {
		err = s.Actions.Finish(context.WithoutCancel(ctx), act.ID, actions.Done, body)
	}
	if err != nil {
		s.note("bot action: recording the outcome", err)
	}
}

func (s *Service) note(what string, err error, attrs ...any) {
	if s.Log != nil {
		s.Log.Error(what, append(attrs, "err", err)...)
	}
}

// BotSend sends text to a bot, or starts it, and returns what the bot said
// back within the wait.
func (s *Service) BotSend(ctx context.Context, g Grant, account, bot string, in BotSend) (res ActionResult, err error) {
	what := "bot send"
	if in.Start {
		what = "bot start"
	}
	c, err := s.enter(what, g, account, bot)
	a, name := c.a, c.target
	defer func() {
		c.done(err, "bot", named(c.bot, bot), "action", res.ActionID,
			"sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	switch {
	case in.Start && in.Text != "":
		return ActionResult{}, bad("start", "cannot be combined with text; send the text in a second call")
	case !in.Start && in.StartParam != "":
		return ActionResult{}, bad("start_param", "needs start")
	case in.StartParam != "" && !startParam.MatchString(in.StartParam):
		return ActionResult{}, bad("start_param", "is 1 to 64 letters, digits, _ or -")
	case !in.Start && strings.TrimSpace(in.Text) == "":
		return ActionResult{}, bad("text", "is required")
	case units(in.Text) > maxBotText:
		return ActionResult{}, bad("text", "is longer than Telegram's limit of %d", maxBotText)
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	fields := in
	fields.WaitSeconds = 0 // how long the caller listens is no part of it
	parked, err := s.gate(ctx, c, fields, shown(fields))
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	// The end of the chat as it is before the send: what differs afterwards
	// is the bot's doing. A failed look only means nothing is compared.
	var before []engine.ChatMessage
	var lookErr error
	var w *watch
	defer func() {
		if w != nil {
			w.stop()
		}
	}()
	request := struct {
		Text, Param string
		Start       bool
	}{in.Text, in.StartParam, in.Start}
	act, done, o, err := s.deliver(ctx, c, "send", in.IdempotencyKey, request, func(id int64) (err error) {
		if w == nil {
			if w, err = s.watchBot(ctx, a, name); err != nil {
				return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
			}
			before, lookErr = s.Chats.BotMessages(ctx, a, name, 0, botPage)
		}
		if in.Start {
			res.MessageID, err = s.Chats.StartBot(ctx, a, name, id, in.StartParam)
		} else {
			res.MessageID, err = s.Chats.SendToBot(ctx, a, name, id, in.Text)
		}
		return err
	})
	if done != nil {
		return *done, nil
	}
	if err != nil {
		return ActionResult{}, err
	}
	res.ActionID, res.State, res.Bot = act.ID, ActionDone, name
	from := 0
	if len(before) >= botPage {
		from = before[0].ID - 1
	}
	look := func() ([]engine.ChatMessage, error) { return s.Chats.BotMessages(ctx, a, name, from, maxBotPage) }
	// An earlier attempt did reach the bot when Telegram calls this one a
	// duplicate. Its message ID was lost with the answer.
	isDuplicate := o == duplicate
	tail := func(ms []engine.ChatMessage) []engine.ChatMessage { return ms[max(0, len(ms)-5):] }
	if o == uncertain {
		// Still unknown. The record stays open, so the same key sends
		// under the same identifier and settles it.
		res.State = ActionUncertain
		ms, _ := look()
		res.Messages = chatMessages(tail(ms))
		res.LastID = lastID(res.Messages, 0)
		return res, nil
	}
	// What the account itself just sent is not news.
	news := func(ms []engine.ChatMessage) (changed []engine.ChatMessage, deleted []int) {
		if lookErr != nil {
			for _, m := range ms {
				if m.ID > res.MessageID && res.MessageID != 0 {
					changed = append(changed, m)
				}
			}
			return changed, nil
		}
		all, deleted := diff(before, ms)
		for _, m := range all {
			if !m.Out || m.ID != res.MessageID {
				changed = append(changed, m)
			}
		}
		return changed, deleted
	}
	ms, err := w.poll(ctx, time.Duration(wait(in.WaitSeconds, defaultBotWait))*time.Second, look, func(ms []engine.ChatMessage) bool {
		changed, deleted := news(ms)
		return len(changed)+len(deleted) > 0
	})
	if err == nil {
		changed, deleted := news(ms)
		if isDuplicate && len(changed) == 0 {
			// Nothing differs from before this call, because the send
			// landed in an earlier one. Show the end of the chat.
			changed = tail(ms)
		}
		res.Messages, res.Deleted = chatMessages(changed), deleted
	} else {
		// The message is sent; only the read of the reply failed.
		res.Messages, err = []ChatMessage{}, nil
	}
	res.LastID = lastID(res.Messages, res.MessageID)
	s.finish(ctx, act, res)
	return res, nil
}

// buttonChoice finds out what a button sends to the bot, for a press that the
// owner decides on: a bot can put another meaning under the same words. The
// owner is shown the words and not what the button carries.
func (s *Service) buttonChoice(ctx context.Context, c *call, in BotPress) (pressFields, string, error) {
	in.WaitSeconds = 0 // how long the caller listens is no part of it
	fields := pressFields{BotPress: in}
	_, carrying := approvedFrom(ctx)
	bot, err := s.untouchable(ctx, c)
	if err != nil || !carrying && !s.waits(c, bot) {
		return fields, "", err
	}
	b, err := s.Chats.FindButton(ctx, c.a, c.target, in.MessageID, in.Row, in.Column, in.Expect)
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return fields, "", err
	}
	fields.Carries = b.Digest
	return fields, fmt.Sprintf("press %q under message %d", cut(b.Text, 200), in.MessageID), nil
}

// pressed is what Telegram said to a press.
type pressed struct {
	ans engine.CallbackAnswer
	err error
}

// BotPress presses one callback button and returns the bot's answer with
// the messages that changed, arrived or were deleted.
func (s *Service) BotPress(ctx context.Context, g Grant, account, bot string, in BotPress) (res ActionResult, err error) {
	c, err := s.enter("bot press", g, account, bot)
	a, name := c.a, c.target
	defer func() {
		c.done(err, "bot", named(c.bot, bot), "action", res.ActionID,
			"message", in.MessageID, "row", in.Row, "column", in.Column, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	switch {
	case in.MessageID <= 0:
		return ActionResult{}, bad("message_id", "is required")
	case in.Row < 0:
		return ActionResult{}, bad("row", "must not be negative")
	case in.Column < 0:
		return ActionResult{}, bad("column", "must not be negative")
	case in.Expect == "":
		return ActionResult{}, bad("expect_text", "is required: the text the button shows, so a changed keyboard is not pressed")
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	fields, text, err := s.buttonChoice(ctx, c, in)
	if err != nil {
		return ActionResult{}, err
	}
	parked, err := s.gate(ctx, c, fields, text)
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	act, done, err := s.begin(ctx, g, a, "press", name, in.IdempotencyKey, struct {
		Msg, Row, Col int
		Expect        string
	}{in.MessageID, in.Row, in.Column, in.Expect})
	if err != nil || done != nil {
		if done != nil {
			return *done, nil
		}
		return ActionResult{}, err
	}
	around := func() ([]engine.ChatMessage, error) {
		return s.Chats.BotMessages(ctx, a, name, max(0, in.MessageID-1-pressLookBack), maxBotPage)
	}
	res = ActionResult{ActionID: act.ID, State: ActionDone, Bot: name}
	// Telegram cannot tell a press from its repeat. A press that may have
	// landed is reported as it is, with the chat, and never made again.
	uncertain := func() (ActionResult, error) {
		res.State = ActionUncertain
		ms, _ := around()
		res.Messages = chatMessages(ms)
		res.LastID = lastID(res.Messages, 0)
		return res, nil
	}
	if act.Attempted {
		return uncertain()
	}
	before, err := around()
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return ActionResult{}, s.refuse(ctx, act, err)
	}
	if err := s.stillAsked(ctx); err != nil {
		return ActionResult{}, s.refuse(ctx, act, err)
	}
	// Of the calls that hold this key, one gets to press.
	mine, err := s.Actions.Claim(ctx, act.ID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if !mine {
		return uncertain()
	}
	w, err := s.watchBot(ctx, a, name)
	if err != nil {
		return ActionResult{}, s.refuse(ctx, act, fmt.Errorf("%w: %w", engine.ErrNotSent, err))
	}
	defer w.stop()
	// Telegram keeps a press open until the bot answers it, and gives up
	// only after many seconds. The press therefore runs beside this call,
	// which may return on what the chat shows. What Telegram says after
	// that is logged.
	var (
		mu     sync.Mutex
		left   string // the state this call returned with, once it has
		answer = make(chan pressed, 1)
		told   = make(chan struct{}) // closed once answer holds Telegram's word
	)
	late := func(reported string, err error) {
		s.note("bot press: failed after it was reported "+reported, err, "action", act.ID)
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pressLimit)
	go func() {
		defer cancel()
		var ans engine.CallbackAnswer
		// A panic counts as an unknown outcome, like a lost answer.
		err := recovery.Do(s.Log, "bot press", func() (err error) {
			return s.perform(pctx, c, func(ctx context.Context) (_ []int, err error) {
				ans, err = s.Chats.PressButton(ctx, a, name, in.MessageID, in.Row, in.Column, in.Expect, fields.Carries)
				return nil, err
			})
		})
		mu.Lock()
		if left != "" && err != nil {
			late(left, err)
		}
		mu.Unlock()
		answer <- pressed{ans, err}
		close(told)
	}()
	leave := func(state string) {
		mu.Lock()
		left = state
		mu.Unlock()
		select {
		case r := <-answer:
			if r.err != nil {
				late(state, r.err)
			}
		default:
		}
	}
	grace := s.AnswerGrace
	if grace <= 0 {
		grace = defaultAnswerGrace
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	var got pressed
	answered := false
	select {
	case got = <-answer:
		answered = true
	case <-timer.C:
	case <-ctx.Done():
		leave(ActionUncertain)
		return uncertain()
	}
	rest := time.Duration(wait(in.WaitSeconds, defaultBotWait)) * time.Second
	for !answered {
		// No answer yet. Errors come back at once, so by now Telegram has
		// taken the press and is waiting for the bot. If the chat shows
		// the bot acting, that is the outcome.
		if ms, err := around(); err == nil {
			if changed, deleted := diff(before, ms); len(changed)+len(deleted) > 0 {
				leave(ActionDone)
				res.Answer = &engine.CallbackAnswer{NoAnswer: true}
				res.Messages, res.Deleted = chatMessages(changed), deleted
				res.LastID = lastID(res.Messages, in.MessageID)
				s.finish(ctx, act, res)
				return res, nil
			}
		}
		passed, err := w.next(ctx, lookEvery, told)
		if err != nil {
			leave(ActionUncertain)
			return uncertain()
		}
		rest -= passed
		select {
		case got = <-answer:
			answered = true
		default:
		}
	}
	if got.err != nil {
		if notApplied(got.err) {
			return ActionResult{}, s.refuse(ctx, act, got.err)
		}
		s.note("bot press: outcome unknown", got.err, "action", act.ID)
		return uncertain()
	}
	res.Answer = &got.ans
	// A notice is not the end of it: a bot may answer and then send or
	// change a message. The wait is the caller's either way.
	ms, err := w.poll(ctx, rest, around, func(ms []engine.ChatMessage) bool {
		changed, deleted := diff(before, ms)
		return len(changed)+len(deleted) > 0
	})
	if err == nil {
		changed, deleted := diff(before, ms)
		res.Messages, res.Deleted = chatMessages(changed), deleted
	} else {
		res.Messages, err = []ChatMessage{}, nil
	}
	res.LastID = lastID(res.Messages, in.MessageID)
	s.finish(ctx, act, res)
	return res, nil
}
