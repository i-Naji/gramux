package app_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// A failure tells the caller what happened in a stable word, Telegram's
// own reason when it has one, how long to wait and what to do next. A
// model retries a vague error blindly.
func TestAProblemSaysWhatToDoNext(t *testing.T) {
	for _, c := range []struct {
		err                    error
		code, telegram, action string
		retry                  int
		field                  string
	}{
		{engine.FloodWait{Wait: 42 * time.Second, Reason: "FLOOD_WAIT"}, "flood_wait", "FLOOD_WAIT", "wait 42 s", 42, ""},
		{fmt.Errorf("x: %w", engine.FloodWait{Wait: 1500 * time.Millisecond, Reason: "SLOWMODE_WAIT"}), "flood_wait", "SLOWMODE_WAIT", "wait 2 s", 2, ""},
		{fmt.Errorf("x: %w", &engine.Refusal{Kind: engine.ErrDenied, Reason: "CHAT_WRITE_FORBIDDEN"}), "denied", "CHAT_WRITE_FORBIDDEN", "do not retry", 0, ""},
		{&engine.Refusal{Kind: engine.ErrLimited, Reason: "PEER_FLOOD"}, "limited", "PEER_FLOOD", "do not retry", 0, ""},
		{&engine.Refusal{Kind: engine.ErrUnavailable, Reason: "INTERNAL"}, "unavailable", "INTERNAL", "may have been made: look before asking again", 0, ""},
		{&engine.Refusal{Kind: engine.ErrRejected, Reason: "MESSAGE_AUTHOR_REQUIRED"}, "rejected", "MESSAGE_AUTHOR_REQUIRED", "do not repeat", 0, ""},
		{&app.InputError{Field: "q", Problem: "is required"}, "invalid_request", "", "correct", 0, "q"},
		{fmt.Errorf("x: %w", engine.ErrUnknownCursor), "invalid_request", "", "correct", 0, "cursor"},
		{engine.ErrDuplicateSend, "rejected", "", "", 0, ""},
		{engine.ErrNotSent, "not_sent", "", "can be made again", 0, ""},
		{policy.ErrForbidden, "forbidden", "", "do not retry", 0, ""},
		{policy.ErrAccessEnded, "forbidden", "", "do not retry", 0, ""},
		{fmt.Errorf("x: %w", &engine.OtherUser{Account: u1, Was: 5, Is: 6}), "other_user", "", "gramux import --force --account U1 --tenant T1", 0, ""},
		{fmt.Errorf("x: %w", &engine.LoginEnded{Account: u1, Reason: "USER_DEACTIVATED", Source: engine.OwnLogin}), "account_not_connected", "USER_DEACTIVATED", "will not help", 0, ""},
		{&engine.LoginEnded{Account: u1, Reason: engine.NeverSignedIn, Source: engine.OwnLogin}, "account_not_connected", "", "Tell them: Sign in: gramux login --account U1", 0, ""},
		{&engine.Refusal{Kind: engine.ErrNotAuthorized, Reason: "SESSION_REVOKED"}, "account_not_connected", "SESSION_REVOKED", "only the owner", 0, ""},
	} {
		p := app.Explain(c.err)
		if p.Code != c.code || p.Telegram != c.telegram || p.RetryAfter != c.retry || p.Field != c.field || !strings.Contains(p.Action, c.action) {
			t.Errorf("%v: %+v", c.err, p)
		}
		if p.Message == "" {
			t.Errorf("%v: no message", c.err)
		}
	}
	// An imported session is given again; a bot or a QR login has none to give,
	// and the saved one is set aside. The error itself says the same.
	other := &engine.OtherUser{Account: u1, Was: 5, Is: 6}
	for _, text := range []string{app.Explain(other).Action, other.Error()} {
		for _, want := range []string{"imported the new user's session", "the same --session-file or --tdata again", "a bot or a QR login", "alone, which also sets the saved session aside"} {
			if !strings.Contains(text, want) {
				t.Errorf("another user: %q does not say %q", text, want)
			}
		}
	}
	// Where the owner keeps the configuration is not the agent's to know.
	ended := &engine.LoginEnded{Account: u1, Reason: "SESSION_REVOKED", Source: engine.OwnLogin, ConfigArg: " --config /home/x/live.json"}
	if p := app.Explain(ended); strings.Contains(p.Text(), "live.json") || !strings.Contains(ended.Advice(), "live.json") {
		t.Errorf("an ended login: %q, for the owner %q", p.Text(), ended.Advice())
	}
	// Internals are not shown.
	p := app.Explain(errors.New("dial tcp 10.0.0.7:443: connection refused"))
	if p.Code != "internal" || !strings.Contains(p.Action, "may have been made: look before asking again") || strings.Contains(p.Text(), "10.0.0.7") {
		t.Errorf("an internal failure: %+v", p)
	}
	text := app.Explain(engine.FloodWait{Wait: 42 * time.Second, Reason: "FLOOD_WAIT"}).Text()
	if !strings.HasPrefix(text, "flood_wait: ") || !strings.Contains(text, "FLOOD_WAIT") || !strings.Contains(text, "42 s") {
		t.Errorf("the line for a tool result: %q", text)
	}
}
