package engine

import (
	"fmt"
	"time"
)

// Where an account's authorization comes from. Only a login that Gramux made
// itself can be made again by it.
const (
	OwnLogin      = "login"    // gramux login
	ImportedLogin = "imported" // a copy that gramux import made
	DesktopLogin  = "tdata"    // Telegram Desktop's folder, in place
	StringLogin   = "string"   // a session string file, in place
)

// NeverSignedIn is the reason of an account that nobody has signed in yet.
// The other reasons are Telegram's own words, such as USER_DEACTIVATED.
const NeverSignedIn = "NEVER_SIGNED_IN"

// SignedOut is the reason after the owner signed the account out with Gramux.
const SignedOut = "SIGNED_OUT"

// LoginEnded means that Telegram does not accept an account's authorization.
// Asking again does not change that, so calls answer it at once.
type LoginEnded struct {
	Account Account
	Reason  string
	Since   time.Time // when Gramux learned of it
	Source  string    // OwnLogin and so on; "" when not known here
	// ConfigArg goes with the commands of the advice, when they need to name
	// the configuration.
	ConfigArg string
}

func (e *LoginEnded) Error() string {
	return fmt.Sprintf("account %s: %s. %s", e.Account, e.Message(), e.Advice())
}

// Unwrap makes it an account without an authorization.
func (e *LoginEnded) Unwrap() error { return ErrNotAuthorized }

// Message says what happened, and no more than Telegram said.
func (e *LoginEnded) Message() string {
	switch e.Reason {
	case NeverSignedIn:
		return "nobody has signed in to this account yet"
	case SignedOut:
		return "you signed this account out with Gramux"
	case "USER_DEACTIVATED":
		return "this Telegram account was deleted or deactivated"
	case "USER_DEACTIVATED_BAN":
		return "Telegram banned this account"
	case "AUTH_KEY_DUPLICATED":
		return "this login was used in two places at once, so Telegram ended it"
	case "SESSION_REVOKED":
		return "this login was ended from another device"
	case "SESSION_EXPIRED":
		return "this login expired"
	}
	return "Telegram no longer accepts this login: it was signed out, or the account is gone"
}

// Advice is what the owner can do about it.
func (e *LoginEnded) Advice() string {
	id := e.Account.User + e.ConfigArg
	switch e.Reason {
	case "USER_DEACTIVATED":
		return "Signing in again will not help. To take the account out of Gramux: gramux account remove " + id
	case "USER_DEACTIVATED_BAN":
		return "Signing in again will not help. Open Telegram's own app to see how to appeal"
	}
	own := ""
	if e.Reason == "AUTH_KEY_DUPLICATED" {
		own = ". A QR login of its own avoids this: remove the account, then gramux account add " + e.Account.User + " --qr" + e.ConfigArg
	}
	switch e.Source {
	case OwnLogin:
		if e.Reason == NeverSignedIn {
			return "Sign in: gramux login " + id
		}
		return "Sign in again: gramux login " + id
	case ImportedLogin:
		return "Stop Gramux, then import a new session: gramux import --force --account " + id + ", with --session-file or --tdata" + own
	case DesktopLogin:
		return "Sign in again in Telegram Desktop; Gramux then uses the new login by itself" + own
	case StringLogin:
		return "Put a new session string in its file; Gramux then uses it by itself" + own
	}
	return "The owner has to sign the account in again"
}
