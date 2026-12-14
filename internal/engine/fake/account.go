package fake

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// MarkRead implements engine.ChatMarker; LastMark records it.
func (e *Engine) MarkRead(_ context.Context, a engine.Account, chatID string, upToID int) error {
	return e.mark(a, chatID, "read:"+strconv.Itoa(upToID))
}

// MarkUnread implements engine.ChatMarker; LastMark records it.
func (e *Engine) MarkUnread(_ context.Context, a engine.Account, chatID string) error {
	return e.mark(a, chatID, "unread")
}

func (e *Engine) mark(a engine.Account, chatID, how string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "mark"); err != nil {
		return err
	}
	if !e.listed(chatID) {
		return fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	e.LastMark = chatID + " " + how
	return nil
}

// Contacts implements engine.Directory: Alice and Carol.
func (e *Engine) Contacts(_ context.Context, a engine.Account) ([]engine.Contact, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "contacts"); err != nil {
		return nil, err
	}
	return []engine.Contact{{ID: "user:501", Name: "Alice", Username: "alice", Mutual: true}, {ID: "user:503", Name: "Carol"}}, nil
}

// public is a channel outside the list that names find.
var public = engine.Found{ID: "channel:900", Kind: "channel", Title: "News", Username: "news_channel"}

// FindChats implements engine.Directory over the chat list and one public
// channel.
func (e *Engine) FindChats(_ context.Context, a engine.Account, query string, limit int) ([]engine.Found, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "find"); err != nil {
		return nil, err
	}
	e.LastFind = limit
	q := strings.ToLower(query)
	out := []engine.Found{}
	for _, c := range e.chatList() {
		if strings.Contains(strings.ToLower(c.Title), q) || strings.Contains(c.Username, q) {
			out = append(out, engine.Found{ID: c.ID, Kind: c.Kind, Title: c.Title, Username: c.Username, InList: true})
		}
	}
	if strings.Contains(public.Username, q) {
		out = append(out, public)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ResolveName implements engine.Directory for the list's usernames and the
// public channel.
func (e *Engine) ResolveName(_ context.Context, a engine.Account, username string) (engine.Found, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "resolve_name"); err != nil {
		return engine.Found{}, err
	}
	name := strings.TrimPrefix(username, "@")
	for _, c := range e.chatList() {
		if c.Username != "" && strings.EqualFold(c.Username, name) { // as Telegram, in any case
			return engine.Found{ID: c.ID, Kind: c.Kind, Title: c.Title, Username: c.Username, InList: true}, nil
		}
	}
	if strings.EqualFold(name, public.Username) {
		return public, nil
	}
	return engine.Found{}, fmt.Errorf("%w: @%s", engine.ErrNotFound, name)
}

// Organize implements engine.ChatExtras; LastOrganize records it.
func (e *Engine) Organize(_ context.Context, a engine.Account, chatID, op string, until time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "organize", chatID); err != nil {
		return err
	}
	if op == engine.Leave && strings.HasPrefix(chatID, "user:") {
		return fmt.Errorf("%w: a chat with a person cannot be left", engine.ErrRejected)
	}
	e.LastOrganize = chatID + " " + op
	if op == engine.Mute {
		if until.IsZero() {
			e.LastOrganize += " for ever"
		} else {
			e.LastOrganize += " " + until.UTC().Format(time.RFC3339)
		}
	}
	return nil
}
