package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/transport/transporttest"
)

// The launcher is what a client starts as an MCP server over stdio. It
// holds no Telegram state: every message goes to the running service.
func TestTheStdioLauncherForwardsToTheService(t *testing.T) {
	w := transporttest.New(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- bridge(ctx, inR, outW, w.Server.URL+"/mcp?tools=bots", transporttest.TalkerToken)
		outW.Close()
	}()
	lines := bufio.NewScanner(outR)
	lines.Buffer(make([]byte, 1<<20), 1<<20)
	send := func(msg string) {
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]any {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no answer: %v", lines.Err())
		}
		var m map[string]any
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %s", lines.Text())
		}
		return m
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if init := read(); init["id"] != float64(1) || init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`) // a notification gets no answer
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	list := read()
	raw, _ := json.Marshal(list["result"])
	if list["id"] != float64(2) || !strings.Contains(string(raw), "bot_start") {
		t.Fatalf("tools/list: %s", raw)
	}
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bot_read","arguments":{"account":"U1","bot":"@shop_bot"}}}`)
	if call := read(); call["id"] != float64(3) || call["result"] == nil {
		t.Fatalf("tools/call: %v", call)
	}
	inW.Close()
	if err := <-done; err != nil {
		t.Errorf("the launcher ended with %v", err)
	}
}

func TestTheStdioLauncherSaysWhenTheServiceRefuses(t *testing.T) {
	w := transporttest.New(t)
	in := strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}` + "\n")
	var out strings.Builder
	if err := bridge(context.Background(), in, &out, w.Server.URL+"/mcp", "wrong-token"); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &m); err != nil {
		t.Fatalf("not JSON: %q", out.String())
	}
	e, _ := m["error"].(map[string]any)
	if m["id"] != float64(7) || e == nil || !strings.Contains(e["message"].(string), "401") {
		t.Errorf("answer to a refused message: %v", m)
	}
}

// The launcher lives as long as the agent that started it, so it is the
// agent's session, whatever the client knows of sessions.
func TestTheStdioLauncherIsOneSession(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.Header.Get("Mcp-Session-Id"))
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	if err := bridge(context.Background(), in, io.Discard, srv.URL, "t"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[0] != seen[1] || len(seen[0]) < 20 || seen[2] != strings.Replace(seen[0], "POST", "DELETE", 1) {
		t.Errorf("requests: %q, want two calls of one session and its end", seen)
	}
}

func TestCancellationOvertakesWait(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			return
		}
		var h struct{ ID int }
		json.NewDecoder(r.Body).Decode(&h)
		if h.ID == 1 {
			close(started)
			select {
			case <-r.Context().Done():
				close(stopped)
			case <-time.After(5 * time.Second):
			}
			return
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{}}`)
	}))
	defer srv.Close()
	in, writer := io.Pipe()
	defer writer.Close()
	var out strings.Builder
	done := make(chan error, 1)
	go func() { done <- bridge(context.Background(), in, &out, srv.URL, "test") }()
	io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`+"\n")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no wait")
	}
	io.WriteString(writer, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}
`)
	writer.Close()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("wait not cancelled")
	}
	if err := <-done; err != nil || !strings.Contains(out.String(), `"id":2`) {
		t.Fatalf("%s %v", out.String(), err)
	}
}
