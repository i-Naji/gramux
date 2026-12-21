package gotd

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/private"
)

// OwnMark ends the name of the file, beside an account's session, that says
// which login Gramux made itself.
const OwnMark = ".own"

// keyOf names the authorization in the account's session file.
func (l *Live) keyOf(ctx context.Context, a engine.Account) (string, error) {
	data, err := (&session.Loader{Storage: &session.FileStorage{Path: l.SessionPath(a)}}).Load(ctx)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(data.AuthKeyID), nil
}

// markOwn notes that the account's login was made here.
func (l *Live) markOwn(ctx context.Context, a engine.Account) {
	key, err := l.keyOf(ctx, a)
	if err == nil {
		err = private.Write(l.SessionPath(a)+OwnMark, []byte(key+"\n"))
	}
	if err != nil {
		l.log().Warn("the login works, but Gramux cannot note that it made it, so it will not sign it out", "account", a.String(), "err", err)
	}
}

// madeHere reports whether the account's login is one that Gramux made. A
// session that was put in its place since is another one.
func (l *Live) madeHere(ctx context.Context, a engine.Account) bool {
	mark, err := os.ReadFile(l.SessionPath(a) + OwnMark)
	if err != nil {
		return false
	}
	key, err := l.keyOf(ctx, a)
	return err == nil && key != "" && strings.TrimSpace(string(mark)) == key
}

// SignOut implements engine.SignOuter. It ends only a login that Gramux made:
// a borrowed or imported one is also that of the app it came from.
func (l *Live) SignOut(ctx context.Context, a engine.Account) error {
	const byHand = "end it in Telegram under Settings, Devices"
	if l.isBot(a) {
		return fmt.Errorf("%w: a bot's login ends when @BotFather revokes its token", engine.ErrRejected)
	}
	if src, ok := l.Sources[a]; ok {
		return fmt.Errorf("%w: %s uses %s in place, and signing out would end that app's login too; %s if you want that", engine.ErrRejected, a, src.Describe(), byHand)
	}
	if l.source(a) == engine.ImportedLogin {
		return fmt.Errorf("%w: the login of %s was imported, and signing out would end it for the app it came from too; %s if you want that", engine.ErrRejected, a, byHand)
	}
	if e, _ := l.stands(a); e != nil {
		return e
	}
	if !l.madeHere(ctx, a) {
		return fmt.Errorf("%w: Gramux has no note that it made the login of %s itself, so it does not sign it out; %s", engine.ErrRejected, a, byHand)
	}
	s := l.account(a, true)
	out := func() func(context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.signOut
	}
	do := out()
	if do == nil && l.onDemand(a) {
		l.Engine.Usage.Use(ctx, a) // or an account idle for long is not connected
		if err := l.Demand(ctx, a); err != nil {
			return err
		}
		do = out()
	}
	if do == nil {
		return fmt.Errorf("%w: %s is not connected", engine.ErrNotAuthorized, a)
	}
	return do(ctx)
}

// errSignedOut ends the connection of an account that was signed out here. To
// what still runs on it, the authorization is gone.
var errSignedOut = tgerr.New(401, engine.SignedOut)

// signOutOf ends the authorization of a connection and then the connection.
// The session stays if Telegram did not answer, so that it can be tried again.
func (l *Live) signOutOf(a engine.Account, api *tg.Client, over func(error)) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := api.AuthLogOut(ctx)
		if _, gone := authLost(err); err != nil && !gone {
			return fmt.Errorf("Telegram did not confirm that %s is signed out: %w", a, classify(err))
		}
		// The owner did this, so nobody has to tell them.
		s := l.account(a, true)
		s.mu.Lock()
		s.ended = endedState{err: &engine.LoginEnded{Account: a, Reason: engine.SignedOut, Since: l.now().UTC(), Source: engine.OwnLogin, ConfigArg: l.ConfigArg},
			n: s.ended.n + 1, due: l.now().Add(endedAgain)}
		s.login = nil
		s.mu.Unlock()
		s.woke()
		if err := os.Remove(l.SessionPath(a) + OwnMark); err != nil && !errors.Is(err, os.ErrNotExist) {
			l.log().Warn("the note of a login that is over stays", "account", a.String(), "err", err)
		}
		over(errSignedOut)
		return nil
	}
}
