package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/i-Naji/gramux/internal/testkit"
)

func TestAPanicWhileTheChatListLoadsFailsThatLoadOnly(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	asked := 0
	script.Answer(l.Servers[t1], func(*tg.MessagesGetDialogsRequest) (*tg.MessagesDialogs, error) {
		if asked++; asked == 1 {
			panic("odd dialog")
		}
		return &tg.MessagesDialogs{}, nil
	})
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); !errors.Is(err, recovery.ErrPanic) {
		t.Fatalf("the load that panicked: %v", err)
	}
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Errorf("the next load: %v", err)
	}
}

func TestAPanicOnAnUpdateEndsTheLoopAsAnErrorDoes(t *testing.T) {
	l, srv := listedLane(t)
	run, err := l.Start(ctx, t1, gotd.RunOptions{WrapHandler: func(telegram.UpdateHandler) telegram.UpdateHandler {
		return telegram.UpdateHandlerFunc(func(context.Context, tg.UpdatesClass) error { panic("odd update") })
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv.PersonWrites(501, "hello")
	ended := make(chan error, 1)
	go func() { ended <- run.Wait() }()
	select {
	case err := <-ended:
		if !errors.Is(err, recovery.ErrPanic) {
			t.Errorf("the loop ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop went on past an update it could not apply")
	}
}

func TestAPanicOnAnApprovalPressLeavesTheBotRunning(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at, 0)
	var presses atomic.Int32
	r.live.OnApprovalPress = func(context.Context, engine.Account, botstore.Press) error {
		presses.Add(1)
		panic("odd press")
	}
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()})
	for n := range int32(2) {
		if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Updates: []tg.UpdateClass{
			&tg.UpdateBotCallbackQuery{QueryID: 9, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 30, Data: []byte("apv:y:abc:nonce")},
		}}); err != nil {
			t.Fatal(err)
		}
		testkit.Eventually(t, "the press reached the service", func() bool { return presses.Load() == n+1 })
	}
	if st, err := r.live.LoginStatus(ctx, t1); err != nil || st.State != engine.LoginDone {
		t.Errorf("the bot after the panics: %+v %v", st, err)
	}
}

// oddConn is a connection whose first question panics.
type oddConn struct{ *scriptedConn }

func (oddConn) Status(context.Context) (*auth.Status, error) { panic("odd status") }

func TestAPanicOnAConnectionEndsThatConnectionAndItIsMadeAgain(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	live := &gotd.Live{Store: l.Store, Mirror: l.Mirror, Engine: gotd.New(), Now: time.Now}
	if err := live.Serve(ctx, t1, oddConn{&scriptedConn{srv: l.Servers[t1]}}); !errors.Is(err, recovery.ErrPanic) {
		t.Errorf("the connection ended with %v", err)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	began := time.Now()
	dials := 0
	live.Keep(run, t1, func(context.Context) error {
		if dials++; dials == 2 {
			cancel()
			return nil
		}
		panic("odd dial")
	})
	if took := time.Since(began); dials != 2 || took < time.Second {
		t.Errorf("%d dials in %s, want a second one after a pause", dials, took)
	}
}
