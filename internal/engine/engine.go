// Package engine is the service-facing contract every Telegram adapter
// implements. It carries no engine types: peers and messages are identified
// by the caller's account plus stable string and integer IDs.
package engine

import (
	"context"
)

// ChatList is the account's list of chats, kept locally as TDLib keeps it.
type ChatList interface {
	Chats(ctx context.Context, a Account, q ChatQuery) (ChatPage, error)
}

// ChatReader reads a chat of the account's list from Telegram when asked.
// Nothing read is kept, and nothing is marked as read.
type ChatReader interface {
	// ChatHistory returns messages oldest first. A chat that is not in the
	// list answers ErrNotFound.
	ChatHistory(ctx context.Context, a Account, chatID string, q HistoryQuery) ([]ChatMessage, error)
}

// Chats is everything the service does in the account's own chats. Both
// engines implement all of it.
type Chats interface {
	ChatList
	ChatReader
}
