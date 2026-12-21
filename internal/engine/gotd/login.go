package gotd

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

// Login is the login of one account. By QR code, the owner scans a code with
// a Telegram app that is already signed in, and the service never sees a phone
// number or a login code. phone.go has the login by phone number.
//
// The QR flow is Telegram's (core.telegram.org/api/qr-login): export a token,
// show it, and when the app has accepted it export again to receive the
// authorization. An account with two-step verification then also needs its
// password.
type Login struct {
	QR qrlogin.QR
	// Auth signs in with a phone number and a code.
	Auth *auth.Client
	// CheckPassword completes two-step verification.
	CheckPassword func(ctx context.Context, password string) (*tg.AuthAuthorization, error)
	Now           func() time.Time
	// Check, when set, refuses a user who may not be this account. The login
	// is not done then.
	Check func(ctx context.Context, user *tg.User) error
	// OnAuthorized is called once, when the account is connected.
	OnAuthorized func(user *tg.User)

	mu   sync.Mutex
	st   engine.LoginState
	code phoneCode // set in LoginCode
}

// Status reports the login without asking Telegram.
func (l *Login) Status() engine.LoginState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status()
}

func (l *Login) status() engine.LoginState {
	switch {
	case l.st.State == "":
		return engine.LoginState{State: engine.LoginNone}
	case (l.st.State == engine.LoginScan || l.st.State == engine.LoginCode) && !l.Now().Before(l.st.Expires):
		return engine.LoginState{State: engine.LoginNone, Reason: "code_expired"}
	}
	return l.st
}

// done records the authorization. Callers hold l.mu.
func (l *Login) done(ctx context.Context, a *tg.AuthAuthorization) error {
	user, ok := a.User.(*tg.User)
	if !ok {
		return fmt.Errorf("gotd: authorization carries %T, not a user", a.User)
	}
	first := l.st.State != engine.LoginDone
	if first && l.Check != nil {
		if err := l.Check(ctx, user); err != nil {
			l.st = engine.LoginState{State: engine.LoginNone, Reason: "refused"}
			return err
		}
	}
	l.st = engine.LoginState{State: engine.LoginDone}
	if first && l.OnAuthorized != nil {
		l.OnAuthorized(user)
	}
	return nil
}

// Start returns the code to scan. A code that is still valid is returned
// again without a request, since Telegram limits how often one may be asked
// for. If the last code was scanned and the notice of it was missed, the
// request for a new one returns the authorization instead.
func (l *Login) Start(ctx context.Context) (engine.LoginState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Who asks for a code to scan has given up on the one for a phone number.
	if st := l.status(); st.State != engine.LoginNone && st.State != engine.LoginCode {
		return st, nil
	}
	res, err := l.QR.ExportResult(ctx)
	if err != nil {
		return l.fromImport(ctx, nil, err)
	}
	switch {
	case res.Authorization != nil:
		return l.fromImport(ctx, res.Authorization, nil)
	case res.MigrateTo != nil:
		// The account lives in another data centre. Import moves there
		// and finishes the login.
		a, err := l.QR.Import(ctx)
		return l.fromImport(ctx, a, err)
	}
	l.st = engine.LoginState{State: engine.LoginScan, URL: res.Token.URL(), Expires: res.Token.Expires().UTC()}
	return l.st, nil
}

// fromImport turns the answer to an export or import into a state. Callers
// hold l.mu.
func (l *Login) fromImport(ctx context.Context, a *tg.AuthAuthorization, err error) (engine.LoginState, error) {
	switch {
	case err == nil:
		if err := l.done(ctx, a); err != nil {
			return l.status(), err
		}
		return l.st, nil
	case tgerr.Is(err, "SESSION_PASSWORD_NEEDED"):
		l.st = engine.LoginState{State: engine.LoginPassword}
		return l.st, nil
	}
	return l.status(), classify(err)
}

// Accepted is called when Telegram says the code was scanned. It collects
// the authorization, or learns that a password is needed first.
func (l *Login) Accepted(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.st.State != engine.LoginScan {
		// Nothing was shown to scan, so the notice is not about this login.
		return nil
	}
	a, err := l.QR.Import(ctx)
	_, err = l.fromImport(ctx, a, err)
	return err
}

// Password answers two-step verification. The password is passed to the
// check and not kept.
func (l *Login) Password(ctx context.Context, password string) (engine.LoginState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.st.State != engine.LoginPassword {
		return l.status(), fmt.Errorf("%w: no password is expected", engine.ErrRejected)
	}
	a, err := l.CheckPassword(ctx, password)
	switch {
	case errors.Is(err, auth.ErrPasswordInvalid):
		l.st = engine.LoginState{State: engine.LoginPassword, Reason: "password_invalid"}
		return l.st, nil
	case err != nil:
		return l.st, classify(err)
	}
	if err := l.done(ctx, a); err != nil {
		return l.st, err
	}
	return l.st, nil
}
