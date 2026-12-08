package gotd_test

import (
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
)

func chatOf(t *testing.T, page engine.ChatPage, id string) engine.Chat {
	t.Helper()
	for _, c := range page.Chats {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no %s in the list", id)
	return engine.Chat{}
}

// The list says where the account stopped reading each chat.
func TestTheListSaysWhereReadingStopped(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	alice := chatOf(t, page, "user:501")
	if alice.Unread != 2 || alice.LastReadID != alice.LastMessageID-2 {
		t.Errorf("Alice: unread %d, last read %d, last message %d", alice.Unread, alice.LastReadID, alice.LastMessageID)
	}
}
