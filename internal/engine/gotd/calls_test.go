package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

// guarded is a lane whose calls pass through the account's guard with the
// given limits; sleeps of the guard's own pacing are recorded, not slept.
func guarded(t *testing.T, set func(*gotd.Limits)) (*script.Lane, *script.Server, *[]time.Duration) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	var mu sync.Mutex
	var slept []time.Duration
	l.Calls[t1].Configure(func(lim *gotd.Limits) {
		lim.Sleep = func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			slept = append(slept, d)
			return nil
		}
		if set != nil {
			set(lim)
		}
	})
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	return l, l.Servers[t1], &slept
}

func floodOf(err error) (engine.FloodWait, bool) {
	var f engine.FloodWait
	return f, errors.As(err, &f)
}

// A short flood wait is waited out for the caller; a long one is said at
// once, and the next call of the method is answered without asking
// Telegram while the wait lasts.
func TestFloodWaitsWithinTheBudgetAreWaitedOut(t *testing.T) {
	l, srv, _ := guarded(t, nil)
	srv.Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(420, "FLOOD_WAIT_1"), 1)
	began := time.Now()
	if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 5})); err != nil {
		t.Fatalf("a wait of 1 s: %v", err)
	}
	if took := time.Since(began); took < time.Second {
		t.Errorf("answered after %s, before the wait was over", took)
	}

	srv.Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(420, "FLOOD_WAIT_120"), 1)
	began = time.Now()
	_, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 5}))
	if f, ok := floodOf(err); !ok || f.Wait != 120*time.Second || f.Reason != "FLOOD_WAIT" || time.Since(began) > time.Second {
		t.Fatalf("a wait of 2 minutes: %v after %s", err, time.Since(began))
	}
	before := srv.Calls()["dialog_history"]
	_, err = shown(l.Engine.ChatHistory(ctx, t1, "user:502", engine.HistoryQuery{Limit: 5}))
	if f, ok := floodOf(err); !ok || f.Wait < 115*time.Second || f.Wait > 120*time.Second {
		t.Errorf("the next read while the wait lasts: %v", err)
	}
	if srv.Calls()["dialog_history"] != before {
		t.Error("Telegram was asked while its wait lasted")
	}
	// Other methods go on.
	if _, err := l.Engine.SearchChat(ctx, t1, "user:501", engine.SearchQuery{Text: "x"}); err != nil {
		t.Errorf("a search during the read's wait: %v", err)
	}
}

// A call never starts a wait its own deadline would cut off: the caller is
// told how long to wait instead of losing the answer.
func TestAWaitPastTheCallsDeadlineIsSaidAtOnce(t *testing.T) {
	l, srv, _ := guarded(t, nil)
	srv.Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(420, "FLOOD_WAIT_10"), 1)
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	began := time.Now()
	_, err := shown(l.Engine.ChatHistory(short, t1, "user:501", engine.HistoryQuery{}))
	if f, ok := floodOf(err); !ok || f.Wait != 10*time.Second || time.Since(began) > time.Second {
		t.Errorf("a wait of 10 s with 3 s left: %v after %s", err, time.Since(began))
	}
}

// Three flood waits of one method within ten minutes stop it for five.
func TestRepeatedFloodWaitsStopTheMethod(t *testing.T) {
	l, srv, _ := guarded(t, func(lim *gotd.Limits) { lim.Budget = 100 * time.Millisecond })
	for range 3 {
		srv.Fault(tg.MessagesSearchRequestTypeID, tgerr.New(420, "FLOOD_WAIT_1"), 1)
		if _, err := l.Engine.SearchChat(ctx, t1, "user:501", engine.SearchQuery{Text: "x"}); err == nil {
			t.Fatal("a flood wait over the budget was waited out")
		}
		time.Sleep(1100 * time.Millisecond)
	}
	before := srv.Calls()["dialog_search"]
	_, err := l.Engine.SearchChat(ctx, t1, "user:501", engine.SearchQuery{Text: "x"})
	if f, ok := floodOf(err); !ok || f.Wait < 4*time.Minute {
		t.Fatalf("after three flood waits: %v", err)
	}
	if srv.Calls()["dialog_search"] != before {
		t.Error("Telegram was asked while the method was stopped")
	}
}

// PEER_FLOOD stops every send of the account for an hour; reads go on.
func TestPeerFloodPausesSends(t *testing.T) {
	l, srv, _ := guarded(t, nil)
	srv.Fault(tg.MessagesSendMessageRequestTypeID, tgerr.New(400, "PEER_FLOOD"), 1)
	if _, err := l.Engine.SendTo(ctx, t1, "user:502", 1, "hi", engine.SendOptions{}); !errors.Is(err, engine.ErrLimited) {
		t.Fatalf("PEER_FLOOD: %v", err)
	}
	if _, err := l.Engine.SendTo(ctx, t1, "chat:601", 2, "hi", engine.SendOptions{}); !errors.Is(err, engine.ErrLimited) || srv.Sent(502) != 0 || srv.LastText(601) == "hi" {
		t.Errorf("a send to another chat during the pause: %v", err)
	}
	if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{})); err != nil {
		t.Errorf("a read during the pause: %v", err)
	}
}

// A server error is asked again for a read and never for a press.
func TestServerErrorsAreRetriedForReadsOnly(t *testing.T) {
	l, srv, _ := guarded(t, nil)
	srv.Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(500, "INTERNAL"), 1)
	if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{})); err != nil {
		t.Errorf("a read after a server error: %v", err)
	}
	if n := srv.Faulted(); n != 1 {
		t.Errorf("%d faults answered, want 1", n)
	}
}

// Reads of history are spaced as Telegram tolerates: 24 in 30 seconds.
func TestHistoryReadsAreSpaced(t *testing.T) {
	l, _, slept := guarded(t, func(lim *gotd.Limits) { lim.Pacing = true })
	for range 25 {
		if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 1})); err != nil {
			t.Fatal(err)
		}
	}
	if len(*slept) != 1 || (*slept)[0] < time.Second || (*slept)[0] > 1300*time.Millisecond {
		t.Errorf("sleeps before the reads: %v", *slept)
	}
}

// Slow mode belongs to one group: sends elsewhere go on.
func TestSlowModeHoldsOnlyItsGroup(t *testing.T) {
	l, srv, _ := guarded(t, nil)
	srv.Fault(tg.MessagesSendMessageRequestTypeID, tgerr.New(420, "SLOWMODE_WAIT_120"), 1)
	_, err := l.Engine.SendTo(ctx, t1, "chat:601", 1, "hi", engine.SendOptions{})
	if f, ok := floodOf(err); !ok || f.Reason != "SLOWMODE_WAIT" || f.Wait != 2*time.Minute {
		t.Fatalf("a send in slow mode: %v", err)
	}
	if _, err := l.Engine.SendTo(ctx, t1, "user:502", 2, "hi", engine.SendOptions{}); err != nil {
		t.Errorf("a send to someone else: %v", err)
	}
}

// Messages to one person are a second or so apart; another person does not
// wait for them. A pause longer than the budget is said, not slept, and its
// turn is given back.
func TestSendsToOnePersonAreSpaced(t *testing.T) {
	l, srv, slept := guarded(t, func(lim *gotd.Limits) { lim.Pacing = true })
	for i, chat := range []string{"user:502", "user:501", "user:502"} {
		if _, err := l.Engine.SendTo(ctx, t1, chat, int64(i+1), "hi", engine.SendOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*slept) != 1 || (*slept)[0] < 900*time.Millisecond || (*slept)[0] > 1100*time.Millisecond {
		t.Errorf("sleeps before the sends: %v, want one of about 1.1 s", *slept)
	}
	l.Calls[t1].Configure(func(lim *gotd.Limits) { lim.Budget = 100 * time.Millisecond })
	for range 2 {
		_, err := l.Engine.SendTo(ctx, t1, "user:502", 9, "too soon", engine.SendOptions{})
		if f, ok := floodOf(err); !ok || f.Reason != "LOCAL_LIMIT" || f.Wait > 2300*time.Millisecond {
			t.Errorf("a send too soon: %v", err)
		}
	}
	if srv.LastText(502) == "too soon" {
		t.Error("a send over the budget went out")
	}
}

// The parts of a file are not held to the pace of other calls: a file of
// gigabytes has thousands.
func TestFilePartsAreNotHeldToTheGeneralPace(t *testing.T) {
	limits := gotd.DefaultLimits()
	limits.PerSecond, limits.Burst = 2, 1
	calls := gotd.NewCalls(limits)
	defer calls.Start(ctx)()
	api := calls.Wrap(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return nil }))
	began := time.Now()
	for range 20 {
		for _, part := range []bin.Encoder{&tg.UploadGetFileRequest{}, &tg.UploadSaveFilePartRequest{}, &tg.UploadSaveBigFilePartRequest{}} {
			if err := api.Invoke(ctx, part, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if took := time.Since(began); took > 450*time.Millisecond {
		t.Errorf("60 file parts took %s", took)
	}
	for range 3 {
		if err := api.Invoke(ctx, &tg.HelpGetConfigRequest{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(began); took < 900*time.Millisecond {
		t.Errorf("three other calls at 2 a second took %s", took)
	}
}

// A failure on Telegram's side does not say whether the request was carried
// out. Only what may be carried out twice is asked again: reads and the parts
// of a file. Sends are repeated by the journal, which knows of the first one.
func TestOnlyWhatMayHappenTwiceIsAskedAgainAfterAServerError(t *testing.T) {
	peer := &tg.InputPeerUser{UserID: 1}
	for _, c := range []struct {
		name string
		call func(api *tg.Client) error
		want int
	}{
		{"a history", func(api *tg.Client) error {
			_, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer})
			return err
		}, 4},
		{"missed updates", func(api *tg.Client) error {
			_, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{})
			return err
		}, 4},
		{"a part of a file", func(api *tg.Client) error {
			_, err := api.UploadSaveFilePart(ctx, &tg.UploadSaveFilePartRequest{FileID: 1})
			return err
		}, 4},
		{"a part of a big file", func(api *tg.Client) error {
			_, err := api.UploadSaveBigFilePart(ctx, &tg.UploadSaveBigFilePartRequest{FileID: 1})
			return err
		}, 4},
		{"a message", func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, RandomID: 7})
			return err
		}, 1},
		{"an album", func(api *tg.Client) error {
			_, err := api.MessagesSendMultiMedia(ctx, &tg.MessagesSendMultiMediaRequest{Peer: peer, MultiMedia: []tg.InputSingleMedia{{Media: &tg.InputMediaEmpty{}, RandomID: 7}}})
			return err
		}, 1},
		{"a new group", func(api *tg.Client) error {
			_, err := api.MessagesCreateChat(ctx, &tg.MessagesCreateChatRequest{Title: "x"})
			return err
		}, 1},
		{"a new channel", func(api *tg.Client) error {
			_, err := api.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{Title: "x"})
			return err
		}, 1},
		{"a new invite link", func(api *tg.Client) error {
			_, err := api.MessagesExportChatInvite(ctx, &tg.MessagesExportChatInviteRequest{Peer: peer})
			return err
		}, 1},
		{"a new contact", func(api *tg.Client) error {
			_, err := api.ContactsImportContacts(ctx, []tg.InputPhoneContact{{Phone: "1"}})
			return err
		}, 1},
		{"a message without an identifier", func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer})
			return err
		}, 1},
		{"a press", func(api *tg.Client) error {
			_, err := api.MessagesGetBotCallbackAnswer(ctx, &tg.MessagesGetBotCallbackAnswerRequest{Peer: peer})
			return err
		}, 1},
	} {
		for _, kind := range []string{"INTERNAL", "WORKER_BUSY_TOO_LONG_RETRY"} {
			t.Run(c.name+" "+kind, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					if kind != "INTERNAL" && c.want > 1 {
						return // how often a busy server is asked again is the waiter's matter
					}
					asked := 0
					calls := gotd.NewCalls(gotd.DefaultLimits())
					stop := calls.Start(t.Context())
					err := c.call(tg.NewClient(calls.Wrap(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
						asked++
						return tgerr.New(500, kind)
					}))))
					stop()
					synctest.Wait()
					if !tgerr.Is(err, kind) {
						t.Errorf("the answer was lost: %v", err)
					}
					if asked != c.want {
						t.Errorf("asked %d times, want %d", asked, c.want)
					}
				})
			})
		}
	}
}

// What is not asked again after a server error still waits out a short
// flood wait: Telegram did nothing with the request it refused.
func TestACreationStillWaitsOutAFloodWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		calls := gotd.NewCalls(gotd.DefaultLimits())
		stop := calls.Start(t.Context())
		api := calls.Wrap(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
			if asked++; asked == 1 {
				return tgerr.New(420, "FLOOD_WAIT_2")
			}
			return nil
		}))
		err := api.Invoke(ctx, &tg.MessagesCreateChatRequest{Title: "x"}, nil)
		stop()
		synctest.Wait()
		if err != nil || asked != 2 {
			t.Errorf("asked %d times: %v", asked, err)
		}
	})
}

func TestLosingAuthorizationDoesNotSettleAWriteInFlight(t *testing.T) {
	c := gotd.NewCalls(gotd.DefaultLimits())
	defer c.Start(ctx)()
	cut := errors.New("connection closed")
	started, release := make(chan struct{}), make(chan struct{})
	inv := c.Wrap(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
		if _, ok := input.(*tg.MessagesSendMessageRequest); ok {
			close(started)
			<-release
			return cut
		}
		return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
	}))
	done := make(chan error, 1)
	go func() { done <- inv.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 7}, nil) }()
	<-started
	err := inv.Invoke(ctx, &tg.UpdatesGetStateRequest{}, nil)
	close(release)
	if !tgerr.Is(err, "AUTH_KEY_UNREGISTERED") {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, cut) || errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("the write: %v", err)
	}
	if err := inv.Invoke(ctx, &tg.MessagesSendMessageRequest{}, nil); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("the next write: %v", err)
	}
}

func TestAForwardIsCheckedAfterEachWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := gotd.NewCalls(gotd.DefaultLimits())
		defer calls.Start(t.Context())()
		checks, sends := 0, 0
		changed := errors.New("source changed")
		inv := calls.Wrap(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
			if _, ok := in.(*tg.MessagesForwardMessagesRequest); ok {
				sends++
				return tgerr.New(420, "FLOOD_WAIT_1")
			}
			return nil
		}))
		checked := gotd.New().BeforeForward(t.Context(), func(ctx context.Context) error {
			if err := inv.Invoke(ctx, &tg.MessagesGetMessagesRequest{}, nil); err != nil {
				return err
			}
			checks++
			if sends != 0 {
				return changed
			}
			return nil
		})
		err := inv.Invoke(checked, &tg.MessagesForwardMessagesRequest{DropAuthor: true}, nil)
		if !errors.Is(err, changed) || checks != 2 || sends != 1 {
			t.Errorf("%d checks, %d sends: %v", checks, sends, err)
		}
	})
}

func TestStoppingTheWaiterReleasesANestedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := gotd.NewCalls(gotd.DefaultLimits())
		stop := calls.Start(t.Context())
		reading := make(chan struct{})
		inv := calls.Wrap(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
			if _, ok := in.(*tg.MessagesGetMessagesRequest); ok {
				close(reading)
				return tgerr.New(420, "FLOOD_WAIT_5")
			}
			return errors.New("unexpected forward")
		}))
		caller, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		checked := gotd.New().BeforeForward(caller, func(ctx context.Context) error {
			return inv.Invoke(ctx, &tg.MessagesGetMessagesRequest{}, nil)
		})
		done := make(chan error, 1)
		go func() { done <- inv.Invoke(checked, &tg.MessagesForwardMessagesRequest{}, nil) }()
		<-reading
		synctest.Wait()
		stop()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("forward: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("waiter stuck waiting for its own queue")
		}
	})
}

func TestScheduledChangesAreCheckedAgainAfterAFloodWait(t *testing.T) {
	for _, req := range []bin.Encoder{&tg.MessagesSendScheduledMessagesRequest{}, &tg.MessagesDeleteScheduledMessagesRequest{}} {
		synctest.Test(t, func(t *testing.T) {
			calls := gotd.NewCalls(gotd.DefaultLimits())
			defer calls.Start(t.Context())()
			attempts := 0
			changed := errors.New("scheduled message changed")
			inv := calls.Wrap(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
				attempts++
				return tgerr.New(420, "FLOOD_WAIT_1")
			}))
			checked := gotd.New().BeforeScheduled(t.Context(), func(context.Context) error {
				if attempts > 0 {
					return changed
				}
				return nil
			})
			if err := inv.Invoke(checked, req, nil); !errors.Is(err, changed) || attempts != 1 {
				t.Errorf("%T: %d attempts, %v", req, attempts, err)
			}
		})
	}
}
