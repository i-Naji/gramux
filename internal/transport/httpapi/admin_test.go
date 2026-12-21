package httpapi_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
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

func TestAnAccountIsConnectedByPhoneNumberOverHTTP(t *testing.T) {
	w := New(t)
	u1 := engine.Account{Tenant: "T1", User: "U1"}
	w.Engine.Disconnect(u1)
	w.Engine.Passwords = map[engine.Account]string{u1: "secret"}
	const login = "/admin/accounts/U1/login"
	for path, body := range map[string]any{"/phone": map[string]string{"phone": "+442079460000"}, "/code": map[string]string{"code": fake.LoginCode}, "/resend": nil} {
		if r := do(t, w, AgentToken, "POST", login+path, body); r.status != http.StatusForbidden {
			t.Errorf("%s without the accounts scope: %d %s", path, r.status, r.raw)
		}
	}
	if r := do(t, w, OwnerToken, "POST", login+"/code", map[string]string{"code": "1"}); r.status != http.StatusConflict {
		t.Errorf("a code nobody asked for: %d %s", r.status, r.raw)
	}
	for _, step := range []struct {
		path        string
		body        map[string]string
		state, more string
	}{
		{"/phone", map[string]string{"phone": "+442079460000"}, engine.LoginCode, `"sent":"app","length":5`},
		{"/resend", nil, engine.LoginCode, `"sent":"sms"`},
		{"/code", map[string]string{"code": "54321"}, engine.LoginCode, `"reason":"code_invalid"`},
		{"/code", map[string]string{"code": fake.LoginCode}, engine.LoginPassword, ""},
		{"/password", map[string]string{"password": "secret"}, engine.LoginDone, ""},
	} {
		r := do(t, w, OwnerToken, "POST", login+step.path, step.body)
		if r.status != http.StatusOK || r.body["state"] != step.state || !strings.Contains(r.raw, step.more) {
			t.Fatalf("%s: %d %s", step.path, r.status, r.raw)
		}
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
	for _, path := range []string{"/admin/stats", "/admin/accounts", "/admin/accounts/U1", "/admin/bots"} {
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

// unsure is an authority that cannot look a token up now, or knows it as
// expired.
type unsure struct {
	Grants
	err error
}

func (u unsure) Authenticate(string) (policy.Principal, error) { return policy.Principal{}, u.err }

// A client throws a token away that gets a 401, so one that cannot be
// checked gets another answer.
func TestATokenThatCannotBeCheckedIsNotCalledWrong(t *testing.T) {
	w := New(t)
	for name, c := range map[string]struct {
		err    error
		status int
		says   string
	}{
		"unknown":        {policy.ErrUnknownToken, http.StatusUnauthorized, "a valid bearer token is required"},
		"expired":        {&policy.ExpiredError{At: time.Unix(0, 0)}, http.StatusUnauthorized, "this access expired at 1970-01-01T00:00:00Z"},
		"not answerable": {errors.New("database is locked"), http.StatusServiceUnavailable, "try again"},
	} {
		w.Server = httptest.NewServer(httpapi.New(w.Service, unsure{w.Grants, c.err}, nil, w.DB))
		r := do(t, w, OwnerToken, "GET", "/admin/accounts", nil)
		w.Server.Close()
		if r.status != c.status || !strings.Contains(r.raw, c.says) || strings.Contains(r.raw, "locked") {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
}

// The owner finds the cause in the log; the client's token is not there.
func TestATokenThatCannotBeCheckedIsLogged(t *testing.T) {
	w := New(t)
	var log bytes.Buffer
	w.Service.Log = slog.New(slog.NewTextHandler(&log, nil))
	for _, c := range []struct {
		err  error
		want bool
	}{{errors.New("database is locked"), true}, {policy.ErrUnknownToken, false}} {
		log.Reset()
		h := httpapi.New(w.Service, unsure{w.Grants, c.err}, nil, w.DB)
		req := httptest.NewRequest("GET", "/admin/accounts", nil)
		req.Header.Set("Authorization", "Bearer "+OwnerToken)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got := strings.Contains(log.String(), "database is locked"); got != c.want {
			t.Errorf("%v: the log has it: %v\n%s", c.err, got, log.String())
		}
		if s := log.String(); strings.Contains(s, OwnerToken) || strings.Contains(s, Credential(OwnerToken)[2:]) {
			t.Errorf("the token is in the log:\n%s", s)
		}
	}
}

func TestFailedLoginsAreLoggedOncePerMinutePerAddressAndReadinessFollowsTheWorker(t *testing.T) {
	w := New(t)
	var logs bytes.Buffer
	w.Service.Log = slog.New(slog.NewTextHandler(&logs, nil))
	now := time.Now()
	meter := httpapi.NewMeter(func() time.Time { return now })
	srv := httptest.NewServer(httpapi.New(w.Service, w.Grants, nil, w.DB, meter))
	defer srv.Close()
	get := func(path, token string) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for range 5 {
		get("/admin/accounts", "guess")
	}
	if n := strings.Count(logs.String(), "unknown or expired token"); n != 1 {
		t.Errorf("%d lines for five failed logins from one address, want 1", n)
	}
	if code := get("/readyz", ""); code != 200 {
		t.Fatalf("ready = %d", code)
	}
	meter.Worker(true)
	now = now.Add(30 * time.Second)
	if code := get("/readyz", ""); code != 200 {
		t.Errorf("ready after 30 s of a failing worker = %d", code)
	}
	now = now.Add(time.Minute)
	if code := get("/readyz", ""); code != http.StatusServiceUnavailable {
		t.Errorf("ready after a minute of a failing worker = %d, want 503", code)
	}
	meter.Worker(false)
	if code := get("/readyz", ""); code != 200 {
		t.Errorf("ready after the worker recovered = %d", code)
	}
}
