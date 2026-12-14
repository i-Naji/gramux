package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

type world struct {
	srv   *oauth.Server
	http  *httptest.Server
	asked []oauth.Request
	// choices are those of each request, by its id.
	choices map[string][]app.Choice

	mu     sync.Mutex
	offers []policy.Principal
	now    time.Time
}

func (w *world) offered() []policy.Principal {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.offers)
}

// offer makes these the accesses a client may be given.
func (w *world) offer(ps ...policy.Principal) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.offers = ps
}

// access is one whose token is token.
func access(name, token string, scopes ...string) policy.Principal {
	g := policy.Grant{Name: name, Tenant: "T", Accounts: []string{"main"}, Scopes: append([]string{policy.ScopeChats}, scopes...)}
	return policy.Principal{Tenant: "T", Access: name, Credential: "t:" + token, Grant: g}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := &world{now: time.Now(), choices: map[string][]app.Choice{}, offers: []policy.Principal{access("claude", "1"), access("reader", "2")}}
	w.srv = &oauth.Server{DB: db, Issuer: "https://gramux.example", Accesses: w.offered,
		Now: func() time.Time { return w.now },
		Ask: func(_ context.Context, r oauth.Request, choices []app.Choice) error {
			w.asked = append(w.asked, r)
			w.choices[r.ID] = choices
			return nil
		}}
	w.srv.Open(100 * 365 * 24 * time.Hour) // new clients are let in, unless a test is about that
	w.http = httptest.NewServer(w.srv.Handler())
	t.Cleanup(w.http.Close)
	return w
}

// choose presses the button of a request for an access, or the one to deny.
func (w *world) choose(r oauth.Request, access string) (string, error) {
	for _, c := range w.choices[r.ID] {
		if c.Access == access {
			st, _, err := w.srv.Decide(context.Background(), "T", c.ID)
			return st, err
		}
	}
	return "", errors.New("there is no such button")
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (w *world) register(t *testing.T) string {
	t.Helper()
	res, err := http.Post(w.http.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"claude.ai","redirect_uris":["https://claude.ai/cb"]}`))
	if err != nil || res.StatusCode != 201 {
		t.Fatalf("register: %v %v", res.StatusCode, err)
	}
	var v struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(res.Body).Decode(&v)
	return v.ClientID
}

const verifier = "a-verifier-that-is-long-enough-to-count-as-pkce-0123456789"

func challenge() string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (w *world) authorize(t *testing.T, client string) oauth.Request {
	t.Helper()
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"https://claude.ai/cb"},
		"code_challenge": {challenge()}, "code_challenge_method": {"S256"}, "state": {"xyz"}}
	res, err := noRedirect.Get(w.http.URL + "/oauth/authorize?" + q.Encode())
	if err != nil || res.StatusCode != 200 || len(w.asked) == 0 {
		t.Fatalf("authorize: %v %v", res.StatusCode, err)
	}
	return w.asked[len(w.asked)-1]
}

func (w *world) status(t *testing.T, id string) (status, redirect string) {
	t.Helper()
	res, err := http.Get(w.http.URL + "/oauth/authorize/status?id=" + id)
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Status, Redirect string }
	_ = json.NewDecoder(res.Body).Decode(&v)
	return v.Status, v.Redirect
}

func (w *world) token(form url.Values) (int, map[string]any) {
	res, err := http.PostForm(w.http.URL+"/oauth/token", form)
	if err != nil {
		return 0, nil
	}
	v := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&v)
	return res.StatusCode, v
}

func TestAClientConnectsOnceTheOwnerChoosesAnAccess(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	client := w.register(t)
	req := w.authorize(t, client)
	if st, _ := w.status(t, req.ID); st != "waiting" {
		t.Fatalf("before the owner answers: %s", st)
	}
	for _, id := range []string{"", "0", req.ID, w.choices[req.ID][0].ID + "x"} {
		if _, _, err := w.srv.Decide(ctx, "T", id); !errors.Is(err, app.ErrChoiceGone) {
			t.Errorf("a press of %q: %v", id, err)
		}
	}
	if _, _, err := w.srv.Decide(ctx, "T2", w.choices[req.ID][0].ID); !errors.Is(err, app.ErrChoiceGone) {
		t.Errorf("the owner of another tenant: %v", err)
	}
	if _, err := w.choose(req, "owner"); err == nil {
		t.Error("an access not offered was given")
	}
	if st, err := w.choose(req, "claude"); err != nil || st != "approved" {
		t.Fatalf("decide: %s %v", st, err)
	}
	if _, err := w.choose(req, "reader"); !errors.Is(err, app.ErrChoiceMade) {
		t.Errorf("a second answer: %v", err)
	}
	st, redirect := w.status(t, req.ID)
	u, _ := url.Parse(redirect)
	code := u.Query().Get("code")
	if st != "approved" || code == "" || u.Query().Get("state") != "xyz" || !strings.HasPrefix(redirect, "https://claude.ai/cb") {
		t.Fatalf("redirect: %s %s", st, redirect)
	}
	if st, _ := w.status(t, req.ID); st != "used" {
		t.Errorf("a second look made another code: %s", st)
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "redirect_uri": {"https://claude.ai/cb"}, "code_verifier": {verifier}}
	wrong := url.Values{}
	for k, v := range exchange {
		wrong[k] = v
	}
	code1, tok := w.token(exchange)
	if code1 != 200 || tok["access_token"] == nil {
		t.Fatalf("exchange: %d %v", code1, tok)
	}
	if again, _ := w.token(exchange); again != 400 {
		t.Errorf("a code used twice: %d", again)
	}
	access := tok["access_token"].(string)
	if p, err := w.srv.Authenticate(ctx, access); err != nil || p.Access != "claude" || !strings.HasPrefix(p.Credential, "o:") || !p.Expires.After(w.now) {
		t.Errorf("principal: %+v %v", p, err)
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {client}}
	if c, next := w.token(refresh); c != 200 || next["access_token"] == access {
		t.Errorf("refresh: %d %v", c, next)
	}
	if c, _ := w.token(refresh); c != 400 {
		t.Errorf("a refresh token used twice: %d", c)
	}
	if found, _ := w.srv.Revoke(ctx, client); !found {
		t.Fatal("revoke")
	}
	if _, err := w.srv.Authenticate(ctx, access); !errors.Is(err, policy.ErrUnknownToken) {
		t.Error("a revoked client's token still works")
	}
}

func TestDeniedWrongVerifierAndUnknownRedirect(t *testing.T) {
	w := newWorld(t)
	client := w.register(t)
	req := w.authorize(t, client)
	_, _ = w.choose(req, "")
	if st, redirect := w.status(t, req.ID); st != "denied" || !strings.Contains(redirect, "error=access_denied") {
		t.Errorf("denied: %s %s", st, redirect)
	}
	req = w.authorize(t, client)
	_, _ = w.choose(req, "reader")
	_, redirect := w.status(t, req.ID)
	u, _ := url.Parse(redirect)
	if c, _ := w.token(url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "client_id": {client},
		"redirect_uri": {"https://claude.ai/cb"}, "code_verifier": {"not-the-verifier-not-the-verifier-not-the-verifier"}}); c != 400 {
		t.Errorf("a wrong verifier: %d", c)
	}
	res, _ := noRedirect.Get(w.http.URL + "/oauth/authorize?response_type=code&client_id=" + client + "&redirect_uri=https://evil.example/cb&code_challenge_method=S256&code_challenge=" + challenge())
	if res.StatusCode != 400 {
		t.Errorf("an unregistered redirect: %d", res.StatusCode)
	}
	res, _ = http.Post(w.http.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["http://evil.example/cb"]}`))
	if res.StatusCode != 400 {
		t.Errorf("a plain http redirect elsewhere registered: %d", res.StatusCode)
	}
}
