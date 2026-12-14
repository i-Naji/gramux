package oauth_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
)

var ctx = context.Background()

// approve registers a client, has the owner give it an access, and returns
// the request that exchanges its code.
func (w *world) approve(t *testing.T, name string) url.Values {
	t.Helper()
	client := w.register(t)
	req := w.authorize(t, client)
	if st, err := w.choose(req, name); err != nil || st != "approved" {
		t.Fatalf("decide: %s %v", st, err)
	}
	_, redirect := w.status(t, req.ID)
	u, _ := url.Parse(redirect)
	return url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "client_id": {client},
		"redirect_uri": {"https://claude.ai/cb"}, "code_verifier": {verifier}}
}

// held is what a connected client has.
type held struct{ client, access, refresh string }

func (w *world) connect(t *testing.T, name string) held {
	t.Helper()
	form := w.approve(t, name)
	code, tok := w.token(form)
	if code != 200 {
		t.Fatalf("exchange: %d %v", code, tok)
	}
	return held{form.Get("client_id"), tok["access_token"].(string), tok["refresh_token"].(string)}
}

func (h held) renewal() url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {h.refresh}, "client_id": {h.client}}
}

// A client was given one access, with what it allowed then. Anything else
// that comes to bear its name or its token is not what the owner agreed to.
func TestAClientDoesNotInheritARecreatedAccess(t *testing.T) {
	was := access("claude", "1")
	renamed := access("claude-two", "1")
	other := access("claude", "1")
	other.Tenant, other.Grant.Tenant = "T2", "T2"
	for name, now := range map[string][]policy.Principal{
		"made again with the same name": {access("claude", "new"), access("reader", "2")},
		"allowed more":                  {access("claude", "1", policy.ScopeSend)},
		"renamed":                       {renamed},
		"in another tenant":             {other},
		"no longer offered":             {access("reader", "2")},
	} {
		t.Run(name, func(t *testing.T) {
			// Each way to find out ends the family, whichever comes first.
			for how, find := range map[string]func(w *world, h held, credential string) bool{
				"a call": func(w *world, h held, _ string) bool {
					_, err := w.srv.Authenticate(ctx, h.access)
					return err == nil
				},
				"work for later": func(w *world, _ held, credential string) bool {
					_, err := w.srv.Current(ctx, "T", credential)
					return err == nil
				},
				"a refresh": func(w *world, h held, _ string) bool {
					code, _ := w.token(h.renewal())
					return code == 200
				},
			} {
				w := newWorld(t)
				h := w.connect(t, "claude")
				p, err := w.srv.Authenticate(ctx, h.access)
				if err != nil {
					t.Fatal(err)
				}
				if g, err := w.srv.Current(ctx, "T", p.Credential); err != nil || policy.GrantDigest(g) != policy.GrantDigest(was.Grant) {
					t.Fatalf("before the change: %+v %v", g, err)
				}
				w.offer(now...)
				if find(w, h, p.Credential) {
					t.Errorf("%s goes on", how)
				}
				// The old configuration does not bring it back.
				w.offer(was)
				if _, err := w.srv.Authenticate(ctx, h.access); !errors.Is(err, policy.ErrUnknownToken) {
					t.Errorf("after %s its token is good again: %v", how, err)
				}
				if _, err := w.srv.Current(ctx, "T", p.Credential); err == nil {
					t.Errorf("after %s it is current again", how)
				}
				if code, _ := w.token(h.renewal()); code != 400 {
					t.Errorf("after %s it can refresh again: %d", how, code)
				}
			}

			// And a code that was not exchanged yet starts nothing.
			w := newWorld(t)
			form := w.approve(t, "claude")
			w.offer(now...)
			if code, tok := w.token(form); code != 400 || tok["access_token"] != nil {
				t.Errorf("a code: %d %v", code, tok)
			}
			w.offer(was)
			if code, _ := w.token(form); code != 400 {
				t.Errorf("the code works again: %d", code)
			}
		})
	}
}

// The owner agrees to what the button stood for when they were asked. If the
// access was changed since, nobody gets the new one by it, also under the same
// name or with a new order of the accesses.
func TestAButtonGivesOnlyTheAccessItWasMadeFor(t *testing.T) {
	was := access("claude", "1")
	for name, c := range map[string]struct {
		now    []policy.Principal
		stands bool
	}{
		"another order":                 {[]policy.Principal{access("reader", "2"), was}, true},
		"allowed more":                  {[]policy.Principal{access("claude", "1", policy.ScopeSend), access("reader", "2")}, false},
		"made again with the same name": {[]policy.Principal{access("claude", "new"), access("reader", "2")}, false},
		"no longer offered":             {[]policy.Principal{access("reader", "2")}, false},
		"nothing is offered":            {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			client := w.register(t)
			req := w.authorize(t, client)
			w.offer(c.now...)
			st, err := w.choose(req, "claude")
			if c.stands && (err != nil || st != "approved") || !c.stands && !errors.Is(err, app.ErrChoiceGone) {
				t.Fatalf("the press: %q %v", st, err)
			}
			st, redirect := w.status(t, req.ID)
			if !c.stands {
				// The page that waits is told, and the other buttons are over.
				if st != "denied" || !strings.Contains(redirect, "access_denied") {
					t.Errorf("the page: %s %s", st, redirect)
				}
				if _, err := w.choose(req, "reader"); !errors.Is(err, app.ErrChoiceMade) {
					t.Errorf("another button: %v", err)
				}
				return
			}
			u, _ := url.Parse(redirect)
			code, tok := w.token(url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "client_id": {client},
				"redirect_uri": {"https://claude.ai/cb"}, "code_verifier": {verifier}})
			if code != 200 {
				t.Fatalf("exchange: %d %v", code, tok)
			}
			if p, err := w.srv.Authenticate(ctx, tok["access_token"].(string)); err != nil || p.Access != "claude" {
				t.Errorf("principal: %+v %v", p, err)
			}
		})
	}
}

func TestAButtonIsOverWithItsRequest(t *testing.T) {
	w := newWorld(t)
	client := w.register(t)
	req := w.authorize(t, client)
	w.now = w.now.Add(5 * time.Minute)
	if _, err := w.choose(req, "claude"); !errors.Is(err, app.ErrChoiceGone) {
		t.Errorf("a press after five minutes: %v", err)
	}
	w.now = w.now.Add(time.Second)
	w.authorize(t, client) // which clears what is over
	var left int
	if err := w.srv.DB.QueryRow(`SELECT count(*) FROM oauth_choice WHERE request = ?`, req.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d choices left, %v", left, err)
	}
	// Two presses at once give one answer.
	req = w.authorize(t, client)
	var approved atomic.Int32
	var wg sync.WaitGroup
	for _, name := range []string{"claude", "reader", "", "claude", "reader", ""} {
		wg.Go(func() {
			if _, err := w.choose(req, name); err == nil {
				approved.Add(1)
			} else if !errors.Is(err, app.ErrChoiceMade) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := approved.Load(); n != 1 {
		t.Errorf("%d answers counted", n)
	}
}

func TestARefreshedClientIsTheSameClient(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	first, _ := w.srv.Authenticate(ctx, h.access)
	for range 3 {
		code, tok := w.token(h.renewal())
		if code != 200 {
			t.Fatalf("refresh: %d %v", code, tok)
		}
		h.access, h.refresh = tok["access_token"].(string), tok["refresh_token"].(string)
		if p, err := w.srv.Authenticate(ctx, h.access); err != nil || p.Credential != first.Credential {
			t.Fatalf("after a refresh: %+v %v", p, err)
		}
	}
	if two := w.connect(t, "claude"); true {
		if p, _ := w.srv.Authenticate(ctx, two.access); p.Credential == first.Credential || p.Credential == "" {
			t.Errorf("two clients with one access share a credential: %q", p.Credential)
		}
	}
	for _, who := range [][2]string{{"T2", first.Credential}, {"T", "o:"}, {"T", ""}, {"T", first.Credential[2:]}, {"T", "t:1"}} {
		if _, err := w.srv.Current(ctx, who[0], who[1]); err == nil {
			t.Errorf("%q is taken for a client", who)
		}
	}
	// The client is gone for a month: its refresh token ran out.
	w.now = w.now.Add(oauth.RefreshLife)
	if _, err := w.srv.Current(ctx, "T", first.Credential); err == nil {
		t.Error("current after its refresh token ran out")
	}
}

func TestARevokedClientIsNotCurrent(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	p, _ := w.srv.Authenticate(ctx, h.access)
	if found, err := w.srv.Revoke(ctx, h.client); !found || err != nil {
		t.Fatal(found, err)
	}
	if _, err := w.srv.Current(ctx, "T", p.Credential); err == nil {
		t.Error("current after the revocation")
	}
}

// An access that expired can be prolonged, and its clients go on: that
// gives them nothing new.
func TestAnExpiredAccessComesBackWhenItIsProlonged(t *testing.T) {
	w := newWorld(t)
	short := access("claude", "1")
	short.Expires = w.now.Add(10 * time.Minute)
	short.Grant.Expires = short.Expires
	w.offer(short)
	h := w.connect(t, "claude")
	p, err := w.srv.Authenticate(ctx, h.access)
	if err != nil || !p.Expires.Equal(short.Expires) {
		t.Fatalf("a token outlives its access: %+v %v", p, err)
	}
	w.now = w.now.Add(11 * time.Minute)
	var expired *policy.ExpiredError
	if _, err := w.srv.Authenticate(ctx, h.access); !errors.As(err, &expired) {
		t.Errorf("after the access expired: %v", err)
	}
	if _, err := w.srv.Current(ctx, "T", p.Credential); err == nil {
		t.Error("current after the access expired")
	}
	if code, _ := w.token(h.renewal()); code != 400 {
		t.Errorf("a refresh after the access expired: %d", code)
	}
	w.offer(access("claude", "1"))
	if _, err := w.srv.Current(ctx, "T", p.Credential); err != nil {
		t.Error("not current once the access was prolonged")
	}
	if code, _ := w.token(h.renewal()); code != 200 {
		t.Errorf("a refresh once the access was prolonged: %d", code)
	}
}

// Work for a client looks at its family at any moment, also while the client
// changes its refresh token.
func TestAClientIsCurrentWhileItRefreshes(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	p, _ := w.srv.Authenticate(ctx, h.access)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 40 {
			code, tok := w.token(h.renewal())
			if code != 200 {
				t.Errorf("refresh: %d", code)
				return
			}
			h.refresh = tok["refresh_token"].(string)
		}
	}()
	for looks := 0; ; looks++ {
		select {
		case <-done:
			if looks < 40 {
				t.Errorf("only %d looks", looks)
			}
			return
		default:
		}
		if _, err := w.srv.Current(ctx, "T", p.Credential); err != nil {
			t.Fatal("a client that refreshes was taken for a revoked one")
		}
	}
}

// Tokens from before families were kept stand for nothing.
func TestATokenWithoutAFamilyIsRefused(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	if _, err := w.srv.DB.Exec(`UPDATE oauth_token SET family = '', access_credential = '', grant_digest = ''`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.Authenticate(ctx, h.access); !errors.Is(err, policy.ErrUnknownToken) {
		t.Errorf("a call: %v", err)
	}
	if code, _ := w.token(h.renewal()); code != 400 {
		t.Errorf("a refresh: %d", code)
	}
}

// live counts the families whose refresh token works.
func (w *world) live(t *testing.T) (n int) {
	t.Helper()
	if err := w.srv.DB.QueryRow(`SELECT count(DISTINCT family) FROM oauth_token WHERE revoked = 0`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A service that starts looks at every client once, also one that is idle, so
// a configuration that was there for one start has its effect for good.
func TestAStartEndsTheClientsOfAccessesThatChanged(t *testing.T) {
	was := access("claude", "1", policy.ScopeSend, policy.ScopeRead)
	reordered := access("claude", "1", policy.ScopeRead, policy.ScopeSend)
	for name, c := range map[string]struct {
		offers []policy.Principal
		stands bool
	}{
		"nothing changed":        {[]policy.Principal{was, access("reader", "2")}, true},
		"lists in another order": {[]policy.Principal{access("reader", "2"), reordered}, true},
		"another access offered": {[]policy.Principal{access("reader", "2")}, false},
		"a changed access":       {[]policy.Principal{access("claude", "1")}, false},
		"no OAuth any more":      {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.offer(was)
			h := w.connect(t, "claude")
			uncollected := w.approve(t, "claude") // a code that is not exchanged yet
			w.offer(c.offers...)
			if err := w.srv.EndChanged(ctx); err != nil {
				t.Fatal(err)
			}
			w.offer(was)
			if err := w.srv.EndChanged(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := w.srv.Authenticate(ctx, h.access); (err == nil) != c.stands {
				t.Errorf("its token: %v", err)
			}
			if code, _ := w.token(uncollected); (code == 200) != c.stands {
				t.Errorf("a code from before: %d", code)
			}
			if code, _ := w.token(h.renewal()); (code == 200) != c.stands {
				t.Errorf("a refresh: %d", code)
			}
		})
	}
	// One that expired waits to be prolonged.
	w := newWorld(t)
	w.connect(t, "claude")
	short := access("claude", "1")
	short.Expires = w.now.Add(-time.Minute)
	w.offer(short)
	if err := w.srv.EndChanged(ctx); err != nil || w.live(t) != 1 {
		t.Errorf("an expired access: %v, %d clients", err, w.live(t))
	}
	// A start that cannot look says so.
	if _, err := w.srv.DB.Exec(`ALTER TABLE oauth_token RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	if err := w.srv.EndChanged(ctx); err == nil {
		t.Error("a fault went unnoticed")
	}
	if _, err := w.srv.Current(ctx, "T", "o:x"); err == nil || errors.Is(err, policy.ErrUnknownToken) {
		t.Errorf("a fault reads as a revocation: %v", err)
	}
}
