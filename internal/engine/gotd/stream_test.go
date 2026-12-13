package gotd_test

import (
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/testkit"
)

// What the update stream brings besides the chat list: changes as they happen,
// notices of what was lost, and the channels it follows.
func TestTheUpdateStreamTellsWhatHappenedAndWhatWasLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.db")
	l := lane(t, path)
	srv, c := l.Servers[t1], l.Client(t1)
	c.Changes = engine.NewChangeLog(0)
	all := func(string) bool { return true }
	start, _ := c.Changes.Page("", all, 0)
	told := func() (out []string) {
		p, err := c.Changes.Page(start.Cursor, all, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range p.Changes {
			text := ch.Reason
			if ch.Message != nil {
				text = ch.Message.Text
			}
			out = append(out, ch.Kind+" "+ch.Chat+" "+text)
		}
		return out
	}
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The channels of the chat list are followed from where the list has them.
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]int{701: 50, 702: 80} {
		if pts, found, err := l.Store.GetChannelPts(ctx, l.UserIDs[t1], id); err != nil || !found || pts != want {
			t.Errorf("channel %d is followed from %d (%v, %v), want %d", id, pts, found, err, want)
		}
	}
	srv.GroupWrites(701, "news")
	testkit.Eventually(t, "the post to be told", func() bool { got := told(); return len(got) == 1 && got[0] == "new channel:701 news" })
	srv.ChannelTooLong(701, 5)
	testkit.Eventually(t, "the gap to be told", func() bool { got := told(); return len(got) == 2 && got[1] == "gap channel:701 update_gap" })

	// A loop that is not stopped leaves the next one without a clean end.
	srv.Attach(nil)
	again, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Stop()
	if got := told(); got[len(got)-1] != "gap  unclean_stop" {
		t.Errorf("after an unclean stop: %v", got)
	}
	if st, err := c.Chats.Status(ctx, l.UserIDs[t1]); err != nil || !st.Stale {
		t.Errorf("the chat list after an unclean stop: %+v %v", st, err)
	}
	_ = run.Updates.Stop()
}
