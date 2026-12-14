package app

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// Limits of the calls below.
const (
	minAhead      = time.Minute
	maxAhead      = 365 * 24 * time.Hour
	DefaultDoing  = 5
	MaxDoing      = 45
	renewDoing    = 4 * time.Second // Telegram shows it for about six
	maxVotersPage = 50
)

// later checks the time a message is left for, and returns the options of
// its send. Once the time has passed it is only good for a key used before,
// which settles what became of the first call.
func (s *Service) later(ctx context.Context, g policy.Grant, a engine.Account, chat string, at time.Time, replyTo int, key string) (engine.SendOptions, error) {
	o := engine.SendOptions{ReplyTo: replyTo, At: at}
	if replyTo < 0 {
		return o, bad("reply_to", "must not be negative")
	}
	if at.IsZero() {
		return o, nil
	}
	if _, own, err := s.ownSaved(ctx, a, chat); err != nil {
		return o, err
	} else if own && s.ApprovalsInSaved && replyTo != 0 {
		// It gets its number when Telegram sends it, and nothing would tell it
		// from an answer of the owner.
		return o, errReserved
	}
	switch ahead := at.Sub(s.Now()); {
	case ahead > maxAhead:
		return o, bad("send_at", "is at most a year ahead")
	case ahead < minAhead:
		known := false
		if key != "" && s.Actions != nil {
			var err error
			if known, err = s.Actions.Known(ctx, a.Tenant, a.User, g.Name, key); err != nil {
				return o, err
			}
		}
		if !known {
			return o, bad("send_at", "is at least a minute ahead")
		}
	}
	return o, nil
}

// CardRequest is a place, a contact or a throw of dice for a chat.
type CardRequest struct {
	engine.Card
	ReplyTo        int       `json:"reply_to,omitempty"`
	SendAt         time.Time `json:"send_at,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
}

// dice are the emoji Telegram throws.
var dice = []string{"🎲", "🎯", "🏀", "⚽", "🎳", "🎰"}

var phone = regexp.MustCompile(`^\+?[0-9]{5,15}$`)

func checkCard(c engine.Card) error {
	set := 0
	for _, has := range []bool{c.Place != nil, c.Contact != nil, c.Dice != ""} {
		if has {
			set++
		}
	}
	if set != 1 {
		return bad("card", "is one of place, contact and dice")
	}
	switch {
	case c.Dice != "":
		if !slices.Contains(dice, c.Dice) {
			return bad("dice", "is one of %s", strings.Join(dice, " "))
		}
	case c.Place != nil:
		p := c.Place
		switch {
		case !(p.Lat >= -90 && p.Lat <= 90):
			return bad("place.lat", "is between -90 and 90")
		case !(p.Long >= -180 && p.Long <= 180):
			return bad("place.long", "is between -180 and 180")
		case p.Title == "" && p.Address != "":
			return bad("place.title", "is required with an address")
		case units(p.Title) > maxQuestion || units(p.Address) > maxQuestion:
			return bad("place.title", "and address are at most %d characters each", maxQuestion)
		}
	default:
		switch n := c.Contact; {
		case !phone.MatchString(n.Phone):
			return bad("contact.phone", "is a phone number: digits, with or without +")
		case strings.TrimSpace(n.FirstName) == "" || units(n.FirstName) > 64 || units(n.LastName) > 64:
			return bad("contact.first_name", "is required; names are at most 64 characters")
		}
	}
	return nil
}

// CardSend sends a place, a contact or a throw of dice to a chat of the
// send list, journaled like any send. Value is what the dice showed.
func (s *Service) CardSend(ctx context.Context, g policy.Grant, account, chat string, in CardRequest) (res ActionResult, err error) {
	c, err := s.enter("card send", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "action", res.ActionID, "sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := checkCard(in.Card); err != nil {
		return ActionResult{}, err
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, c.a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	c.on(nil, in.ReplyTo)
	request := in
	request.IdempotencyKey = ""
	c.entry, c.sendAt = entry{"card", in.IdempotencyKey, request}, in.SendAt
	parked, err := s.gate(ctx, c, in, shown(in))
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	return s.journaled(ctx, c, write{result: ActionResult{ScheduledFor: in.SendAt},
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageID, sent.Value, err = s.Chats.SendCard(ctx, c.a, chat, id, in.Card, o)
				return sentNow(in.SendAt, sent.MessageID), err
			})
		}})
}

// ScheduledList returns the messages waiting to be sent to a chat of the
// read list, the next one first. Their dates are when they go out, and
// their ids are good for ScheduledChange only.
func (s *Service) ScheduledList(ctx context.Context, g policy.Grant, account, chat string) (view ChatView, err error) {
	c, err := s.enter("scheduled list", g, account, chat)
	defer func() { c.done(err, "chat", chat, "messages", len(view.Messages)) }()
	if err != nil {
		return ChatView{}, err
	}
	ms, err := s.Chats.Scheduled(ctx, c.a, chat)
	if err != nil {
		return ChatView{}, err
	}
	return ChatView{Chat: chat, Messages: chatMessages(ms)}, nil
}

// ScheduledRequest sends scheduled messages now ("send_now"), or deletes
// them unsent ("delete"), which needs the delete scope.
type ScheduledRequest struct {
	MessageIDs []int  `json:"message_ids"`
	Do         string `json:"do"`
}

// ScheduledChange does it.
func (s *Service) ScheduledChange(ctx context.Context, g policy.Grant, account, chat string, in ScheduledRequest) (res Changed, err error) {
	what := map[string]string{"send_now": "scheduled send now", "delete": "scheduled delete"}[in.Do]
	if what == "" {
		return Changed{}, bad("do", "is send_now or delete")
	}
	c, err := s.enter(what, g, account, chat)
	defer func() { c.done(err, "chat", chat, "do", in.Do, "messages", len(in.MessageIDs)) }()
	if err != nil {
		return Changed{}, err
	}
	if err := messageIDs(in.MessageIDs); err != nil {
		return Changed{}, err
	}
	// Scheduled messages have numbers of their own, which say nothing about
	// the messages of the chat. One that is sent now can answer a card; one that
	// is deleted can be the owner's answer.
	if in.Do == "delete" {
		c.on(everyMessage, 0)
	} else {
		c.on(nil, 0)
	}
	if _, err := s.untouchable(ctx, c); err != nil {
		return Changed{}, err // before anything is asked about it
	}
	waiting, err := s.Chats.Scheduled(ctx, c.a, chat)
	if err != nil {
		return Changed{}, err
	}
	fields := scheduledFields{ScheduledRequest: in}
	describe := func(m engine.ChatMessage) scheduledMessage {
		return scheduledMessage{m.Date.Unix(), m.ID, m.Text, m.Media, m.ReplyTo, m.Links, m.Digest}
	}
	preview := ""
	for _, id := range in.MessageIDs {
		i := slices.IndexFunc(waiting, func(m engine.ChatMessage) bool { return m.ID == id })
		if i < 0 {
			return Changed{}, fmt.Errorf("%w: no message %d is waiting to be sent to %s", engine.ErrNotFound, id, chat)
		}
		m := waiting[i]
		fields.Messages = append(fields.Messages, describe(m))
		preview += fmt.Sprintf("message %d, due %s", m.ID, showValue(m.Date))
		if m.ReplyTo != 0 {
			preview += fmt.Sprintf(", answers message %d", m.ReplyTo)
		}
		if m.Media != "" {
			preview += ", with " + m.Media
		}
		preview += "\n" + linkFacts(m.Links, m.Buttons) + textLines(cut(m.Text, maxField)) + "\n"
		if in.Do == "send_now" {
			c.on(nil, m.ReplyTo)
		}
	}
	parked, err := s.gate(ctx, c, fields, preview)
	if err != nil || parked != nil {
		return parkedChange(c, in.MessageIDs, parked), err
	}
	var sent []int
	if err := s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
		if isCarrying(ctx) {
			same := func(ctx context.Context) error {
				now, err := s.Chats.Scheduled(ctx, c.a, chat)
				if err != nil {
					return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
				}
				for _, want := range fields.Messages {
					i := slices.IndexFunc(now, func(m engine.ChatMessage) bool { return m.ID == want.ID })
					if i < 0 || !reflect.DeepEqual(describe(now[i]), want) {
						return errChanged
					}
				}
				return s.stillAsked(ctx)
			}
			if paced, ok := s.Chats.(interface {
				BeforeScheduled(context.Context, func(context.Context) error) context.Context
			}); ok {
				ctx = paced.BeforeScheduled(ctx, same)
			} else if err := same(ctx); err != nil {
				return nil, err
			}
		}
		if in.Do == "delete" {
			return nil, s.Chats.DropScheduled(ctx, c.a, chat, in.MessageIDs)
		}
		sent, err = s.Chats.SendScheduled(ctx, c.a, chat, in.MessageIDs)
		return sent, err
	}); err != nil {
		return Changed{}, err
	}
	done := map[string]string{"send_now": "sent", "delete": "deleted"}[in.Do]
	return Changed{Chat: chat, Done: done, MessageIDs: in.MessageIDs, SentIDs: sent}, nil
}

// DraftsView is the drafts of the chats on the read list.
type DraftsView struct {
	Drafts []engine.Draft `json:"drafts"`
}

// DraftList returns what the person began to write in the chats of the read
// list.
func (s *Service) DraftList(ctx context.Context, g policy.Grant, account string) (view DraftsView, err error) {
	c, err := s.enter("drafts", g, account, "")
	g = c.g
	defer func() { c.done(err, "drafts", len(view.Drafts)) }()
	if err != nil {
		return DraftsView{}, err
	}
	all, err := s.Chats.Drafts(ctx, c.a)
	if err != nil {
		return DraftsView{}, err
	}
	view.Drafts = []engine.Draft{}
	for _, d := range all {
		if g.Readable(d.Chat) {
			view.Drafts = append(view.Drafts, d)
		}
	}
	return view, nil
}

// DraftRequest is text to leave in a chat's input field, unsent. Replace
// allows it to take the place of a draft that is there.
type DraftRequest struct {
	Text    string `json:"text"`
	ReplyTo int    `json:"reply_to,omitempty"`
	Replace bool   `json:"replace,omitempty"`
}

// DraftSave leaves a draft in a chat of the send list for the person to
// look over and send. A draft they began themselves is not written over
// unless the request says so.
func (s *Service) DraftSave(ctx context.Context, g policy.Grant, account, chat string, in DraftRequest) (res Changed, err error) {
	c, err := s.enter("draft save", g, account, chat)
	defer func() { c.done(err, "chat", chat, "replace", in.Replace) }()
	if err != nil {
		return Changed{}, err
	}
	switch {
	case strings.TrimSpace(in.Text) == "":
		return Changed{}, bad("text", "is required")
	case units(in.Text) > maxBotText:
		return Changed{}, bad("text", "is longer than Telegram's limit of %d", maxBotText)
	case in.ReplyTo < 0:
		return Changed{}, bad("reply_to", "must not be negative")
	}
	// What stands in the input field goes out with the owner's next answer.
	c.on(everyMessage, in.ReplyTo)
	if _, err := s.gate(ctx, c, in, ""); err != nil {
		return Changed{}, err
	}
	if !in.Replace {
		drafts, err := s.Chats.Drafts(ctx, c.a)
		if err != nil {
			return Changed{}, err
		}
		for _, d := range drafts {
			if d.Chat == chat {
				return Changed{}, bad("replace", "must be true: the chat has a draft already, which would be lost")
			}
		}
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.SaveDraft(ctx, c.a, chat, in.Text, in.ReplyTo)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "saved", MessageIDs: []int{}}, nil
}

// DraftClear takes the draft of a chat of the send list away.
func (s *Service) DraftClear(ctx context.Context, g policy.Grant, account, chat string) (res Changed, err error) {
	c, err := s.enter("draft clear", g, account, chat)
	defer func() { c.done(err, "chat", chat) }()
	if err != nil {
		return Changed{}, err
	}
	c.on(everyMessage, 0)
	if _, err := s.gate(ctx, c, nil, ""); err != nil {
		return Changed{}, err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.SaveDraft(ctx, c.a, chat, "", 0)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "cleared", MessageIDs: []int{}}, nil
}

// DoingRequest shows the other side that the person is typing, recording a
// voice note ("recording_voice") or sending a file ("sending_file"), for
// some seconds.
type DoingRequest struct {
	As      string `json:"as,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
}

// ShowDoing shows it in a chat of the send list until the time is up, and
// always takes it away at the end. It runs once at a time in a chat.
func (s *Service) ShowDoing(ctx context.Context, g policy.Grant, account, chat string, in DoingRequest) (res Changed, err error) {
	c, err := s.enter("show doing", g, account, chat)
	defer func() { c.done(err, "chat", chat, "as", in.As, "seconds", in.Seconds) }()
	if err != nil {
		return Changed{}, err
	}
	if in.As == "" {
		in.As = engine.Typing
	}
	switch {
	case in.As != engine.Typing && in.As != engine.RecordingVoice && in.As != engine.SendingFile:
		return Changed{}, bad("as", "is typing, recording_voice or sending_file")
	case in.Seconds < 0:
		return Changed{}, bad("seconds", "must not be negative")
	}
	in.Seconds = size(in.Seconds, DefaultDoing, MaxDoing)
	if _, err := s.gate(ctx, c, in, ""); err != nil {
		return Changed{}, err
	}
	key := c.a.String() + " " + chat
	if _, busy := s.doing.LoadOrStore(key, true); busy {
		return Changed{}, bad("chat", "is being shown something already; wait for that call to end")
	}
	defer s.doing.Delete(key)
	defer func() {
		// Also after the caller went away.
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.Chats.ShowDoing(end, c.a, chat, engine.DoingNothing); err != nil {
			s.note("show doing: taking it away", err)
		}
	}()
	showing, over := s.Work.Waiting(ctx)
	defer over()
	for left := time.Duration(in.Seconds) * time.Second; left > 0; {
		if err := s.Chats.ShowDoing(ctx, c.a, chat, in.As); err != nil {
			return Changed{}, err
		}
		step := min(left, renewDoing)
		if err := s.sleep(showing, step); err != nil {
			if engine.Stopped(showing) {
				break // it was shown, for less long
			}
			return Changed{}, err
		}
		left -= step
	}
	return Changed{Chat: chat, Done: "shown", MessageIDs: []int{}}, nil
}

// UnpinAll unpins every message of a chat of the send list, for everyone.
func (s *Service) UnpinAll(ctx context.Context, g policy.Grant, account, chat string) (res Changed, err error) {
	c, err := s.enter("unpin all", g, account, chat)
	defer func() { c.done(err, "chat", chat) }()
	if err != nil {
		return Changed{}, err
	}
	c.on(everyMessage, 0)
	parked, err := s.gate(ctx, c, struct{}{}, "unpin every message, for everyone")
	if err != nil || parked != nil {
		return parkedChange(c, []int{}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.UnpinAll(ctx, c.a, chat)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "unpinned", MessageIDs: []int{}}, nil
}

// PollClose ends a poll the account sent to a chat of the send list. It
// cannot be opened again.
func (s *Service) PollClose(ctx context.Context, g policy.Grant, account, chat string, msgID int) (res Changed, err error) {
	c, err := s.enter("poll close", g, account, chat)
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	if err != nil {
		return Changed{}, err
	}
	if msgID <= 0 {
		return Changed{}, bad("message_id", "is required")
	}
	c.on([]int{msgID}, 0)
	parked, err := s.gate(ctx, c, messageField{msgID}, fmt.Sprintf("close the poll in message %d, for good", msgID))
	if err != nil || parked != nil {
		return parkedChange(c, []int{msgID}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.ClosePoll(ctx, c.a, chat, msgID)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "closed", MessageIDs: []int{msgID}}, nil
}

// VotersQuery selects who voted in a poll.
type VotersQuery struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// PollVoters lists who voted in a public poll of a chat of the read list,
// and for what. An anonymous poll tells no one.
func (s *Service) PollVoters(ctx context.Context, g policy.Grant, account, chat string, msgID int, q VotersQuery) (view engine.BallotPage, err error) {
	c, err := s.enter("poll voters", g, account, chat)
	defer func() { c.done(err, "chat", chat, "message", msgID, "ballots", len(view.Ballots)) }()
	if err != nil {
		return engine.BallotPage{}, err
	}
	if msgID <= 0 {
		return engine.BallotPage{}, bad("message_id", "is required")
	}
	limit, err := page(q.Limit, maxVotersPage)
	if err != nil {
		return engine.BallotPage{}, err
	}
	return s.Chats.Ballots(ctx, c.a, chat, msgID, q.Cursor, min(limit, maxVotersPage))
}
