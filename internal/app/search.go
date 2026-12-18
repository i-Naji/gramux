package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// MaxSearchText is the longest search, in characters.
const MaxSearchText = 256

// SearchQuery selects messages of one chat that contain Text.
type SearchQuery struct {
	Text string `json:"q"`
	// From keeps to one person's messages; Media, MentionsMe and Pinned
	// to one kind, at most one of them.
	From       string    `json:"from,omitempty"`
	Media      string    `json:"media,omitempty"`
	MentionsMe bool      `json:"mentions_me,omitempty"`
	Pinned     bool      `json:"pinned,omitempty"`
	BeforeID   int       `json:"before_id,omitempty"`
	Limit      int       `json:"limit,omitempty"`
	Since      time.Time `json:"since,omitzero"`
	Until      time.Time `json:"until,omitzero"`
}

// SearchView is a page of a search in one chat, newest first. Pass
// NextBeforeID as before_id for the next page.
type SearchView struct {
	Chat         string        `json:"chat"`
	Messages     []ChatMessage `json:"messages"`
	NextBeforeID int           `json:"next_before_id,omitempty"`
}

// GlobalSearch selects messages across the account's chats.
type GlobalSearch struct {
	Text   string    `json:"q"`
	Media  string    `json:"media,omitempty"`
	Kind   string    `json:"kind,omitempty"`
	Cursor string    `json:"cursor,omitempty"`
	Limit  int       `json:"limit,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	Until  time.Time `json:"until,omitzero"`
}

// FoundMessage is a message found across chats, with the chat it is in.
type FoundMessage = engine.FoundMessage

// GlobalView is a page of a search across chats, newest first. Next, when
// set, is the cursor of the next page.
type GlobalView struct {
	Messages []FoundMessage `json:"messages"`
	Next     string         `json:"next,omitempty"`
}

// searchFilter is the one kind a search keeps to, if any.
func searchFilter(media string, mentions, pinned bool) (string, error) {
	n := 0
	for _, on := range []bool{media != "", mentions, pinned} {
		if on {
			n++
		}
	}
	if n > 1 {
		return "", bad("media", "give one of media, mentions_me and pinned")
	}
	switch {
	case mentions:
		return "mentions", nil
	case pinned:
		return "pinned", nil
	case media == "":
		return "", nil
	}
	if _, ok := engine.SearchFilters[media]; !ok || media == "mentions" || media == "pinned" {
		return "", bad("media", "is photo, video, voice, round, file, link, music or gif")
	}
	return media, nil
}

func searchText(text string) error {
	switch n := len([]rune(text)); {
	case strings.TrimSpace(text) == "":
		return bad("q", "is required")
	case n > MaxSearchText:
		return bad("q", "is longer than %d characters", MaxSearchText)
	}
	return nil
}

// ChatSearch searches one chat of the list on Telegram's servers. Nothing
// found is kept and nothing is marked as read.
func (s *Service) ChatSearch(ctx context.Context, g policy.Grant, account, chat string, q SearchQuery) (view SearchView, err error) {
	c, err := s.enter("chat search", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "found", len(view.Messages))
	}()
	if err != nil {
		return SearchView{}, err
	}
	switch {
	case q.BeforeID < 0:
		return SearchView{}, bad("before_id", "must not be negative")
	case q.Limit < 0:
		return SearchView{}, bad("limit", "must not be negative")
	}
	filter, err := searchFilter(q.Media, q.MentionsMe, q.Pinned)
	if err != nil {
		return SearchView{}, err
	}
	if q.From != "" && !strings.HasPrefix(q.From, "user:") || q.From != "" && !chatID.MatchString(q.From) {
		return SearchView{}, bad("from", "is a person, such as user:123 or @name")
	}
	if q.From != "" && strings.HasPrefix(chat, "user:") {
		// Telegram records a sender only in groups: in a private chat every
		// message is one of the two people's, and from would find nothing.
		return SearchView{}, bad("from", "works in groups; in a private chat each message is yours (out: true) or theirs, so search or read it without from")
	}
	if filter == "" && q.From == "" || strings.TrimSpace(q.Text) != "" {
		if err := searchText(q.Text); err != nil {
			return SearchView{}, err
		}
	}
	limit := q.Limit
	if limit == 0 {
		limit = HistoryPage
	}
	ms, err := s.Chats.SearchChat(ctx, a, chat, engine.SearchQuery{Text: q.Text, BeforeID: q.BeforeID, Limit: min(limit, MaxHistoryPage), Since: q.Since, Until: q.Until,
		From: q.From, Filter: filter})
	if err != nil {
		return SearchView{}, err
	}
	view = SearchView{Chat: chat, Messages: chatMessages(ms)}
	if n := len(view.Messages); n > 0 {
		view.NextBeforeID = view.Messages[n-1].ID
	}
	return view, nil
}

// SearchAll searches every chat of the account on Telegram's servers and
// shows what was found in the chats the grant may read. A message in any
// other chat is left out without a trace, so a page can come back shorter
// than its limit, or empty, with a cursor for more.
func (s *Service) SearchAll(ctx context.Context, g policy.Grant, account string, q GlobalSearch) (view GlobalView, err error) {
	c, err := s.enter("search all", g, account, "")
	g = c.g
	a := c.a
	found := 0
	defer func() {
		c.done(err, "kind", q.Kind, "found", found, "shown", len(view.Messages))
	}()
	if err != nil {
		return GlobalView{}, err
	}
	if len(g.ReadChats) == 0 {
		return GlobalView{}, policy.ErrForbidden
	}
	switch {
	case q.Kind != "" && q.Kind != "user" && q.Kind != "group" && q.Kind != "channel":
		return GlobalView{}, bad("kind", "is user, group or channel")
	case q.Limit < 0:
		return GlobalView{}, bad("limit", "must not be negative")
	case len(q.Cursor) > 200:
		return GlobalView{}, bad("cursor", "is not a cursor this service gave")
	}
	filter, err := searchFilter(q.Media, false, false)
	if err != nil {
		return GlobalView{}, err
	}
	if filter == "" || strings.TrimSpace(q.Text) != "" {
		if err := searchText(q.Text); err != nil {
			return GlobalView{}, err
		}
	}
	limit := q.Limit
	if limit == 0 {
		limit = HistoryPage
	}
	// Where a page ends is a message that the caller may not be allowed to
	// know of, so it gets that sealed.
	from, ok := s.places.open(q.Cursor, a)
	if !ok {
		return GlobalView{}, bad("cursor", "is not a cursor this service gave, or is from before it was last started")
	}
	page, err := s.Chats.SearchAll(ctx, a, engine.GlobalQuery{Text: q.Text, Kind: q.Kind, Cursor: from, Limit: min(limit, MaxHistoryPage), Since: q.Since, Until: q.Until,
		Filter: filter})
	if errors.Is(err, engine.ErrUnknownCursor) {
		return GlobalView{}, bad("cursor", "is not a cursor this service gave")
	}
	if err != nil {
		return GlobalView{}, err
	}
	found = len(page.Messages)
	view = GlobalView{Messages: []FoundMessage{}, Next: s.places.seal(page.Next, a)}
	for _, f := range page.Messages {
		if !g.Readable(f.Chat) {
			continue
		}
		view.Messages = append(view.Messages, f)
	}
	return view, nil
}
