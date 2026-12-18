package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/private/privatetest"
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
	privatetest.Want(t, saved.Path)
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
	// It also ends in time for its caller to hear of it.
	w.eng.LongHistory(350)
	w.svc.ExportTime, w.svc.Chats = time.Nanosecond, slowPages{w.eng}
	part, err = w.svc.ChatExport(ctx, scholar, "U1", "user:501", app.ExportRequest{})
	if err != nil || part.Messages != 100 || part.Complete || part.Stopped != "time" || part.NextBeforeID != 251 {
		t.Errorf("out of time: %+v %v", part, err)
	}
}

// slowPages takes a while for each page, which every clock can tell.
type slowPages struct{ *fake.Engine }

func (s slowPages) ChatHistory(ctx context.Context, a engine.Account, chat string, q engine.HistoryQuery) (engine.HistoryPage, error) {
	time.Sleep(30 * time.Millisecond)
	return s.Engine.ChatHistory(ctx, a, chat, q)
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
