package app

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/recovery"
	"golang.org/x/sync/errgroup"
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
	Since string        `json:"since"`
	Chats []CatchUpChat `json:"chats"`
	// NotRead are the chats that had messages and were not read. After a call
	// with from_mark the next one reads those that can be read first.
	NotRead []NotRead `json:"not_read,omitempty"`
	// Partial says that only the newest chats of the account are known, so others
	// may have had messages too.
	Partial  bool   `json:"partial,omitempty"`
	Complete bool   `json:"complete"`
	Mark     string `json:"mark,omitempty"`
}

// NotRead is a chat that a catch-up left out, and why: "limit", or the code of
// what Telegram said.
type NotRead struct {
	Chat  string `json:"chat"`
	Title string `json:"title,omitempty"`
	Why   string `json:"why"`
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
func (s *Service) CatchUp(ctx context.Context, g policy.Grant, account string, q CatchUpQuery) (view CatchUpView, err error) {
	c, err := s.enter("catch up", g, account, "")
	g, a := c.g, c.a
	defer func() { c.done(err, "chats", len(view.Chats)) }()
	if err != nil {
		return CatchUpView{}, err
	}
	if !g.Can(policy.ScopeChats) || len(g.ReadChats) == 0 {
		return CatchUpView{}, policy.ErrForbidden
	}
	now := s.clock()
	since := q.Since
	if since.IsZero() {
		since = now.Add(-24 * time.Hour)
	}
	left := map[string]time.Time{} // by an earlier call
	if q.FromMark && s.Marks != nil {
		if left, err = s.Marks.Left(ctx, g.Tenant, g.Name, account); err != nil {
			return CatchUpView{}, err
		}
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
			if g.Readable(ch.ID) && (!ch.LastDate.Before(since) || !left[ch.ID].IsZero()) {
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
			if chatID.MatchString(id) && g.Readable(id) && (!ch.LastDate.Before(since) || !left[id].IsZero()) {
				todo = append(todo, ch)
			}
		}
	}
	// What was left out waits the longest.
	rank := func(ch engine.Chat) int {
		if !left[ch.ID].IsZero() {
			return catchUpRank(ch) - 10
		}
		return catchUpRank(ch)
	}
	sort.SliceStable(todo, func(i, j int) bool {
		a, b := left[todo[i].ID], left[todo[j].ID]
		if !a.IsZero() && !b.IsZero() && !a.Equal(b) {
			return a.Before(b)
		}
		return rank(todo[i]) < rank(todo[j])
	})
	from := func(ch engine.Chat) time.Time {
		if at := left[ch.ID]; !at.IsZero() && at.Before(since) {
			return at
		}
		return since
	}
	view = CatchUpView{Since: since.UTC().Format(time.RFC3339), Chats: []CatchUpChat{}, Complete: !page.Partial, Partial: page.Partial}
	later := map[string]time.Time{} // for the next call
	skip := func(ch engine.Chat, why string, again bool) {
		view.Complete = false
		view.NotRead = append(view.NotRead, NotRead{Chat: ch.ID, Title: ch.Title, Why: why})
		if again {
			later[ch.ID] = from(ch)
		}
	}
	over := todo[min(len(todo), maxChats):]
	todo = todo[:min(len(todo), maxChats)]
	reads, errs := make([]ChatView, len(todo)), make([]error, len(todo))
	s.threeAtATime(len(todo), "catch up", errs, func(i int) (err error) {
		reads[i], err = s.windowRead(ctx, a, todo[i].ID, HistoryQuery{Since: from(todo[i]), Limit: per})
		return err
	})
	if err := ctx.Err(); err != nil {
		return CatchUpView{}, err
	}
	var settled []string
	for i, ch := range todo {
		read, err := reads[i], errs[i]
		gone := errors.Is(err, engine.ErrNotFound) || errors.Is(err, engine.ErrRejected) || errors.Is(err, engine.ErrDenied)
		if err != nil {
			if !gone && len(todo) == 1 {
				return CatchUpView{}, err
			}
			// One that cannot be read (left, not in the list) is named, and not
			// tried first each time.
			skip(ch, Code(err), !gone)
			if !gone {
				continue
			}
		}
		settled = append(settled, ch.ID)
		if len(read.Messages) == 0 {
			continue
		}
		out := CatchUpChat{Chat: ch.ID, Title: ch.Title, Kind: ch.Kind, Unread: ch.Unread, Mentions: ch.Mentions, Messages: read.Messages, Complete: true}
		if read.Window != nil && !read.Window.Complete {
			out.Complete, out.Next, view.Complete = false, read.Next, false
		}
		view.Chats = append(view.Chats, out)
	}
	for _, ch := range over {
		skip(ch, "limit", true)
	}
	if q.FromMark && s.Marks != nil {
		if err := s.Marks.Set(ctx, g.Tenant, g.Name, account, now, settled, later); err != nil {
			return CatchUpView{}, err
		}
		view.Mark = now.UTC().Format(time.RFC3339)
	}
	return view, nil
}

// threeAtATime runs do for 0 to n-1, as many at once as the inbox reads chats,
// and puts the error of each in its place.
func (s *Service) threeAtATime(n int, what string, errs []error, do func(i int) error) {
	var group errgroup.Group
	group.SetLimit(inboxReads)
	for i := range n {
		group.Go(func() error {
			errs[i] = recovery.Do(s.Log, what, func() error { return do(i) })
			return nil
		})
	}
	_ = group.Wait()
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
func (s *Service) PendingReplies(ctx context.Context, g policy.Grant, account string, days, limit int) (view PendingView, err error) {
	c, err := s.enter("pending replies", g, account, "")
	g, a := c.g, c.a
	defer func() { c.done(err, "chats", len(view.Chats)) }()
	if err != nil {
		return PendingView{}, err
	}
	if !g.Can(policy.ScopeChats) || len(g.ReadChats) == 0 {
		return PendingView{}, policy.ErrForbidden
	}
	days, limit = size(days, 7, 30), size(limit, 20, 50)
	since := s.clock().Add(-time.Duration(days) * 24 * time.Hour)
	page, err := s.source(a).Chats(ctx, a, engine.ChatQuery{})
	if err != nil {
		return PendingView{}, err
	}
	view = PendingView{Chats: []Waiting{}}
	own := s.ownChat(ctx, a)
	var asked []engine.Chat
	for _, ch := range page.Chats {
		if len(asked) == 3*limit {
			break
		}
		if !g.Readable(ch.ID) || ch.ID == own || ch.LastDate.Before(since) || !slices.Contains([]string{"user", "group", "supergroup"}, ch.Kind) {
			continue
		}
		if ch.Kind != "user" && ch.Mentions == 0 && ch.Unread == 0 {
			continue // a group that does not call on the account
		}
		asked = append(asked, ch)
	}
	for batch := range slices.Chunk(asked, inboxReads) {
		pages, errs := make([]engine.HistoryPage, len(batch)), make([]error, len(batch))
		s.threeAtATime(len(batch), "pending replies", errs, func(i int) (err error) {
			pages[i], err = s.source(a).ChatHistory(ctx, a, batch[i].ID, engine.HistoryQuery{Limit: 1})
			return err
		})
		for i, ch := range batch {
			ms := pages[i].Messages
			if errs[i] != nil || len(ms) == 0 || len(view.Chats) == limit {
				continue
			}
			last, why := ms[len(ms)-1], ""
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
		if len(view.Chats) == limit {
			break
		}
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
