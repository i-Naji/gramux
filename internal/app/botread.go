package app

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
)

// historian is where an account's chats are read from: Telegram through
// the engine, or, for a bot, the store of what it received.
type historian interface {
	Chats(ctx context.Context, a engine.Account, q engine.ChatQuery) (engine.ChatPage, error)
	ChatHistory(ctx context.Context, a engine.Account, chatID string, q engine.HistoryQuery) ([]engine.ChatMessage, error)
	WaitMessages(ctx context.Context, a engine.Account, chatID string, afterID int, wait time.Duration) ([]engine.ChatMessage, int, error)
}

var _ historian = (*botstore.Store)(nil)

func (s *Service) source(a engine.Account) historian {
	if s.Bots[a] && s.BotStore != nil {
		return s.BotStore
	}
	return s.Chats
}

// Kept says how far back a bot's view of a chat goes.
type Kept struct {
	Since time.Time `json:"since"`
	Note  string    `json:"note"`
}

const keptNote = "a bot cannot fetch history: these are the messages it received since then"

// kept fills in a bot chat's coverage.
func (s *Service) kept(ctx context.Context, a engine.Account, chat string) *Kept {
	if !s.Bots[a] || s.BotStore == nil {
		return nil
	}
	since, ok, err := s.BotStore.KeptSince(ctx, a, chat)
	if err != nil || !ok {
		return nil
	}
	return &Kept{Since: since, Note: keptNote}
}
