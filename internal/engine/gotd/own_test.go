package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/testkit"
)

// heard is what reached the update loop: the updates it applied, and the
// account's positions it stored.
type heard struct {
	updates.StateStorage
	mu      sync.Mutex
	list    []tg.UpdateClass
	pts     []int
	refuse  error
	handler telegram.UpdateHandler
}

func (h *heard) options() gotd.RunOptions {
	return gotd.RunOptions{
		WrapHandler: func(next telegram.UpdateHandler) telegram.UpdateHandler { h.handler = next; return h },
		WrapStorage: func(s updates.StateStorage) updates.StateStorage { h.StateStorage = s; return h },
	}
}

func (h *heard) Handle(ctx context.Context, u tg.UpdatesClass) error {
	h.mu.Lock()
	if v, ok := u.(*tg.Updates); ok {
		h.list = append(h.list, v.Updates...)
	}
	refuse := h.refuse
	h.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	return h.handler.Handle(ctx, u)
}

func (h *heard) SetPts(ctx context.Context, user int64, pts int) error {
	h.mu.Lock()
	h.pts = append(h.pts, pts)
	h.mu.Unlock()
	return h.StateStorage.SetPts(ctx, user, pts)
}

func (h *heard) counts() (applied, positions int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.list), len(h.pts)
}

// What the account does itself moves its position. If the loop did not hear of
// it, the next message of another person would look like the end of a gap.
func TestAnIncomingMessageAfterAnOwnActionIsAppliedAtOnce(t *testing.T) {
	l, srv := listedLane(t)
	h := &heard{}
	run, err := l.Start(ctx, t1, h.options())
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	testkit.Eventually(t, "the first difference", func() bool { return srv.Calls()["difference"] == 1 })
	l.Client(t1).Changes = engine.NewChangeLog(0)
	all := func(string) bool { return true }
	unread := func() int {
		p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return titles(p)["Bob"].Unread
	}
	var mine int
	var start string
	for i, c := range []struct {
		name string
		do   func() error
	}{
		{"a send", func() (err error) {
			page, _ := l.Engine.Changes(ctx, t1, "", all, 0, 10)
			start = page.Cursor
			mine, err = l.Engine.SendTo(ctx, t1, "user:502", 77, "see you at six", engine.SendOptions{})
			return err
		}},
		{"an edit", func() error { return l.Engine.EditMessage(ctx, t1, "user:502", mine, "see you at seven") }},
		{"a read", func() error { return l.Engine.MarkRead(ctx, t1, "user:501", 0) }},
		{"a deletion", func() error { return l.Engine.DeleteMessages(ctx, t1, "user:502", []int{mine}) }},
	} {
		asked := srv.Calls()["difference"]
		before := unread()
		if err := c.do(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		began := time.Now()
		srv.PersonWrites(502, "ok")
		testkit.Eventually(t, "Bob's message after "+c.name, func() bool { return unread() == before+1 })
		if took := time.Since(began); took > 400*time.Millisecond {
			t.Errorf("after %s it took %v", c.name, took)
		}
		if n := srv.Calls()["difference"] - asked; n != 0 {
			t.Errorf("after %s the loop asked for the difference %d times", c.name, n)
		}
		if i == 0 {
			// The short answer to a send has no text. It comes from the request.
			p, err := l.Engine.Changes(ctx, t1, start, all, 0, 10)
			if err != nil || len(p.Changes) == 0 || p.Changes[0].Chat != "user:502" || p.Changes[0].Message.Text != "see you at six" || !p.Changes[0].Message.Out || p.Changes[0].Message.ID != mine {
				t.Errorf("the change feed: %+v %v", p.Changes, err)
			}
		}
	}
}

// A request that was carried out stays carried out, whatever becomes of its
// answer in the update loop.
func TestAnOwnSendDoesNotDependOnTheUpdateLoop(t *testing.T) {
	l, srv := listedLane(t)
	h := &heard{}
	run, err := l.Start(ctx, t1, h.options())
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.refuse = errors.New("the disk is full")
	h.mu.Unlock()
	id, err := l.Engine.SendTo(ctx, t1, "user:502", 78, "hi", engine.SendOptions{})
	if err != nil || id == 0 || srv.Sent(502) != 1 {
		t.Fatalf("the first: %d %v, %d sent", id, err, srv.Sent(502))
	}
	if err := run.Wait(); err == nil {
		t.Error("the loop went on after it could not apply an update")
	}
	// The loop is over, and the client does not know it yet.
	gotd.KeepLoopForTest(l.Client(t1), run.Updates)
	id, err = l.Engine.SendTo(ctx, t1, "user:502", 79, "hello?", engine.SendOptions{})
	if err != nil || id == 0 || srv.Sent(502) != 2 {
		t.Errorf("the second: %d %v, %d sent", id, err, srv.Sent(502))
	}
	st, err := l.Client(t1).Chats.Status(ctx, l.UserIDs[t1])
	if err != nil || !st.Stale {
		t.Errorf("the chat list: %+v %v", st, err)
	}
}

func TestEachAnswerReachesTheUpdateLoopOnce(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(*tg.MessagesCreateChatRequest) (*tg.MessagesInvitedUsers, error) {
		return &tg.MessagesInvitedUsers{Updates: &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateChat{ChatID: 650}},
			Chats: []tg.ChatClass{&tg.Chat{ID: 650, Title: "New", Photo: &tg.ChatPhotoEmpty{}}}, Date: 1}}, nil
	})
	script.Answer(srv, func(*tg.MessagesImportChatInviteRequest) (*tg.MessagesChatInviteJoinResultOk, error) {
		return &tg.MessagesChatInviteJoinResultOk{Updates: &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateChannel{ChannelID: 660}},
			Chats: []tg.ChatClass{channel(660, "Private", "", true)}, Date: 1}}, nil
	})
	for _, label := range []string{"A", "C"} {
		if _, err := l.Engine.Resolve(ctx, t1, label); err != nil {
			t.Fatal(err)
		}
	}
	h := &heard{}
	run, err := l.Start(ctx, t1, h.options())
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	mine := 0
	var up engine.Upload
	for _, c := range []struct {
		name               string
		do                 func() error
		applied, positions int
	}{
		{"join by name", func() error { _, err := l.Engine.Join(ctx, t1, "A"); return err }, 1, 0},
		{"join by invite", func() error { _, err := l.Engine.Join(ctx, t1, "C"); return err }, 1, 0},
		{"group creation", func() error {
			_, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "group_create", Kind: "group", Title: "New"})
			return err
		}, 1, 0},
		{"short send", func() (err error) {
			mine, err = l.Engine.SendTo(ctx, t1, "user:502", 80, "hi", engine.SendOptions{})
			return err
		}, 1, 1},
		{"read", func() error { return l.Engine.MarkRead(ctx, t1, "user:501", 0) }, 0, 1},
		{"upload", func() (err error) {
			up, err = l.Engine.Upload(ctx, t1, "user:502", outFile("a.txt", "text/plain", []byte("x")))
			return err
		}, 0, 0},
		{"ordinary send", func() error {
			_, err := l.Engine.SendFile(ctx, t1, "user:502", 81, up, "", engine.SendOptions{})
			return err
		}, 2, 1}, // the message and its number
		{"delete", func() error { return l.Engine.DeleteMessages(ctx, t1, "user:502", []int{mine}) }, 0, 1},
	} {
		applied, positions := h.counts()
		if err := c.do(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for wait := 0; wait < 500; wait++ {
			if a, p := h.counts(); a-applied >= c.applied && p-positions >= c.positions {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // for one too many
		a, p := h.counts()
		if a-applied != c.applied || p-positions != c.positions {
			t.Errorf("%s: %d updates and %d positions, want %d and %d", c.name, a-applied, p-positions, c.applied, c.positions)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.IsSorted(h.pts) || len(slices.Compact(slices.Clone(h.pts))) != len(h.pts) {
		t.Errorf("positions %v", h.pts)
	}
}

// A start asks for what each channel missed. An agent's call does not stand
// behind a hundred of those.
func TestACallAfterConnectingDoesNotWaitForTheChannels(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	user := l.UserIDs[t1]
	for id := int64(5001); id <= 5100; id++ {
		if err := errors.Join(l.Store.SetChannelAccessHash(ctx, user, id, 1), l.Store.SetChannelPts(ctx, user, id, 10)); err != nil {
			t.Fatal(err)
		}
	}
	script.Answer(srv, func(*tg.UpdatesGetChannelDifferenceRequest) (*tg.UpdatesChannelDifferenceEmpty, error) {
		return &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: 10}, nil
	})
	// The calls of a live account: ten a second.
	calls := gotd.NewCalls(gotd.DefaultLimits())
	defer calls.Start(ctx)()
	l.Client(t1).Connect(calls.Wrap(srv))
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 10})); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("a read right after connecting waited %v", took)
	}
}

// What a bot sends is kept from the request, and comes to its update loop from
// the answer as well. It is one message.
func TestABotsOwnMessageIsStoredOnce(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 502, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	if err := r.lane.Store.SetUserAccessHash(ctx, 900, 502, 502*7+3); err != nil {
		t.Fatal(err)
	}
	srv := r.lane.Servers[t1]
	pts, asked := 1, srv.Calls()["difference"]
	script.Answer(srv, func(req *tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		pts++
		return &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 30, RandomID: req.RandomID}, &tg.UpdateNewMessage{Pts: pts, PtsCount: 1,
			Message: &tg.Message{ID: 30, Out: true, PeerID: &tg.PeerUser{UserID: 502}, Message: req.Message, Date: int(r.at().Unix())}}},
			Users: []tg.UserClass{person(502, "Bob")}, Date: int(r.at().Unix())}, nil
	})
	if id, err := r.live.SendTo(ctx, t1, "user:502", 90, "done", engine.SendOptions{}); err != nil || id != 30 {
		t.Fatal(id, err)
	}
	time.Sleep(50 * time.Millisecond)
	ms, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:502", engine.HistoryQuery{}))
	if err != nil || len(ms) != 1 || ms[0].Text != "done" || !ms[0].Out {
		t.Errorf("kept: %+v %v", ms, err)
	}
	if n := srv.Calls()["difference"] - asked; n > 1 { // the one of the start may come late
		t.Errorf("the loop asked for the difference %d times", n)
	}
}

// Telegram reports an account's own deletion only as a new position, so the
// deletion has to reach the chat list and the change feed from the request.
func TestAnOwnDeletionReachesTheChatListAndTheFeedOnce(t *testing.T) {
	l, _ := listedLane(t)
	l.Client(t1).Changes = engine.NewChangeLog(0)
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	all := func(string) bool { return true }
	page, _ := l.Engine.Changes(ctx, t1, "", all, 0, 10)
	id, err := l.Engine.SendTo(ctx, t1, "user:502", 90, "to be deleted", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Engine.DeleteMessages(ctx, t1, "user:502", []int{id}); err != nil {
		t.Fatal(err)
	}
	p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(p)["Bob"].LastMessageID; got == id {
		t.Errorf("the chat list still names the deleted message %d as the newest", id)
	}
	feed, err := l.Engine.Changes(ctx, t1, page.Cursor, all, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	deletes := 0
	for _, c := range feed.Changes {
		if c.Kind == engine.ChangeDelete && slices.Contains(c.IDs, id) {
			deletes++
		}
	}
	if deletes != 1 {
		t.Errorf("the feed has %d deletions of the message: %+v", deletes, feed.Changes)
	}
}

// The request can finish while the loop still has the send queued.
func TestALateSendCannotRestoreADeletedMessage(t *testing.T) {
	l, srv := listedLane(t)
	c := l.Client(t1)
	c.Changes = engine.NewChangeLog(10)
	resume := make(chan struct{})
	run, err := l.Start(ctx, t1, gotd.RunOptions{
		WrapHandler: func(next telegram.UpdateHandler) telegram.UpdateHandler {
			return telegram.UpdateHandlerFunc(func(ctx context.Context, u tg.UpdatesClass) error {
				select {
				case <-resume:
					return next.Handle(ctx, u)
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	testkit.Eventually(t, "the first difference", func() bool { return srv.Calls()["difference"] == 1 })
	all := func(string) bool { return true }
	start, _ := c.Changes.Page("", all, 0)
	id, err := l.Engine.SendTo(ctx, t1, "user:502", 90, "to be deleted", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Engine.DeleteMessages(ctx, t1, "user:502", []int{id}); err != nil {
		t.Fatal(err)
	}
	close(resume)
	testkit.Eventually(t, "the loop to process the send and deletion", func() bool {
		st, ok, err := l.Store.GetState(ctx, c.UserID)
		return err == nil && ok && st.Pts == 3
	})
	p, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if bob, ok := titles(p)["Bob"]; !ok || bob.LastMessageID == id {
		t.Errorf("Bob's chat after deleting %d: %+v", id, bob)
	}
	page, err := c.Changes.Page(start.Cursor, all, 0)
	if err != nil || len(page.Changes) != 1 || page.Changes[0].Kind != engine.ChangeDelete || page.Changes[0].Chat != "user:502" || !slices.Equal(page.Changes[0].IDs, []int{id}) {
		t.Errorf("changes after the delayed send: %+v %v", page.Changes, err)
	}
}
