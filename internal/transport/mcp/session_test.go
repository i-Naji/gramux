package mcpapi_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/usage"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// probe notes which account each call uses, as the live engine does.
type probe struct {
	chats
	book *usage.Book
}

// chats is engine.Chats under a name that does not hide its Chats method.
type chats = engine.Chats

func (p probe) ChatHistory(ctx context.Context, a engine.Account, chat string, q engine.HistoryQuery) ([]engine.ChatMessage, error) {
	p.book.Use(ctx, a)
	return p.chats.ChatHistory(ctx, a, chat, q)
}

func watched(t *testing.T) (*World, func() time.Duration) {
	w := New(t)
	book := usage.NewBook(time.Now)
	w.Service.Chats = probe{w.Engine, book}
	return w, func() time.Duration {
		return time.Until(book.Until(engine.Account{Tenant: "T1", User: "U1"}, usage.Windows{Plain: time.Minute, Open: 5 * time.Minute, Closed: 20 * time.Second}))
	}
}

func about(got, want time.Duration) bool { return got > want-5*time.Second && got <= want }

const hello = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`

// An agent's connection lasts as long as its session: the client says when
// it is done.
func TestAnAgentsSessionEndsWithItsClient(t *testing.T) {
	w, kept := watched(t)
	start := func() string {
		res := rpc(t, w, OwnerToken, "POST", "", hello)
		id := res.Header.Get("Mcp-Session-Id")
		if res.StatusCode != http.StatusOK || len(id) < 16 {
			t.Fatalf("initialize: %d, session %q", res.StatusCode, id)
		}
		if res := rpc(t, w, OwnerToken, "POST", id, infoCall); res.StatusCode != http.StatusOK {
			t.Fatalf("a call: %d", res.StatusCode)
		}
		return id
	}
	one, two := start(), start()
	if one == two {
		t.Error("two agents share a session")
	}
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("with two agents at work: kept for %s", d)
	}
	rpc(t, w, OwnerToken, "DELETE", one, "")
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("with one left: kept for %s", d)
	}
	rpc(t, w, OwnerToken, "DELETE", two, "")
	if d := kept(); !about(d, 20*time.Second) {
		t.Errorf("with none left: kept for %s", d)
	}
}

func rpc(t *testing.T, w *World, token, method, session, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, w.Server.URL+"/mcp?tools=all", strings.NewReader(body))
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
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res
}

const infoCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"account":"U1","chat":"user:501"}}}`

// A session id gives nothing: one from before a restart is taken up as it
// is, and one caller's means nothing to another.
func TestASessionIDAllowsNothing(t *testing.T) {
	w, kept := watched(t)
	if res := rpc(t, w, OwnerToken, "POST", "from-before-the-restart", infoCall); res.StatusCode != http.StatusOK {
		t.Fatalf("a session of an earlier run: %d", res.StatusCode)
	}
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("kept for %s", d)
	}
	if res := rpc(t, w, ChatsToken, "DELETE", "from-before-the-restart", ""); res.StatusCode != http.StatusNotFound {
		t.Errorf("another caller closing it: %d", res.StatusCode)
	}
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("another caller closed the session: kept for %s", d)
	}
	if res := rpc(t, w, OwnerToken, "DELETE", "from-before-the-restart", ""); res.StatusCode != http.StatusNoContent {
		t.Errorf("closing it: %d", res.StatusCode)
	}
	if d := kept(); !about(d, 20*time.Second) {
		t.Errorf("after closing: kept for %s", d)
	}
	if res := rpc(t, w, OwnerToken, "POST", strings.Repeat("x", 500), infoCall); res.StatusCode != http.StatusBadRequest {
		t.Errorf("an id no one gave: %d", res.StatusCode)
	}
}

// MCP of 2026-07-28 has no sessions, and some clients drop the id: their
// calls are kept for as an open session is.
func TestACallWithoutASessionIsKeptForAWhile(t *testing.T) {
	w, kept := watched(t)
	if res := rpc(t, w, OwnerToken, "POST", "", infoCall); res.StatusCode != http.StatusOK || res.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("a call without a session: %d %q", res.StatusCode, res.Header.Get("Mcp-Session-Id"))
	}
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("kept for %s", d)
	}
	// The SDK's own client speaks that version.
	s := connect(t, w, OwnerToken)
	call(t, s, "read", map[string]any{"account": "U1", "chat": "user:501"})
	s.Close()
	if d := kept(); !about(d, 5*time.Minute) {
		t.Errorf("after a client without sessions: kept for %s", d)
	}
}
