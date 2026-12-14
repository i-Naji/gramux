package mcpapi_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/testkit"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
	"github.com/i-Naji/gramux/internal/transport/mcpapi"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// families is an authority where some tokens are of one OAuth family.
type families struct {
	Grants
	of map[string]string // token: credential
}

func (f families) Authenticate(token string) (policy.Principal, error) {
	p, err := f.Grants.Authenticate(token)
	if c := f.of[token]; c != "" {
		p.Credential, p.Expires = c, time.Now().Add(time.Hour)
	}
	return p, err
}

func (f families) Current(ctx context.Context, tenant, credential string) (policy.Grant, error) {
	for token, c := range f.of {
		if c == credential {
			p, err := f.Grants.Authenticate(token)
			return p.Grant, err
		}
	}
	return f.Grants.Current(ctx, tenant, credential)
}

// sessionWorld is a service with its own MCP handler, whose sessions end
// after idle without a call.
func sessionWorld(t *testing.T, idle time.Duration) (*World, *mcpapi.Handler) {
	t.Helper()
	w := New(t)
	twin := w.Grants[OwnerToken]
	w.Grants["twin-token"], w.Grants["family-1"], w.Grants["family-2"] = twin, twin, twin
	auth := families{w.Grants, map[string]string{"family-1": "o:f", "family-2": "o:f"}}
	w.Service.Authority = auth
	h := mcpapi.NewIdle(w.Service, idle)
	w.Server = httptest.NewServer(httpapi.New(w.Service, auth, h, w.DB))
	t.Cleanup(w.Server.Close)
	t.Cleanup(h.Close) // first: an open stream would hold the server
	return w, h
}

// ask makes one request to the session endpoint and returns the status and
// the session the answer names.
func ask(t testing.TB, ctx context.Context, w *World, token, method, session, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, w.Server.URL+"/mcp/session?tools=all&account=U1", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	res, err := Client(token).Do(req)
	if err != nil {
		return 0, ""
	}
	defer res.Body.Close()
	if method == http.MethodPost {
		_, _ = io.Copy(io.Discard, res.Body)
	}
	return res.StatusCode, res.Header.Get("Mcp-Session-Id")
}

const sendCall = `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"send","arguments":{"account":"U1","chat":"user:502","text":"hi","idempotency_key":"k1"}}}`

func TestASessionServesOnlyTheCredentialThatOpenedIt(t *testing.T) {
	w, _ := sessionWorld(t, time.Minute)
	status, id := ask(t, ctx, w, OwnerToken, "POST", "", hello)
	if status != http.StatusOK || id == "" {
		t.Fatalf("initialize: %d, session %q", status, id)
	}
	for who, token := range map[string]string{
		"an equal grant": "twin-token", "fewer scopes": ChatsToken, "another tenant": OtherToken, "an OAuth client": "family-1",
	} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			if got, _ := ask(t, ctx, w, token, method, id, sendCall); got != http.StatusForbidden {
				t.Errorf("%s with %s: %d, want 403", method, who, got)
			}
		}
	}
	if got, _ := ask(t, ctx, w, "nobody", "POST", id, sendCall); got != http.StatusUnauthorized {
		t.Errorf("a token of nobody: %d", got)
	}
	if n := w.Engine.SentTo("user:502"); n != 0 {
		t.Fatalf("%d messages were sent for others", n)
	}
	if got, _ := ask(t, ctx, w, OwnerToken, "POST", id, sendCall); got != http.StatusOK || w.Engine.SentTo("user:502") != 1 {
		t.Errorf("its own token: %d, %d sent", got, w.Engine.SentTo("user:502"))
	}
	if got, _ := ask(t, ctx, w, OwnerToken, "DELETE", id, ""); got != http.StatusNoContent {
		t.Errorf("closing it: %d", got)
	}

	// A client that refreshed its token is the same client.
	_, id = ask(t, ctx, w, "family-1", "POST", "", hello)
	for _, method := range []string{"POST", "DELETE"} {
		if got, _ := ask(t, ctx, w, "family-2", method, id, sendCall); got != http.StatusOK && got != http.StatusNoContent {
			t.Errorf("%s with a refreshed token: %d", method, got)
		}
	}
}

func TestACredentialHasAtMost32Sessions(t *testing.T) {
	w, _ := sessionWorld(t, time.Minute)
	var ids []string
	for i := range 32 {
		status, id := ask(t, ctx, w, OwnerToken, "POST", "", hello)
		if status != http.StatusOK {
			t.Fatalf("session %d: %d", i+1, status)
		}
		ids = append(ids, id)
	}
	if status, id := ask(t, ctx, w, OwnerToken, "POST", "", hello); status != http.StatusTooManyRequests || id != "" {
		t.Errorf("session 33: %d %q", status, id)
	}
	if status, _ := ask(t, ctx, w, "twin-token", "POST", "", hello); status != http.StatusOK {
		t.Errorf("another credential's first session: %d", status)
	}
	if status, _ := ask(t, ctx, w, OwnerToken, "POST", ids[5], sendCall); status != http.StatusOK {
		t.Errorf("a session there is: %d", status)
	}
	if status, _ := ask(t, ctx, w, OwnerToken, "DELETE", ids[0], ""); status != http.StatusNoContent {
		t.Fatalf("closing one: %d", status)
	}
	testkit.Eventually(t, "a place was free again", func() bool {
		status, _ := ask(t, ctx, w, OwnerToken, "POST", "", hello)
		return status == http.StatusOK
	})
}

// counted says whether exactly n sessions of a credential are counted.
func counted(h *mcpapi.Handler, token string, n int) func() bool {
	return func() bool { return h.Sessions(Credential(token)) == n }
}

func TestEverySessionThatEndsGivesItsPlaceBack(t *testing.T) {
	w, h := sessionWorld(t, time.Minute)
	// Many at once never pass the limit together.
	var ids sync.Map
	var opened, refused atomic.Int32
	var all sync.WaitGroup
	for range 100 {
		all.Go(func() {
			switch status, id := ask(t, ctx, w, OwnerToken, "POST", "", hello); status {
			case http.StatusOK:
				opened.Add(1)
				ids.Store(id, true)
			case http.StatusTooManyRequests:
				refused.Add(1)
			default:
				t.Errorf("initialize: %d", status)
			}
		})
	}
	all.Wait()
	if opened.Load() != 32 || refused.Load() != 68 {
		t.Fatalf("%d opened and %d refused, want 32 and 68", opened.Load(), refused.Load())
	}
	ids.Range(func(id, _ any) bool {
		all.Go(func() { ask(t, ctx, w, OwnerToken, "DELETE", id.(string), "") })
		return true
	})
	all.Wait()
	testkit.Eventually(t, "closed sessions gave their places back", counted(h, OwnerToken, 0))

	// Starts that fail: no message, no initialize, a batch, a wrong version,
	// an account the token does not have, a client that does not wait.
	for range 20 {
		for _, body := range []string{"", "{", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, `[]`, `{"jsonrpc":"2.0","method":"notifications/initialized"}`} {
			all.Go(func() { ask(t, ctx, w, OwnerToken, "POST", "", body) })
		}
		all.Go(func() {
			req, _ := http.NewRequest("POST", w.Server.URL+"/mcp/session?account=nope", strings.NewReader(hello))
			if res, err := Client(OwnerToken).Do(req); err == nil {
				res.Body.Close()
			}
		})
		all.Go(func() {
			brief, cancel := context.WithTimeout(ctx, 200*time.Microsecond)
			defer cancel()
			ask(t, brief, w, OwnerToken, "POST", "", hello)
		})
	}
	all.Wait()
	testkit.Eventually(t, "failed starts gave their places back", func() bool { return h.Sessions(Credential(OwnerToken)) <= 20 })
	h.Close() // those whose client went away after the answer
	testkit.Eventually(t, "a shutdown gave the places back", counted(h, OwnerToken, 0))
}

func TestASessionNobodyUsesGivesItsPlaceBack(t *testing.T) {
	w, h := sessionWorld(t, 50*time.Millisecond)
	for range 5 {
		if status, _ := ask(t, ctx, w, OwnerToken, "POST", "", hello); status != http.StatusOK {
			t.Fatalf("initialize: %d", status)
		}
	}
	testkit.Eventually(t, "idle sessions ended", counted(h, OwnerToken, 0))
	if status, _ := ask(t, ctx, w, OwnerToken, "POST", "", hello); status != http.StatusOK {
		t.Errorf("after they ended: %d", status)
	}
}

// A shutdown ends the streams that clients hold open, which would keep the
// HTTP server waiting.
func TestCloseEndsOpenStreams(t *testing.T) {
	w, h := sessionWorld(t, time.Minute)
	_, id := ask(t, ctx, w, OwnerToken, "POST", "", hello)
	req, _ := http.NewRequest("GET", w.Server.URL+"/mcp/session", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Mcp-Session-Id", id)
	res, err := Client(OwnerToken).Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("the stream: %v %v", res, err)
	}
	defer res.Body.Close()
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, res.Body); close(ended) }()
	h.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the stream went on")
	}
}

// Equal grants of two credentials are two clients, and share no server.
func TestTwoCredentialsShareNoServer(t *testing.T) {
	w, h := sessionWorld(t, time.Minute)
	for _, token := range []string{OwnerToken, "twin-token", OwnerToken, "twin-token"} {
		toolNames(t, w, token)
	}
	if n := h.Servers(); n != 2 {
		t.Errorf("%d servers were built for two clients", n)
	}
	toolNames(t, w, "family-1")
	toolNames(t, w, "family-2")
	if n := h.Servers(); n != 3 {
		t.Errorf("%d servers with a third client that refreshed its token", n)
	}
}

// ending lets a token in and then says that its access has ended, as when the
// accesses are replaced in between.
type ending struct{ Grants }

func (ending) Current(context.Context, string, string) (policy.Grant, error) {
	return policy.Grant{}, policy.ErrUnknownToken
}

func TestASessionOpenedWhileItsAccessEndsIsClosed(t *testing.T) {
	w, _ := sessionWorld(t, time.Minute)
	w.Service.Authority = ending{w.Grants}
	code, id := ask(t, t.Context(), w, OwnerToken, http.MethodPost, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		code, _ = ask(t, t.Context(), w, OwnerToken, http.MethodPost, id, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		if code == http.StatusNotFound {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("it is still open: %d", code)
		}
	}
}

// That an access cannot be looked up now is no reason to end its session.
func TestASessionOutlivesAFaultOfTheLookUp(t *testing.T) {
	w, h := sessionWorld(t, time.Minute)
	stand := w.Service.Authority
	w.Service.Authority = unsure{w.Grants}
	code, id := ask(t, t.Context(), w, OwnerToken, http.MethodPost, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	if n := h.EndLeftBehind(t.Context()); n != 0 {
		t.Errorf("%d sessions ended", n)
	}
	w.Service.Authority = stand
	if code, _ = ask(t, t.Context(), w, OwnerToken, http.MethodPost, id, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); code != http.StatusOK {
		t.Errorf("afterwards: %d", code)
	}
}

// unsure cannot say what a credential may do now.
type unsure struct{ Grants }

func (unsure) Current(context.Context, string, string) (policy.Grant, error) {
	return policy.Grant{}, errors.New("disk I/O error")
}
