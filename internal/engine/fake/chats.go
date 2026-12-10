package fake

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// chatList is every fixture account's chat list.
func (e *Engine) chatList() []engine.Chat {
	at := func(min int) time.Time { return e.f.Now.Add(-time.Duration(min) * time.Minute) }
	return append([]engine.Chat{
		{ID: "user:501", Kind: "user", Title: "Alice", Username: "alice", Unread: 2, LastMessageID: 12, LastReadID: 10, LastDate: at(5)},
		{ID: "user:502", Kind: "user", Title: "Bob", LastMessageID: 20, LastReadID: 20, LastDate: at(30)},
		{ID: "chat:601", Kind: "group", Title: "Family", Unread: 3, LastMessageID: 40, LastReadID: 37, LastDate: at(60), Pinned: true,
			MutedUntil: e.f.Now.Add(10 * time.Hour)},
		{ID: "user:7777", Kind: "bot", Title: "Shop", Username: "shop_bot", LastMessageID: 5001, LastDate: at(90)},
		{ID: "channel:702", Kind: "channel", Title: "Old news", LastMessageID: 80, LastDate: at(120), Archived: true},
	}, e.ExtraChats...)
}

// Chats implements engine.ChatList.
func (e *Engine) Chats(_ context.Context, a engine.Account, q engine.ChatQuery) (engine.ChatPage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "chats"); err != nil {
		return engine.ChatPage{}, err
	}
	e.Calls["chats"]++
	e.LastChatQuery = q
	all := e.chatList()
	page := engine.ChatPage{Counts: map[string]int{}, Updated: e.f.Now, Chats: []engine.Chat{}}
	for _, c := range all {
		page.Counts[c.Kind]++
		page.Counts["all"]++
		if c.Unread > 0 {
			page.Counts["unread"]++
		}
		if c.Archived {
			page.Counts["archived"]++
		}
		if (q.Kind != "" && c.Kind != q.Kind) || (q.Unread && c.Unread == 0) || (!q.Archived && c.Archived) ||
			(!q.NotMutedAt.IsZero() && c.MutedUntil.After(q.NotMutedAt)) {
			continue
		}
		page.Chats = append(page.Chats, c)
	}
	sort.SliceStable(page.Chats, func(i, j int) bool {
		if page.Chats[i].Pinned != page.Chats[j].Pinned {
			return page.Chats[i].Pinned
		}
		return page.Chats[i].LastDate.After(page.Chats[j].LastDate)
	})
	if q.Limit > 0 && len(page.Chats) > q.Limit {
		page.Chats = page.Chats[:q.Limit]
	}
	return page, nil
}

func (e *Engine) listed(chatID string) bool {
	if chatID == SelfID {
		return true // Saved Messages
	}
	for _, c := range e.chatList() {
		if c.ID == chatID {
			return true
		}
	}
	return false
}

func (e *Engine) inList(a engine.Account, op, chatID string) error {
	if err := e.gate(a, op); err != nil {
		return err
	}
	if !e.listed(chatID) {
		return fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	return nil
}
