package gotd

import (
	"errors"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
)

// waits are Telegram's answers that ask to wait, with how long in the
// error's argument (TDLib NetQueryDelayer).
var waits = []string{"FLOOD_WAIT", "FLOOD_PREMIUM_WAIT", "SLOWMODE_WAIT", "TAKEOUT_INIT_DELAY", "2FA_CONFIRM_WAIT", "FLOOD_TEST_PHONE_WAIT"}

// denials are Telegram's answers that the account may not do something.
var denials = []string{
	"CHANNEL_PRIVATE", "USER_BANNED_IN_CHANNEL", "INVITE_HASH_EXPIRED", "CHANNELS_TOO_MUCH", "CHAT_WRITE_FORBIDDEN",
	"CHAT_ADMIN_REQUIRED", "CHAT_RESTRICTED", "CHAT_SEND_MEDIA_FORBIDDEN", "CHAT_SEND_POLL_FORBIDDEN", "USER_IS_BLOCKED",
	"USER_PRIVACY_RESTRICTED", "YOUR_PRIVACY_RESTRICTED", "PREMIUM_ACCOUNT_REQUIRED", "RICH_MESSAGE_UNSUPPORTED", "TRANSLATIONS_DISABLED",
	"BROADCAST_FORBIDDEN", "USER_NOT_PARTICIPANT", "TOPIC_CLOSED", "BOT_INLINE_DISABLED",
}

// absences are Telegram's answers that what was named is not there.
var absences = []string{
	"USERNAME_NOT_OCCUPIED", "USERNAME_INVALID", "INVITE_HASH_INVALID", "MESSAGE_ID_INVALID", "MSG_ID_INVALID",
	"PEER_ID_INVALID", "CHANNEL_INVALID", "CHAT_ID_INVALID", "USER_ID_INVALID", "TOPIC_ID_INVALID",
}

// classify names an error of a call to Telegram once, as the engine error
// it counts as, with Telegram's own word for it:
//
//   - a wait (FLOOD_WAIT_X and the like) is engine.FloodWait;
//   - PEER_FLOOD is ErrLimited: asking again makes it worse;
//   - a lost authorization (401, AUTH_KEY_DUPLICATED, SESSION_REVOKED…) is
//     ErrNotAuthorized;
//   - FROZEN_* and the denials are ErrDenied; the absences ErrNotFound;
//   - any other answer of 400 to 499 is ErrRejected: Telegram answered and
//     applied nothing;
//   - 500 and -503 are ErrUnavailable: whether a change arrived is unknown.
//
// What did not come from Telegram, a lost connection, is returned as it is.
func classify(err error) error {
	if err == nil {
		return nil
	}
	rpc, ok := tgerr.As(err)
	if !ok {
		return err
	}
	for _, w := range waits {
		if rpc.Type == w {
			return engine.FloodWait{Wait: time.Duration(max(rpc.Argument, 1)) * time.Second, Reason: rpc.Type}
		}
	}
	switch {
	case rpc.Type == "PEER_FLOOD":
		return refusal(engine.ErrLimited, err)
	case telegram.IsAuthLost(err), rpc.Code == 401:
		return refusal(engine.ErrNotAuthorized, err)
	case strings.HasPrefix(rpc.Type, "FROZEN_"), tgerr.Is(err, denials...):
		return refusal(engine.ErrDenied, err)
	case tgerr.Is(err, absences...):
		return refusal(engine.ErrNotFound, err)
	case rpc.Code >= 500 || rpc.Code < 0:
		return refusal(engine.ErrUnavailable, err)
	case rpc.Code >= 400:
		return refusal(engine.ErrRejected, err)
	}
	return err
}

// refusal names Telegram's answer as the engine error it counts as, with
// Telegram's own word for it.
func refusal(kind, err error) error {
	reason := err.Error()
	if rpc, ok := tgerr.As(err); ok {
		reason = rpc.Type
	}
	return &engine.Refusal{Kind: kind, Reason: reason}
}

// sendErr classifies the failure of a send. RANDOM_ID_DUPLICATE means an
// earlier attempt under the same identifier arrived.
func sendErr(err error) error {
	if tgerr.Is(err, "RANDOM_ID_DUPLICATE") {
		return &engine.Refusal{Kind: engine.ErrDuplicateSend, Reason: "RANDOM_ID_DUPLICATE"}
	}
	return classify(err)
}

// notApplied reports whether an error means the request changed nothing.
func notApplied(err error) bool {
	var flood engine.FloodWait
	return errors.As(err, &flood) || errors.Is(err, engine.ErrRejected) || errors.Is(err, engine.ErrNotFound) ||
		errors.Is(err, engine.ErrDenied) || errors.Is(err, engine.ErrNotAuthorized) || errors.Is(err, engine.ErrLimited) ||
		errors.Is(err, engine.ErrNotSent)
}
