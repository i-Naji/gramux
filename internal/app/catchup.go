package app

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// CatchUpQuery asks what happened in the readable chats since a time, or
// since the caller's last catch-up.
type CatchUpQuery struct {
	Since time.Time
	// FromMark starts at the caller's last catch-up on the account, or at
	// Since when there is none; the mark moves to now afterwards.
	FromMark bool
	MaxChats int
	PerChat  int
}

// CatchUpChat is what one chat had.
type CatchUpChat struct {
	Chat     string        `json:"chat"`
	Title    string        `json:"title"`
	Kind     string        `json:"kind"`
	Unread   int           `json:"unread,omitempty"`
	Mentions int           `json:"mentions,omitempty"`
	Messages []ChatMessage `json:"messages"`
	Complete bool          `json:"complete"`
	Next     int           `json:"next,omitempty"`
}

// CatchUpView is a catch-up: the chats that had messages, most pressing
// first, and how far it reached.
type CatchUpView struct {
	Since    string        `json:"since"`
	Chats    []CatchUpChat `json:"chats"`
	Skipped  int           `json:"chats_not_read,omitempty"`
	Complete bool          `json:"complete"`
	Mark     string        `json:"mark,omitempty"`
}

// Bounds of a catch-up.
const (
	DefaultCatchUpChats = 20
	MaxCatchUpChats     = 50
	DefaultCatchUpPer   = 40
	MaxCatchUpPer       = 200
)

// CatchUp reads every readable chat that had messages since a time,
// private chats and mentions first.
func (s *Service) CatchUp(ctx context.Context, g Grant, account string, q CatchUpQuery) (view CatchUpView, err error) {
	c, err := s.enter("catch up", g, account, need{scope: ScopeRead, chats: true})
	g, a := c.g, c.a
	defer func() { c.done(err, "chats", len(view.Chats)) }()
	if err != nil {
		return CatchUpView{}, err
	}
	if !g.Can(ScopeChats) || len(g.ReadChats) == 0 {
		return CatchUpView{}, ErrForbidden
	}
	now := s.clock()
	since := q.Since
	if since.IsZero() {
		since = now.Add(-24 * time.Hour)
	}
	if q.FromMark && s.Marks != nil {
		if at, ok, err := s.Marks.Get(ctx, g.Tenant, g.Name, account); err != nil {
			return CatchUpView{}, err
		} else if ok {
			since = at
		}
	}
	if !since.Before(now) {
		return CatchUpView{}, bad("since", "is in the past")
	}
	maxChats, per := size(q.MaxChats, DefaultCatchUpChats, MaxCatchUpChats), size(q.PerChat, DefaultCatchUpPer, MaxCatchUpPer)
	// The whole list: on a busy account the chats of interest are not
	// always among the newest.
	page, err := s.source(a).Chats(ctx, a, engine.ChatQuery{})
	if err != nil {
		return CatchUpView{}, err
	}
	var todo []engine.Chat
	if slices.Contains(g.ReadChats, "*") {
		for _, ch := range page.Chats {
			if !ch.LastDate.Before(since) {
				todo = append(todo, ch)
			}
		}
	} else {
		// A token that names its chats reads those, listed or not.
		known := map[string]engine.Chat{}
		for _, ch := range page.Chats {
			known[ch.ID] = ch
		}
		for _, id := range g.ReadChats {
			ch, ok := known[id]
			if !ok {
				ch = engine.Chat{ID: id, Kind: kindOfID(id), LastDate: now}
			}
			if chatID.MatchString(id) && !ch.LastDate.Before(since) {
				todo = append(todo, ch)
			}
		}
	}
	sort.SliceStable(todo, func(i, j int) bool { return catchUpRank(todo[i]) < catchUpRank(todo[j]) })
	view = CatchUpView{Since: since.UTC().Format(time.RFC3339), Chats: []CatchUpChat{}, Complete: true}
	if len(todo) > maxChats {
		view.Skipped, view.Complete = len(todo)-maxChats, false
		todo = todo[:maxChats]
	}
	for _, ch := range todo {
		read, err := s.windowRead(ctx, a, ch.ID, HistoryQuery{Since: since, Limit: per})
		if errors.Is(err, engine.ErrNotFound) || errors.Is(err, engine.ErrRejected) || errors.Is(err, engine.ErrDenied) {
			// A chat that cannot be read now (left, not in the list) is
			// counted, not a reason to fail the rest.
			view.Skipped, view.Complete = view.Skipped+1, false
			continue
		}
		if err != nil {
			return CatchUpView{}, err
		}
		out := CatchUpChat{Chat: ch.ID, Title: ch.Title, Kind: ch.Kind, Unread: ch.Unread, Mentions: ch.Mentions, Messages: read.Messages, Complete: true}
		if read.Window != nil && !read.Window.Complete {
			out.Complete, out.Next, view.Complete = false, read.Next, false
		}
		if len(out.Messages) > 0 {
			view.Chats = append(view.Chats, out)
		}
	}
	if q.FromMark && s.Marks != nil {
		if err := s.Marks.Set(ctx, g.Tenant, g.Name, account, now); err != nil {
			return CatchUpView{}, err
		}
		view.Mark = now.UTC().Format(time.RFC3339)
	}
	return view, nil
}

// catchUpRank puts private chats with unread messages first, then chats
// that mention the account, then the rest, newest first within each.
func catchUpRank(ch engine.Chat) int {
	switch {
	case (ch.Kind == "user") && ch.Unread > 0:
		return 0
	case ch.Mentions > 0:
		return 1
	case ch.Kind == "user":
		return 2
	case ch.Unread > 0:
		return 3
	}
	return 4
}

// Waiting is a chat where someone waits on the account.
type Waiting struct {
	Chat  string      `json:"chat"`
	Title string      `json:"title"`
	Kind  string      `json:"kind"`
	Since string      `json:"waiting_since"`
	Last  ChatMessage `json:"last_message"`
	Why   string      `json:"why"`
}

// PendingView is the chats waiting on the account.
type PendingView struct {
	Chats []Waiting `json:"chats"`
}

// PendingReplies lists readable chats whose newest message is someone
// else's in a private chat, or mentions or replies to the account in a
// group, within the last Days, even when it was read.
func (s *Service) PendingReplies(ctx context.Context, g Grant, account string, days, limit int) (view PendingView, err error) {
	c, err := s.enter("pending replies", g, account, need{scope: ScopeRead, chats: true})
	g, a := c.g, c.a
	defer func() { c.done(err, "chats", len(view.Chats)) }()
	if err != nil {
		return PendingView{}, err
	}
	if !g.Can(ScopeChats) || len(g.ReadChats) == 0 {
		return PendingView{}, ErrForbidden
	}
	days, limit = size(days, 7, 30), size(limit, 20, 50)
	since := s.clock().Add(-time.Duration(days) * 24 * time.Hour)
	page, err := s.source(a).Chats(ctx, a, engine.ChatQuery{})
	if err != nil {
		return PendingView{}, err
	}
	view = PendingView{Chats: []Waiting{}}
	own := s.ownChat(ctx, a)
	looked := 0
	for _, ch := range page.Chats {
		if len(view.Chats) == limit || looked == 3*limit {
			break
		}
		if !g.readable(ch.ID) || ch.ID == own || ch.LastDate.Before(since) || !slices.Contains([]string{"user", "group", "supergroup"}, ch.Kind) {
			continue
		}
		if ch.Kind != "user" && ch.Mentions == 0 && ch.Unread == 0 {
			continue // a group that does not call on the account
		}
		looked++
		ms, err := s.source(a).ChatHistory(ctx, a, ch.ID, engine.HistoryQuery{Limit: 1})
		if err != nil || len(ms) == 0 {
			continue
		}
		last := ms[len(ms)-1]
		why := ""
		switch {
		case last.Out:
		case ch.Kind == "user":
			why = "their message is the last"
		case last.MentionsMe:
			why = "mentions or replies to you"
		}
		if why == "" {
			continue
		}
		view.Chats = append(view.Chats, Waiting{Chat: ch.ID, Title: ch.Title, Kind: ch.Kind, Since: last.Date.UTC().Format(time.RFC3339),
			Last: chatMessages([]engine.ChatMessage{last})[0], Why: why})
	}
	return view, nil
}

func (s *Service) clock() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// kindOfID is a chat's kind as far as its id tells.
func kindOfID(id string) string {
	switch {
	case strings.HasPrefix(id, "user:"):
		return "user"
	case strings.HasPrefix(id, "chat:"):
		return "group"
	}
	return "channel"
}
