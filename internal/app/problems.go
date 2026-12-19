package app

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/policy"
)

// PartlySent is the error of a text in several messages that was stopped
// after some had gone out.
type PartlySent struct {
	Sent  []int // their ids; 0 for one whose id is not known
	Total int
	Err   error // what stopped it
}

func (e *PartlySent) Error() string { return e.count() + ": " + e.Err.Error() }

func (e *PartlySent) Unwrap() error { return e.Err }

// count is how much went out, for a person.
func (e *PartlySent) count() string {
	return fmt.Sprintf("%d of %d messages were sent", len(e.Sent), e.Total)
}

// why is what stopped it, for a person.
func (e *PartlySent) why() string {
	if errors.Is(e.Err, errStopped) {
		return "it was stopped before the rest"
	}
	return why(e.Err)
}

// why says in a few words, for a person, what stopped something half way.
func why(err error) string {
	switch {
	case errors.Is(err, policy.ErrAccessEnded):
		return whyEnded("known")
	case errors.Is(err, errUnchecked):
		return "whether the access still stands could not be checked"
	case retryAfter(err) > 0:
		return fmt.Sprintf("Telegram asked to wait %d s", retryAfter(err))
	case !notApplied(err):
		return "Telegram did not answer the next step"
	}
	return "the next step was not taken: " + problems[Code(err)].message
}

// errStopped stands for a reason that is not known, because the service stopped
// or an previously stored request did not keep it.
var errStopped = errors.New("app: stopped before the rest")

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
	"not_ready":             {"the job has no result yet", "ask again later"},
	"key_reused":            {"this idempotency key already names a different request", "use a new key for a new request"},
	"unsupported":           {"this instance does not support that", "do not retry"},
	"rejected":              {"that does not apply here: this kind of chat or message does not have it, it is not the account's to change, or a button changed meanwhile", "do not repeat the same request; read the chat again"},
	"account_not_connected": {"the account is not connected to Telegram", "connect the account first"},
	"other_user":            {"the account's name belongs to another Telegram user than the one who is signed in now, so it is not connected", ""},
	"denied":                {"Telegram does not let the account do that", "do not retry"},
	"too_many_waiting":      {"too much waits for the owner's approval already", "nothing was sent and the owner was not asked. Wait until they decided some of it: approval_status tells. Do not split the request up"},
	"partly_sent":           {"only a part was sent", "do not send it again: read the chat, then send only what is missing, if it is still wanted"},
	"not_sent":              {"nothing was sent", "the same request can be made again"},
	"stopping":              {"the service is stopping, and nothing was done", "make the same request again in a minute"},
	"file_too_large":        {"the file is larger than this account or instance allows", "do not retry with the same file"},
	"loading":               {"the chat list is still being read from Telegram", "try again in a minute"},
	"flood_wait":            {"Telegram asked to wait", ""},
	"cap_reached":           {"a cap the owner set on writes is reached", ""},
	"limited":               {"Telegram limits this account for now", "do not retry: sending is paused, and asking again prolongs the limit"},
	"unavailable":           {"Telegram did not answer", "a failed read can simply be tried again; a failed change may have been made: look before asking again"},
	"internal":              {"the request could not be completed", "if you asked for a change, it may have been made: look before asking again"},
}

// Code names what went wrong in one stable word. Both entry points report
// errors by it and the log records it.
func Code(err error) string {
	var input *InputError
	var flood engine.FloodWait
	var capped *caps.Exceeded
	var other *engine.OtherUser
	var part *PartlySent
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &part):
		return ActionPartly
	case errors.Is(err, errWaiting):
		return "too_many_waiting"
	case errors.As(err, &capped):
		return "cap_reached"
	case errors.As(err, &input), errors.Is(err, engine.ErrUnknownCursor):
		return "invalid_request"
	case errors.Is(err, policy.ErrForbidden), errors.Is(err, engine.ErrReserved):
		return "forbidden"
	case errors.Is(err, ErrNotFound), errors.Is(err, engine.ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrNotReady):
		return "not_ready"
	case errors.Is(err, jobs.ErrKeyReused):
		return "key_reused"
	case errors.Is(err, ErrUnsupported):
		return "unsupported"
	case errors.Is(err, engine.ErrRejected), errors.Is(err, engine.ErrDuplicateSend):
		return "rejected"
	case errors.As(err, &flood):
		return "flood_wait"
	case errors.Is(err, engine.ErrLimited):
		return "limited"
	case errors.As(err, &other):
		return "other_user"
	case errors.Is(err, engine.ErrNotAuthorized):
		return "account_not_connected"
	case errors.Is(err, engine.ErrDenied):
		return "denied"
	case errors.Is(err, ErrStopping):
		return "stopping"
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
	var other *engine.OtherUser
	var ended *engine.LoginEnded
	var part *PartlySent
	var unlisted *notListed
	switch {
	case errors.As(err, &part):
		p.Message = fmt.Sprintf("%s (message ids %v), because %s", part.count(), part.Sent, part.why())
		p.RetryAfter = retryAfter(part.Err)
		if !errors.Is(part.Err, errStopped) {
			p.Action = "to send the rest, make the same request again with the same idempotency_key, which skips what was sent. A new key would send all of it again"
			if p.RetryAfter > 0 {
				p.Action = fmt.Sprintf("wait %d s. Then, %s", p.RetryAfter, p.Action)
			}
		}
	case errors.As(err, &other):
		p.Action = "do not retry: this is for the owner, who can sign in as the user it was. " + other.Advice()
	case errors.As(err, &ended):
		mine := *ended
		mine.ConfigArg = "" // where the configuration is, is not the agent's to know
		p.Message = ended.Message()
		p.Action = "do not retry: only the owner can settle this. Tell them: " + mine.Advice()
		if ended.Reason != engine.NeverSignedIn {
			p.Telegram = ended.Reason
		}
	case errors.As(err, &refused) && errors.Is(err, engine.ErrNotAuthorized):
		// The call that learned of it; the next one also names the account.
		e := engine.LoginEnded{Reason: refused.Reason}
		p.Message, p.Action = e.Message(), "do not retry: only the owner can settle this. "+e.Advice()
	case errors.Is(err, engine.ErrReserved):
		p.Message = "that belongs to the approval of writes: the chat with one of the service's own bots, or a card in Saved Messages and what is there while it waits. Only the owner acts there"
		p.Action = "do not retry, and do not look for another way; notify_owner and ask_owner reach the owner"
	case errors.As(err, &unlisted):
		p.Message = unlisted.Error()
		p.Action = "do not retry; the owner can add that chat to what the token may read"
	case errors.As(err, &input):
		p.Message, p.Field = input.Problem, input.Field
	case errors.Is(err, engine.ErrUnknownCursor):
		p.Message, p.Field = "is not a cursor this service gave", "cursor"
	case errors.As(err, &flood):
		p.RetryAfter = int(math.Ceil(flood.Wait.Seconds()))
		p.Telegram = flood.Reason
		p.Message = fmt.Sprintf("Telegram asked to wait %d s", p.RetryAfter)
		p.Action = fmt.Sprintf("wait %d s before trying again; do not retry sooner", p.RetryAfter)
	case errors.Is(err, errWaiting):
		p.Message = strings.TrimPrefix(err.Error(), errWaiting.Error()+": ")
	case errors.Is(err, engine.ErrDuplicateSend):
		p.Message, p.Action = "that identifier was used before: the earlier request arrived", ""
	}
	var capped *caps.Exceeded
	if errors.As(err, &capped) {
		p.RetryAfter = max(1, int(math.Ceil(time.Until(capped.ResetAt).Seconds())))
		p.Message = capped.Error()
		p.Action = "nothing was sent; the same request can be made again once a place frees up, or the owner can raise the cap. Call usage to see where the caps stand"
	}
	if errors.As(err, &refused) {
		p.Telegram = refused.Reason
	}
	return p
}
