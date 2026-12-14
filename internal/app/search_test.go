package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
)

func searchWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	return w
}

func TestAListedChatIsSearched(t *testing.T) {
	w := searchWorld(t)
	log := logged(w)
	view, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", app.SearchQuery{Text: "message", Limit: 2})
	if err != nil || len(view.Messages) != 2 || view.Chat != "user:501" {
		t.Fatalf("search: %+v %v", view, err)
	}
	if view.Messages[0].ID <= view.Messages[1].ID {
		t.Errorf("not newest first: %d, %d", view.Messages[0].ID, view.Messages[1].ID)
	}
	if view.NextBeforeID != view.Messages[1].ID {
		t.Errorf("next_before_id %d, last message %d", view.NextBeforeID, view.Messages[1].ID)
	}
	more, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", app.SearchQuery{Text: "message", BeforeID: view.NextBeforeID, Limit: 2})
	if err != nil || len(more.Messages) == 0 || more.Messages[0].ID >= view.NextBeforeID {
		t.Errorf("the next page: %+v %v", more, err)
	}
	if !strings.Contains(log.String(), "chat search") || strings.Contains(log.String(), "q=message") || strings.Contains(log.String(), view.Messages[0].Text) {
		t.Errorf("the log holds the search words or a message:\n%s", log.String())
	}
}

func TestSearchingAChatNeedsTheReadScopeAndTheChatOnTheList(t *testing.T) {
	w := searchWorld(t)
	noScope := reader
	noScope.Scopes = []string{policy.ScopeChats, policy.ScopeSend}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no read scope": {noScope, "user:501"}, "a chat not listed": {reader, "user:502"}} {
		if _, err := w.svc.ChatSearch(ctx, c.g, "U1", c.chat, app.SearchQuery{Text: "x"}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	for field, q := range map[string]app.SearchQuery{
		"q": {Text: "  "}, "before_id": {Text: "x", BeforeID: -1}, "limit": {Text: "x", Limit: -1},
	} {
		if _, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", q); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", app.SearchQuery{Text: strings.Repeat("x", app.MaxSearchText+1)}); !errors.As(err, &input) || input.Field != "q" {
		t.Errorf("a long search: %v", err)
	}
	if _, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", app.SearchQuery{Text: "x", Limit: 5000}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastSearch.Limit; got != app.MaxHistoryPage {
		t.Errorf("asked the engine for %d, want %d", got, app.MaxHistoryPage)
	}
	w.svc.Chats = nil
	if _, err := w.svc.ChatSearch(ctx, reader, "U1", "user:501", app.SearchQuery{Text: "x"}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a searcher: %v", err)
	}
}

// A search across chats shows only what the grant may read: a message found
// in a chat off the list is left out, and the page says nothing about it.
func TestASearchAcrossChatsShowsOnlyListedChats(t *testing.T) {
	w := searchWorld(t)
	view, err := w.svc.SearchAll(ctx, reader, "U1", app.GlobalSearch{Text: "message"})
	if err != nil || len(view.Messages) == 0 {
		t.Fatalf("search: %+v %v", view, err)
	}
	for _, m := range view.Messages {
		if m.Chat != "user:501" {
			t.Errorf("found a message in %s, which is not on the read list", m.Chat)
		}
	}
	if w.eng.LastGlobal.Text != "message" {
		t.Errorf("the engine was asked %+v", w.eng.LastGlobal)
	}
	any := reader
	any.ReadChats = []string{"*"}
	all, err := w.svc.SearchAll(ctx, any, "U1", app.GlobalSearch{Text: "message"})
	if err != nil || len(all.Messages) <= len(view.Messages) {
		t.Errorf("a grant for any chat found %d, the listed one %d: %v", len(all.Messages), len(view.Messages), err)
	}
	var input *app.InputError
	for field, q := range map[string]app.GlobalSearch{
		"q": {}, "kind": {Text: "x", Kind: "bot"}, "limit": {Text: "x", Limit: -1}, "cursor": {Text: "x", Cursor: strings.Repeat("c", 300)},
	} {
		if _, err := w.svc.SearchAll(ctx, reader, "U1", q); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.SearchAll(ctx, reader, "U1", app.GlobalSearch{Text: "x", Cursor: "made-up"}); !errors.As(err, &input) || input.Field != "cursor" {
		t.Errorf("a cursor the engine did not give: %v", err)
	}
	noScope := reader
	noScope.Scopes = []string{policy.ScopeChats}
	if _, err := w.svc.SearchAll(ctx, noScope, "U1", app.GlobalSearch{Text: "x"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("no read scope: %v", err)
	}
	none := reader
	none.ReadChats = nil
	if _, err := w.svc.SearchAll(ctx, none, "U1", app.GlobalSearch{Text: "x"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an empty read list: %v", err)
	}
}
