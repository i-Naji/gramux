package fake

import (
	"context"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/enginetest"
	"github.com/i-Naji/gramux/internal/fixture"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
)

func load(t *testing.T) *Engine {
	t.Helper()
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	return New(f)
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
