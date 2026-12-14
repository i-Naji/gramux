package app

import (
	"context"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// ChangesQuery asks for what changed after a cursor.
type ChangesQuery struct {
	Cursor      string
	WaitSeconds int
	Limit       int
}

// Change is a new, edited or deleted message, or a gap: changes lost in a
// chat, or anywhere when it names none.
type Change struct {
	Kind      string       `json:"kind"`
	Chat      string       `json:"chat,omitempty"`
	ChatTitle string       `json:"chat_title,omitempty"`
	Message   *ChatMessage `json:"message,omitempty"`
	IDs       []int        `json:"ids,omitempty"`
	Reason    string       `json:"reason,omitempty"`
	At        string       `json:"at"`
}

// ChangesView is a page of the change feed.
type ChangesView struct {
	Changes []Change `json:"changes"`
	Cursor  string   `json:"cursor"`
	Reset   string   `json:"reset,omitempty"`
	More    bool     `json:"more,omitempty"`
}

// DefaultChanges and MaxChanges bound a page of changes.
const (
	DefaultChanges = 100
	MaxChanges     = 500
)

// Changes returns the new, edited and deleted messages in the chats of the
// read list after a cursor, waiting up to WaitSeconds for one. An empty
// cursor gives the cursor of now.
func (s *Service) Changes(ctx context.Context, g policy.Grant, account string, q ChangesQuery) (view ChangesView, err error) {
	c, err := s.enter("changes", g, account, "")
	g = c.g
	a := c.a
	defer func() {
		c.done(err, "changes", len(view.Changes), "reset", view.Reset)
	}()
	if err != nil {
		return ChangesView{}, err
	}
	if len(g.ReadChats) == 0 {
		return ChangesView{}, policy.ErrForbidden
	}
	feed, ok := s.Chats.(engine.ChangeFeed)
	if !ok {
		return ChangesView{}, errors.New("this engine has no change feed")
	}
	switch {
	case q.WaitSeconds < 0 || q.WaitSeconds > MaxChatWait:
		return ChangesView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	case q.Limit < 0:
		return ChangesView{}, bad("limit", "must not be negative")
	}
	page, err := feed.Changes(ctx, a, q.Cursor, g.Readable, time.Duration(q.WaitSeconds)*time.Second, size(q.Limit, DefaultChanges, MaxChanges))
	if err == nil {
		err = s.stillAsked(ctx)
	}
	if err != nil {
		return ChangesView{}, err
	}
	view = ChangesView{Changes: []Change{}, Cursor: page.Cursor, Reset: page.Reset, More: page.More}
	for _, ch := range page.Changes {
		// The engine filters; this check is what holds.
		if !(ch.Kind == engine.ChangeGap && ch.Chat == "") && !g.Readable(ch.Chat) {
			continue
		}
		out := Change{Kind: ch.Kind, Chat: ch.Chat, ChatTitle: ch.ChatTitle, IDs: ch.IDs, Reason: ch.Reason, At: ch.At.UTC().Format(time.RFC3339)}
		if ch.Message != nil {
			m := chatMessages([]engine.ChatMessage{*ch.Message})[0]
			out.Message = &m
		}
		view.Changes = append(view.Changes, out)
	}
	return view, nil
}
