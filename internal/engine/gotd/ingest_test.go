package gotd

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/mirror"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

const (
	self    = int64(1)
	chanA   = int64(42)
	hashA   = int64(4242)
	ptsDown = 10 // checkpoint when the process stopped
	ptsUp   = 13 // server position after the missed updates
)

var acct = engine.Account{Tenant: "T1", User: "U1"}

// offlineAPI answers like a server that moved on while the client was down:
// one new post, one edit and one deletion in channel A.
type offlineAPI struct{ channelCalls int }

func chMsg(id int, text string, edit int) *tg.Message {
	m := &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: chanA}, Date: 1765000000 + id, Message: text, Post: true}
	if edit != 0 {
		m.SetEditDate(edit)
	}
	return m
}

func (a *offlineAPI) UpdatesGetState(context.Context) (*tg.UpdatesState, error) {
	return &tg.UpdatesState{Pts: 1, Date: 1}, nil
}

func (a *offlineAPI) UpdatesGetDifference(context.Context, *tg.UpdatesGetDifferenceRequest) (tg.UpdatesDifferenceClass, error) {
	return &tg.UpdatesDifferenceEmpty{Date: 1}, nil
}

func (a *offlineAPI) UpdatesGetChannelDifference(_ context.Context, r *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error) {
	a.channelCalls++
	in, ok := r.Channel.(*tg.InputChannel)
	if !ok || in.ChannelID != chanA || in.AccessHash != hashA {
		return nil, errors.New("CHANNEL_INVALID")
	}
	if r.Pts >= ptsUp {
		return &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: ptsUp}, nil
	}
	return &tg.UpdatesChannelDifference{
		Final:       true,
		Pts:         ptsUp,
		NewMessages: []tg.MessageClass{chMsg(106, "Birch 1.0 stable release.", 0)},
		OtherUpdates: []tg.UpdateClass{
			&tg.UpdateEditChannelMessage{Message: chMsg(103, "Cedar 4.0 beta, earlier label corrected", 1765009999), Pts: 12, PtsCount: 1},
			&tg.UpdateDeleteChannelMessages{ChannelID: chanA, Messages: []int{104}, Pts: 13, PtsCount: 1},
		},
		Chats: []tg.ChatClass{&tg.Channel{ID: chanA, AccessHash: hashA, Title: "A", Broadcast: true}},
	}, nil
}

type env struct {
	store  *state.Store
	mirror *mirror.Mirror
}

// stopped builds the on-disk state of a process that read A/103 and A/104
// and then went down at ptsDown.
func stopped(t *testing.T) env {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := env{store: state.New(db), mirror: mirror.New(db)}
	ctx := context.Background()
	must(t, e.store.SetState(ctx, self, updates.State{Pts: 1, Date: 1}))
	must(t, e.store.SetChannelPts(ctx, self, chanA, ptsDown))
	must(t, e.store.SetChannelAccessHash(ctx, self, chanA, hashA))
	must(t, e.store.SavePeer(ctx, self, state.Peer{Name: "A", Ref: "@a", ChannelID: chanA, Public: true}))
	for id, text := range map[int]string{103: "Cedar 4.0 marked stable in the announcement.", 104: "Office hours moved to Monday."} {
		m, err := FromMessage(chMsg(id, text, 0), "A", nil)
		must(t, err)
		must(t, e.mirror.Upsert(ctx, acct, m))
	}
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (e env) channelPts(t *testing.T) int {
	t.Helper()
	pts, _, err := e.store.GetChannelPts(context.Background(), self, chanA)
	must(t, err)
	return pts
}

func (e env) rec(t *testing.T, id int) (mirror.Record, bool) {
	t.Helper()
	r, ok, err := e.mirror.Get(context.Background(), acct, engine.MsgRef{Peer: "A", ID: id})
	must(t, err)
	return r, ok
}

// run starts a fresh manager on the stored state, as a process restart does.
func (e env) run(t *testing.T, h telegram.UpdateHandler) (wait func() error, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := updates.New(updates.Config{Handler: h, Storage: e.store, AccessHasher: e.store, StopOnApplyError: true})
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, &offlineAPI{}, self, updates.AuthOptions{}) }()
	return func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("manager did not return")
			return nil
		}
	}, cancel
}

func TestRestartAppliesMissedPostEditAndDeletionFromTheStoredCheckpoint(t *testing.T) {
	e := stopped(t)
	_, stop := e.run(t, &Ingest{Account: acct, UserID: self, Mirror: e.mirror, Peers: e.store})
	defer stop()
	testkit.Eventually(t, "channel checkpoint to reach the server position", func() bool { return e.channelPts(t) == ptsUp })

	if r, ok := e.rec(t, 106); !ok || r.Text != "Birch 1.0 stable release." {
		t.Errorf("missed post 106 = %+v ok=%v", r, ok)
	}
	if r, _ := e.rec(t, 103); r.Version != 2 || r.Text != "Cedar 4.0 beta, earlier label corrected" {
		t.Errorf("edited 103 = version %d %q", r.Version, r.Text)
	}
	if r, _ := e.rec(t, 104); !r.Deleted {
		t.Errorf("104 not tombstoned: %+v", r)
	}
}

// crashAfterWrite applies the batch to the mirror and then fails, which is
// what a kill between the mirror write and the checkpoint write looks like.
type crashAfterWrite struct{ next telegram.UpdateHandler }

var errKilled = errors.New("killed after mirror write")

func (c crashAfterWrite) Handle(ctx context.Context, u tg.UpdatesClass) error {
	if err := c.next.Handle(ctx, u); err != nil {
		return err
	}
	return errKilled
}

func TestKillBetweenMirrorWriteAndCheckpointReplaysWithoutDuplicateVersions(t *testing.T) {
	e := stopped(t)
	ingest := &Ingest{Account: acct, UserID: self, Mirror: e.mirror, Peers: e.store}

	wait, stop := e.run(t, crashAfterWrite{ingest})
	if err := wait(); !errors.Is(err, errKilled) {
		t.Fatalf("first run returned %v, want the injected kill", err)
	}
	stop()
	if _, ok := e.rec(t, 106); !ok {
		t.Fatal("precondition: the mirror write should have landed before the kill")
	}
	// The checkpoint must not have moved, or the batch would never be replayed.
	if pts := e.channelPts(t); pts != ptsDown {
		t.Fatalf("checkpoint advanced to %d although the handler failed", pts)
	}

	_, stop = e.run(t, ingest)
	defer stop()
	testkit.Eventually(t, "checkpoint after restart", func() bool { return e.channelPts(t) == ptsUp })
	if r, _ := e.rec(t, 106); r.Version != 1 {
		t.Errorf("106 has version %d after replay, want 1", r.Version)
	}
	if r, _ := e.rec(t, 103); r.Version != 2 {
		t.Errorf("103 has version %d after replay, want 2", r.Version)
	}
	if r, _ := e.rec(t, 104); !r.Deleted || r.Version != 2 {
		t.Errorf("104 = %+v after replay, want one tombstone version", r)
	}
}
