package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Limits of the calls below.
const (
	maxQuestion = 255
	maxOption   = 100
	maxOptions  = 10
	// TranscribeWait is how long a transcription Telegram is still working
	// on is waited for, in seconds.
	TranscribeWait = 20
)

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
	c, err := s.enter("wait all", g, account, need{scope: ScopeRead, chats: true})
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
	c, err := s.enter("poll send", g, account, sending(ScopeSend, chat))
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
	p := engine.OutPoll{Question: in.Question, Options: in.Options, Multiple: in.Multiple, Quiz: in.Quiz, Correct: in.Correct, Public: in.Public}
	request := struct {
		engine.OutPoll
		SendAt time.Time `json:",omitzero"`
	}{p, in.SendAt}
	return s.journaled(ctx, g, a, "poll", chat, in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		msgID, err := s.Chats.SendPoll(ctx, a, chat, id, p, o)
		return ActionResult{MessageID: msgID, ScheduledFor: in.SendAt}, err
	})
}

// VoteRequest chooses answers of a poll by index; none takes the vote back.
type VoteRequest struct {
	Options []int `json:"options"`
}

// PollVote votes in a poll of a chat of the send list.
func (s *Service) PollVote(ctx context.Context, g Grant, account, chat string, msgID int, in VoteRequest) (res Changed, err error) {
	c, err := s.enter("poll vote", g, account, sending(ScopeSend, chat))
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
	if err := s.Chats.Vote(ctx, a, chat, msgID, in.Options); err != nil {
		return Changed{}, err
	}
	done := "voted"
	if len(in.Options) == 0 {
		done = "unvoted"
	}
	return Changed{Chat: chat, Done: done, MessageIDs: []int{msgID}}, nil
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
	c, err := s.enter("transcribe", g, account, reading(ScopeRead, chat))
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
	c, err := s.enter("album send", g, account, sending(ScopeSend, chat))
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
	files := make([]engine.OutFile, len(in.Files))
	marks := make([]string, len(in.Files))
	total := 0
	for i, f := range in.Files {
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
		if files[i], marks[i], err = s.outFile(ctx, g, a, f); err != nil {
			var input *InputError
			if errors.As(err, &input) {
				input.Field = "files." + input.Field
			}
			return ActionResult{}, err
		}
	}
	request := struct {
		Files   []string
		Caption string
		ReplyTo int
		SendAt  time.Time `json:",omitzero"`
	}{marks, in.Caption, in.ReplyTo, in.SendAt}
	ups := s.uploads(a, chat, files...)
	return s.journaled(ctx, g, a, "album", chat, in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		up, err := ups(ctx)
		if err != nil {
			return ActionResult{}, err
		}
		ids, err := s.Chats.SendAlbum(ctx, a, chat, id, up, in.Caption, o)
		return ActionResult{MessageIDs: ids, ScheduledFor: in.SendAt}, err
	})
}
