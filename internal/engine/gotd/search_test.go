package gotd_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
)

// A chat of the list is searched on Telegram's servers, page by page, newest
// first, and nothing found is kept or marked as read.
func TestAChatIsSearchedOnTelegram(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	srv.GiveHistory(501, 30) // "message 0" .. "message 29"
	var all []engine.ChatMessage
	before := 0
	for range 4 {
		page, err := l.Engine.SearchChat(ctx, t1, "user:501", engine.SearchQuery{Text: "message 2", BeforeID: before, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for i := 1; i < len(page); i++ {
			if page[i].ID >= page[i-1].ID {
				t.Fatalf("not newest first: %d then %d", page[i-1].ID, page[i].ID)
			}
		}
		all = append(all, page...)
		before = page[len(page)-1].ID
	}
	// "message 2" and "message 20" to "message 29".
	if len(all) != 11 {
		t.Fatalf("found %d messages, want 11", len(all))
	}
	for _, m := range all {
		if !strings.Contains(m.Text, "message 2") {
			t.Errorf("found %q", m.Text)
		}
		if !m.Out && m.From != "Alice" {
			t.Errorf("message %d from %q", m.ID, m.From)
		}
	}
	if all[0].Text != "message 29" || all[10].Text != "message 2" {
		t.Errorf("first %q, last %q", all[0].Text, all[10].Text)
	}
	if n := srv.Calls()["read_history"]; n != 0 {
		t.Errorf("searching sent %d read receipts", n)
	}
	for _, id := range []string{"user:999", "chat:999", "nonsense"} {
		if _, err := l.Engine.SearchChat(ctx, t1, id, engine.SearchQuery{Text: "x"}); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// A search across chats names the chat of each message and continues from
// its cursor until nothing is left.
func TestMessagesAreSearchedAcrossChats(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	srv.GiveHistory(501, 10)
	srv.GiveHistory(601, 10)
	first, err := l.Engine.SearchAll(ctx, t1, engine.GlobalQuery{Text: "message", Limit: 15})
	if err != nil || len(first.Messages) != 15 || first.Next == "" {
		t.Fatalf("first page: %d messages, next %q, %v", len(first.Messages), first.Next, err)
	}
	second, err := l.Engine.SearchAll(ctx, t1, engine.GlobalQuery{Text: "message", Limit: 15, Cursor: first.Next})
	if err != nil || len(second.Messages) != 5 || second.Next != "" {
		t.Fatalf("second page: %d messages, next %q, %v", len(second.Messages), second.Next, err)
	}
	seen := map[string]bool{}
	titles := map[string]string{}
	for _, m := range append(first.Messages, second.Messages...) {
		key := m.Chat + "/" + m.Text
		if seen[key] {
			t.Errorf("%s found twice", key)
		}
		seen[key] = true
		titles[m.Chat] = m.ChatTitle
		if !m.Out && m.From == "" {
			t.Errorf("%s: no sender", key)
		}
	}
	if titles["user:501"] != "Alice" || titles["chat:601"] != "Family" || len(titles) != 2 {
		t.Errorf("chats named: %v", titles)
	}
	groups, err := l.Engine.SearchAll(ctx, t1, engine.GlobalQuery{Text: "message", Kind: "group", Limit: 50})
	if err != nil || len(groups.Messages) != 10 {
		t.Fatalf("groups only: %d %v", len(groups.Messages), err)
	}
	for _, m := range groups.Messages {
		if m.Chat != "chat:601" {
			t.Errorf("groups only found a message in %s", m.Chat)
		}
	}
	for _, cur := range []string{"made-up", "1/user:501/5/6", "0/user:501/5", "1/friends/5", "1/user:501/0", "x/user:501/5"} {
		if _, err := l.Engine.SearchAll(ctx, t1, engine.GlobalQuery{Text: "message", Cursor: cur}); !errors.Is(err, engine.ErrUnknownCursor) {
			t.Errorf("a made-up cursor %q: %v", cur, err)
		}
	}
}
