package gotd

import (
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
)

// Every answer of Telegram is named in one place: what it counts as, and
// Telegram's own word for it.
func TestTelegramAnswersAreNamedInOnePlace(t *testing.T) {
	for _, c := range []struct {
		in     error
		kind   error
		reason string
		wait   time.Duration
	}{
		{tgerr.New(420, "FLOOD_WAIT_42"), nil, "FLOOD_WAIT", 42 * time.Second},
		{tgerr.New(420, "FLOOD_PREMIUM_WAIT_7"), nil, "FLOOD_PREMIUM_WAIT", 7 * time.Second},
		{tgerr.New(420, "SLOWMODE_WAIT_30"), nil, "SLOWMODE_WAIT", 30 * time.Second},
		{tgerr.New(420, "TAKEOUT_INIT_DELAY_60"), nil, "TAKEOUT_INIT_DELAY", time.Minute},
		{tgerr.New(400, "PEER_FLOOD"), engine.ErrLimited, "PEER_FLOOD", 0},
		{tgerr.New(406, "FROZEN_METHOD_INVALID"), engine.ErrDenied, "FROZEN_METHOD_INVALID", 0},
		{tgerr.New(401, "AUTH_KEY_UNREGISTERED"), engine.ErrNotAuthorized, "AUTH_KEY_UNREGISTERED", 0},
		{tgerr.New(406, "AUTH_KEY_DUPLICATED"), engine.ErrNotAuthorized, "AUTH_KEY_DUPLICATED", 0},
		{tgerr.New(403, "CHAT_WRITE_FORBIDDEN"), engine.ErrDenied, "CHAT_WRITE_FORBIDDEN", 0},
		{tgerr.New(400, "CHANNEL_PRIVATE"), engine.ErrDenied, "CHANNEL_PRIVATE", 0},
		{tgerr.New(403, "PREMIUM_ACCOUNT_REQUIRED"), engine.ErrDenied, "PREMIUM_ACCOUNT_REQUIRED", 0},
		{tgerr.New(400, "USERNAME_NOT_OCCUPIED"), engine.ErrNotFound, "USERNAME_NOT_OCCUPIED", 0},
		{tgerr.New(400, "MESSAGE_ID_INVALID"), engine.ErrNotFound, "MESSAGE_ID_INVALID", 0},
		{tgerr.New(403, "MESSAGE_AUTHOR_REQUIRED"), engine.ErrRejected, "MESSAGE_AUTHOR_REQUIRED", 0},
		{tgerr.New(400, "SOMETHING_NEW"), engine.ErrRejected, "SOMETHING_NEW", 0},
		{tgerr.New(500, "INTERNAL"), engine.ErrUnavailable, "INTERNAL", 0},
		{tgerr.New(-503, "Timeout"), engine.ErrUnavailable, "Timeout", 0},
	} {
		got := classify(c.in)
		var flood engine.FloodWait
		var refusal *engine.Refusal
		switch {
		case c.wait > 0:
			if !errors.As(got, &flood) || flood.Wait != c.wait || flood.Reason != c.reason {
				t.Errorf("%v: %#v", c.in, got)
			}
		case !errors.Is(got, c.kind) || !errors.As(got, &refusal) || refusal.Reason != c.reason:
			t.Errorf("%v: %v", c.in, got)
		}
	}
	// What did not come from Telegram stays as it is: whether a change
	// arrived is unknown.
	dial := errors.New("dial tcp: i/o timeout")
	if got := classify(dial); got != dial {
		t.Errorf("a connection failure: %v", got)
	}
	if classify(nil) != nil {
		t.Error("nil is not nil")
	}
	already := engine.FloodWait{Wait: time.Second, Reason: "LOCAL_LIMIT"}
	if got := classify(already); got != error(already) {
		t.Errorf("an engine error: %v", got)
	}
}
