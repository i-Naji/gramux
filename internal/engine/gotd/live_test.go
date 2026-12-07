package gotd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

func TestLoginIsOnlyForAccountsThisInstanceRuns(t *testing.T) {
	ctx, a := context.Background(), engine.Account{Tenant: "T1", User: "U1"}
	live := &Live{Now: time.Now}
	if _, err := live.StartLogin(ctx, a); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("login for an account that was never started: %v", err)
	}
	live.Updates(a)
	st, err := live.StartLogin(ctx, a)
	if err != nil || st.State != engine.LoginNone || st.Reason != "connecting" {
		t.Errorf("login before the connection is up: %+v %v", st, err)
	}
	if _, err := live.SubmitPassword(ctx, a, "x"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("password before the connection is up: %v", err)
	}
}
