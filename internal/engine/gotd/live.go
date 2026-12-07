package gotd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// Conn is one connection of an account to Telegram: what Serve needs from
// gotd's client.
type Conn interface {
	API() *tg.Client
	Status(ctx context.Context) (*auth.Status, error)
	QR() qrlogin.QR
	Password(ctx context.Context, password string) (*tg.AuthAuthorization, error)
}

// Live keeps one connection per account. It implements engine.Login.
type Live struct {
	AppID   int
	AppHash string
	// Dir holds one session file per account. A session file is the
	// account's authorization: it is written with mode 0600 and must not
	// leave the host.
	Dir string
	Now func() time.Time
	Log *slog.Logger

	mu       sync.Mutex
	accounts map[engine.Account]*liveAccount
}

type liveAccount struct {
	scanned chan struct{} // latch: Telegram said the code was accepted

	mu    sync.Mutex
	login *Login // set while a connection is up
}

func (l *Live) log() *slog.Logger {
	if l.Log != nil {
		return l.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (l *Live) account(a engine.Account, create bool) *liveAccount {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.accounts[a]
	if s == nil && create {
		if l.accounts == nil {
			l.accounts = map[engine.Account]*liveAccount{}
		}
		s = &liveAccount{scanned: make(chan struct{}, 1)}
		l.accounts[a] = s
	}
	return s
}

// Updates returns the handler to give the account's connection. It watches
// for the notice that the login code was scanned.
func (l *Live) Updates(a engine.Account) telegram.UpdateHandler {
	s := l.account(a, true)
	return telegram.UpdateHandlerFunc(func(ctx context.Context, u tg.UpdatesClass) error {
		if hasLoginToken(u) {
			select {
			case s.scanned <- struct{}{}:
			default:
			}
		}
		return nil
	})
}

func hasLoginToken(u tg.UpdatesClass) bool {
	var list []tg.UpdateClass
	switch v := u.(type) {
	case *tg.UpdateShort:
		list = []tg.UpdateClass{v.Update}
	case *tg.Updates:
		list = v.Updates
	case *tg.UpdatesCombined:
		list = v.Updates
	}
	for _, x := range list {
		if _, ok := x.(*tg.UpdateLoginToken); ok {
			return true
		}
	}
	return false
}

// Serve runs the account on one connection until ctx ends. It waits for the
// owner to sign in if needed.
func (l *Live) Serve(ctx context.Context, a engine.Account, c Conn) error {
	s := l.account(a, true)
	st, err := c.Status(ctx)
	if err != nil {
		return classify(err)
	}
	authorized := make(chan *tg.User, 1)
	login := &Login{
		QR: c.QR(), CheckPassword: c.Password, Now: l.Now,
		OnAuthorized: func(u *tg.User) { authorized <- u },
	}
	user := st.User
	if st.Authorized {
		login.st = engine.LoginState{State: engine.LoginDone}
	} else {
		user = nil
		// A notice left over from an earlier connection is not for this one.
		select {
		case <-s.scanned:
		default:
		}
	}
	s.mu.Lock()
	s.login = login
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.login = nil
		s.mu.Unlock()
	}()

	for user == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.scanned:
			if err := login.Accepted(ctx); err != nil {
				l.log().Warn("login not completed", "account", a.String(), "err", err)
			}
		case user = <-authorized:
		}
	}

	l.log().Info("account connected", "account", a.String(), "user", user.ID)
	<-ctx.Done()
	return ctx.Err()
}

// session returns the login of the account's current connection.
func (l *Live) session(a engine.Account) (*Login, error) {
	s := l.account(a, false)
	if s == nil {
		return nil, fmt.Errorf("%w: %s is not an account of this instance", engine.ErrNotFound, a)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.login, nil
}

var connecting = engine.LoginState{State: engine.LoginNone, Reason: "connecting"}

// StartLogin implements engine.Login.
func (l *Live) StartLogin(ctx context.Context, a engine.Account) (engine.LoginState, error) {
	login, err := l.session(a)
	if err != nil || login == nil {
		return connecting, err
	}
	return login.Start(ctx)
}

// LoginStatus implements engine.Login.
func (l *Live) LoginStatus(ctx context.Context, a engine.Account) (engine.LoginState, error) {
	login, err := l.session(a)
	if err != nil || login == nil {
		return connecting, err
	}
	return login.Status(), nil
}

// SubmitPassword implements engine.Login.
func (l *Live) SubmitPassword(ctx context.Context, a engine.Account, password string) (engine.LoginState, error) {
	login, err := l.session(a)
	if err != nil {
		return connecting, err
	}
	if login == nil {
		return connecting, fmt.Errorf("%w: no password is expected", engine.ErrRejected)
	}
	return login.Password(ctx, password)
}

// Everything below talks to Telegram. It is written from gotd's source at
// the pinned revision and has not been run: connecting an account is a
// separately requested smoke test.

type liveConn struct{ c *telegram.Client }

func (c liveConn) API() *tg.Client { return c.c.API() }
func (c liveConn) QR() qrlogin.QR  { return c.c.QR() }
func (c liveConn) Status(ctx context.Context) (*auth.Status, error) {
	return c.c.Auth().Status(ctx)
}
func (c liveConn) Password(ctx context.Context, password string) (*tg.AuthAuthorization, error) {
	return c.c.Auth().Password(ctx, password)
}

// SessionPath is where the account's session file lives.
func (l *Live) SessionPath(a engine.Account) string {
	return filepath.Join(l.Dir, a.Tenant, a.User+".session")
}

// keep runs one account's connections until ctx ends, reconnecting after a
// failure. dial runs one connection.
func (l *Live) keep(ctx context.Context, a engine.Account, dial func(ctx context.Context) error) {
	pause := time.Second
	for ctx.Err() == nil {
		began := time.Now()
		err := dial(ctx)
		if ctx.Err() != nil {
			return
		}
		l.log().Warn("connection ended", "account", a.String(), "err", err)
		if time.Since(began) > time.Minute {
			pause = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, 2*time.Minute)
	}
}

// Run keeps the accounts' connections until ctx ends.
func (l *Live) Run(ctx context.Context, accounts []engine.Account) error {
	for _, a := range accounts {
		if err := os.MkdirAll(filepath.Dir(l.SessionPath(a)), 0o700); err != nil {
			return err
		}
	}
	var wg sync.WaitGroup
	for _, a := range accounts {
		handler := l.Updates(a)
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.keep(ctx, a, func(ctx context.Context) error {
				opts := telegram.Options{SessionStorage: &session.FileStorage{Path: l.SessionPath(a)}, UpdateHandler: handler}
				client := telegram.NewClient(l.AppID, l.AppHash, opts)
				return client.Run(ctx, func(ctx context.Context) error {
					return l.Serve(ctx, a, liveConn{client})
				})
			})
		}()
	}
	wg.Wait()
	return ctx.Err()
}
