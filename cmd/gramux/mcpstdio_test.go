package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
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
	if m["id"] != float64(7) || e == nil || !strings.Contains(e["message"].(string), "401") || !strings.Contains(e["message"].(string), "another configuration") {
		t.Errorf("answer to a refused message: %v", m)
	}
}

func TestTheStdioLauncherSaysHowToStartAStoppedService(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens there now
	in := strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}` + "\n")
	var out strings.Builder
	if err := bridge(context.Background(), in, &out, "http://"+addr+"/mcp", "t"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Gramux is not running at "+addr) || !strings.Contains(out.String(), "gramux service start") {
		t.Errorf("answer when nothing listens: %s", out.String())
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

// launch runs the launcher over some lines and returns its answers by id.
func launch(t *testing.T, url, token string, lines ...string) map[string]map[string]any {
	t.Helper()
	var out strings.Builder
	if err := bridge(t.Context(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, url, token); err != nil {
		t.Fatal(err)
	}
	answers := map[string]map[string]any{}
	for line := range strings.Lines(out.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not JSON: %.200s", line)
		}
		id, _ := json.Marshal(m["id"])
		answers[string(id)] = m
	}
	return answers
}

func TestTheLauncherSaysWhichProtocolItSpeaks(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var h struct {
			ID     json.RawMessage
			Method string
		}
		_ = json.Unmarshal(raw, &h)
		mu.Lock()
		defer mu.Unlock()
		seen[h.Method] = r.Header
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(h.ID)+`,"result":{"protocolVersion":"2025-06-18"}}`)
	}))
	defer srv.Close()
	launch(t, srv.URL, "t", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"telegram://access","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	for method, want := range map[string][3]string{"initialize": {}, "tools/list": {"2025-06-18"},
		"tools/call": {"2026-07-28", "tools/call", "read"}, "resources/read": {"2026-07-28", "resources/read", "telegram://access"}} {
		h := seen[method]
		if got := [3]string{h.Get("Mcp-Protocol-Version"), h.Get("Mcp-Method"), h.Get("Mcp-Name")}; got != want {
			t.Errorf("%s: %q, want %q", method, got, want)
		}
	}
}

// A current client through the launcher, against the real handler.
func TestTheLauncherServesTheNewestProtocol(t *testing.T) {
	w := transporttest.New(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}`
	got := launch(t, w.Server.URL+"/mcp?tools=bots", transporttest.TalkerToken,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bot_read","arguments":{"bot":"@shop_bot"},`+meta+`}}`)
	for _, id := range []string{"1", "2"} {
		if got[id]["result"] == nil {
			t.Errorf("request %s: %v", id, got[id])
		}
	}
}

func TestTheLauncherGivesTheAnswerToItsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(raw), `"id":1,`): // a notice goes before the answer
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"it\":true}}\n\n")
		case strings.Contains(string(raw), `"id":2,`):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2025-06-18"]}}}`)
		case strings.Contains(string(raw), `"id":3,`):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32020,"message":"header mismatch"}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":99,"result":{}}`)
		}
	}))
	defer srv.Close()
	got := launch(t, srv.URL, "t", `{"jsonrpc":"2.0","id":1,"method":"a"}`, `{"jsonrpc":"2.0","id":2,"method":"b"}`,
		`{"jsonrpc":"2.0","id":3,"method":"c"}`, `{"jsonrpc":"2.0","id":4,"method":"d"}`)
	if r, _ := got["1"]["result"].(map[string]any); r["it"] != true {
		t.Errorf("after a notice: %v", got["1"])
	}
	for id, code := range map[string]float64{"2": -32022, "3": -32020, "4": -32603} {
		e, _ := got[id]["error"].(map[string]any)
		if e["code"] != code || id == "2" && e["data"] == nil {
			t.Errorf("request %s: %v", id, got[id])
		}
	}
}

func TestALineThatIsTooLongIsAnswered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 100 {
			t.Errorf("a message of %d bytes was passed on", len(raw))
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{}}`)
	}))
	defer srv.Close()
	long := strings.Repeat("a", 9<<20)
	got := launch(t, srv.URL, "t",
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"id":1,"data":"`+long+`"}}`,
		`{"method":"tools/call","params":{"id":[2,{"id":3}],"data":"\"id\":4`+long+`"},"jsonrpc":"2.0","id":"last \" one"}`,
		long,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
	for _, id := range []string{"5", `"last \" one"`, "null"} {
		if e, _ := got[id]["error"].(map[string]any); e == nil || !strings.Contains(e["message"].(string), "larger than 8 MB") {
			t.Errorf("request %s: %v", id, got[id])
		}
	}
	if got["7"]["result"] == nil {
		t.Errorf("the one after them: %v", got["7"])
	}
}
