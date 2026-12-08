package gotd_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// An account that is not connected on demand answers at once that it is
// not there, as before.
func TestAnAccountThatStaysConnectedIsNotWaitedFor(t *testing.T) {
	r, _ := onDemand(t, 0)
	r.live.Register(engine.Account{Tenant: "T1", User: "U2"}) // known, and not connected
	soon, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	began := time.Now()
	if err := r.live.Demand(soon, engine.Account{Tenant: "T1", User: "U2"}); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("an account on its way up: %v", err)
	}
	if took := time.Since(began); took > 500*time.Millisecond {
		t.Errorf("waited %s for an account that connects by itself", took)
	}
}
