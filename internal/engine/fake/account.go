package fake

import (
	"context"
	"fmt"
	"github.com/i-Naji/gramux/internal/engine"
	"strconv"
	"strings"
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

// public is a channel outside the list that names find.
var public = engine.Found{ID: "channel:900", Kind: "channel", Title: "News", Username: "news_channel"}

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
