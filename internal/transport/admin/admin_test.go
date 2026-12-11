package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

type reply struct {
	status int
	body   map[string]any
	raw    string
}

func do(t *testing.T, w *World, token, method, path string, body any) reply {
	t.Helper()
	var rd io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			rd = strings.NewReader(b)
		default:
			raw, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, w.Server.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Client(token).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := reply{status: res.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (r reply) code() string {
	e, _ := r.body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestACallerWithoutAValidTokenGetsNothing(t *testing.T) {
	w := New(t)
	for _, token := range []string{"", "wrong"} {
		for _, path := range []string{"/admin/accounts", "/admin/stats", "/mcp", "/admin/accounts/U1/login"} {
			if r := do(t, w, token, "GET", path, nil); r.status != http.StatusUnauthorized {
				t.Errorf("token %q GET %s = %d, want 401", token, path, r.status)
			}
		}
		if r := do(t, w, token, "POST", "/admin/accounts/U1/login", w.Request()); r.status != http.StatusUnauthorized {
			t.Errorf("token %q POST /admin/accounts/U1/login = %d, want 401", token, r.status)
		}
	}
	if r := do(t, w, "", "GET", "/healthz", nil); r.status != http.StatusOK {
		t.Errorf("health without a token = %d", r.status)
	}
	if r := do(t, w, "", "GET", "/readyz", nil); r.status != http.StatusOK {
		t.Errorf("ready without a token = %d", r.status)
	}
}

func TestAnAccountIsConnectedOverHTTP(t *testing.T) {
	w := New(t)
	u1 := engine.Account{Tenant: "T1", User: "U1"}
	w.Engine.Disconnect(u1)
	if r := do(t, w, AgentToken, "POST", "/admin/accounts/U1/login", nil); r.status != http.StatusForbidden {
		t.Errorf("login without the accounts scope: %d %s", r.status, r.raw)
	}
	if r := do(t, w, OtherToken, "POST", "/admin/accounts/U1/login", nil); r.status != http.StatusForbidden {
		t.Errorf("T2 started a login for T1's account: %d %s", r.status, r.raw)
	}
	r := do(t, w, OwnerToken, "POST", "/admin/accounts/U1/login", nil)
	url, _ := r.body["url"].(string)
	if r.status != http.StatusOK || r.body["state"] != engine.LoginScan || !strings.HasPrefix(url, "tg://login?token=") {
		t.Fatalf("start login: %d %s", r.status, r.raw)
	}
	w.Engine.Scan(u1)
	if r := do(t, w, OwnerToken, "GET", "/admin/accounts/U1/login", nil); r.body["state"] != engine.LoginDone {
		t.Errorf("after the scan: %s", r.raw)
	}
	if r := do(t, w, OwnerToken, "POST", "/admin/accounts/U1/login/password", map[string]string{"password": "x"}); r.status != http.StatusConflict {
		t.Errorf("a password nobody asked for: %d %s", r.status, r.raw)
	}
}

func TestTheMCPEndpointAnswersBehindAProxyAndCapsItsBody(t *testing.T) {
	w := New(t)
	post := func(host, body string) *http.Response {
		req, err := http.NewRequest("POST", w.Server.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := Client(OwnerToken).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := post("research.example.com", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(raw), "read") {
		t.Errorf("tools/list under a proxy's host name: %d %s", res.StatusCode, raw)
	}
	// The cap holds a file of 5 MB as base64, and no more.
	big := post("", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"`+strings.Repeat("x", 8<<20)+`"}}`)
	raw, _ = io.ReadAll(big.Body)
	big.Body.Close()
	if big.StatusCode == http.StatusOK {
		t.Errorf("an 8 MB MCP request was accepted: %s", raw[:min(len(raw), 200)])
	}
}

func TestAdminScope(t *testing.T) {
	w := New(t)
	for _, path := range []string{"/admin/stats", "/admin/accounts", "/admin/accounts/U1"} {
		if got := do(t, w, AgentToken, "GET", path, nil); got.status != 403 {
			t.Fatal(path, got.status)
		}
		if got := do(t, w, OwnerToken, "GET", path, nil); got.status != 200 {
			t.Fatal(path, got.status)
		}
	}
	if got := do(t, w, OtherToken, "GET", "/admin/accounts/U1", nil); got.status != 403 {
		t.Fatal(got.status)
	}
}

func TestBotHealthIsTheOwners(t *testing.T) {
	w := New(t)
	if got := do(t, w, AgentToken, "GET", "/admin/bots", nil); got.status != 403 {
		t.Errorf("an agent: %d", got.status)
	}
	if got := do(t, w, OwnerToken, "GET", "/admin/bots", nil); got.status != 200 {
		t.Errorf("the owner: %d", got.status)
	}
}
