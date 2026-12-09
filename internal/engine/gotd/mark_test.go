package gotd_test

import (
	"errors"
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

// Marking as read goes to Telegram and shows in the list at once; marking
// part of a chat as read has the chat's count read again.
func TestAChatIsMarkedAsRead(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	loads := srv.Calls()["dialogs"]
	if err := l.Engine.MarkRead(ctx, t1, "user:501", 0); err != nil {
		t.Fatal(err)
	}
	if n := srv.Unread("user:501"); n != 0 {
		t.Errorf("Telegram still counts %d unread for Alice", n)
	}
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	if alice := chatOf(t, page, "user:501"); alice.Unread != 0 || alice.LastReadID != alice.LastMessageID {
		t.Errorf("the list after reading Alice: %+v", alice)
	}
	// A supergroup is read through its own method.
	if err := l.Engine.MarkRead(ctx, t1, "channel:701", 0); err != nil || srv.Unread("channel:701") != 0 {
		t.Errorf("the supergroup: %d unread, %v", srv.Unread("channel:701"), err)
	}
	// Part of the family chat: the count comes from Telegram.
	family := chatOf(t, page, "chat:601")
	if err := l.Engine.MarkRead(ctx, t1, "chat:601", family.LastMessageID-1); err != nil {
		t.Fatal(err)
	}
	if n := srv.Unread("chat:601"); n != 1 {
		t.Fatalf("Telegram counts %d unread in the family chat, want 1", n)
	}
	page, err = l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := chatOf(t, page, "chat:601"); got.Unread != 1 || got.LastReadID != family.LastMessageID-1 {
		t.Errorf("the family chat after reading part of it: %+v", got)
	}
	if n := srv.Calls()["dialogs"]; n != loads {
		t.Errorf("the whole list was read again: %d requests, %d before", n, loads)
	}
	if n := srv.Calls()["peer_dialogs"]; n != 1 {
		t.Errorf("the family chat was asked about %d times, want 1", n)
	}
	// A basic group needs no access hash: only the list says it is not there.
	before := srv.Calls()["read_history"]
	for _, id := range []string{"user:999", "chat:999", "nonsense"} {
		if err := l.Engine.MarkRead(ctx, t1, id, 0); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: %v", id, err)
		}
		if err := l.Engine.MarkUnread(ctx, t1, id); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("unread %s: %v", id, err)
		}
	}
	if n := srv.Calls()["read_history"] - before; n != 0 {
		t.Errorf("%d chats off the list were marked on Telegram", n)
	}
}

func TestAChatIsMarkedAsUnreadAndReadAgain(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	if err := l.Engine.MarkUnread(ctx, t1, "user:502"); err != nil {
		t.Fatal(err)
	}
	if !srv.Marked("user:502") {
		t.Error("Telegram did not get the mark")
	}
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Unread: true})
	if err != nil {
		t.Fatal(err)
	}
	if !chatOf(t, page, "user:502").MarkedUnread {
		t.Error("the list does not show the mark")
	}
	// Reading the chat takes the mark away, on Telegram and in the list.
	if err := l.Engine.MarkRead(ctx, t1, "user:502", 0); err != nil {
		t.Fatal(err)
	}
	if srv.Marked("user:502") {
		t.Error("Telegram kept the mark after the chat was read")
	}
	page, err = l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if chatOf(t, page, "user:502").MarkedUnread {
		t.Error("the list kept the mark after the chat was read")
	}
}
