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
	"github.com/i-Naji/gramux/internal/fixture"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
)

func lane(t *testing.T, path string) *script.Lane {
	t.Helper()
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := script.Open(f, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func TestJoiningAPendingSourceAgainSendsNoSecondRequest(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	if _, err := l.Engine.Resolve(ctx, t1, "C"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if o, err := l.Engine.Join(ctx, t1, "C"); err != nil || o != engine.Requested {
			t.Fatalf("join %d: %v %v", i+1, o, err)
		}
	}
	if n := l.Servers[t1].Calls()["join_request:C"]; n != 1 {
		t.Fatalf("server received %d join requests, want 1", n)
	}
}

func TestResolvingAStoredSourceMakesNoSecondRequest(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	for i := 0; i < 2; i++ {
		if _, err := l.Engine.Resolve(ctx, t1, "A"); err != nil {
			t.Fatal(err)
		}
	}
	if n := l.Servers[t1].Calls()["resolve:A"]; n != 1 {
		t.Fatalf("username resolved %d times, want 1", n)
	}
}

func TestAnUnconfiguredLabelIsNeverSentToTelegram(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	if _, err := l.Engine.Resolve(ctx, t1, "a_channel"); err == nil {
		t.Fatal("resolved a name the owner did not configure")
	}
	if calls := l.Servers[t1].Calls(); len(calls) != 0 {
		t.Fatalf("server saw %v", calls)
	}
}

func TestOnlyAClientErrorAnswerMeansTheSendWasNotApplied(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Servers[t1].RejectNextSend(400, "MESSAGE_TOO_LONG")
	if _, err := l.Engine.Send(ctx, t1, 1, "x"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("400 answer: %v, want ErrRejected", err)
	}
	// One server-side failure is asked again under the same identifier.
	l.Servers[t1].RejectNextSend(500, "INTERNAL")
	if _, err := l.Engine.Send(ctx, t1, 2, "x"); err != nil {
		t.Errorf("one 500 answer: %v", err)
	}
	// One that persists does not promise the message was not stored.
	l.Servers[t1].Fault(tg.MessagesSendMessageRequestTypeID, tgerr.New(500, "INTERNAL"), 2)
	if _, err := l.Engine.Send(ctx, t1, 3, "x"); err == nil || errors.Is(err, engine.ErrRejected) || !errors.Is(err, engine.ErrUnavailable) {
		t.Errorf("500 answers: %v, want an unknown outcome", err)
	}
}

func TestAPageSizeOfOneStillReadsTheWholeHistory(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Client(t1).PageSize = 1
	if _, err := l.Engine.Resolve(ctx, t1, "A"); err != nil {
		t.Fatal(err)
	}
	// A change makes the server page by its own rule, not the listed batches.
	l.Servers[t1].Post("A", 106, "Birch 1.0 stable release.", time.Date(2026, 12, 9, 19, 0, 0, 0, time.UTC))
	seen := map[int]bool{}
	var cur engine.Cursor
	for i := 0; i < 20; i++ {
		p, err := l.Engine.History(ctx, t1, "A", cur)
		if err != nil {
			t.Fatal(err)
		}
		if p.End {
			break
		}
		for _, m := range p.Messages {
			seen[m.Ref.ID] = true
		}
		cur = p.Next
	}
	if len(seen) != 7 {
		t.Fatalf("read %d of 7 records with a page size of one", len(seen))
	}
}

func TestStoppingAnOldLoopLeavesTheNewLoopTracking(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	old, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Stop()
	_ = old.Updates.Stop()
	if _, err := l.Engine.Resolve(ctx, t1, "A"); err != nil {
		t.Fatal(err)
	}
	if reason, open, _ := l.Mirror.Gap(ctx, t1, "A"); !open || reason != "tracking_started" {
		t.Fatalf("A resolved under the new loop was not handed to it: gap=%q open=%v", reason, open)
	}
}

func TestSourcesCanBeResolvedWhileTheLoopStops(t *testing.T) {
	// Meaningful under -race: the hook is read by callers and cleared by Stop.
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	u, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, p := range []string{"A", "B", "C"} {
			_, _ = l.Engine.Resolve(ctx, t1, p)
		}
	}()
	_ = u.Stop()
	<-done
}

// The service names sources by the owner's reference. With no label table
// the reference itself is the peer's name.
func TestASourceIsResolvedByTheOwnersReference(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Client(t1).Sources = nil
	peer, err := l.Engine.Resolve(ctx, t1, "@a_channel")
	if err != nil || peer != "@a_channel" {
		t.Fatalf("Resolve(@a_channel) = %q %v", peer, err)
	}
	page, err := l.Engine.History(ctx, t1, peer, "")
	if err != nil || len(page.Messages) == 0 || page.Messages[0].Ref.Peer != "@a_channel" {
		t.Fatalf("history of %s: %+v %v", peer, page, err)
	}
	if peer, err := l.Engine.Resolve(ctx, t1, "+invB"); err != nil || peer != "+invB" {
		t.Fatalf("Resolve(+invB) = %q %v", peer, err)
	}
	// B/201 is a forward of A/101: the origin is named by its reference too.
	hits, err := l.Engine.Search(ctx, t1, "+invB", "Aria")
	if err != nil {
		t.Fatal(err)
	}
	var origin *engine.MsgRef
	for _, h := range hits {
		if h.Ref.ID == 201 {
			origin = h.Forward
		}
	}
	if origin == nil || *origin != (engine.MsgRef{Peer: "@a_channel", ID: 101}) {
		t.Errorf("forward origin of +invB/201 = %v, want @a_channel/101", origin)
	}
	before := len(l.Servers[t1].Calls())
	for _, bad := range []string{"a_channel", "A", "", "@", "+"} {
		if _, err := l.Engine.Resolve(ctx, t1, bad); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("Resolve(%q) = %v, want ErrNotFound", bad, err)
		}
	}
	if after := len(l.Servers[t1].Calls()); after != before {
		t.Errorf("a string that is not a reference was sent to Telegram")
	}
}

func TestAnAccountWithoutALiveClientIsNotAuthorized(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	nobody := engine.Account{Tenant: "T9", User: "U9"}
	if _, err := l.Engine.Resolve(ctx, nobody, "@a_channel"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("resolve: %v, want ErrNotAuthorized", err)
	}
	if _, err := l.Engine.Send(ctx, nobody, 1, "x"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("send: %v, want ErrNotAuthorized", err)
	}
	c := l.Client(t1)
	l.Engine.Remove(t1)
	if _, err := l.Engine.History(ctx, t1, "A", ""); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("after the client went away: %v, want ErrNotAuthorized", err)
	}
	l.Engine.Add(c)
	if _, err := l.Engine.Resolve(ctx, t1, "A"); err != nil {
		t.Errorf("after the client came back: %v", err)
	}
}

// Telegram answers 401 when an authorization was revoked. That is "not
// connected", not a failure of the request.
func TestARevokedAuthorizationIsNotAuthorized(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Servers[t1].RejectNextSend(401, "AUTH_KEY_UNREGISTERED")
	if _, err := l.Engine.Send(ctx, t1, 1, "x"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("401 answer: %v, want ErrNotAuthorized", err)
	}
}

// Telegram does not say whether a join request is waiting. If the answer to
// one is lost, only a note written before the request stops a second one.
func TestAJoinRequestWhoseAnswerWasLostIsNotSentAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.db")
	l := lane(t, path)
	if _, err := l.Engine.Resolve(ctx, t1, "C"); err != nil {
		t.Fatal(err)
	}
	l.Servers[t1].LoseNextJoinAnswer()
	if o, err := l.Engine.Join(ctx, t1, "C"); err == nil {
		t.Fatalf("a join with no answer reported %v", o)
	}
	// A restarted process has only the store to go by.
	restarted := gotd.New(&gotd.Client{
		Account: t1, UserID: l.UserIDs[t1], API: l.Client(t1).API, Store: l.Store,
		Sources: l.Client(t1).Sources, PageSize: 100,
	})
	if m, err := restarted.Membership(ctx, t1, "C"); err != nil || m != engine.JoinUnknown {
		t.Errorf("membership after the lost answer: %v %v, want unknown", m, err)
	}
	if o, err := restarted.Join(ctx, t1, "C"); err != nil || o != engine.Unanswered {
		t.Errorf("join after the lost answer: %v %v, want unanswered", o, err)
	}
	if n := l.Servers[t1].Calls()["join_request:C"]; n != 1 {
		t.Errorf("server received %d join requests, want 1", n)
	}
}
