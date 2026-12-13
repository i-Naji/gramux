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
	// Kept, for a bot, says from when its messages of the chat are kept.
	Kept *Kept `json:"kept,omitempty"`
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
	c, err := s.enter("chat read", g, account, chat)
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
		if err == nil {
			view.Kept = s.kept(ctx, a, chat)
		}
		return view, err
	}
	asked, err := q.ask()
	if err != nil {
		return ChatView{}, err
	}
	limit := asked.Limit
	asked.Limit = min(limit+1, 100)
	page, err := s.source(a).ChatHistory(ctx, a, chat, asked)
	if err != nil {
		return ChatView{}, err
	}
	ms, forward, more, next := page.Messages, q.AfterID > 0, false, page.Next
	if more = len(ms) > limit; more && forward {
		ms = ms[:limit]
		next = ms[limit-1].ID
	} else if more {
		ms = ms[len(ms)-limit:]
		next = ms[0].ID
	} else if !page.End {
		// A short page is not the end of the chat: look whether one follows.
		extra := engine.HistoryQuery{BeforeID: next, Limit: 1}
		if forward {
			extra = engine.HistoryQuery{AfterID: next, Limit: 1}
		}
		tail, err := s.source(a).ChatHistory(ctx, a, chat, extra)
		if err != nil {
			return ChatView{}, err
		}
		more = !tail.End || len(tail.Messages) > 0
	}
	view = chatView(chat, ms)
	view.Next = next
	view.More = more
	view.Kept = s.kept(ctx, a, chat)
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
