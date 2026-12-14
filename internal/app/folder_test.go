package app_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/marks"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestAFolderStandsForItsChatsNow(t *testing.T) {
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Include: []string{"user:501"}, Groups: true, Bots: true, ExcludeMuted: true}}
	g := policy.Grant{Name: "worker", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"folder:work"}}
	// Before the folder is read it stands for nothing.
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Fatalf("an unread folder: %v", err)
	}
	w.svc.ResolveFolders(ctx, g, "U1")
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:501", app.HistoryQuery{}); err != nil {
		t.Errorf("a chat the folder names: %v", err)
	}
	// Bots are taken in by kind; the muted group is excluded; Bob is not in it.
	got := w.svc.Access(g).ReadChats[0].Folder["U1"]
	if strings.Join(got, ",") != "user:501,user:7777" {
		t.Errorf("the folder's chats: %v", got)
	}
	for _, chat := range []string{"chat:601", "user:502"} {
		if _, err := w.svc.ChatRead(ctx, g, "U1", chat, app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s outside the folder: %v", chat, err)
		}
	}
	// A chat moved into the folder counts once it is read again, within a
	// minute.
	w.eng.FolderList[0].Include = append(w.eng.FolderList[0].Include, "user:502")
	w.svc.ResolveFolders(ctx, g, "U1")
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:502", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("before a minute: %v", err)
	}
	w.clk.Add(61 * time.Second)
	w.svc.ResolveFolders(ctx, g, "U1")
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:502", app.HistoryQuery{}); err != nil {
		t.Errorf("after a minute: %v", err)
	}
}

func TestAFolderThatCannotBeToldSaysWhy(t *testing.T) {
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{Title: "Friends", Include: []string{"user:502"}, Contacts: true}}
	g := policy.Grant{Name: "worker", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead},
		ReadChats: []string{"folder:Friends", "folder:Nope"}}
	w.svc.ResolveFolders(ctx, g, "U1")
	v := w.svc.Access(g)
	friends, nope := v.ReadChats[0], v.ReadChats[1]
	if strings.Join(friends.Folder["U1"], ",") != "user:502" || !strings.Contains(friends.Problem["U1"], "contacts") {
		t.Errorf("a folder of contacts: %+v", friends)
	}
	if len(nope.Folder["U1"]) != 0 || !strings.Contains(nope.Problem["U1"], "no folder titled nope") {
		t.Errorf("a missing folder: %+v", nope)
	}
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a contact by flag only: %v", err)
	}
}

func TestListingsSayWhatTheTokenMayDoInEachChat(t *testing.T) {
	w := sendWorld(t)
	g := policy.Grant{Name: "helper", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend},
		ReadChats: []string{"user:501", "chat:601"}, SendTo: []string{"user:501"}}
	page, err := w.svc.ChatList(ctx, g, "U1", app.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range page.Chats {
		switch {
		case c.Access == nil:
			got[c.ID] = "-"
		case c.Access.Read && c.Access.Send:
			got[c.ID] = "read+send"
		case c.Access.Read:
			got[c.ID] = "read"
		}
	}
	if got["user:501"] != "read+send" || got["chat:601"] != "read" || got["user:502"] != "-" {
		t.Errorf("access per chat: %v", got)
	}
}

func TestSearchFiltersReachTelegram(t *testing.T) {
	w := sendWorld(t)
	g := policy.Grant{Name: "reader", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"user:501"}}
	// A filter needs no words.
	g.ReadChats = append(g.ReadChats, "chat:601")
	if _, err := w.svc.ChatSearch(ctx, g, "U1", "chat:601", app.SearchQuery{From: "user:501", Media: "voice"}); err != nil {
		t.Fatal(err)
	}
	if q := w.eng.LastSearch; q.From != "user:501" || q.Filter != "voice" || q.Text != "" {
		t.Errorf("query: %+v", q)
	}
	if _, err := w.svc.ChatSearch(ctx, g, "U1", "user:501", app.SearchQuery{From: "user:501"}); app.Code(err) != "invalid_request" {
		t.Errorf("from in a private chat: %v", err)
	}
	if _, err := w.svc.ChatSearch(ctx, g, "U1", "user:501", app.SearchQuery{Text: "lunch", MentionsMe: true}); err != nil || w.eng.LastSearch.Filter != "mentions" {
		t.Errorf("mentions: %+v %v", w.eng.LastSearch, err)
	}
	for name, q := range map[string]app.SearchQuery{
		"nothing":       {},
		"two filters":   {Media: "photo", Pinned: true},
		"unknown media": {Media: "sticker"},
		"a group":       {From: "chat:601", Text: "x"},
	} {
		if _, err := w.svc.ChatSearch(ctx, g, "U1", "user:501", q); app.Code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.SearchAll(ctx, g, "U1", app.GlobalSearch{Media: "link"}); err != nil || w.eng.LastGlobal.Filter != "link" {
		t.Errorf("global by media: %+v %v", w.eng.LastGlobal, err)
	}
}

func TestCatchUpPutsPeopleFirstAndKeepsAMark(t *testing.T) {
	w := sendWorld(t)
	w.svc.Marks = marks.New(w.db)
	g := policy.Grant{Name: "reader", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"*"}}
	v, err := w.svc.CatchUp(ctx, g, "U1", app.CatchUpQuery{Since: w.clk.Now().Add(-2 * time.Hour), FromMark: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Chats) == 0 || v.Chats[0].Chat != "user:501" || v.Mark == "" {
		t.Fatalf("catch-up: %+v", v)
	}
	for _, ch := range v.Chats {
		if len(ch.Messages) == 0 {
			t.Errorf("%s came without messages", ch.Chat)
		}
	}
	// The next catch-up starts at the mark.
	w.clk.Add(time.Minute)
	again, err := w.svc.CatchUp(ctx, g, "U1", app.CatchUpQuery{FromMark: true})
	if err != nil || again.Since != v.Mark {
		t.Errorf("from the mark: %+v %v", again.Since, err)
	}
	narrow := g
	narrow.ReadChats = []string{"chat:601"}
	if v, _ := w.svc.CatchUp(ctx, narrow, "U1", app.CatchUpQuery{Since: w.clk.Now().Add(-2 * time.Hour)}); len(v.Chats) > 1 || len(v.Chats) == 1 && v.Chats[0].Chat != "chat:601" {
		t.Errorf("a narrow grant: %+v", v.Chats)
	}
	p, err := w.svc.PendingReplies(ctx, g, "U1", 7, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range p.Chats {
		if c.Last.Out || c.Why == "" {
			t.Errorf("waiting: %+v", c)
		}
	}
}

// Chats that one catch-up has no room for come first in the next.
func TestCatchUpsReadEveryBusyChat(t *testing.T) {
	w := sendWorld(t)
	w.svc.Marks = marks.New(w.db)
	w.eng.ChatMessages = map[string][]engine.ChatMessage{}
	for i := range 120 {
		id := fmt.Sprintf("chat:%d", 9000+i)
		w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: id, Kind: "group", Title: id, LastDate: w.clk.Now()})
		w.eng.ChatMessages[id] = []engine.ChatMessage{{ID: 1, Text: "x", Date: w.clk.Now().Add(-time.Minute)}}
	}
	g := policy.Grant{Name: "reader", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"*"}}
	read := map[string]bool{}
	for range 4 {
		v, err := w.svc.CatchUp(ctx, g, "U1", app.CatchUpQuery{FromMark: true, MaxChats: 35})
		if err != nil {
			t.Fatal(err)
		}
		if len(read) == 0 && (v.Complete || len(v.NotRead) < 85 || v.NotRead[0].Why != "limit") {
			t.Errorf("the first says %v, %d not read", v.Complete, len(v.NotRead))
		}
		for _, ch := range v.Chats {
			read[ch.Chat] = true
		}
		w.clk.Add(time.Minute)
	}
	for id := range w.eng.ChatMessages {
		if !read[id] {
			t.Errorf("%s was never read", id)
		}
	}
}
