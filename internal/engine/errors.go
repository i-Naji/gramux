package engine

import (
	"errors"
	"time"
)

var (
	// ErrDenied means the account may not read or act on the peer.
	ErrDenied = errors.New("engine: denied")
	// ErrUnknownCursor means the cursor was not issued for this account and peer.
	ErrUnknownCursor = errors.New("engine: unknown cursor")
	// ErrNotFound means the reference did not resolve for this account.
	ErrNotFound = errors.New("engine: not found")
	// ErrDuplicateSend means Telegram refused a send because its identifier
	// was already used: the earlier send was applied, and no message ID comes
	// with this answer.
	ErrDuplicateSend = errors.New("engine: send identifier already used")
	// ErrRejected means Telegram answered and did not apply the request.
	ErrRejected = errors.New("engine: rejected")
	// ErrNotSent wraps a failure that happened before a request that would
	// change something left for Telegram: nothing was sent, press or send.
	ErrNotSent = errors.New("engine: not sent")
	// ErrNotAuthorized means the account has no live Telegram authorization:
	// it was never connected, or the authorization was revoked. Nothing was
	// sent to Telegram for the call.
	ErrNotAuthorized = errors.New("engine: account not authorized")
	// ErrLoading means the chat list is being read from Telegram and the
	// call could not wait for it. The load goes on; ask again later.
	ErrLoading = errors.New("engine: the chat list is being loaded")
	// ErrTooLarge means a file is larger than the caller allows. Nothing of
	// it was fetched.
	ErrTooLarge = errors.New("engine: the file is larger than allowed")
	// ErrUnavailable means Telegram failed on its side (an internal error or
	// a timeout). A read may be asked again; whether a change arrived is
	// unknown.
	ErrUnavailable = errors.New("engine: Telegram did not answer")
	// ErrLimited means Telegram limits what the account may do for now
	// (PEER_FLOOD): asking again makes it worse.
	ErrLimited = errors.New("engine: the account is limited by Telegram")
)

// Refusal is Telegram's answer that refused a request. Kind is the error
// it counts as (ErrDenied, ErrRejected, ErrNotFound); Reason is Telegram's
// own word for it, such as PREMIUM_ACCOUNT_REQUIRED.
type Refusal struct {
	Kind   error
	Reason string
}

func (r *Refusal) Error() string { return r.Kind.Error() + ": " + r.Reason }

func (r *Refusal) Unwrap() error { return r.Kind }

// FloodWait asks the caller to retry no sooner than Wait from now. Reason
// is Telegram's word for it: FLOOD_WAIT, FLOOD_PREMIUM_WAIT, SLOWMODE_WAIT.
type FloodWait struct {
	Wait   time.Duration
	Reason string
}

func (f FloodWait) Error() string { return "engine: flood wait " + f.Wait.String() }
