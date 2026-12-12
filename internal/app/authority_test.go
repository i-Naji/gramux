package app_test

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

// accesses is the authority of a test world: what each credential may do
// now.
type accesses struct {
	mu    sync.Mutex
	known map[string]app.Grant
	asked int
	// after, when set, runs before each answer of Current with the number of
	// the question.
	after func(asked int)
	// failing is how many questions from now the one is that fails with fault.
	failing int
	fault   error
}

// fail makes the n-th question from now on fail, once.
func (a *accesses) fail(n int, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failing, a.fault = n, err
}

func (a *accesses) Authenticate(string) (app.Principal, error) {
	return app.Principal{}, errors.New("the tests of this package have no tokens")
}

func (a *accesses) Current(_ context.Context, tenant, credential string) (app.Grant, error) {
	a.mu.Lock()
	a.asked++
	n, after := a.asked, a.after
	a.mu.Unlock()
	if after != nil {
		after(n)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failing > 0 {
		if a.failing--; a.failing == 0 {
			return app.Grant{}, a.fault
		}
	}
	g, ok := a.known[credential]
	switch {
	case !ok || g.Tenant != tenant:
		return app.Grant{}, app.ErrUnknownToken
	case !g.Expires.IsZero() && !time.Now().Before(g.Expires):
		return app.Grant{}, &app.ExpiredError{At: g.Expires}
	}
	return g, nil
}

func (a *accesses) set(credential string, g app.Grant) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.known == nil {
		a.known = map[string]app.Grant{}
	}
	a.known[credential] = g
}

func (a *accesses) revoke(credential string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.known, credential)
}

// login is a request with a token that has this grant from now on.
func (w *world) login(token string, g app.Grant) context.Context {
	w.auth.set("t:"+token, g)
	return app.WithPrincipal(ctx, app.Principal{Tenant: g.Tenant, Access: g.Name, Credential: "t:" + token, Expires: g.Expires, Grant: g})
}

// as is a request of an access that has this grant and a token of its own.
func (w *world) as(g app.Grant) context.Context { return w.login(app.GrantDigest(g), g) }
