package oauth_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/policy"
)

func (w *world) tryRegister(t *testing.T) (int, string) {
	t.Helper()
	res, err := http.Post(w.http.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"claude.ai","redirect_uris":["https://claude.ai/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// Strangers find nothing to fill, and nobody to bother, unless the owner lets
// new clients in. Those that are connected go on.
func TestNewClientsAreLetInOnlyWhileTheOwnerAllowsIt(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	known := w.register(t)
	w.srv.Shut()
	asked, clients := len(w.asked), w.count(t, `SELECT count(*) FROM oauth_client`)
	closed := func(when string) {
		t.Helper()
		for range 100 { // more than any limit: it is answered before them
			if code, body := w.tryRegister(t); code != http.StatusForbidden || !strings.Contains(body, "gramux oauth open") {
				t.Fatalf("%s, registering: %d %s", when, code, body)
			}
		}
		res := w.ask(t, known)
		page, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(page), "gramux oauth open") {
			t.Errorf("%s, asking for consent: %d %s", when, res.StatusCode, page)
		}
		if len(w.asked) != asked || w.count(t, `SELECT count(*) FROM oauth_client`) != clients || w.count(t, `SELECT count(*) FROM oauth_request WHERE status = 'waiting'`) != 0 {
			t.Errorf("%s: something was kept, or the owner was asked", when)
		}
	}
	closed("closed")
	code, next := w.token(h.renewal())
	if code != 200 {
		t.Fatalf("a connected client: %d", code)
	}
	if _, err := w.srv.Authenticate(ctx, next["access_token"].(string)); err != nil {
		t.Error(err)
	}

	until := w.srv.Open(10 * time.Minute)
	if !until.Equal(w.now.Add(10 * time.Minute)) {
		t.Errorf("open until %v, now it is %v", until, w.now)
	}
	// All that was asked while it was closed did not use up the minute.
	if code, body := w.tryRegister(t); code != 201 {
		t.Errorf("open: %d %s", code, body)
	}
	req := w.authorize(t, known)
	w.srv.Shut()
	asked, clients = len(w.asked), clients+1
	// What the owner approves now was asked while it was open, and goes on.
	if _, err := w.choose(req, "claude"); err != nil {
		t.Error(err)
	}
	closed("closed early")
	if st, redirect := w.status(t, req.ID); !strings.Contains(redirect, "code=") {
		t.Errorf("the page that waits: %s %s", st, redirect)
	}
	w.srv.Open(10 * time.Minute)
	w.later(10 * time.Minute)
	closed("the time is over")
}

// Who was connected can ask again under its own id, also when its tokens ended
// because the access changed or the service restarted.
func TestAClientThatWasConnectedIsNotForgotten(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, w *world){
		"its access changed": func(t *testing.T, w *world) {
			w.offer(access("claude", "1", policy.ScopeRead), access("reader", "2"))
			if err := w.srv.EndChanged(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"ending a token family ends all tokens": func(t *testing.T, w *world) {
			if _, err := w.srv.DB.Exec(`UPDATE oauth_token SET revoked = 1, family = ''`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		w := newWorld(t)
		h := w.connect(t, "claude")
		for range 20 {
			w.later(24 * time.Hour)
			code, next := w.token(h.renewal())
			if code != 200 {
				t.Fatal(code)
			}
			h.refresh = next["refresh_token"].(string)
		}
		end(t, w)
		w.later(25 * time.Hour)
		w.register(t) // which makes room
		if res := w.ask(t, h.client); res.StatusCode != 200 {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
		if found, err := w.srv.Revoke(ctx, h.client); !found || err != nil {
			t.Fatal(found, err)
		}
		w.later(6 * time.Minute)
		if res := w.ask(t, h.client); res.StatusCode != 400 {
			t.Errorf("%s, after oauth revoke: %d", name, res.StatusCode)
		}
	}
}

// A page that is loaded again finds the answer that was given.
func TestAPageLoadedAgainAfterTheAnswerAsksNobody(t *testing.T) {
	w := newWorld(t)
	client := w.register(t)
	req := w.authorize(t, client)
	if _, err := w.choose(req, "claude"); err != nil {
		t.Fatal(err)
	}
	res := w.ask(t, client)
	page, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || len(w.asked) != 1 || !strings.Contains(string(page), req.ID) {
		t.Errorf("%d, the owner was asked %d times", res.StatusCode, len(w.asked))
	}
	if st, redirect := w.status(t, req.ID); !strings.Contains(redirect, "code=") {
		t.Errorf("%s %s", st, redirect)
	}
}
