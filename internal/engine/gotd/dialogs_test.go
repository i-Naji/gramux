package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/testkit"
)

func titles(p engine.ChatPage) map[string]engine.Chat {
	out := map[string]engine.Chat{}
	for _, c := range p.Chats {
		out[c.Title] = c
	}
	return out
}

// The chat list is read from Telegram once, page by page, and served from
// the database after that.
func TestTheChatListIsLoadedOnceAndServedLocally(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	srv.DialogPage = 2 // so the list takes several pages
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	got := titles(page)
	for title, want := range map[string]struct {
		kind   string
		unread int
	}{
		"Alice": {"user", 2}, "Bob": {"user", 0}, "Weather": {"bot", 0}, "Family": {"group", 3},
		"Big group": {"supergroup", 1}, "Old news": {"channel", 0},
	} {
		c, ok := got[title]
		if !ok || c.Kind != want.kind || c.Unread != want.unread {
			t.Errorf("%s: %+v (listed %v), want %s with %d unread", title, c, ok, want.kind, want.unread)
		}
	}
	if got["Family"].MutedUntil.IsZero() || !got["Alice"].MutedUntil.IsZero() {
		t.Errorf("mutes: Family %v, Alice %v", got["Family"].MutedUntil, got["Alice"].MutedUntil)
	}
	if !got["Old news"].Archived || got["Alice"].Archived {
		t.Errorf("archive: %+v %+v", got["Old news"], got["Alice"])
	}
	if got["Alice"].ID != "user:501" || got["Family"].ID != "chat:601" || got["Big group"].ID != "channel:701" {
		t.Errorf("ids: %s %s %s", got["Alice"].ID, got["Family"].ID, got["Big group"].ID)
	}
	if page.Counts["user"] != 2 || page.Counts["bot"] != 1 || page.Counts["unread"] != 3 || page.Counts["all"] != len(page.Chats) {
		t.Errorf("counts %v for %d chats", page.Counts, len(page.Chats))
	}
	if n := srv.Calls()["dialogs"]; n < 3 {
		t.Errorf("%d pages read, want the list read in pages of 2", n)
	}
	before := srv.Calls()["dialogs"]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Kind: "user"}); err != nil {
		t.Fatal(err)
	}
	if n := srv.Calls()["dialogs"]; n != before {
		t.Errorf("a second listing asked Telegram again: %d pages", n-before)
	}
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Refresh: true}); err != nil {
		t.Fatal(err)
	}
	if n := srv.Calls()["dialogs"]; n == before {
		t.Error("a refresh did not ask Telegram")
	}
}

// After loading, the list follows the account's updates: a new message, a
// read on another device.
func TestTheChatListFollowsTheUpdates(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	list := func() map[string]engine.Chat {
		p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
		if err != nil {
			t.Fatal(err)
		}
		return titles(p)
	}
	pages := srv.Calls()["dialogs"]
	srv.PersonWrites(502, "are you there?")
	testkit.Eventually(t, "Bob's message to count", func() bool { return list()["Bob"].Unread == 1 })
	srv.PersonWrites(503, "hello, I am new here")
	testkit.Eventually(t, "Carol to appear", func() bool { c, ok := list()["Carol"]; return ok && c.Unread == 1 })
	srv.ReadOnAnotherDevice(501)
	testkit.Eventually(t, "Alice's chat to be read", func() bool { return list()["Alice"].Unread == 0 })
	srv.GroupWrites(701, "in the big group")
	testkit.Eventually(t, "the big group's message to count", func() bool { return list()["Big group"].Unread == 2 })
	if n := srv.Calls()["dialogs"]; n != pages {
		t.Errorf("the updates were applied by reading the list again (%d pages)", n-pages)
	}
	if first := list()["Big group"]; first.LastMessageID == 0 {
		t.Errorf("no last message: %+v", first)
	}
}

// When Telegram says too much happened to replay, the list is read again
// rather than trusted.
func TestAGapTooLongToReplayReloadsTheChatList(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	pages := srv.Calls()["dialogs"]
	srv.SkipAhead() // the account's position jumps; the server will not replay it
	testkit.Eventually(t, "the next listing to reload", func() bool {
		if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
			t.Fatal(err)
		}
		return srv.Calls()["dialogs"] > pages
	})
}

// running loads the list and starts the update loop.
func running(t *testing.T) (*script.Lane, *script.Server, func() map[string]engine.Chat) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { run.Stop() })
	return l, srv, func() map[string]engine.Chat {
		p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
		if err != nil {
			t.Fatal(err)
		}
		return titles(p)
	}
}

// A deletion names messages, not chats. The chat they were in is corrected
// with one request about that chat, not by reading the whole list again.
func TestADeletedMessageRepairsItsChatAlone(t *testing.T) {
	_, srv, list := running(t)
	pages := srv.Calls()["dialogs"]
	srv.DeleteNewest(501) // one of Alice's two unread messages
	testkit.Eventually(t, "Alice's count to follow the deletion", func() bool { return list()["Alice"].Unread == 1 })
	if n := srv.Calls()["peer_dialogs"]; n != 1 {
		t.Errorf("%d repair requests, want 1", n)
	}
	if n := srv.Calls()["dialogs"]; n != pages {
		t.Errorf("the whole list was read again for one chat")
	}
	before := srv.Calls()["peer_dialogs"]
	list()
	if n := srv.Calls()["peer_dialogs"]; n != before {
		t.Errorf("a repaired chat was repaired again")
	}
}

// A message from someone the update does not describe is listed under the
// name Telegram gives on repair.
func TestAChatNamedNowhereInItsUpdateGetsItsNameOnRepair(t *testing.T) {
	_, srv, list := running(t)
	srv.StrangerWrites(504, "Dave", "hi, it's Dave")
	testkit.Eventually(t, "Dave to be listed by name", func() bool { d, ok := list()["Dave"]; return ok && d.Unread == 1 && d.Kind == "user" })
}

func TestMarksMutesAndALongChannelGapReachTheList(t *testing.T) {
	_, srv, list := running(t)
	until := srv.Now().Add(8 * time.Hour).Truncate(time.Second)
	srv.MarkUnread(502)
	srv.Mute(501, until)
	testkit.Eventually(t, "Bob to be marked", func() bool { return list()["Bob"].MarkedUnread })
	testkit.Eventually(t, "Alice to be muted", func() bool { return list()["Alice"].MutedUntil.Equal(until) })
	// The big group got messages the server will not replay one by one.
	srv.ChannelTooLong(701, 4)
	testkit.Eventually(t, "the big group's count after its gap", func() bool { return list()["Big group"].Unread == 5 })
}

// Telegram limits how fast the list may be read. A short wait is waited out;
// a long one ends the call, and the next call goes on from the same page.
func TestAFloodWaitDuringTheListIsWaitedOutOrResumed(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	srv.DialogPage = 2
	var slept []time.Duration
	l.Client(t1).Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	srv.FloodDialogs(2, 11) // the third page request waits 11 s
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil || len(page.Chats) != 6 {
		t.Fatalf("with a short wait: %d chats, %v", len(page.Chats), err)
	}
	if len(slept) != 1 || slept[0] != 11*time.Second {
		t.Errorf("waited %v, want 11s once", slept)
	}

	l2 := lane(t, filepath.Join(t.TempDir(), "svc2.db"))
	srv2 := l2.Servers[t1]
	srv2.DialogPage = 2
	srv2.FloodDialogs(2, 600)
	_, err = l2.Engine.Chats(ctx, t1, engine.ChatQuery{})
	var flood engine.FloodWait
	if !errors.As(err, &flood) || flood.Wait != 600*time.Second {
		t.Fatalf("with a long wait: %v", err)
	}
	read := srv2.Calls()["dialogs"]
	page, err = l2.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil || len(page.Chats) != 6 {
		t.Fatalf("after the wait: %d chats, %v", len(page.Chats), err)
	}
	// Two pages were read before the wait; they are not read again. Left
	// are the main list's last page and its end, and one archive page.
	if again := srv2.Calls()["dialogs"] - read; again != 3 {
		t.Errorf("the resumed load made %d requests, want 3", again)
	}
}

// Reading a long list can take minutes of flood waits. The load runs on its
// own: a caller who cannot wait is told it is loading, and the load goes on.
func TestALongListLoadOutlivesTheCallThatStartedIt(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	srv.DialogPage = 2
	c := l.Client(t1)
	release := make(chan struct{})
	c.Sleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.LoadWait = 20 * time.Millisecond
	srv.FloodDialogs(2, 20)
	callCtx, cancel := context.WithCancel(ctx)
	_, err := l.Engine.Chats(callCtx, t1, engine.ChatQuery{})
	cancel() // the caller goes away
	if !errors.Is(err, engine.ErrLoading) {
		t.Fatalf("a call during a long load: %v, want ErrLoading", err)
	}
	// A second caller does not start a second load.
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); !errors.Is(err, engine.ErrLoading) {
		t.Fatalf("a second call: %v", err)
	}
	close(release)
	var page engine.ChatPage
	testkit.Eventually(t, "the load to finish", func() bool {
		page, err = l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
		return err == nil
	})
	if len(page.Chats) != 6 {
		t.Errorf("after the load: %d chats", len(page.Chats))
	}
	// One load: the pages before the wait, and the rest after it.
	if n := srv.Calls()["dialogs"]; n != 5 {
		t.Errorf("%d list requests, want 5 for one load", n)
	}
}

// Muted chats can be left out of the list.
func TestTheChatListCanLeaveOutMutedChats(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	all, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	until := titles(all)["Family"].MutedUntil
	loud, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{NotMutedAt: until.Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if _, listed := titles(loud)["Family"]; listed || len(loud.Chats) != len(all.Chats)-1 {
		t.Errorf("chats not muted: %+v", loud.Chats)
	}
}

// The list is read while a flood wait holds it up, and people go on writing.
func TestWhoWritesWhileTheListLoadsIsCurrentAfterwards(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	testkit.Eventually(t, "the first difference", func() bool { return srv.Calls()["difference"] == 1 })
	srv.DialogPage = 2
	srv.FloodDialogs(1, 5)
	c := l.Client(t1)
	c.Sleep = func(context.Context, time.Duration) error {
		for _, id := range []int64{501, 502, 503} {
			srv.PersonWrites(id, "are you there?")
		}
		testkit.Eventually(t, "the messages to be applied", func() bool {
			ch, ok, err := c.Chats.Get(ctx, l.UserIDs[t1], "user", 503)
			return err == nil && ok && ch.TopID > 0
		})
		return nil
	}
	p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	got := titles(p)
	for title, unread := range map[string]int{"Alice": 3, "Bob": 1, "Carol": 1} {
		if got[title].Unread != unread {
			t.Errorf("%s has %d unread, want %d", title, got[title].Unread, unread)
		}
	}
}
