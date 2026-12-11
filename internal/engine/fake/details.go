package fake

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// The calls below record what they were asked as LastAsk and answer with
// one fixed thing each.

func (e *Engine) ask(a engine.Account, op, chatID, format string, args ...any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, op, chatID); err != nil {
		return err
	}
	e.LastAsk = op + " " + chatID + " " + fmt.Sprintf(format, args...)
	return nil
}

func history(q engine.HistoryQuery) string {
	return fmt.Sprintf("before %d after %d limit %d", q.BeforeID, q.AfterID, q.Limit)
}

// Thread implements engine.Threads: two comments in a discussion group.
func (e *Engine) Thread(_ context.Context, a engine.Account, chatID string, rootID int, q engine.HistoryQuery) (engine.Thread, error) {
	return engine.Thread{Chat: "channel:790", Count: 2, Messages: []engine.ChatMessage{
		{ID: 51, Text: "nice", From: "Bob"}, {ID: 52, Text: "agreed", From: "Alice"}}}, e.ask(a, "thread", chatID, "%d %s", rootID, history(q))
}

// Topics implements engine.Threads.
func (e *Engine) Topics(_ context.Context, a engine.Account, chatID, text, cursor string, limit int) (engine.TopicPage, error) {
	if cursor != "" && cursor != "go-on" {
		return engine.TopicPage{}, engine.ErrUnknownCursor
	}
	return engine.TopicPage{Count: 1, Next: "go-on", Topics: []engine.Topic{{ID: 9, Title: "Plans", Unread: 2}}},
		e.ask(a, "topics", chatID, "%q %q %d", text, cursor, limit)
}

// MarkTopicRead implements engine.Threads.
func (e *Engine) MarkTopicRead(_ context.Context, a engine.Account, chatID string, topicID, upToID int) error {
	return e.ask(a, "topic read", chatID, "%d to %d", topicID, upToID)
}

// ChatInfo implements engine.Details.
func (e *Engine) ChatInfo(_ context.Context, a engine.Account, chatID string) (engine.ChatInfo, error) {
	return engine.ChatInfo{ID: chatID, Kind: "user", Title: "Alice", About: "Gardener", LastSeen: engine.SeenRecent}, e.ask(a, "info", chatID, "")
}

// ProfilePhotos implements engine.Details.
func (e *Engine) ProfilePhotos(_ context.Context, a engine.Account, chatID string, limit int) ([]engine.ProfilePhoto, int, error) {
	return []engine.ProfilePhoto{{ID: "31", Date: e.f.Now}}, 9, e.ask(a, "photos", chatID, "%d", limit)
}

// DownloadProfilePhoto implements engine.Details.
func (e *Engine) DownloadProfilePhoto(_ context.Context, a engine.Account, chatID, photoID string, max int64, w io.Writer) (engine.FileInfo, error) {
	if err := e.ask(a, "photo", chatID, "%s max %d", photoID, max); err != nil {
		return engine.FileInfo{}, err
	}
	n, err := w.Write([]byte("\xff\xd8\xff\xe0photo"))
	return engine.FileInfo{Name: "photo.jpg", MimeType: "image/jpeg", Size: int64(n), Media: "photo"}, err
}

// CommonChats implements engine.Details.
func (e *Engine) CommonChats(_ context.Context, a engine.Account, chatID, afterID string, limit int) ([]engine.Found, error) {
	return []engine.Found{{ID: "chat:601", Kind: "group", Title: "Family", InList: true}}, e.ask(a, "common", chatID, "%q %d", afterID, limit)
}

// Readers implements engine.Details.
func (e *Engine) Readers(_ context.Context, a engine.Account, chatID string, msgID int) (engine.Readers, error) {
	return engine.Readers{State: engine.ReadByOther, ReadAt: e.f.Now}, e.ask(a, "readers", chatID, "%d", msgID)
}

// Reactions implements engine.Details.
func (e *Engine) Reactions(_ context.Context, a engine.Account, chatID string, msgID int, cursor string, limit int) (engine.ReactionPage, error) {
	return engine.ReactionPage{Count: 1, People: []engine.Person{{ID: "user:501", Name: "Alice", Reaction: "👍"}}},
		e.ask(a, "reactions", chatID, "%d %q %d", msgID, cursor, limit)
}

// Unseen implements engine.Details.
func (e *Engine) Unseen(_ context.Context, a engine.Account, chatID, what string, limit int) ([]engine.ChatMessage, error) {
	return []engine.ChatMessage{{ID: 12, From: "Alice", FromID: "user:501", FromUsername: "alice", Text: "@me look", MentionsMe: true}}, e.ask(a, "unseen", chatID, "%s %d", what, limit)
}

// ClearUnseen implements engine.Details.
func (e *Engine) ClearUnseen(_ context.Context, a engine.Account, chatID, what string) error {
	return e.ask(a, "clear", chatID, "%s", what)
}

// SearchPosts implements engine.Library.
func (e *Engine) SearchPosts(_ context.Context, a engine.Account, hashtag, cursor string, limit int) (engine.GlobalPage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "posts"); err != nil {
		return engine.GlobalPage{}, err
	}
	if cursor != "" && cursor != "go-on" {
		return engine.GlobalPage{}, engine.ErrUnknownCursor
	}
	e.LastAsk = fmt.Sprintf("posts %s %q %d", hashtag, cursor, limit)
	return engine.GlobalPage{Next: "go-on", Messages: []engine.FoundMessage{{Chat: "channel:796", ChatTitle: "Open", Link: "https://t.me/open_net/40",
		ChatMessage: engine.ChatMessage{ID: 40, Text: "#vpn works", Date: e.f.Now}}}}, nil
}

// SavedChats implements engine.Library; user:501 stands for Saved Messages.
func (e *Engine) SavedChats(_ context.Context, a engine.Account, chatID, cursor string, limit int) (engine.SavedPage, error) {
	if cursor != "" && cursor != "go-on" {
		return engine.SavedPage{}, engine.ErrUnknownCursor
	}
	return engine.SavedPage{Next: "go-on", Chats: []engine.SavedChat{{ID: "channel:798", Title: "Recipes", LastMessageID: 80}}},
		e.ask(a, "saved", chatID, "%q %d", cursor, limit)
}

// SavedHistory implements engine.Library.
func (e *Engine) SavedHistory(_ context.Context, a engine.Account, chatID, from string, q engine.HistoryQuery) ([]engine.ChatMessage, error) {
	return []engine.ChatMessage{{ID: 70, Text: "older"}, {ID: 80, Text: "a post"}}, e.ask(a, "saved from", chatID, "%s %s", from, history(q))
}

// LongHistory makes the chat with Alice n messages long, numbered from 1.
func (e *Engine) LongHistory(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.long = nil
	for i := 1; i <= n; i++ {
		e.long = append(e.long, engine.ChatMessage{ID: i, From: "Alice", Text: fmt.Sprint("line ", i), Date: e.f.Now.Add(time.Duration(i-n) * time.Minute)})
	}
}
