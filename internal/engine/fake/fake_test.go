package fake

import (
	"context"
	"errors"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/enginetest"
	"github.com/i-Naji/gramux/internal/fixture"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
	t2  = engine.Account{Tenant: "T2", User: "U2"}
)

func load(t *testing.T) *Engine {
	t.Helper()
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	return New(f)
}

func ids(ms []engine.Message) []int {
	out := make([]int, len(ms))
	for i, m := range ms {
		out[i] = m.Ref.ID
	}
	return out
}

func eq(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestReadsOfPendingAndUngrantedPeersAreDenied(t *testing.T) {
	e := load(t)
	for _, peer := range []string{"C", "D"} {
		if _, err := e.History(ctx, t1, peer, ""); !errors.Is(err, engine.ErrDenied) {
			t.Fatalf("history %s: %v", peer, err)
		}
		if _, err := e.Search(ctx, t1, peer, "stable"); !errors.Is(err, engine.ErrDenied) {
			t.Fatalf("search %s: %v", peer, err)
		}
	}
}

func TestMembershipAndJoinOutcomes(t *testing.T) {
	e := load(t)
	if m, _ := e.Membership(ctx, t1, "A"); m != engine.NotMember {
		t.Fatalf("A before join = %v", m)
	}
	if o, _ := e.Join(ctx, t1, "A"); o != engine.Joined {
		t.Fatalf("join A = %v", o)
	}
	if m, _ := e.Membership(ctx, t1, "A"); m != engine.Member {
		t.Fatalf("A after join = %v", m)
	}
	if o, _ := e.Join(ctx, t1, "B"); o != engine.AlreadyMember {
		t.Fatalf("join B = %v", o)
	}
	if o, _ := e.Join(ctx, t1, "C"); o != engine.Requested {
		t.Fatalf("join C = %v", o)
	}
	if m, _ := e.Membership(ctx, t1, "C"); m != engine.Pending {
		t.Fatalf("C after request = %v", m)
	}
	if n := e.Calls["join_request:C"]; n != 1 {
		t.Fatalf("join requests sent to C = %d", n)
	}
}

func TestSearchReturnsListedHitsFilteredToTheRawTerm(t *testing.T) {
	e := load(t)
	got, _ := e.Search(ctx, t1, "A", "stable")
	if !eq(ids(got), []int{103, 101}) {
		t.Fatalf("A stable = %v", ids(got))
	}
	got, _ = e.Search(ctx, t1, "B", "beta")
	if !eq(ids(got), []int{202}) {
		t.Fatalf("B beta = %v", ids(got))
	}
	// Server search does not normalize: the Persian-yeh query finds nothing,
	// although B/203 is relevant. Only an exhaustive history read recovers it.
	got, _ = e.Search(ctx, t1, "B", "پایدار")
	if len(got) != 0 {
		t.Fatalf("Persian exact form = %v, want none", ids(got))
	}
}

// The service passes the owner's reference, not a fixture label.
func TestResolveTakesTheOwnersReference(t *testing.T) {
	e := load(t)
	for ref, want := range map[string]string{"@a_channel": "A", "+invB": "B", "+invC": "C"} {
		if peer, err := e.Resolve(ctx, t1, ref); err != nil || peer != want {
			t.Errorf("Resolve(%s) = %q %v, want %s", ref, peer, err, want)
		}
	}
	if _, err := e.Resolve(ctx, t1, "@nobody"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("unknown handle: %v, want ErrNotFound", err)
	}
	// T2's channel A is private, so it has an invite and no handle.
	if _, err := e.Resolve(ctx, t2, "@a_channel"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("T2 resolved T1's public handle: %v", err)
	}
	if peer, err := e.Resolve(ctx, t2, "+invA"); err != nil || peer != "A" {
		t.Errorf("T2 Resolve(+invA) = %q %v", peer, err)
	}
}

func TestAnAccountThatIsNotConnectedIsRefused(t *testing.T) {
	e := load(t)
	e.Disconnect(t1)
	if _, err := e.Resolve(ctx, t1, "@a_channel"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Fatalf("resolve: %v, want ErrNotAuthorized", err)
	}
	if _, err := e.Send(ctx, t1, 1, "x"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Fatalf("send: %v, want ErrNotAuthorized", err)
	}
	if n := e.SinkSize(); n != 0 {
		t.Fatalf("a send for a disconnected account was applied")
	}
}

func TestAnAccountIsConnectedByScanningACode(t *testing.T) {
	e := load(t)
	e.Disconnect(t1)
	if st, _ := e.LoginStatus(ctx, t1); st.State != engine.LoginNone {
		t.Fatalf("before login: %+v", st)
	}
	st, err := e.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginScan || st.URL == "" || st.Expires.IsZero() {
		t.Fatalf("start: %+v %v", st, err)
	}
	if other, _ := e.StartLogin(ctx, t2); other.State != engine.LoginDone {
		t.Fatalf("an account that is connected was offered a login: %+v", other)
	}
	e.Scan(t1)
	if st, _ := e.LoginStatus(ctx, t1); st.State != engine.LoginDone || st.URL != "" {
		t.Fatalf("after the scan: %+v", st)
	}
	if _, err := e.Resolve(ctx, t1, "@a_channel"); err != nil {
		t.Fatalf("the connected account cannot read: %v", err)
	}
}

func TestTwoStepVerificationAsksForThePassword(t *testing.T) {
	e := load(t)
	e.Disconnect(t1)
	e.Passwords = map[engine.Account]string{t1: "correct horse"}
	e.StartLogin(ctx, t1)
	e.Scan(t1)
	if st, _ := e.LoginStatus(ctx, t1); st.State != engine.LoginPassword {
		t.Fatalf("after the scan: %+v", st)
	}
	if st, err := e.SubmitPassword(ctx, t1, "wrong"); err != nil || st.State != engine.LoginPassword || st.Reason == "" {
		t.Fatalf("wrong password: %+v %v", st, err)
	}
	if e.Authorized(t1) {
		t.Fatal("a wrong password connected the account")
	}
	if st, err := e.SubmitPassword(ctx, t1, "correct horse"); err != nil || st.State != engine.LoginDone {
		t.Fatalf("right password: %+v %v", st, err)
	}
}

func TestTheFixtureEngineTalksToTheScriptedBot(t *testing.T) {
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	enginetest.RunBotChat(t, New(f), engine.Account{Tenant: "T1", User: "U1"}, engine.Account{Tenant: "T2", User: "U2"})
}
