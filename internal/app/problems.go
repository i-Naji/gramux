// Package app holds the service's use cases. HTTP and MCP both call it, and
// it reaches Telegram only through engine.Engine.
package app

import (
	"github.com/i-Naji/gramux/internal/actions"

	"errors"
	"fmt"
	"math"

	"github.com/i-Naji/gramux/internal/engine"
)

// Problem is what a caller is told about a failure: a stable code, words for
// a person, the field at fault, Telegram's own reason, how long to wait, and
// what to do next. A model retries a vague error blindly, so every problem
// says whether to retry.
type Problem struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Field      string `json:"field,omitempty"`
	Telegram   string `json:"telegram_error,omitempty"`
	RetryAfter int    `json:"retry_after_seconds,omitempty"`
	Action     string `json:"action,omitempty"`
}

// Text is the problem on one line, for a tool result or a chat message.
func (p Problem) Text() string {
	line := p.Code + ": "
	if p.Field != "" {
		line += p.Field + ": "
	}
	line += p.Message
	if p.Telegram != "" {
		line += " (Telegram: " + p.Telegram + ")"
	}
	if p.Action != "" {
		line += ". " + p.Action
	}
	return line
}

// problems gives each code its words and what to do next.
var problems = map[string]struct{ message, action string }{
	"invalid_request":       {"the request is not valid", "correct the request and send it again"},
	"forbidden":             {"this token is not allowed to do that", "do not retry: call access to see the accounts and chats this token may use (me is the owner's Saved Messages), or ask the owner to change the token"},
	"not_found":             {"nothing by that name for this token", "check the id or name"},
	"key_reused":            {"this idempotency key already names a different request", "use a new key for a new request"},
	"unsupported":           {"this instance does not support that", "do not retry"},
	"rejected":              {"that does not apply here: this kind of chat or message does not have it, it is not the account's to change, or a button changed meanwhile", "do not repeat the same request; read the chat again"},
	"account_not_connected": {"the account is not connected to Telegram", "connect the account first"},
	"denied":                {"Telegram does not let the account do that", "do not retry"},
	"not_sent":              {"nothing was sent", "the same request can be made again"},
	"file_too_large":        {"the file is larger than this account or instance allows", "do not retry with the same file"},
	"loading":               {"the chat list is still being read from Telegram", "try again in a minute"},
	"flood_wait":            {"Telegram asked to wait", ""},
	"limited":               {"Telegram limits this account for now", "do not retry: sending is paused, and asking again prolongs the limit"},
	"unavailable":           {"Telegram did not answer", "try again in a few seconds"},
	"internal":              {"the request could not be completed", "try again later"},
}

// Code names what went wrong in one stable word. Both entry points report
// errors by it and the log records it.
func Code(err error) string {
	var input *InputError
	var flood engine.FloodWait
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &input), errors.Is(err, engine.ErrUnknownCursor):
		return "invalid_request"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, ErrNotFound), errors.Is(err, engine.ErrNotFound):
		return "not_found"
	case errors.Is(err, actions.ErrKeyReused):
		return "key_reused"
	case errors.Is(err, ErrUnsupported):
		return "unsupported"
	case errors.Is(err, engine.ErrRejected), errors.Is(err, engine.ErrDuplicateSend):
		return "rejected"
	case errors.As(err, &flood):
		return "flood_wait"
	case errors.Is(err, engine.ErrLimited):
		return "limited"
	case errors.Is(err, engine.ErrNotAuthorized):
		return "account_not_connected"
	case errors.Is(err, engine.ErrDenied):
		return "denied"
	case errors.Is(err, engine.ErrNotSent):
		return "not_sent"
	case errors.Is(err, engine.ErrUnavailable):
		return "unavailable"
	case errors.Is(err, engine.ErrLoading):
		return "loading"
	case errors.Is(err, engine.ErrTooLarge):
		return "file_too_large"
	}
	return "internal"
}

// Explain turns an error into what the caller is told. The cause of an
// internal failure may name internals and is not shown.
func Explain(err error) Problem {
	code := Code(err)
	p := Problem{Code: code, Message: problems[code].message, Action: problems[code].action}
	var input *InputError
	var refused *engine.Refusal
	var flood engine.FloodWait
	switch {
	case errors.As(err, &input):
		p.Message, p.Field = input.Problem, input.Field
	case errors.Is(err, engine.ErrUnknownCursor):
		p.Message, p.Field = "is not a cursor this service gave", "cursor"
	case errors.As(err, &flood):
		p.RetryAfter = int(math.Ceil(flood.Wait.Seconds()))
		p.Telegram = flood.Reason
		p.Message = fmt.Sprintf("Telegram asked to wait %d s", p.RetryAfter)
		p.Action = fmt.Sprintf("wait %d s before trying again; do not retry sooner", p.RetryAfter)
	case errors.Is(err, engine.ErrDuplicateSend):
		p.Message, p.Action = "that identifier was used before: the earlier request arrived", ""
	}
	if errors.As(err, &refused) {
		p.Telegram = refused.Reason
	}
	return p
}

// Where a result goes.
const (
	// SavedMessages delivers to the Saved Messages of the account the job
	// runs on. It is the only Telegram destination: a result is never sent
	// to a chat named anywhere else.
	SavedMessages = "saved_messages"
)

// InputError says which part of a request is not acceptable.
type InputError struct{ Field, Problem string }

func (e *InputError) Error() string { return e.Field + ": " + e.Problem }

func bad(field, format string, args ...any) error {
	return &InputError{Field: field, Problem: fmt.Sprintf(format, args...)}
}
