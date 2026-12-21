package gotd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

const (
	// endedAgain is how long a login that Telegram ended is taken as ended
	// before it is tried once more: a ban can be lifted.
	endedAgain = time.Hour
	// sourceLook is how often a borrowed authorization is read to see whether
	// its app has signed in again.
	sourceLook = 5 * time.Second
)

// endedState is what is known of a login that Telegram ended.
type endedState struct {
	err *engine.LoginEnded
	n   int       // how often Telegram has said so
	due time.Time // when to try again
}

// authLost is Telegram's word for an authorization that is gone, if err says
// so. A login that only lacks its password is not lost.
func authLost(err error) (reason string, ok bool) {
	rpc, is := tgerr.As(err)
	switch {
	case !is || rpc.Type == "SESSION_PASSWORD_NEEDED":
		return "", false
	case telegram.IsAuthLost(err) || rpc.Code == 401:
		return rpc.Type, true
	}
	return "", false
}

// statusOf asks who is signed in on a connection. Without an authorization it
// also says why, in Telegram's words, if it did.
func statusOf(ctx context.Context, c Conn) (st *auth.Status, reason string, err error) {
	st, err = c.Status(ctx)
	if err == nil {
		return st, "", nil
	}
	if reason, ok := authLost(err); ok || auth.IsUnauthorized(err) {
		return &auth.Status{}, reason, nil
	}
	return nil, "", err
}

// source says where the account's authorization comes from.
func (l *Live) source(a engine.Account) string {
	if src, ok := l.Sources[a]; ok {
		if src.TData != "" {
			return engine.DesktopLogin
		}
		return engine.StringLogin
	}
	if _, err := os.Stat(l.SessionPath(a) + ".imported"); err == nil {
		return engine.ImportedLogin
	}
	return engine.OwnLogin
}

// vague reports whether a reason says only that the authorization is gone.
func vague(reason string) bool {
	return reason == "" || reason == "AUTH_KEY_UNREGISTERED" || reason == "AUTH_KEY_INVALID"
}

// ended notes that Telegram does not accept the account's authorization, and
// tells the owner the first time. A reason that says more is not replaced by
// one that says less: a later connection often gets only the general one.
func (l *Live) ended(ctx context.Context, a engine.Account, reason string) *engine.LoginEnded {
	if vague(reason) {
		if _, known, err := l.Store.Identities().Get(context.WithoutCancel(ctx), a); err == nil && !known && l.source(a) == engine.OwnLogin {
			reason = engine.NeverSignedIn
		} else if reason == "" {
			reason = "AUTH_KEY_UNREGISTERED"
		}
	}
	e := &engine.LoginEnded{Account: a, Reason: reason, Since: l.now().UTC(), Source: l.source(a), ConfigArg: l.ConfigArg}
	s := l.account(a, true)
	s.mu.Lock()
	first := s.ended.err == nil
	if !first && (vague(reason) || s.ended.err.Reason == reason) {
		e = s.ended.err
	}
	s.ended = endedState{err: e, n: s.ended.n + 1, due: l.now().Add(endedAgain)}
	s.login = nil // whoever signs in again waits for the next connection
	s.mu.Unlock()
	s.woke()
	if first && reason != engine.NeverSignedIn && l.OnEnded != nil {
		l.OnEnded(e)
	}
	return e
}

// Ended is why the account's login ended, or nil.
func (l *Live) Ended(a engine.Account) *engine.LoginEnded {
	s := l.account(a, false)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended.err
}

// stands returns the ended login of an account that is not worth another try
// now, and how often it has ended.
func (l *Live) stands(a engine.Account) (*engine.LoginEnded, int) {
	s := l.account(a, true)
	s.mu.Lock()
	e, n, key, looked := s.ended.err, s.ended.n, s.key, s.looked
	due := !l.now().Before(s.ended.due)
	look := e != nil && time.Since(looked) >= sourceLook
	if look {
		s.looked = time.Now()
	}
	s.mu.Unlock()
	if e == nil || due {
		return nil, n
	}
	if src, borrowed := l.Sources[a]; borrowed && look {
		if data, err := src.Data(); err == nil && !bytes.Equal(data.AuthKeyID, key) {
			s.mu.Lock()
			s.ended.err = nil // it has a new login
			s.mu.Unlock()
			return nil, n
		}
	}
	return e, n
}

// again returns the ended login if Telegram has said so once more since n.
func (s *liveAccount) again(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended.err != nil && s.ended.n != n {
		return s.ended.err
	}
	return nil
}

// noteEnd looks at how a connection ended, for what Telegram says before the
// account is served, and reports whether its login is over.
func (l *Live) noteEnd(ctx context.Context, a engine.Account, err error) bool {
	var known *engine.LoginEnded
	if errors.As(err, &known) {
		return true
	}
	reason, lost := authLost(err)
	if lost && !l.isBot(a) {
		_ = l.ended(ctx, a, reason)
	}
	return lost
}
