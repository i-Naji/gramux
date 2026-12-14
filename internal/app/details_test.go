package app_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// scholar may look at everything about the chat with Alice, and search
// public posts.
var scholar = policy.Grant{Name: "scholar", Tenant: "T1", Accounts: []string{"U1"}, ReadChats: []string{"user:501"},
	Scopes: []string{policy.ScopeRead, policy.ScopeChats, policy.ScopeFiles, policy.ScopeMark, policy.ScopeResearch, policy.ScopeEvidence}}

func without(g policy.Grant, scope string) policy.Grant {
	var left []string
	for _, s := range g.Scopes {
		if s != scope {
			left = append(left, s)
		}
	}
	g.Scopes = left
	return g
}

// Each of these passes the caller's question on within its limits.
func TestQuestionsAboutAChatReachTheEngineWithinLimits(t *testing.T) {
	w := extrasWorld(t)
	const chat = "user:501"
	threads := scholar
	threads.ReadChats = []string{chat, "channel:790"} // where the comments are
	for _, c := range []struct {
		name string
		run  func() (any, error)
		ask  string
	}{
		{"thread", func() (any, error) {
			return w.svc.ThreadRead(ctx, threads, "U1", chat, 11, app.HistoryQuery{BeforeID: 60, AfterID: 40, Limit: 5000})
		}, "thread user:501 11 before 60 after 40 limit 100"},
		{"topics", func() (any, error) {
			return w.svc.TopicList(ctx, scholar, "U1", chat, app.TopicQuery{Text: "pla", Cursor: "go-on"})
		}, `topics user:501 "pla" "go-on" 50`},
		{"info", func() (any, error) { return w.svc.ChatInfo(ctx, scholar, "U1", chat) }, "info user:501 "},
		{"photos", func() (any, error) { return w.svc.ProfilePhotos(ctx, scholar, "U1", chat, app.PhotosQuery{}) }, "photos user:501 20"},
		{"common", func() (any, error) {
			return w.svc.CommonChats(ctx, scholar, "U1", chat, app.CommonQuery{After: "chat:600", Limit: 900})
		}, `common user:501 "chat:600" 100`},
		{"readers", func() (any, error) { return w.svc.MessageReaders(ctx, scholar, "U1", chat, 5) }, "readers user:501 5"},
		{"reactions", func() (any, error) {
			return w.svc.MessageReactions(ctx, scholar, "U1", chat, 5, app.ReactionsQuery{Cursor: "x"})
		}, `reactions user:501 5 "x" 50`},
		{"unseen", func() (any, error) {
			return w.svc.UnseenList(ctx, scholar, "U1", chat, app.UnseenQuery{What: "reactions"})
		}, "unseen user:501 reactions 30"},
		{"posts", func() (any, error) {
			return w.svc.PostSearch(ctx, scholar, "U1", app.PostQuery{Hashtag: "#vpn", Cursor: "go-on", Limit: 7})
		}, `posts vpn "go-on" 7`},
		{"saved chats", func() (any, error) { return w.svc.SavedList(ctx, scholar, "U1", chat, app.SavedQuery{}) }, `saved user:501 "" 50`},
		{"saved messages", func() (any, error) {
			return w.svc.SavedRead(ctx, scholar, "U1", chat, "channel:798", app.HistoryQuery{Limit: 3})
		}, "saved from user:501 channel:798 before 0 after 0 limit 3"},
		{"mentions seen", func() (any, error) {
			return w.svc.ChatMark(ctx, scholar, "U1", chat, app.MarkRequest{As: "mentions_read"})
		}, "clear user:501 mentions"},
		{"reactions seen", func() (any, error) {
			return w.svc.ChatMark(ctx, scholar, "U1", chat, app.MarkRequest{As: "reactions_read"})
		}, "clear user:501 reactions"},
		{"topic read", func() (any, error) {
			return w.svc.ChatMark(ctx, scholar, "U1", chat, app.MarkRequest{As: "read", TopicID: 9, UpToID: 80})
		}, "topic read user:501 9 to 80"},
	} {
		w.eng.LastAsk = ""
		if res, err := c.run(); err != nil || w.eng.LastAsk != c.ask {
			t.Errorf("%s: %+v %v\nasked %q, want %q", c.name, res, err, w.eng.LastAsk, c.ask)
		}
	}
	view, err := w.svc.ThreadRead(ctx, threads, "U1", chat, 11, app.HistoryQuery{})
	if err != nil || view.Chat != "channel:790" || view.OldestID != 51 || view.NewestID != 52 || view.Count != 2 {
		t.Errorf("a thread: %+v %v", view, err)
	}
}

// None of them answers about a chat off the read list, or without the
// scope.
func TestQuestionsAboutAChatNeedTheGrant(t *testing.T) {
	w := extrasWorld(t)
	calls := map[string]struct {
		scope string
		run   func(g policy.Grant, chat string) error
	}{
		"thread": {policy.ScopeRead, func(g policy.Grant, c string) error {
			g.ReadChats = append([]string{"channel:790"}, g.ReadChats...) // where the comments are
			_, err := w.svc.ThreadRead(ctx, g, "U1", c, 11, app.HistoryQuery{})
			return err
		}},
		"topics": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.TopicList(ctx, g, "U1", c, app.TopicQuery{})
			return err
		}},
		"info": {policy.ScopeRead, func(g policy.Grant, c string) error { _, err := w.svc.ChatInfo(ctx, g, "U1", c); return err }},
		"photos": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.ProfilePhotos(ctx, g, "U1", c, app.PhotosQuery{})
			return err
		}},
		"photo": {policy.ScopeFiles, func(g policy.Grant, c string) error {
			_, err := w.svc.SaveProfilePhoto(ctx, g, "U1", c, "31")
			return err
		}},
		// It names other chats of the account, as the chat list does.
		"common": {policy.ScopeChats, func(g policy.Grant, c string) error {
			_, err := w.svc.CommonChats(ctx, g, "U1", c, app.CommonQuery{})
			return err
		}},
		"common read": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.CommonChats(ctx, g, "U1", c, app.CommonQuery{})
			return err
		}},
		"readers": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.MessageReaders(ctx, g, "U1", c, 5)
			return err
		}},
		"reactions": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.MessageReactions(ctx, g, "U1", c, 5, app.ReactionsQuery{})
			return err
		}},
		"unseen": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.UnseenList(ctx, g, "U1", c, app.UnseenQuery{What: "mentions"})
			return err
		}},
		"saved chats": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.SavedList(ctx, g, "U1", c, app.SavedQuery{})
			return err
		}},
		"saved messages": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.SavedRead(ctx, g, "U1", c, "channel:798", app.HistoryQuery{})
			return err
		}},
		"export": {policy.ScopeFiles, func(g policy.Grant, c string) error {
			_, err := w.svc.ChatExport(ctx, g, "U1", c, app.ExportRequest{})
			return err
		}},
		"export read": {policy.ScopeRead, func(g policy.Grant, c string) error {
			_, err := w.svc.ChatExport(ctx, g, "U1", c, app.ExportRequest{})
			return err
		}},
	}
	for name, c := range calls {
		if err := c.run(scholar, "user:501"); err != nil {
			t.Errorf("%s with the grant: %v", name, err)
		}
		if err := c.run(scholar, "user:502"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s of a chat off the read list: %v", name, err)
		}
		if err := c.run(without(scholar, c.scope), "user:501"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s without the %s scope: %v", name, c.scope, err)
		}
	}
	// Public posts are text of channels no list names, so the search is
	// for a token that may research any channel and see what posts say.
	narrow := scholar
	narrow.Sources = []string{"@a_channel"}
	for name, g := range map[string]policy.Grant{"without research": without(scholar, policy.ScopeResearch),
		"without evidence": without(scholar, policy.ScopeEvidence), "limited to some channels": narrow} {
		if _, err := w.svc.PostSearch(ctx, g, "U1", app.PostQuery{Hashtag: "vpn"}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("a search of posts %s: %v", name, err)
		}
	}
}

func TestAProfilePhotoIsSaved(t *testing.T) {
	w := extrasWorld(t)
	saved, err := w.svc.SaveProfilePhoto(ctx, scholar, "U1", "user:501", "31")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(saved.Path)
	if err != nil || !strings.HasPrefix(string(data), "\xff\xd8") || !strings.HasSuffix(saved.Path, "user_501-profile-31-photo.jpg") {
		t.Errorf("saved %+v: %d bytes, %v", saved, len(data), err)
	}
	if info, err := os.Stat(saved.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", info.Mode(), err)
	}
}

func lines(t *testing.T, path string) []engine.ChatMessage {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []engine.ChatMessage
	for s := bufio.NewScanner(f); s.Scan(); {
		var m engine.ChatMessage
		if err := json.Unmarshal(s.Bytes(), &m); err != nil {
			t.Fatalf("line %d: %v", len(out)+1, err)
		}
		out = append(out, m)
	}
	return out
}

// A long chat is exported in parts: each call writes one file, newest
// message first, and says where the next one goes on.
func TestAChatIsExportedInParts(t *testing.T) {
	w := extrasWorld(t)
	w.eng.LongHistory(350)
	part, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{Max: 220})
	if err != nil || part.Messages != 220 || part.Complete || part.NewestID != 350 || part.NextBeforeID != 131 {
		t.Fatalf("first part: %+v %v", part, err)
	}
	got := lines(t, part.Path)
	if len(got) != 220 || got[0].ID != 350 || got[0].Text != "line 350" || got[219].ID != 131 {
		t.Fatalf("%d lines, from %d to %d", len(got), got[0].ID, got[len(got)-1].ID)
	}
	rest, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{BeforeID: part.NextBeforeID, Max: 500})
	if err != nil || rest.Messages != 130 || !rest.Complete || rest.NextBeforeID != 0 || rest.Path == part.Path {
		t.Fatalf("the rest: %+v %v", rest, err)
	}
	if got := lines(t, rest.Path); len(got) != 130 || got[0].ID != 130 || got[129].ID != 1 {
		t.Errorf("the rest has %d lines", len(got))
	}
	since, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{AfterID: 340})
	if err != nil || since.Messages != 10 || !since.Complete {
		t.Errorf("only what is new: %+v %v", since, err)
	}
	if none, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{AfterID: 350}); err != nil || none.Messages != 0 || !none.Complete || none.Path != "" {
		t.Errorf("nothing new: %+v %v", none, err)
	}
}

func TestAnExportAfterAMessageGoesOnFromThere(t *testing.T) {
	w := extrasWorld(t)
	w.eng.LongHistory(1000)
	all, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{AfterID: 500})
	if err != nil || all.Messages != 500 || !all.Complete {
		t.Fatalf("%+v %v", all, err)
	}
	if got := lines(t, all.Path); len(got) != 500 || got[0].ID != 501 || got[499].ID != 1000 {
		t.Errorf("%d lines", len(got))
	}
	part, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{AfterID: 500, Max: 150})
	if err != nil || part.Complete || part.NextAfterID != 650 || part.NextBeforeID != 0 {
		t.Errorf("a part: %+v %v", part, err)
	}
}

// A wait Telegram asks for in the middle does not lose what was read.
func TestAnExportThatIsStoppedKeepsWhatItHas(t *testing.T) {
	w := extrasWorld(t)
	w.eng.LongHistory(350)
	w.eng.AfterReads(2, engine.FloodWait{Wait: 40 * time.Second})
	part, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{})
	if err != nil || part.Messages != 200 || part.Complete || part.Stopped != "flood_wait" || part.NextBeforeID != 151 {
		t.Fatalf("stopped: %+v %v", part, err)
	}
	if n := len(lines(t, part.Path)); n != 200 {
		t.Errorf("%d lines", n)
	}
	w.eng.AfterReads(0, engine.ErrUnavailable)
	if _, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{}); !errors.Is(err, engine.ErrUnavailable) {
		t.Errorf("stopped before anything was read: %v", err)
	}
	if left := savedFiles(t, w); left != 1 {
		t.Errorf("%d files in the folder, want the one part", left)
	}
}

func savedFiles(t *testing.T, w *world) int {
	t.Helper()
	dir, err := os.ReadDir(fmt.Sprintf("%s/T1/U1/managed", w.svc.FilesDir))
	if err != nil {
		t.Fatal(err)
	}
	return len(dir)
}

// A chat with unread mentions shows them in the inbox.
func TestTheInboxShowsMentions(t *testing.T) {
	w := inboxWorld(t)
	w.eng.ExtraChats = []engine.Chat{{ID: "channel:705", Kind: "supergroup", Title: "Busy", Unread: 900, Mentions: 1, LastDate: w.clk.Now()}}
	g := inboxer
	g.ReadChats = []string{"*"}
	view, err := w.svc.Inbox(ctx, g, "U1", app.InboxQuery{})
	if err != nil || len(view.Chats) != 2 {
		t.Fatalf("inbox: %+v %v", view, err)
	}
	if busy := view.Chats[0]; len(busy.MentionedIn) != 1 || busy.MentionedIn[0].Text != "@me look" {
		t.Errorf("the chat with a mention: %+v", busy)
	}
	if alice := view.Chats[1]; alice.MentionedIn != nil {
		t.Errorf("a chat without one: %+v", alice)
	}
	if w.eng.LastAsk != "unseen channel:705 mentions 10" {
		t.Errorf("asked %q", w.eng.LastAsk)
	}
}

// An export ends in time for its caller to hear of it.
func TestAnExportEndsWhenItsTimeIsUp(t *testing.T) {
	w := extrasWorld(t)
	w.eng.LongHistory(350)
	w.svc.ExportTime = time.Nanosecond
	part, err := w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{})
	if err != nil || part.Messages != 100 || part.Complete || part.Stopped != "time" || part.NextBeforeID != 251 {
		t.Errorf("out of time: %+v %v", part, err)
	}
}
