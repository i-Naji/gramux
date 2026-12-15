package mcpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
	"github.com/i-Naji/gramux/internal/usage"
)

// lingering looks and sends until it is let go, or its context ends.
type lingering struct {
	chats
	book  *usage.Book
	began chan struct{}
	ended chan error
	free  chan struct{}
}

func (l *lingering) linger(ctx context.Context, a engine.Account) error {
	l.book.Use(ctx, a)
	l.began <- struct{}{}
	var err error
	select {
	case <-l.free:
	case <-ctx.Done():
		err = ctx.Err()
	case <-time.After(5 * time.Second):
		err = io.ErrNoProgress
	}
	l.ended <- err
	return err
}

func (l *lingering) ChatInfo(ctx context.Context, a engine.Account, chat string) (engine.ChatInfo, error) {
	if err := l.linger(ctx, a); err != nil {
		return engine.ChatInfo{}, err
	}
	return l.chats.ChatInfo(ctx, a, chat)
}

func (l *lingering) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	if err := l.linger(ctx, a); err != nil {
		return 0, err
	}
	return l.chats.SendTo(ctx, a, chat, id, text, o)
}

func linger(w *World) *lingering {
	l := &lingering{chats: w.Engine, book: usage.NewBook(time.Now), began: make(chan struct{}, 4), ended: make(chan error, 4), free: make(chan struct{})}
	w.Service.Chats = l
	return l
}

// kept is how long the account is worth keeping connected.
func (l *lingering) kept() time.Duration {
	return time.Until(l.book.Until(engine.Account{Tenant: "T1", User: "U1"}, usage.Windows{Plain: time.Minute, Open: 5 * time.Minute, Closed: 20 * time.Second}))
}

// post makes one request that the caller can give up.
func post(ctx context.Context, w *World, path, token, session, version, body string) (int, string) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.Server.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	res, err := Client(token).Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func TestAReadEndsWithItsCallerAndAWriteGoesOn(t *testing.T) {
	for _, version := range []string{"", "2025-06-18"} {
		w := New(t)
		l := linger(w)
		caller, leave := context.WithCancel(ctx)
		go func() { <-l.began; leave() }()
		post(caller, w, "/mcp?tools=all", OwnerToken, "", version, infoCall)
		if err := <-l.ended; err == nil || err == io.ErrNoProgress {
			t.Errorf("version %q: the read ended with %v", version, err)
		}

		caller, leave = context.WithCancel(ctx)
		go func() { <-l.began; leave() }()
		post(caller, w, "/mcp?tools=all", OwnerToken, "", version, sendCall)
		time.Sleep(50 * time.Millisecond)
		if d := l.kept(); d < 30*time.Minute {
			t.Errorf("version %q: while it is sent the account is kept for %v", version, d)
		}
		close(l.free)
		if err := <-l.ended; err != nil {
			t.Errorf("version %q: the send ended with %v", version, err)
		}
		// The same key has its outcome.
		_, again := post(ctx, w, "/mcp?tools=all", OwnerToken, "", version, sendCall)
		if !strings.Contains(again, `\"repeated\":true`) || !strings.Contains(again, `\"state\":\"done\"`) || w.Engine.SentTo("user:502") != 1 {
			t.Errorf("version %q: asked again: %s, %d sent", version, again, w.Engine.SentTo("user:502"))
		}
	}
}

// A connection that drops is no reason to end a session's call: the client can
// come back to it. Ending the session is.
func TestWhatASessionReadsEndsWithTheSession(t *testing.T) {
	for name, c := range map[string]struct {
		token string
		end   func(t *testing.T, w *World, id string, h interface {
			EndLeftBehind(context.Context) int
		})
	}{
		"closed by the client": {OwnerToken, func(t *testing.T, w *World, id string, _ interface {
			EndLeftBehind(context.Context) int
		}) {
			if got, _ := ask(t, ctx, w, ChatsToken, "DELETE", id, ""); got != http.StatusForbidden {
				t.Errorf("another token closes it: %d", got)
			}
			if got, _ := ask(t, ctx, w, OwnerToken, "DELETE", id, ""); got != http.StatusNoContent {
				t.Errorf("closing it: %d", got)
			}
		}},
		"revoked": {OwnerToken, func(t *testing.T, w *World, _ string, h interface {
			EndLeftBehind(context.Context) int
		}) {
			delete(w.Grants, OwnerToken)
			if n := h.EndLeftBehind(ctx); n != 1 {
				t.Errorf("%d sessions ended", n)
			}
		}},
		"expired": {"short", func(*testing.T, *World, string, interface {
			EndLeftBehind(context.Context) int
		}) {
		}},
	} {
		w, h := sessionWorld(t, time.Minute)
		l := linger(w)
		g := w.Grants[OwnerToken]
		g.Expires = time.Now().Add(700 * time.Millisecond)
		w.Grants["short"] = g
		_, id := ask(t, ctx, w, c.token, "POST", "", hello)
		ask(t, ctx, w, c.token, "POST", id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		caller, leave := context.WithCancel(ctx)
		answered := make(chan struct{})
		go func() { defer close(answered); ask(t, caller, w, c.token, "POST", id, infoCall) }()
		<-l.began
		if d := l.kept(); d < 30*time.Minute {
			t.Errorf("%s: during its call the account is kept for %v", name, d)
		}
		leave()
		<-answered
		select {
		case err := <-l.ended:
			t.Errorf("%s: the call ended with its connection: %v", name, err)
		case <-time.After(50 * time.Millisecond):
		}
		began := time.Now()
		c.end(t, w, id, h)
		if err := <-l.ended; err == nil || err == io.ErrNoProgress || time.Since(began) > 2*time.Second {
			t.Errorf("%s: the call ended with %v after %v", name, err, time.Since(began))
		}
		deadline := time.Now().Add(2 * time.Second)
		for h.Sessions(Credential(c.token)) != 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if n := h.Sessions(Credential(c.token)); n != 0 {
			t.Errorf("%s: %d sessions are open", name, n)
		}
	}
}

// prolonged is an authority that has made an access last longer since it was
// asked about the token.
type prolonged struct{ policy.Authority }

func (p prolonged) Current(ctx context.Context, tenant, credential string) (policy.Grant, error) {
	g, err := p.Authority.Current(ctx, tenant, credential)
	var over *policy.ExpiredError
	if errors.As(err, &over) {
		owner, err := p.Authenticate(OwnerToken)
		return owner.Grant, err
	}
	return g, err
}

func TestASessionOfAProlongedAccessStays(t *testing.T) {
	w, h := sessionWorld(t, time.Minute)
	g := w.Grants[OwnerToken]
	g.Expires = time.Now().Add(100 * time.Millisecond)
	w.Grants["short"] = g
	w.Service.Authority = prolonged{w.Service.Authority}
	ask(t, ctx, w, "short", "POST", "", hello)
	time.Sleep(300 * time.Millisecond)
	if n := h.Sessions(Credential("short")); n != 1 {
		t.Errorf("%d sessions are open", n)
	}
}

func TestAFileOf5MBIsTakenAndNoLarger(t *testing.T) {
	w, _ := sessionWorld(t, time.Minute)
	_, id := ask(t, ctx, w, OwnerToken, "POST", "", hello)
	ask(t, ctx, w, OwnerToken, "POST", id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	for path, session := range map[string]string{"/mcp?tools=all": "", "/mcp/session?tools=all&account=U1": id} {
		for extra, want := range map[int]string{0: `"state":"done"`, 1: "invalid_request: data: is larger than"} {
			body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{"name": "file_send",
				"arguments": map[string]any{"account": "U1", "chat": "user:502", "name": "a.bin", "idempotency_key": path + want,
					"data": base64.StdEncoding.EncodeToString(make([]byte, app.MaxFileData+extra))}}})
			status, got := post(ctx, w, path, OwnerToken, session, "", string(body))
			if status != http.StatusOK || !strings.Contains(strings.ReplaceAll(got, `\"`, `"`), want) {
				t.Errorf("%s, 5 MB and %d bytes: %d %.300s", path, extra, status, got)
			}
			if n := len(w.Engine.LastFile.Data); extra == 0 && n != app.MaxFileData {
				t.Errorf("%s: %d bytes arrived", path, n)
			}
		}
	}
}

// What a stop cuts short is told so, and a change is not let in at all.
func TestAStoppingServiceSaysSo(t *testing.T) {
	w := New(t)
	l := linger(w)
	answer := make(chan string, 1)
	go func() { _, a := post(ctx, w, "/mcp?tools=all", OwnerToken, "", "", infoCall); answer <- a }()
	<-l.began
	if err := w.Service.Work.Stop(ctx); err != nil {
		t.Error(err)
	}
	if a := <-answer; !strings.Contains(a, "stopping: ") {
		t.Errorf("the read: %s", a)
	}
	if _, a := post(ctx, w, "/mcp?tools=all", OwnerToken, "", "", sendCall); !strings.Contains(a, "stopping: ") || w.Engine.SentTo("user:502") != 0 {
		t.Errorf("a send: %s", a)
	}
}
