package gotd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/notify"
	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/i-Naji/gramux/internal/usage"
)

// Conn is one connection of an account to Telegram: what Serve needs from
// gotd's client.
type Conn interface {
	API() *tg.Client
	Status(ctx context.Context) (*auth.Status, error)
	QR() qrlogin.QR
	Auth() *auth.Client // for a login by phone number
	Password(ctx context.Context, password string) (*tg.AuthAuthorization, error)
	// Bot signs a bot in with its token.
	Bot(ctx context.Context, token string) (*tg.AuthAuthorization, error)
	// Keep says that the connection is the account's: what it has stored of
	// its authorization, which waited for this, goes to the account's session.
	Keep(ctx context.Context) error
	// Drop ends a login that this connection made and that is not kept. The
	// account's session stays as it was.
	Drop(ctx context.Context) error
}

// Live keeps one connection per account and makes an account available to
// the engine while it is signed in. It implements engine.Login.
type Live struct {
	// OnUpdate is called for each batch of updates an account applies, and
	// OnCall for each request to Telegram that was answered, with the type
	// of the request, never its content. Either may be nil.
	OnUpdate func(a engine.Account)
	OnCall   func(a engine.Account, method string, flood bool)
	// OnEnded is called once when Telegram ends an account's login, until the
	// account is signed in again. It must not block. It may be nil.
	OnEnded func(e *engine.LoginEnded)
	// ConfigArg goes with the commands that the owner is told to run.
	ConfigArg string

	AppID   int
	AppHash string
	// Dir holds one session file per account. A session file is the
	// account's authorization: it is written with mode 0600 and must not
	// leave the host.
	Dir   string
	Store *state.Store
	// Chats keeps each account's chat list. Nil leaves it out.
	Chats  *chats.Store
	Engine *Engine
	Now    func() time.Time
	Log    *slog.Logger
	// PageSize is the history page asked of Telegram; 0 means 100.
	PageSize int
	// Limits pace each account's calls; nil means DefaultLimits.
	Limits *Limits
	// Idle, when positive, connects an account only when it is used and
	// disconnects it after this long without use. Zero keeps every account
	// connected.
	Idle time.Duration
	// LightWindows are how long a light account stays connected without a
	// call; zero means DefaultLightWindows. It connects on demand whatever
	// Idle says, so that the authorization it shares is in use twice only
	// while someone works with it.
	LightWindows usage.Windows
	// IdleCheck is how often idleness is checked at least; 0 means 30
	// seconds.
	IdleCheck time.Duration
	// ConnectWait is how long a call waits for its account to connect; 0
	// means 30 seconds.
	ConnectWait time.Duration
	// Sources are the accounts that use an existing authorization in place
	// instead of a session file of their own.
	Sources map[engine.Account]AuthSource

	// Light are the accounts that run functions and nothing else, beside an
	// app that uses the same authorization: see light.go.
	Light map[engine.Account]bool

	// Bots are the bot accounts. A bot stays connected, whatever Idle
	// says, and its owner pairs with it through StartLogin.
	Bots map[engine.Account]BotAccount
	// OnApprovalPress receives presses of approval cards, which the service
	// decides. With an error it did not take one: the next start brings it
	// again.
	OnApprovalPress func(ctx context.Context, a engine.Account, p botstore.Press) error
	// Go starts work that goes on beside the connections: see Client.
	Go Starter
	// BotStore keeps what bot accounts receive. Nil keeps nothing.
	BotStore *botstore.Store
	// LockDir holds one lock per bot token, so that one process on the
	// host receives a bot's updates; empty means the system's temporary
	// directory.
	LockDir string

	mu       sync.Mutex
	accounts map[engine.Account]*liveAccount
}

type liveAccount struct {
	account engine.Account
	hub     *notify.Hub
	scanned chan struct{} // latch: Telegram said the code was accepted
	wake    chan struct{} // latch: someone wants the account connected

	mu     sync.Mutex
	ended  endedState
	key    []byte    // the key of the borrowed authorization used last
	looked time.Time // when that was last compared with its source
	// refused is why the last connection was not the account's, for those who
	// want the account. A login that was refused is told once: the next one
	// may be someone else's.
	refused     error
	refusedOnce bool
	login       *Login      // set while a connection is up
	updates     *Updates    // set while the account is signed in
	early       *botStartup // bot updates waiting for the first checkpoint
	bot         *botState
	pair        *pairing
	signOut     func(context.Context) error // set while the account is signed in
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
		s = &liveAccount{account: a, scanned: make(chan struct{}, 1), wake: make(chan struct{}, 1), hub: l.Engine.Hub}
		l.accounts[a] = s
	}
	return s
}

// Updates watches for login scans and holds bot pushes until the account
// is verified. gotd can subscribe before it calls Serve.
func (l *Live) Updates(a engine.Account) telegram.UpdateHandler {
	s := l.account(a, true)
	if l.isBot(a) {
		s.bufferBot()
	}
	return contained(l.log(), telegram.UpdateHandlerFunc(func(ctx context.Context, u tg.UpdatesClass) error {
		if hasLoginToken(u) {
			select {
			case s.scanned <- struct{}{}:
			default:
			}
		}
		if l.isBot(a) {
			l.pairFrom(ctx, a, u)
		}
		s.mu.Lock()
		loop, early := s.updates, s.early
		s.mu.Unlock()
		if early != nil {
			return early.push(ctx, u)
		}
		if loop == nil {
			return nil
		}
		return loop.Handle(ctx, u)
	}))
}

// contained turns a panic in an update handler, which gotd calls on its own
// goroutines, into the handler's error.
func contained(log *slog.Logger, next telegram.UpdateHandler) telegram.UpdateHandler {
	return telegram.UpdateHandlerFunc(func(ctx context.Context, u tg.UpdatesClass) error {
		return recovery.Do(log, "update", func() error { return next.Handle(ctx, u) })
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

// Serve runs the account on one connection until the connection or ctx
// ends. It waits for the owner to sign in if needed, then starts the update
// loop and makes the account available to the engine. On return the account
// is unavailable again. gotd calls it on a goroutine of its own, so a panic
// is caught here and ends the connection as an error does.
func (l *Live) Serve(ctx context.Context, a engine.Account, c Conn) error {
	serve := l.serveUser
	if l.isBot(a) {
		serve = l.serveBot
	}
	err := recovery.Do(l.log(), "connection of "+a.String(), func() error { return serve(ctx, a, c) })
	if errors.Is(err, recovery.ErrPanic) {
		l.Engine.Remove(a)
		s := l.account(a, true)
		s.mu.Lock()
		s.updates, s.bot = nil, nil
		s.mu.Unlock()
	}
	return err
}

// refuse notes that an account's connection is another user's. Any other
// fault may be over the next time, so it is not kept.
func (s *liveAccount) refuse(err error, login bool) {
	var other *engine.OtherUser
	if !errors.As(err, &other) {
		return
	}
	s.mu.Lock()
	s.refused, s.refusedOnce = err, login
	s.mu.Unlock()
	s.woke()
}

// woke tells the calls that wait on the account that something changed.
func (s *liveAccount) woke() { s.hub.Notify(ConnectKey(s.account)) }

// retry forgets a refusal as a new connection begins. One of a login that
// nobody was told of stays until it is told, or the right user is connected.
func (s *liveAccount) retry(settled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if settled || !s.refusedOnce {
		s.refused, s.refusedOnce = nil, false
	}
	if settled {
		s.ended = endedState{n: s.ended.n}
	}
}

// refusal is why the account is refused, if it is.
func (s *liveAccount) refusal() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.refused
	if s.refusedOnce {
		s.refused, s.refusedOnce = nil, false
	}
	return err
}

// admit lets a connection go on only as the Telegram user that the account
// has always been. Nothing else may use the connection before.
func (l *Live) admit(ctx context.Context, a engine.Account, c Conn, user *tg.User) error {
	kind := identity.User
	if user.Bot {
		kind = identity.Bot
	}
	if err := l.Store.Identities().Settle(ctx, a, user.ID, kind, l.now()); err != nil {
		return err
	}
	if err := c.Keep(ctx); err != nil {
		return err
	}
	l.account(a, true).retry(true)
	return nil
}

// drop ends a login that was refused.
func (l *Live) drop(ctx context.Context, a engine.Account, c Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := c.Drop(ctx); err != nil {
		l.log().Warn("a refused login could not be signed out; end it in Telegram under Settings, Devices", "account", a.String(), "err", err)
	}
}

func (l *Live) serveUser(ctx context.Context, a engine.Account, c Conn) error {
	s := l.account(a, true)
	s.retry(false)
	st, reason, err := statusOf(ctx, c)
	if err != nil {
		return classify(err)
	}
	authorized, refused := make(chan *tg.User, 1), make(chan error, 1)
	var checking sync.Mutex // held while it is settled who signed in
	login := &Login{
		QR: c.QR(), Auth: c.Auth(), CheckPassword: c.Password, Now: l.Now,
		Check: func(ctx context.Context, u *tg.User) error {
			checking.Lock()
			defer checking.Unlock()
			// Telegram has signed the user in. Neither the request that
			// asked, nor the end of this connection, leaves that half done.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			err := l.admit(ctx, a, c, u)
			if err == nil {
				l.markOwn(ctx, a)
			} else {
				s.refuse(err, true)
				l.drop(ctx, a, c)
				select {
				case refused <- err:
				default:
				}
			}
			return err
		},
		OnAuthorized: func(u *tg.User) { authorized <- u },
	}
	user, light := st.User, l.Light[a]
	if light && !st.Authorized {
		// Only the app the authorization belongs to can sign in again.
		return l.ended(ctx, a, reason)
	}
	if st.Authorized {
		if user == nil {
			return errors.New("gotd: Telegram did not say who is signed in")
		}
		if err := l.admit(ctx, a, c, user); err != nil {
			s.refuse(err, false)
			return err
		}
		login.st = engine.LoginState{State: engine.LoginDone}
	} else {
		user = nil
		_ = l.ended(ctx, a, reason)
		// A notice left over from an earlier connection is not for this one.
		select {
		case <-s.scanned:
		default:
		}
	}
	s.mu.Lock()
	s.login = login
	s.mu.Unlock()
	s.woke()
	defer func() {
		s.mu.Lock()
		s.login = nil
		s.mu.Unlock()
		s.woke()
	}()

	for user == nil {
		select {
		case <-ctx.Done():
			// A login that is being refused puts the account's session in
			// order. The next connection reads it after that.
			checking.Lock()
			defer checking.Unlock()
			return ctx.Err()
		case <-s.scanned:
			if err := login.Accepted(ctx); err != nil {
				l.log().Warn("login not completed", "account", a.String(), "err", err)
			}
		case err := <-refused:
			return err
		case user = <-authorized:
		}
	}

	size := l.PageSize
	if size <= 0 {
		size = 100
	}
	// Every call of the account passes its guard. Once Telegram says the
	// authorization is gone (the owner ended this session elsewhere, or the
	// key is in use twice), the connection ends, so the account reads as
	// not connected and can be signed in again.
	limits := DefaultLimits()
	if l.Limits != nil {
		limits = *l.Limits
	}
	calls := NewCalls(limits)
	revoked := make(chan error, 1)
	calls.OnAuthLost(func(err error) {
		select {
		case revoked <- err:
		default:
		}
	})
	defer calls.Start(ctx)()
	s.mu.Lock()
	s.signOut = l.signOutOf(a, c.API(), func(err error) {
		select {
		case revoked <- err:
		default:
		}
	})
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.signOut = nil
		s.mu.Unlock()
	}()
	client := &Client{Account: a, UserID: user.ID, Store: l.Store, PageSize: size, Chats: l.Chats, Light: light, Log: l.log(), Go: l.Go}
	if l.OnUpdate != nil {
		client.Beat = func() { l.OnUpdate(a) }
	}
	client.Connect(l.observed(a, calls.Wrap(c.API().Invoker())))
	if !light {
		client.Changes = l.Engine.ChangeLog(a)
	}
	// The account can then address its own chat without looking it up.
	if err := client.remember(ctx, index([]tg.UserClass{user}, nil)); err != nil {
		return err
	}
	if light {
		l.Engine.Add(client)
		defer l.Engine.Remove(a)
		l.log().Info("account connected, functions only", "account", a.String())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case lost := <-revoked:
			return l.lost(ctx, a, lost)
		}
	}
	loop, err := client.StartUpdates(ctx, RunOptions{})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.updates = loop
	s.mu.Unlock()
	l.Engine.Add(client)
	l.log().Info("account connected", "account", a.String())

	ended := make(chan error, 1)
	go func() { ended <- loop.Wait() }()
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case lost := <-revoked:
		err = l.lost(ctx, a, lost)
	case err = <-ended:
		if err == nil {
			err = errors.New("gotd: the update loop ended")
		}
	}
	l.Engine.Remove(a)
	s.mu.Lock()
	s.updates = nil
	s.mu.Unlock()
	if stopErr := loop.Stop(); stopErr != nil && !errors.Is(stopErr, context.Canceled) {
		// Not a clean stop: the next start marks every source unverified.
		l.log().Warn("update loop stopped with an error", "account", a.String(), "err", stopErr)
	}
	return err
}

// lost is the end of a connection whose authorization Telegram ended.
func (l *Live) lost(ctx context.Context, a engine.Account, err error) error {
	reason, _ := authLost(err)
	return l.ended(ctx, a, reason)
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

// wakeUp asks for the account's connection and waits up to ConnectWait for
// its login to be at hand. Login calls count as use.
func (l *Live) wakeUp(ctx context.Context, a engine.Account) (*Login, error) {
	if l.onDemand(a) {
		l.Engine.Usage.Use(ctx, a)
	}
	seen, stop := l.Engine.Hub.Subscribe(ConnectKey(a))
	defer stop()
	login, err := l.session(a)
	if err != nil {
		return nil, err
	}
	s := l.account(a, true)
	if err := s.refusal(); err != nil {
		l.signal(a)
		return nil, err
	}
	if login != nil || !l.onDemand(a) {
		return login, nil
	}
	// A light account is signed in elsewhere, so there is no login to wait for.
	e, n := l.stands(a)
	if e != nil && l.Light[a] {
		return nil, e
	}
	l.signal(a)
	deadline := time.Now().Add(l.connectWait())
	for login == nil && time.Now().Before(deadline) {
		if err := s.refusal(); err != nil {
			return nil, err
		}
		if err := s.again(n); err != nil && l.Light[a] {
			return nil, err
		}
		var werr error
		if seen, werr = l.Engine.Hub.Wait(ctx, ConnectKey(a), seen, time.Until(deadline)); werr != nil {
			return nil, werr
		}
		if login, err = l.session(a); err != nil {
			return nil, err
		}
	}
	return login, nil
}

// StartLogin implements engine.Login.
func (l *Live) StartLogin(ctx context.Context, a engine.Account) (engine.LoginState, error) {
	if l.isBot(a) {
		return l.botLogin(ctx, a, true)
	}
	if src, ok := l.Sources[a]; ok {
		return engine.LoginState{}, fmt.Errorf("%w: %s uses %s in place; it is not signed in here", engine.ErrRejected, a, src.Describe())
	}
	login, err := l.wakeUp(ctx, a)
	if err != nil || login == nil {
		return connecting, err
	}
	st, err := login.Start(ctx)
	if err != nil {
		_ = l.account(a, true).refusal() // told now
	}
	return st, err
}

// LoginStatus implements engine.Login.
func (l *Live) LoginStatus(ctx context.Context, a engine.Account) (engine.LoginState, error) {
	if l.isBot(a) {
		return l.botLogin(ctx, a, false)
	}
	login, err := l.wakeUp(ctx, a)
	var ended *engine.LoginEnded
	if errors.As(err, &ended) {
		return engine.LoginState{State: engine.LoginFailed, Reason: ended.Message() + ". " + ended.Advice()}, nil
	}
	if err != nil || login == nil {
		return connecting, err
	}
	return login.Status(), nil
}

// SubmitPassword implements engine.Login.
func (l *Live) SubmitPassword(ctx context.Context, a engine.Account, password string) (engine.LoginState, error) {
	if l.isBot(a) {
		return engine.LoginState{}, fmt.Errorf("%w: a bot has no password", engine.ErrRejected)
	}
	login, err := l.wakeUp(ctx, a)
	if err != nil {
		return connecting, err
	}
	if login == nil {
		return connecting, fmt.Errorf("%w: no password is expected", engine.ErrRejected)
	}
	st, err := login.Password(ctx, password)
	if err != nil {
		_ = l.account(a, true).refusal() // told now
	}
	return st, err
}

// Everything below talks to Telegram. It is written from gotd's source at
// the pinned revision and has not been run: connecting an account is a
// separately requested smoke test.

type liveConn struct {
	c       *telegram.Client
	session *heldSession
}

func (c liveConn) API() *tg.Client    { return c.c.API() }
func (c liveConn) QR() qrlogin.QR     { return c.c.QR() }
func (c liveConn) Auth() *auth.Client { return c.c.Auth() }
func (c liveConn) Status(ctx context.Context) (*auth.Status, error) {
	// Not Auth().Status, which leaves out why there is no authorization.
	me, err := c.c.Self(ctx)
	if err != nil {
		return nil, err
	}
	return &auth.Status{Authorized: true, User: me}, nil
}
func (c liveConn) Password(ctx context.Context, password string) (*tg.AuthAuthorization, error) {
	return c.c.Auth().Password(ctx, password)
}
func (c liveConn) Bot(ctx context.Context, token string) (*tg.AuthAuthorization, error) {
	return c.c.Auth().Bot(ctx, token)
}

func (c liveConn) Keep(ctx context.Context) error { return c.session.keep(ctx) }

func (c liveConn) Drop(ctx context.Context) error {
	_, err := c.c.LogOut(ctx)
	if err != nil {
		// The login may have used the key of the stored session, which was
		// signed in as nobody. If Telegram still has the wrong user on it,
		// every later connection would be refused: it needs a new key.
		return errors.Join(err, c.session.own.StoreSession(ctx, nil))
	}
	return nil
}

// SessionPath is where the account's session file lives.
func (l *Live) SessionPath(a engine.Account) string {
	return filepath.Join(l.Dir, a.Tenant, a.User+".session")
}

func (l *Live) connectWait() time.Duration {
	if l.ConnectWait > 0 {
		return l.ConnectWait
	}
	return 30 * time.Second
}

func (l *Live) signal(a engine.Account) {
	s := l.account(a, true)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Demand connects an account that is used while it has no connection, and
// waits for it to be usable. It is the engine's Demand. For an account that
// is not connected on demand it only says why there is no connection.
func (l *Live) Demand(ctx context.Context, a engine.Account) error {
	state := l.account(a, false)
	if state == nil {
		return fmt.Errorf("%w: %s is not an account of this instance", engine.ErrNotFound, a)
	}
	if !l.onDemand(a) {
		state.mu.Lock()
		defer state.mu.Unlock()
		switch {
		case state.refused != nil:
			return state.refused
		case state.ended.err != nil:
			return state.ended.err
		}
		return fmt.Errorf("%w: %s has no live client", engine.ErrNotAuthorized, a)
	}
	e, n := l.stands(a)
	if e != nil {
		return e
	}
	seen, stop := l.Engine.Hub.Subscribe(ConnectKey(a))
	defer stop()
	l.signal(a)
	deadline := time.Now().Add(l.connectWait())
	for !l.Engine.Connected(a) {
		state.mu.Lock()
		refused := state.refused
		state.mu.Unlock()
		if refused != nil {
			return refused
		}
		if err := state.again(n); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s did not connect within %v", engine.ErrNotAuthorized, a, l.connectWait())
		}
		var werr error
		if seen, werr = l.Engine.Hub.Wait(ctx, ConnectKey(a), seen, time.Until(deadline)); werr != nil {
			return werr
		}
	}
	return nil
}

// busy reports whether the account's connection is needed although nothing
// uses the account: a login waiting for its scan or password.
func (l *Live) busy(a engine.Account) bool {
	login, _ := l.session(a)
	if login == nil {
		return false
	}
	st := login.Status().State
	return st == engine.LoginScan || st == engine.LoginCode || st == engine.LoginPassword
}

// Keep runs one account's connections until ctx ends. dial runs one
// connection until its context ends. With Idle set, a connection is made
// only when the account is wanted and ends after Idle without use; it ends
// cleanly, so the next one resumes from the saved update position. Without
// Idle the account stays connected, reconnecting after a failure.
func (l *Live) Keep(ctx context.Context, a engine.Account, dial func(ctx context.Context) error) {
	s := l.account(a, true)
	pause := time.Second
	for ctx.Err() == nil {
		// A signal can be left over from a call that found the account on its
		// way up, so each one only means to look again.
		for l.onDemand(a) && !l.wanted(a) {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
		}
		conn, cancel := context.WithCancel(ctx)
		idled := make(chan struct{})
		if l.onDemand(a) {
			if !l.Light[a] {
				l.Engine.Usage.Use(ctx, a)
			}
			go func() {
				if recovery.Do(l.log(), "idle watch", func() error {
					l.watchIdle(conn, a, func() { close(idled); cancel() })
					return nil
				}) != nil {
					cancel() // nothing else would end the connection: make it again
				}
			}()
		}
		began := time.Now()
		err := recovery.Do(l.log(), "connection of "+a.String(), func() error { return dial(conn) })
		cancel()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-idled:
			l.log().Info("account disconnected: no one uses it", "account", a.String())
			pause = time.Second
			continue
		default:
		}
		l.log().Warn("connection ended", "account", a.String(), "err", err)
		if l.noteEnd(ctx, a, err) && l.Light[a] {
			// Another connection would get the same answer. Who asks again
			// after a while, or with a new login, wakes it. A signal can be left
			// over from before.
			for e, _ := l.stands(a); e != nil; e, _ = l.stands(a) {
				select {
				case <-ctx.Done():
					return
				case <-s.wake:
				}
			}
			pause = time.Second
			continue
		}
		if time.Since(began) > time.Minute {
			pause = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		if pause *= 2; pause > 2*time.Minute {
			pause = 2 * time.Minute
		}
	}
}

func (l *Live) watchIdle(ctx context.Context, a engine.Account, idle func()) {
	every := l.IdleCheck
	if every <= 0 {
		every = 30 * time.Second
	}
	// The account is not given up before it had time to connect for the
	// call that asked for it.
	for wait := every; ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if !l.busy(a) && !l.wanted(a) {
			idle()
			return
		}
		left := time.Until(l.Engine.Usage.Until(a, l.windows(a)))
		wait = min(every, max(left, 5*time.Millisecond))
		if l.Light[a] {
			wait = min(wait, 5*time.Second) // a session can close at any time
		}
	}
}

// DefaultLightWindows are how long a light account stays connected.
var DefaultLightWindows = usage.Windows{Plain: time.Minute, Open: 5 * time.Minute, Closed: 20 * time.Second}

func (l *Live) windows(a engine.Account) usage.Windows {
	switch {
	case !l.Light[a]:
		return usage.Windows{Plain: l.Idle, Open: l.Idle, Closed: l.Idle}
	case l.LightWindows != usage.Windows{}:
		return l.LightWindows
	}
	return DefaultLightWindows
}

// onDemand reports whether an account is connected only while it is used.
func (l *Live) onDemand(a engine.Account) bool { return !l.isBot(a) && (l.Idle > 0 || l.Light[a]) }

// wanted reports whether an account's connection is worth keeping now.
func (l *Live) wanted(a engine.Account) bool {
	return l.Engine.Usage.Until(a, l.windows(a)).After(time.Now())
}

// storage is where a connection keeps the account's authorization: its own
// session file, or a source used in place.
func (l *Live) storage(ctx context.Context, a engine.Account) (session.Storage, error) {
	if src, ok := l.Sources[a]; ok {
		data, err := src.Data()
		if err != nil {
			err = fmt.Errorf("%w: %w", engine.ErrNotAuthorized, err)
			s := l.account(a, true)
			s.mu.Lock()
			s.refused = err // until a connection gets further than this
			s.mu.Unlock()
			s.woke()
			return nil, err
		}
		s := l.account(a, true)
		s.mu.Lock()
		s.key = data.AuthKeyID
		s.mu.Unlock()
		return memory(ctx, data)
	}
	return &sessionFile{file: session.FileStorage{Path: l.SessionPath(a)}}, nil
}

// Register makes accounts known before any of them connects, so a call
// that comes first can ask for its connection.
func (l *Live) Register(accounts ...engine.Account) {
	for _, a := range accounts {
		l.account(a, true)
	}
}

// Run keeps the accounts' connections until ctx ends.
func (l *Live) Run(ctx context.Context, accounts []engine.Account) error {
	l.Register(accounts...)
	for _, a := range accounts {
		if err := private.MkdirAll(filepath.Dir(l.SessionPath(a))); err != nil {
			return err
		}
	}
	var wg sync.WaitGroup
	for _, a := range accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Keep(ctx, a, func(ctx context.Context) error {
				if l.isBot(a) {
					release, err := l.lockBot(a)
					if err != nil {
						return err
					}
					defer release()
					// Run can fail before Serve takes the queue.
					defer l.account(a, true).clearBuffer()
				}
				storage, err := l.storage(ctx, a)
				if err != nil {
					return err
				}
				held := &heldSession{own: storage}
				opts := telegram.Options{SessionStorage: held, UpdateHandler: l.Updates(a)}
				if l.Light[a] {
					opts.UpdateHandler, opts.NoUpdates = nil, true
				}
				client := telegram.NewClient(l.AppID, l.AppHash, opts)
				return client.Run(ctx, func(ctx context.Context) error {
					return l.Serve(ctx, a, liveConn{client, held})
				})
			})
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// observed tells OnCall of each request that goes through next.
func (l *Live) observed(a engine.Account, next tg.Invoker) tg.Invoker {
	if l.OnCall == nil {
		return next
	}
	return telegram.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		err := next.Invoke(ctx, input, output)
		l.OnCall(a, strings.TrimPrefix(fmt.Sprintf("%T", input), "*tg."), err != nil && tgerr.Is(err, "FLOOD_WAIT", "PEER_FLOOD"))
		return err
	})
}

// ChatListState says in a word where the account's chat list stands.
func (l *Live) ChatListState(ctx context.Context, a engine.Account) string {
	l.Engine.mu.RLock()
	c := l.Engine.clients[a]
	l.Engine.mu.RUnlock()
	if c == nil || l.Chats == nil {
		return ""
	}
	st, err := l.Chats.Status(ctx, c.UserID)
	switch {
	case err != nil:
		return "unknown"
	case st.Loading:
		return "loading"
	case !st.Loaded:
		return "not_loaded"
	case st.Stale:
		return "stale"
	}
	return "ready"
}
