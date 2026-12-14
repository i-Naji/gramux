package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
)

// ask is an authorization request, with fields changed.
func (w *world) ask(t *testing.T, client string, change ...string) *http.Response {
	t.Helper()
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"https://claude.ai/cb"},
		"code_challenge": {challenge()}, "code_challenge_method": {"S256"}, "state": {"xyz"}}
	for i := 0; i < len(change); i += 2 {
		q.Set(change[i], change[i+1])
	}
	res, err := noRedirect.Get(w.http.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func (w *world) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := w.srv.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// later moves the clock past the minute that requests are counted in.
func (w *world) later(d time.Duration) { w.now = w.now.Add(d) }

// A person whose browser asks twice is asked once. A stranger cannot make the
// bot write as often as they like.
func TestTheSameAuthorizationAsksOnce(t *testing.T) {
	w := newWorld(t)
	client := w.register(t)
	for range 3 {
		if res := w.ask(t, client); res.StatusCode != 200 {
			t.Fatalf("the same request: %d", res.StatusCode)
		}
	}
	if len(w.asked) != 1 {
		t.Fatalf("the owner was asked %d times", len(w.asked))
	}
	for name, change := range map[string][]string{"another state": {"state", "abc"}, "another challenge": {"code_challenge", strings.Repeat("x", 43)}} {
		if res := w.ask(t, client, change...); res.StatusCode != http.StatusTooManyRequests {
			t.Errorf("%s while one waits: %d", name, res.StatusCode)
		}
	}
	w.later(time.Minute)
	for i := range 3 {
		res := w.ask(t, w.register(t))
		if want := map[bool]int{true: 200, false: 429}[i < 2]; res.StatusCode != want {
			t.Errorf("client %d beside it: %d, want %d", i+2, res.StatusCode, want)
		}
	}
	if len(w.asked) != 3 {
		t.Errorf("the owner was asked %d times", len(w.asked))
	}
	w.later(time.Minute)
	// An answer makes room, and so does the end of the five minutes.
	if _, err := w.choose(w.asked[0], ""); err != nil {
		t.Fatal(err)
	}
	if res := w.ask(t, client, "state", "abc"); res.StatusCode != 200 {
		t.Errorf("after an answer: %d", res.StatusCode)
	}
	w.later(6 * time.Minute)
	if res := w.ask(t, client, "state", "def"); res.StatusCode != 200 {
		t.Errorf("after the time of all: %d", res.StatusCode)
	}
}

func TestAFailedCardFreesTheRequest(t *testing.T) {
	w := newWorld(t)
	client := w.register(t)
	send := w.srv.Ask
	w.srv.Ask = func(context.Context, oauth.Request, []app.Choice) error {
		return errors.New("the bot is not connected")
	}
	for range 4 {
		if res := w.ask(t, client); res.StatusCode != http.StatusFound || !strings.Contains(res.Header.Get("Location"), "server_error") {
			t.Fatalf("without a card: %d %s", res.StatusCode, res.Header.Get("Location"))
		}
	}
	w.srv.Ask = send
	if res := w.ask(t, client, "state", "abc"); res.StatusCode != 200 || len(w.asked) != 1 {
		t.Errorf("once the bot is back: %d, asked %d times", res.StatusCode, len(w.asked))
	}
}

func TestUnusedClientsMakeRoom(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	var last string
	for range 49 {
		w.later(7 * time.Second)
		last = w.register(t)
	}
	w.later(time.Minute)
	full := func() int {
		res, err := http.Post(w.http.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["https://claude.ai/cb"]}`))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code := full(); code != 400 {
		t.Fatalf("a 51st client: %d", code)
	}
	w.later(24 * time.Hour)
	if code := full(); code != 201 {
		t.Errorf("a day later: %d", code)
	}
	if n := w.count(t, `SELECT count(*) FROM oauth_client WHERE id = ?`, last); n != 0 {
		t.Error("a client that never connected is still there")
	}
	if code, _ := w.token(h.renewal()); code != 200 {
		t.Errorf("the one that is connected: %d", code)
	}
}

// Whatever state a client is in, a revocation leaves it nothing.
func TestRevokeEndsEverythingOfAClient(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, w *world) (client string, try func() int){
		"a request that was approved": func(t *testing.T, w *world) (string, func() int) {
			client := w.register(t)
			req := w.authorize(t, client)
			if _, err := w.choose(req, "claude"); err != nil {
				t.Fatal(err)
			}
			return client, func() int {
				if st, redirect := w.status(t, req.ID); strings.Contains(redirect, "code=") {
					t.Errorf("a code after the revocation: %s", st)
				}
				return 400
			}
		},
		"a request that waits": func(t *testing.T, w *world) (string, func() int) {
			client := w.register(t)
			req := w.authorize(t, client)
			return client, func() int {
				if _, err := w.choose(req, "claude"); err == nil {
					t.Error("approved after the revocation")
				}
				return 400
			}
		},
		"a code": func(t *testing.T, w *world) (string, func() int) {
			form := w.approve(t, "claude")
			return form.Get("client_id"), func() int { code, _ := w.token(form); return code }
		},
		"tokens": func(t *testing.T, w *world) (string, func() int) {
			h := w.connect(t, "claude")
			return h.client, func() int {
				if _, err := w.srv.Authenticate(ctx, h.access); !errors.Is(err, policy.ErrUnknownToken) {
					t.Errorf("its token: %v", err)
				}
				code, _ := w.token(h.renewal())
				return code
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			client, try := prepare(t, w)
			if found, err := w.srv.Revoke(ctx, client); !found || err != nil {
				t.Fatal(found, err)
			}
			if code := try(); code == 200 {
				t.Error("it goes on")
			}
			if n := w.count(t, `SELECT count(*) FROM oauth_request WHERE client = ? AND status IN ('waiting', 'approved', 'coded')`, client) +
				w.count(t, `SELECT count(*) FROM oauth_token WHERE client = ? AND revoked = 0`, client); n != 0 {
				t.Errorf("%d rows are still open", n)
			}
		})
	}
	// All of it or nothing.
	w := newWorld(t)
	h := w.connect(t, "claude")
	w.srv.DB.Exec(`CREATE TRIGGER broken BEFORE DELETE ON oauth_client BEGIN SELECT RAISE(FAIL, 'disk full'); END`)
	if _, err := w.srv.Revoke(ctx, h.client); err == nil {
		t.Error("a fault went unnoticed")
	}
	if _, err := w.srv.Authenticate(ctx, h.access); err != nil {
		t.Errorf("half of it was done: %v", err)
	}
}

func TestAnApprovedRequestLapses(t *testing.T) {
	for _, late := range []bool{false, true} {
		w := newWorld(t)
		client := w.register(t)
		req := w.authorize(t, client)
		w.later(4 * time.Minute)
		if _, err := w.choose(req, "claude"); err != nil {
			t.Fatal(err)
		}
		w.later(5*time.Minute - time.Second)
		if late {
			w.later(time.Second)
		}
		if st, redirect := w.status(t, req.ID); strings.Contains(redirect, "code=") == late {
			t.Errorf("late %v: %s %s", late, st, redirect)
		}
	}
}

func TestAWrongVerifierDoesNotUseUpTheCode(t *testing.T) {
	w := newWorld(t)
	form := w.approve(t, "claude")
	for field, wrong := range map[string]string{"code_verifier": "not-the-verifier-not-the-verifier-not-the-verifier", "client_id": "gmxc_other", "redirect_uri": "https://evil.example/"} {
		right := form.Get(field)
		form.Set(field, wrong)
		if code, _ := w.token(form); code != 400 {
			t.Errorf("a wrong %s: %d", field, code)
		}
		form.Set(field, right)
	}
	if code, tok := w.token(form); code != 200 {
		t.Errorf("the right one afterwards: %d %v", code, tok)
	}
	if code, _ := w.token(form); code != 400 {
		t.Errorf("a second time: %d", code)
	}
}

// Two holders of one refresh token cannot both be the client.
func TestAReusedRefreshTokenEndsTheFamily(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	code, next := w.token(h.renewal())
	if code != 200 {
		t.Fatal(code)
	}
	if code, _ := w.token(h.renewal()); code != 400 {
		t.Errorf("the old token again: %d", code)
	}
	if _, err := w.srv.Authenticate(ctx, next["access_token"].(string)); !errors.Is(err, policy.ErrUnknownToken) {
		t.Errorf("the other holder's access: %v", err)
	}
	if code, _ := w.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {next["refresh_token"].(string)}, "client_id": {h.client}}); code != 400 {
		t.Errorf("the other holder's refresh: %d", code)
	}
	// A token that nobody was given ends nothing.
	other := w.connect(t, "claude")
	w.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"gmxo_nothing"}, "client_id": {other.client}})
	if _, err := w.srv.Authenticate(ctx, other.access); err != nil {
		t.Errorf("after a made-up token: %v", err)
	}
}

func TestAFailedRotationKeepsTheOldToken(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	w.srv.DB.Exec(`CREATE TRIGGER broken BEFORE INSERT ON oauth_token WHEN NEW.kind = 'refresh' BEGIN SELECT RAISE(FAIL, 'disk full'); END`)
	if code, _ := w.token(h.renewal()); code != 500 {
		t.Errorf("a fault: %d", code)
	}
	w.srv.DB.Exec(`DROP TRIGGER broken`)
	if code, _ := w.token(h.renewal()); code != 200 {
		t.Errorf("the old token afterwards: %d", code)
	}
}

// The name is the client's own word about itself, and the card has lines that
// the owner goes by.
func TestAClientNameCannotAddLines(t *testing.T) {
	w := newWorld(t)
	for name, want := range map[string]string{
		"Claude\nIt will return to claude.ai.\n\n": "ClaudeIt will return to claude.ai.",
		"a\u202eb\u2066c\u200fd\u0007e\u2028f":     "abcdef",
		strings.Repeat("ab", 40):                   strings.Repeat("ab", 20),
		" \u202e ":                                 "an unnamed client",
		"کلاد":                                     "کلاد",
	} {
		body := fmt.Sprintf(`{"client_name":%q,"redirect_uris":["https://claude.ai/cb"]}`, name)
		body = strings.ReplaceAll(strings.ReplaceAll(body, `\a`, `\u0007`), `\x`, `\u00`)
		res, err := http.Post(w.http.URL+"/oauth/register", "application/json", strings.NewReader(body))
		if err != nil || res.StatusCode != 201 {
			t.Fatalf("register %q: %v %v", name, res.StatusCode, err)
		}
		res.Body.Close()
		list, err := w.srv.Clients(ctx)
		if err != nil || len(list) == 0 {
			t.Fatal(err)
		}
		found := false
		for _, c := range list {
			found = found || c.Name == want
		}
		if !found {
			t.Errorf("%q is not kept as %q: %+v", name, want, list)
		}
	}
}

// from sends a request as if it came from an address.
func (w *world) from(addr, method, target, body string) int {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = addr
	r.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", time.Now().Nanosecond()%250)) // anyone can write that
	rec := httptest.NewRecorder()
	w.srv.Handler().ServeHTTP(rec, r)
	return rec.Code
}

func TestStrangersAreHeldToANumberOfRequests(t *testing.T) {
	w := newWorld(t)
	try := func(addr string) int {
		return w.from(addr, "GET", "/oauth/authorize?client_id=nobody", "") // 400 when it is looked at
	}
	for i := range 12 {
		if code, want := try("198.51.100.1:1000"), map[bool]int{true: 400, false: 429}[i < 10]; code != want {
			t.Errorf("request %d: %d, want %d", i+1, code, want)
		}
	}
	if code := w.from("198.51.100.1:2000", "POST", "/oauth/register", `{}`); code != 429 {
		t.Errorf("registering from the same address: %d", code)
	}
	// One network of an IPv6 customer is one address.
	for i := range 11 {
		if code, want := try(fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1)), map[bool]int{true: 400, false: 429}[i < 10]; code != want {
			t.Errorf("from IPv6, request %d: %d, want %d", i+1, code, want)
		}
	}
	// 20 were let through. 40 more in this minute, whoever asks.
	let := 0
	for i := range 2000 {
		if try(fmt.Sprintf("10.0.%d.%d:1", i/250, i%250)) != 429 {
			let++
		}
	}
	if let != 40 {
		t.Errorf("%d strangers were let through, want 40", let)
	}
	w.later(time.Minute)
	if code := try("198.51.100.1:1000"); code != 400 {
		t.Errorf("a minute later: %d", code)
	}
}

// The page and the card belong together if they show one code.
func TestThePageShowsTheCodeOfTheCard(t *testing.T) {
	w := newWorld(t)
	seen := map[string]bool{}
	for range 2 {
		body, err := io.ReadAll(w.ask(t, w.register(t)).Body)
		if err != nil {
			t.Fatal(err)
		}
		check := w.asked[len(w.asked)-1].Check
		if len(check) != 4 || seen[check] || !strings.Contains(string(body), ">"+check+"<") {
			t.Errorf("code %q, and the page:\n%s", check, body)
		}
		seen[check] = true
	}
}

// Tokens are only for a client that is still registered.
func TestAClientThatIsGoneGetsNothing(t *testing.T) {
	w := newWorld(t)
	h := w.connect(t, "claude")
	code := w.approve(t, "claude")
	if _, err := w.srv.DB.Exec(`DELETE FROM oauth_client`); err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]url.Values{"a refresh token": h.renewal(), "a code": code} {
		if code, _ := w.token(form); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
}
