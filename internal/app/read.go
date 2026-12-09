package app

import (
	"context"
	"regexp"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// ScopeRead allows reading the messages of the chats on the grant's
// ReadChats list. It reads from Telegram when asked, keeps nothing and marks
// nothing as read.
const ScopeRead = "read"

// Pages of a chat read.
const (
	HistoryPage    = 20
	MaxHistoryPage = 100
)

var chatID = regexp.MustCompile(`^(user|chat|channel):[1-9][0-9]{0,18}$`)

// HistoryQuery selects messages of a chat.
type HistoryQuery struct {
	BeforeID int `json:"before_id,omitempty"`
	AfterID  int `json:"after_id,omitempty"`
	Limit    int `json:"limit,omitempty"`
	// Since and Until, when set, read the messages sent in that window:
	// see Window.
	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until,omitzero"`
}

// ChatView is a page of a chat, oldest first. Pass OldestID as before_id to
// read further back, NewestID as after_id to read on.
type ChatView struct {
	More     bool          `json:"more"`
	Next     int           `json:"next,omitempty"`
	Chat     string        `json:"chat"`
	Messages []ChatMessage `json:"messages"`
	OldestID int           `json:"oldest_id,omitempty"`
	NewestID int           `json:"newest_id,omitempty"`
	// Window is the coverage of a read over a time window.
	Window *Window `json:"window,omitempty"`
}

func (g Grant) readable(chat string) bool {
	for _, c := range g.ReadChats {
		if c == "*" || c == chat {
			return true
		}
	}
	return false
}

// ChatRead reads a page of one chat of the account's list.
func (s *Service) ChatRead(ctx context.Context, g Grant, account, chat string, q HistoryQuery) (view ChatView, err error) {
	c, err := s.enter("chat read", g, account, reading(ScopeRead, chat))
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "messages", len(view.Messages))
	}()
	if err != nil {
		return ChatView{}, err
	}
	if q.AfterID > 0 && q.BeforeID > 0 {
		return ChatView{}, bad("after_id", "cannot combine with before_id")
	}
	if !q.Since.IsZero() || !q.Until.IsZero() {
		view, err = s.windowRead(ctx, a, chat, q)
		return view, err
	}
	asked, err := q.ask()
	if err != nil {
		return ChatView{}, err
	}
	limit := asked.Limit
	asked.Limit = min(limit+1, 100)
	ms, err := s.Chats.ChatHistory(ctx, a, chat, asked)
	if err != nil {
		return ChatView{}, err
	}
	forward := q.AfterID > 0
	more := len(ms) > limit
	if more {
		if forward {
			ms = ms[:limit]
		} else {
			ms = ms[len(ms)-limit:]
		}
	}
	view = chatView(chat, ms)
	view.Next = view.OldestID
	if forward {
		view.Next = view.NewestID
	}
	if len(ms) == 100 {
		extra := engine.HistoryQuery{Limit: 1}
		if forward {
			extra.AfterID = view.NewestID
		} else {
			extra.BeforeID = view.OldestID
		}
		tail, err := s.Chats.ChatHistory(ctx, a, chat, extra)
		if err != nil {
			return ChatView{}, err
		}
		more = len(tail) > 0
	}
	view.More = more
	return view, nil
}

// ask is the query within the limits of a page.
func (q HistoryQuery) ask() (engine.HistoryQuery, error) {
	switch {
	case q.BeforeID < 0:
		return engine.HistoryQuery{}, bad("before_id", "must not be negative")
	case q.AfterID < 0:
		return engine.HistoryQuery{}, bad("after_id", "must not be negative")
	case q.Limit < 0:
		return engine.HistoryQuery{}, bad("limit", "must not be negative")
	}
	return engine.HistoryQuery{BeforeID: q.BeforeID, AfterID: q.AfterID, Limit: size(q.Limit, HistoryPage, MaxHistoryPage)}, nil
}

func chatView(chat string, ms []engine.ChatMessage) ChatView {
	view := ChatView{Chat: chat, Messages: chatMessages(ms)}
	for _, m := range view.Messages {
		if view.OldestID == 0 || m.ID < view.OldestID {
			view.OldestID = m.ID
		}
		view.NewestID = max(view.NewestID, m.ID)
	}
	return view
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
