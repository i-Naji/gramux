package app_test

import (
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

var windowReader = app.Grant{Name: "windowReader", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeChats, app.ScopeRead}, ReadChats: []string{"user:501"}}

func windowWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	w.eng.LongHistory(300) // ids 1..300, a minute apart, the newest at the fixture's now
	return w
}

func ids(v app.ChatView) (first, last, n int) {
	if len(v.Messages) == 0 {
		return 0, 0, 0
	}
	return v.Messages[0].ID, v.Messages[len(v.Messages)-1].ID, len(v.Messages)
}

func TestAWindowReadsExactlyTheMessagesInIt(t *testing.T) {
	w := windowWorld(t)
	now := w.clk.Now()
	v, err := w.svc.ChatRead(ctx, windowReader, "U1", "user:501", app.HistoryQuery{Since: now.Add(-60 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if first, last, n := ids(v); first != 240 || last != 300 || n != 61 || !v.Window.Complete || v.More {
		t.Errorf("last hour: %d..%d (%d) %+v more=%v", first, last, n, v.Window, v.More)
	}
	v, err = w.svc.ChatRead(ctx, windowReader, "U1", "user:501", app.HistoryQuery{Since: now.Add(-150 * time.Minute), Until: now.Add(-100 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if first, last, n := ids(v); first != 150 || last != 199 || n != 50 || !v.Window.Complete {
		t.Errorf("a window in the past: %d..%d (%d) %+v", first, last, n, v.Window)
	}
}

func TestALargeWindowComesInBoundedPartsNewestFirst(t *testing.T) {
	w := windowWorld(t)
	since := w.clk.Now().Add(-60 * time.Minute)
	v, err := w.svc.ChatRead(ctx, windowReader, "U1", "user:501", app.HistoryQuery{Since: since, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if first, last, n := ids(v); first != 276 || last != 300 || n != 25 || v.Window.Complete || !v.More || v.Next != 276 {
		t.Fatalf("first part: %d..%d (%d) %+v next=%d", first, last, n, v.Window, v.Next)
	}
	seen := 25
	for v.More {
		if v, err = w.svc.ChatRead(ctx, windowReader, "U1", "user:501", app.HistoryQuery{Since: since, Limit: 25, BeforeID: v.Next}); err != nil {
			t.Fatal(err)
		}
		seen += len(v.Messages)
	}
	if seen != 61 || !v.Window.Complete {
		t.Errorf("all parts: %d messages, %+v", seen, v.Window)
	}
	// From before the chat began: everything, and complete.
	v, err = w.svc.ChatRead(ctx, windowReader, "U1", "user:501", app.HistoryQuery{Since: w.clk.Now().Add(-1000 * time.Minute), Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, n := ids(v); n != 300 || !v.Window.Complete {
		t.Errorf("whole chat: %d %+v", n, v.Window)
	}
}

func TestWindowsAreChecked(t *testing.T) {
	w := windowWorld(t)
	now := w.clk.Now()
	var input *app.InputError
	for name, q := range map[string]app.HistoryQuery{
		"after_id":       {Since: now.Add(-time.Hour), AfterID: 5},
		"since >= until": {Since: now, Until: now.Add(-time.Hour)},
		"limit":          {Since: now.Add(-time.Hour), Limit: -1},
	} {
		if _, err := w.svc.ChatRead(ctx, windowReader, "U1", "user:501", q); !errors.As(err, &input) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.ChatRead(ctx, windowReader, "U1", "user:502", app.HistoryQuery{Since: now.Add(-time.Hour)}); !errors.Is(err, app.ErrForbidden) {
		t.Errorf("a window on a chat outside the grant: %v", err)
	}
}

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"48h":                  now.Add(-48 * time.Hour),
		"90m":                  now.Add(-90 * time.Minute),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2w":                   now.Add(-14 * 24 * time.Hour),
		"2026-12-13":           time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC),
		"2026-12-13T08:00:00Z": time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC),
		"":                     {},
	} {
		got, err := app.ParseWhen("since", in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"yesterday", "48", "-2h", "3y", "2026-13-01"} {
		if _, err := app.ParseWhen("since", bad, now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestASearchKeepsToItsWindow(t *testing.T) {
	w := windowWorld(t)
	now := w.clk.Now()
	v, err := w.svc.ChatSearch(ctx, windowReader, "U1", "user:501", app.SearchQuery{Text: "line", Limit: 100, Since: now.Add(-10 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range v.Messages {
		if m.ID < 290 {
			t.Errorf("message %d is older than the window", m.ID)
		}
	}
	if len(v.Messages) != 11 {
		t.Errorf("%d found, want 11", len(v.Messages))
	}
}
