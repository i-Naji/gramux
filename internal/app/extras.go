package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// ScopeOrganize allows archiving, muting, pinning in the list and leaving
// the chats on the grant's ReadChats list, as the owner does in their app.
const ScopeOrganize = "organize"

// Limits of the calls below.
const (
	DefaultAround = 5
	MaxAround     = 20
	maxQuestion   = 255
	maxOption     = 100
	maxOptions    = 10
	// TranscribeWait is how long a transcription Telegram is still working
	// on is waited for, in seconds.
	TranscribeWait = 20
)

// PinRequest pins a message, or unpins it.
type PinRequest struct {
	Unpin bool `json:"unpin,omitempty"`
}

// MessagePin pins a message for everyone in a chat of the send list, or
// unpins it.
func (s *Service) MessagePin(ctx context.Context, g Grant, account, chat string, msgID int, in PinRequest) (res Changed, err error) {
	c, err := s.enter("message pin", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID, "unpin", in.Unpin) }()
	if err != nil {
		return Changed{}, err
	}
	if msgID <= 0 {
		return Changed{}, bad("message_id", "is required")
	}
	c.on([]int{msgID}, 0)
	fields := pinFields{msgID, in}
	parked, err := s.gate(ctx, c, fields, shown(fields))
	if err != nil || parked != nil {
		return parkedChange(c, []int{msgID}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.Pin(ctx, a, chat, msgID, in.Unpin)
	}); err != nil {
		return Changed{}, err
	}
	done := "pinned"
	if in.Unpin {
		done = "unpinned"
	}
	return Changed{Chat: chat, Done: done, MessageIDs: []int{msgID}}, nil
}

// PinnedList returns the pinned messages of a chat of the read list,
// newest first.
func (s *Service) PinnedList(ctx context.Context, g Grant, account, chat string) (view ChatView, err error) {
	c, err := s.enter("pinned", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "messages", len(view.Messages)) }()
	if err != nil {
		return ChatView{}, err
	}
	ms, err := s.Chats.Pinned(ctx, a, chat)
	if err != nil {
		return ChatView{}, err
	}
	return ChatView{Chat: chat, Messages: chatMessages(ms)}, nil
}

// ContextQuery asks for Around messages on each side of a message.
type ContextQuery struct {
	Around int `json:"around,omitempty"`
}

// ContextView is a message among its neighbours, oldest first, with its
// public link when it has one.
type ContextView struct {
	Chat     string        `json:"chat"`
	Messages []ChatMessage `json:"messages"`
	Link     string        `json:"link,omitempty"`
}

// MessageContext returns a message of a chat of the read list with the
// messages around it.
func (s *Service) MessageContext(ctx context.Context, g Grant, account, chat string, msgID int, q ContextQuery) (view ContextView, err error) {
	c, err := s.enter("message context", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	switch {
	case msgID <= 0:
		return ContextView{}, bad("message_id", "is required")
	case q.Around < 0:
		return ContextView{}, bad("around", "must not be negative")
	}
	if err != nil {
		return ContextView{}, err
	}
	ms, link, err := s.Chats.Around(ctx, a, chat, msgID, size(q.Around, DefaultAround, MaxAround))
	if err != nil {
		return ContextView{}, err
	}
	return ContextView{Chat: chat, Messages: chatMessages(ms), Link: link}, nil
}

// WaitAllQuery waits for the next message in any chat of the read list.
type WaitAllQuery struct {
	WaitSeconds int `json:"wait_seconds,omitempty"`
}

// WaitAllView is what others wrote in the chats of the read list.
type WaitAllView struct {
	Messages []FoundMessage `json:"messages"`
	TimedOut bool           `json:"timed_out"`
}

// WaitAll waits until someone writes in a chat of the read list, or the
// wait is over. Messages in other chats do not end it.
func (s *Service) WaitAll(ctx context.Context, g Grant, account string, q WaitAllQuery) (view WaitAllView, err error) {
	c, err := s.enter("wait all", g, account, "")
	g = c.g
	a := c.a
	defer func() {
		c.done(err, "messages", len(view.Messages), "timed_out", view.TimedOut)
	}()
	if err != nil {
		return WaitAllView{}, err
	}
	if len(g.ReadChats) == 0 {
		return WaitAllView{}, ErrForbidden
	}
	if q.WaitSeconds < 0 {
		return WaitAllView{}, bad("wait_seconds", "must not be negative")
	}
	seconds := size(q.WaitSeconds, DefaultChatWait, MaxChatWait)
	found, err := s.Chats.WaitAny(ctx, a, g.readable, time.Duration(seconds)*time.Second)
	if err == nil {
		err = s.stillAsked(ctx)
	}
	if err != nil {
		return WaitAllView{}, err
	}
	view = WaitAllView{Messages: []FoundMessage{}, TimedOut: len(found) == 0}
	for _, f := range found {
		if g.readable(f.Chat) {
			view.Messages = append(view.Messages, FoundMessage{Chat: f.Chat, ChatTitle: f.ChatTitle, ChatMessage: chatMessages([]engine.ChatMessage{f.ChatMessage})[0]})
		}
	}
	return view, nil
}

// PollRequest is a poll to send. A quiz has one Correct answer, by index.
type PollRequest struct {
	Question       string    `json:"question"`
	Options        []string  `json:"options"`
	Multiple       bool      `json:"multiple,omitempty"`
	Quiz           bool      `json:"quiz,omitempty"`
	Correct        int       `json:"correct,omitempty"`
	Public         bool      `json:"public,omitempty"`
	SendAt         time.Time `json:"send_at,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
}

// PollSend sends a poll to a chat of the send list, journaled like a send.
func (s *Service) PollSend(ctx context.Context, g Grant, account, chat string, in PollRequest) (res ActionResult, err error) {
	c, err := s.enter("poll send", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "action", res.ActionID, "sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	switch q := strings.TrimSpace(in.Question); {
	case q == "" || len([]rune(in.Question)) > maxQuestion:
		return ActionResult{}, bad("question", "is 1 to %d characters", maxQuestion)
	case len(in.Options) < 2 || len(in.Options) > maxOptions:
		return ActionResult{}, bad("options", "lists 2 to %d answers", maxOptions)
	case in.Quiz && in.Multiple:
		return ActionResult{}, bad("multiple", "a quiz has one right answer")
	case in.Quiz && (in.Correct < 0 || in.Correct >= len(in.Options)):
		return ActionResult{}, bad("correct", "is the index of the right answer")
	}
	for _, o := range in.Options {
		if strings.TrimSpace(o) == "" || len([]rune(o)) > maxOption {
			return ActionResult{}, bad("options", "are 1 to %d characters each", maxOption)
		}
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, a, chat, in.SendAt, 0, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	c.on(nil, 0)
	request := in
	request.IdempotencyKey = ""
	c.entry, c.sendAt = entry{"poll", in.IdempotencyKey, request}, in.SendAt
	preview := shown(in)
	if in.Quiz {
		preview = fmt.Sprintf("the correct answer: %s\n%s", oneLine(in.Options[in.Correct], maxOption), preview)
	}
	parked, err := s.gate(ctx, c, in, preview)
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	p := engine.OutPoll{Question: in.Question, Options: in.Options, Multiple: in.Multiple, Quiz: in.Quiz, Correct: in.Correct, Public: in.Public}
	return s.journaled(ctx, c, write{result: ActionResult{ScheduledFor: in.SendAt},
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageID, err = s.writer(a).SendPoll(ctx, a, chat, id, p, o)
				return sentNow(in.SendAt, sent.MessageID), err
			})
		}})
}

// VoteRequest chooses answers of a poll by index; none takes the vote back.
type VoteRequest struct {
	Options []int `json:"options"`
}

// PollVote votes in a poll of a chat of the send list.
func (s *Service) PollVote(ctx context.Context, g Grant, account, chat string, msgID int, in VoteRequest) (res Changed, err error) {
	c, err := s.enter("poll vote", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID, "options", in.Options) }()
	if err != nil {
		return Changed{}, err
	}
	if msgID <= 0 {
		return Changed{}, bad("message_id", "is required")
	}
	seen := map[int]bool{}
	for _, o := range in.Options {
		if o < 0 || seen[o] || len(in.Options) > maxOptions {
			return Changed{}, bad("options", "lists answers by index, each once")
		}
		seen[o] = true
	}
	c.on([]int{msgID}, 0)
	fields := voteFields{msgID, in}
	parked, err := s.gate(ctx, c, fields, shown(fields)+fmt.Sprintf("\noptions: %v", in.Options))
	if err != nil || parked != nil {
		return parkedChange(c, []int{msgID}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.Vote(ctx, a, chat, msgID, in.Options)
	}); err != nil {
		return Changed{}, err
	}
	done := "voted"
	if len(in.Options) == 0 {
		done = "unvoted"
	}
	return Changed{Chat: chat, Done: done, MessageIDs: []int{msgID}}, nil
}

// OrganizeRequest is one step: archive, unarchive, mute (until a time, or
// for ever), unmute, pin, unpin or leave.
type OrganizeRequest struct {
	Do    string    `json:"do"`
	Until time.Time `json:"until,omitzero"`
}

var steps = map[string]bool{engine.Archive: true, engine.Unarchive: true, engine.Mute: true, engine.Unmute: true,
	engine.PinChat: true, engine.UnpinChat: true, engine.Leave: true}

// ChatOrganize archives, mutes, pins in the list or leaves a chat of the
// read list.
func (s *Service) ChatOrganize(ctx context.Context, g Grant, account, chat string, in OrganizeRequest) (res Changed, err error) {
	if !steps[in.Do] {
		return Changed{}, bad("do", "is archive, unarchive, mute, unmute, pin, unpin or leave")
	}
	c, err := s.enter("chat "+in.Do, g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "do", in.Do) }()
	if err != nil {
		return Changed{}, err
	}
	switch {
	case !in.Until.IsZero() && in.Do != engine.Mute:
		return Changed{}, bad("until", "goes with mute only")
	case !in.Until.IsZero() && !in.Until.After(s.Now()):
		return Changed{}, bad("until", "is in the future; leave it out to mute for ever")
	}
	var by func(f engine.Folder) bool
	switch in.Do {
	case engine.Mute, engine.Unmute:
		by = func(f engine.Folder) bool { return f.ExcludeMuted }
	case engine.Archive, engine.Unarchive:
		by = func(f engine.Folder) bool { return f.ExcludeArchived }
	}
	if by != nil {
		if err := s.checkKinds(ctx, g, a, by); err != nil {
			return Changed{}, err
		}
	}
	c.on(everyMessage, 0)
	parked, err := s.gate(ctx, c, struct{}{}, "")
	if err != nil || parked != nil {
		return parkedChange(c, []int{}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.Chats.Organize(ctx, a, chat, in.Do, in.Until)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: in.Do, MessageIDs: []int{}}, nil
}

// Transcript is the text of a voice or video note. Pending means Telegram
// had not finished within the wait: ask again.
type Transcript struct {
	Chat      string `json:"chat"`
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	Pending   bool   `json:"pending,omitempty"`
}

// Transcribe asks Telegram for the words of a voice or video note in a chat
// of the read list, and waits for them up to TranscribeWait seconds.
func (s *Service) Transcribe(ctx context.Context, g Grant, account, chat string, msgID int) (res Transcript, err error) {
	c, err := s.enter("transcribe", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "message", msgID, "pending", res.Pending)
	}()
	if msgID <= 0 {
		return Transcript{}, bad("message_id", "is required")
	}
	if err != nil {
		return Transcript{}, err
	}
	res = Transcript{Chat: chat, MessageID: msgID}
	for waited := 0; ; waited++ {
		res.Text, res.Pending, err = s.Chats.Transcribe(ctx, a, chat, msgID)
		if err != nil || !res.Pending || waited >= TranscribeWait {
			return res, err
		}
		if err := s.pause(ctx); err != nil {
			return res, err
		}
	}
}

// AlbumRequest is 2 to 10 files sent as one album, each as file_send takes
// it, with one caption for the album.
type AlbumRequest struct {
	Files          []FileSendRequest `json:"files"`
	Caption        string            `json:"caption,omitempty"`
	ReplyTo        int               `json:"reply_to,omitempty"`
	SendAt         time.Time         `json:"send_at,omitzero"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

// AlbumSend sends an album to a chat of the send list, journaled like a
// send, one identifier per file.
func (s *Service) AlbumSend(ctx context.Context, g Grant, account, chat string, in AlbumRequest) (res ActionResult, err error) {
	c, err := s.enter("album send", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "files", len(in.Files), "action", res.ActionID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	switch {
	case len(in.Files) < 2 || len(in.Files) > 10:
		return ActionResult{}, bad("files", "lists 2 to 10 files")
	case units(in.Caption) > maxCaption:
		return ActionResult{}, bad("caption", "is longer than Telegram's limit of %d", maxCaption)
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	total := 0
	for _, f := range in.Files {
		if f.Caption != "" || f.ReplyTo != 0 || f.IdempotencyKey != "" || !f.SendAt.IsZero() {
			return ActionResult{}, bad("files", "take the caption, reply_to, send_at and key once, for the album")
		}
		if f.As != "" && f.As != engine.AsPhoto {
			return ActionResult{}, bad("files.as", "is photo in an album, or left out")
		}
		total += len(f.Data)
		if total > MaxFileData*4/3 {
			return ActionResult{}, bad("files", "carry at most %d bytes as data together", MaxFileData)
		}
	}
	files, err := s.outFiles(ctx, c, in.Files...)
	if err != nil {
		var input *InputError
		if errors.As(err, &input) {
			err = &InputError{Field: "files." + input.Field, Problem: input.Problem}
		}
		return ActionResult{}, err
	}
	c.files = files
	c.on(nil, in.ReplyTo)
	fields := in
	fields.Files = slices.Clone(in.Files)
	for i := range fields.Files {
		fields.Files[i].Data = "" // its digest stands for it
	}
	facts := fields
	facts.Files = nil // each is shown with its digest
	request := fields
	request.IdempotencyKey = ""
	c.entry, c.sendAt = entry{"album", in.IdempotencyKey, request}, in.SendAt
	parked, err := s.gate(ctx, c, fields, shown(facts))
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	ups := s.uploads(a, chat, files...)
	return s.journaled(ctx, c, write{result: ActionResult{ScheduledFor: in.SendAt}, ready: ups.ready,
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageIDs, err = s.Chats.SendAlbum(ctx, a, chat, id, ups.up, in.Caption, o)
				return sentNow(in.SendAt, sent.MessageIDs...), err
			})
		}})
}
