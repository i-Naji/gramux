package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	// ErrStopping means that the service is stopping. It is the cause of a
	// context that ended for that reason, and the answer to what came too late.
	// Nothing was done.
	ErrStopping = errors.New("engine: the service is stopping")
	// ErrReserved means that a person has to do it: it belongs to the approval
	// of writes.
	ErrReserved = errors.New("engine: only the owner does that")
	// ErrLimited means Telegram limits what the account may do for now
	// (PEER_FLOOD): asking again makes it worse.
	ErrLimited = errors.New("engine: the account is limited by Telegram")
)

// WaitOver is what a wait returns whose context has ended. When the service
// stops, its time is over and no more: the caller gets what there is so far.
func WaitOver(ctx context.Context) error {
	if Stopped(ctx) {
		return nil
	}
	return ctx.Err()
}

// Stopped reports whether a context ended because the service stops.
func Stopped(ctx context.Context) bool {
	return ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrStopping)
}

// Refusal is Telegram's answer that refused a request. Kind is the error
// it counts as (ErrDenied, ErrRejected, ErrNotFound); Reason is Telegram's
// own word for it, such as PREMIUM_ACCOUNT_REQUIRED.
type Refusal struct {
	Kind   error
	Reason string
}

func (r *Refusal) Error() string { return r.Kind.Error() + ": " + r.Reason }

func (r *Refusal) Unwrap() error { return r.Kind }

// PartlyDone is the error of an operation of several steps that stopped after
// the first ones. It does not unwrap: what stopped it can be a refusal, and
// that of a whole request would mean that nothing was done.
type PartlyDone struct {
	Done []string // such as "banned"
	Left string   // what that leaves, such as "not yet unbanned"
	Err  error    // what stopped it
}

func (e *PartlyDone) Error() string {
	return "engine: " + strings.Join(e.Done, ", ") + ", " + e.Left + ": " + e.Err.Error()
}

// FloodWait asks the caller to retry no sooner than Wait from now. Reason
// is Telegram's word for it: FLOOD_WAIT, FLOOD_PREMIUM_WAIT, SLOWMODE_WAIT.
type FloodWait struct {
	Wait   time.Duration
	Reason string
}

func (f FloodWait) Error() string { return "engine: flood wait " + f.Wait.String() }

// OtherUser means that an account was one Telegram user before and an
// authorization is of another. The account is not connected with it: what is
// kept under its name belongs to the first.
type OtherUser struct {
	Account Account
	Was, Is int64
}

func (e *OtherUser) Error() string {
	return fmt.Sprintf("account %s is Telegram user %d, and this authorization is of user %d, so it is not connected. %s", e.Account, e.Was, e.Is, e.Advice())
}

// Advice is what the owner does to let the account be another user. An
// imported session has to be given again: without it the command takes the
// saved one for the old user's.
func (e *OtherUser) Advice() string {
	command := "gramux import --force --account " + e.Account.User + " --tenant " + e.Account.Tenant
	return "To give the account to the new user, stop the service and clear the account's pending approvals, jobs and caches: " +
		"if you imported the new user's session, with " + command + " and the same --session-file or --tdata again; " +
		"for a bot or a QR login, with " + command + " alone, which also sets the saved session aside"
}

// Unwrap makes it an account without an authorization of its own.
func (e *OtherUser) Unwrap() error { return ErrNotAuthorized }

// Sleep waits for d, and returns the context's error if it ends first.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
