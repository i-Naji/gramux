package app

import (
	"context"
	"regexp"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Pages of a read over a time window.
const (
	WindowPage    = 200  // messages a windowed read returns by default
	MaxWindowPage = 1000 // and at most
	// maxWindowPages bounds the engine pages one windowed read asks for.
	maxWindowPages = MaxWindowPage/MaxHistoryPage + 5
)

var relative = regexp.MustCompile(`^(\d{1,5})(m|h|d|w)$`)

// ParseWhen reads a time bound: RFC 3339, a date (taken as 00:00 UTC), or
// a duration back from now such as 90m, 48h, 7d or 2w. Empty is no bound.
func ParseWhen(field, text string, now time.Time) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	if m := relative.FindStringSubmatch(text); m != nil {
		span, err := spanOf(field, m)
		return now.Add(-span).UTC().Truncate(time.Second), err
	}
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", text); err == nil {
		return t, nil
	}
	return time.Time{}, bad(field, "is RFC 3339 (2026-12-13T08:00:00Z), a date (2026-12-13), or a span back from now such as 90m, 48h, 7d or 2w")
}

// maxSpan is the longest span that a time bound takes. More than that would
// overflow at some point.
const maxSpan = 10 * 365 * 24 * time.Hour

// spanOf is the length that relative found.
func spanOf(field string, m []string) (time.Duration, error) {
	n, _ := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour}[m[2]]
	if time.Duration(n) > maxSpan/unit {
		return 0, bad(field, "is a span of at most 10 years")
	}
	return time.Duration(n) * unit, nil
}

// ParseUntil reads the time when something ends: as ParseWhen, but a span
// counts on from now, and a time that has passed is refused.
func ParseUntil(field, text string, now time.Time) (time.Time, error) {
	if m := relative.FindStringSubmatch(text); m != nil {
		span, err := spanOf(field, m)
		return now.Add(span).UTC().Truncate(time.Second), err
	}
	t, err := ParseWhen(field, text, now)
	if err == nil && !t.IsZero() && !t.After(now) {
		return time.Time{}, bad(field, "is in the past")
	}
	return t, err
}

// Window says what part of a time window a read covered.
type Window struct {
	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until,omitzero"`
	// OldestReached is the oldest time the read looked at. Complete is
	// true when it reached Since, or the start of the chat; otherwise pass
	// next as before_id, with the same window, for the older part.
	OldestReached time.Time `json:"oldest_reached,omitzero"`
	Complete      bool      `json:"complete"`
}

// windowRead reads the messages of a chat sent in [since, until), newest
// part first when there are more than the limit, paging the engine itself.
func (s *Service) windowRead(ctx context.Context, a engine.Account, chat string, q HistoryQuery) (ChatView, error) {
	if q.AfterID > 0 {
		return ChatView{}, bad("after_id", "does not go with since or until; use before_id to continue a window")
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return ChatView{}, bad("since", "must be before until")
	}
	if q.Limit < 0 {
		return ChatView{}, bad("limit", "must not be negative")
	}
	limit := size(q.Limit, WindowPage, MaxWindowPage)
	var kept []engine.ChatMessage // newest first
	w := Window{Since: q.Since, Until: q.Until}
	before := q.BeforeID
	done := false     // reached since, or the start of the chat
	overflow := false // a message of the window is left for the next call
	for pages := 0; !done && !overflow; pages++ {
		if pages == maxWindowPages {
			overflow = true // the window is larger than one call reads
			break
		}
		ask := engine.HistoryQuery{BeforeID: before, Limit: MaxHistoryPage}
		if before == 0 {
			ask.BeforeDate = q.Until
		}
		page, err := s.source(a).ChatHistory(ctx, a, chat, ask)
		if err != nil {
			return ChatView{}, err
		}
		for i := len(page.Messages) - 1; i >= 0 && !done && !overflow; i-- { // newest first
			m := page.Messages[i]
			switch {
			case !q.Until.IsZero() && !m.Date.Before(q.Until):
			case !q.Since.IsZero() && m.Date.Before(q.Since):
				done = true
			case len(kept) == limit:
				overflow = true
			default:
				kept = append(kept, m)
				w.OldestReached = m.Date
			}
		}
		if page.End && !overflow {
			done = true // nothing older
		}
		before = page.Next
	}
	w.Complete = done && !overflow
	// Oldest first, like every page.
	ms := make([]engine.ChatMessage, len(kept))
	for i, m := range kept {
		ms[len(kept)-1-i] = m
	}
	view := chatView(chat, ms)
	view.Window = &w
	view.More = !w.Complete
	if view.More {
		view.Next = view.OldestID
		if view.Next == 0 {
			view.Next = before // nothing kept yet: go on from where the read stopped
		}
	}
	return view, nil
}
