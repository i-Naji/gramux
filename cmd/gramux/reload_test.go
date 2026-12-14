package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
)

// served is the composed service over a configuration file that a test
// changes. It is not connected to anything.
type served struct {
	path string
	inst *instance
	srv  *httptest.Server
}

// settings are the parts of the file that the tests change.
type settings struct{ tokens, offered, elicit, rest string }

const (
	ownerAccess = `{"name":"owner","sha256":"%owner%","tenant":"A","accounts":["main"],"scopes":["accounts"]}`
	readerOne   = `{"name":"one","sha256":"%one%","tenant":"A","accounts":["main"],"scopes":["chats","research"]}`
	readerTwo   = `{"name":"two","sha256":"%two%","tenant":"A","accounts":["main"],"scopes":["chats","research"]}`
)

func (s *served) write(t *testing.T, c settings) {
	t.Helper()
	body := `{"listen":"127.0.0.1:0","database":"service.db","sessions":"sessions","engine":"gotd","owner_bot":"cards",
		"approvals":{"bot":"cards","elicit":[` + c.elicit + `]},"oauth":{"issuer":"https://gramux.example","accesses":[` + c.offered + `]},` + c.rest + `
		"accounts":[{"tenant":"A","id":"main"},{"tenant":"A","id":"cards","kind":"bot","bot_token_file":"a"}],"tokens":[` + c.tokens + `]}`
	for _, name := range []string{"owner", "one", "two", "new"} {
		body = strings.ReplaceAll(body, "%"+name+"%", config.Hash("gmx_"+name))
	}
	if err := os.WriteFile(s.path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func serving(t *testing.T, c settings) *served {
	t.Helper()
	s := &served{path: filepath.Join(t.TempDir(), "config.json")}
	s.write(t, c)
	cfg, err := config.Load(s.path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}
	if s.inst, err = build(t.Context(), cfg, func(k string) string { return env[k] }, nil); err != nil {
		t.Fatal(err)
	}
	s.srv = httptest.NewServer(s.inst.handler)
	t.Cleanup(func() {
		s.inst.mcp.Close()
		s.srv.Close()
		_ = s.inst.close()
	})
	return s
}

func (s *served) post(t *testing.T, token, path, session, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", s.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

// session opens one with a stream, which the returned channel sees end.
func (s *served) session(t *testing.T, token string) (id string, ended <-chan struct{}) {
	t.Helper()
	res := s.post(t, token, "/mcp/session?tools=all", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	id = res.Header.Get("Mcp-Session-Id")
	if res.StatusCode != 200 || id == "" {
		t.Fatalf("a session: %d", res.StatusCode)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	s.post(t, token, "/mcp/session?tools=all", id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", s.srv.URL+"/mcp/session?tools=all", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Mcp-Session-Id", id)
	stream, err := http.DefaultClient.Do(req)
	if err != nil || stream.StatusCode != 200 {
		t.Fatalf("a stream: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, stream.Body)
		_ = stream.Body.Close()
	}()
	return id, done
}

const listTools = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`

// works reports how a token fares at its next request.
func (s *served) works(t *testing.T, token string) int {
	t.Helper()
	return s.post(t, token, "/mcp?tools=all", "", listTools).StatusCode
}

func (s *served) reload(t *testing.T, token string) (int, app.Reloaded, string) {
	t.Helper()
	res := s.post(t, token, "/admin/reload", "", "")
	raw, _ := io.ReadAll(res.Body)
	var out app.Reloaded
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, string(raw)
}

// waits makes an approval and a job wait for an access, as they are stored.
func (s *served) waits(t *testing.T, p policy.Principal) (approvalID, jobID string) {
	t.Helper()
	grant, _ := json.Marshal(p.Grant)
	digest := policy.GrantDigest(p.Grant)
	r, _, _, err := s.inst.svc.Approvals.Ask(t.Context(), approval.Request{Tenant: p.Tenant, Account: "main", Caller: p.Access, Action: "send", Chat: "user:1",
		Payload: "{}", PayloadHash: p.Credential, Grant: string(grant), Credential: p.Credential, GrantDigest: digest, Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	j, _, err := s.inst.svc.Jobs.Create(t.Context(), jobs.New{Tenant: p.Tenant, Account: "main", Caller: p.Access, Key: p.Credential, Request: []byte("{}"),
		Credential: p.Credential, GrantDigest: digest, Deadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID, j.ID
}

func (s *served) states(t *testing.T, approvalID, jobID string) (string, string) {
	t.Helper()
	r, err := s.inst.svc.Approvals.Get(t.Context(), approvalID)
	if err != nil {
		t.Fatal(err)
	}
	j, _, err := s.inst.svc.Jobs.Get(t.Context(), "A", jobID)
	if err != nil {
		t.Fatal(err)
	}
	return r.State, j.State
}

func over(ended <-chan struct{}) bool {
	select {
	case <-ended:
		return true
	case <-time.After(3 * time.Second):
		return false
	}
}

func TestAReloadEndsWhatWasTakenAway(t *testing.T) {
	narrowed := strings.Replace(readerOne, `"research"`, `"research","contacts"`, 1)
	rotated := strings.Replace(readerOne, "%one%", "%new%", 1)
	for name, c := range map[string]struct {
		tokens string
		want   int
		report func(app.Reloaded) []string
	}{
		"revoked": {ownerAccess + "," + readerTwo, 401, func(r app.Reloaded) []string { return r.Removed }},
		"changed": {ownerAccess + "," + readerTwo + "," + narrowed, 200, func(r app.Reloaded) []string { return r.Changed }},
		"rotated": {ownerAccess + "," + readerTwo + "," + rotated, 401, func(r app.Reloaded) []string { return r.Changed }},
	} {
		t.Run(name, func(t *testing.T) {
			s := serving(t, settings{tokens: ownerAccess + "," + readerOne + "," + readerTwo, offered: `"two"`})
			one, _ := s.inst.svc.Authority.Authenticate("gmx_one")
			two, _ := s.inst.svc.Authority.Authenticate("gmx_two")
			approvalOne, jobOne := s.waits(t, one)
			approvalTwo, jobTwo := s.waits(t, two)
			_, endedOne := s.session(t, "gmx_one")
			idTwo, _ := s.session(t, "gmx_two")

			s.write(t, settings{tokens: c.tokens, offered: `"two"`})
			if got := s.works(t, "gmx_one"); got != 200 {
				t.Fatalf("before the reload: %d", got)
			}
			status, r, raw := s.reload(t, "gmx_owner")
			if status != 200 || !slices.Equal(c.report(r), []string{"A/one"}) || r.Sessions != 1 || r.Approvals != 1 || r.Jobs != 1 || len(r.Restart) != 0 || r.Problem != "" {
				t.Errorf("the answer: %d %s", status, raw)
			}
			if got := s.works(t, "gmx_one"); got != c.want {
				t.Errorf("its next request: %d, want %d", got, c.want)
			}
			if !over(endedOne) {
				t.Error("its stream is still open")
			}
			if a, j := s.states(t, approvalOne, jobOne); a != approval.Failed || j != jobs.Failed {
				t.Errorf("what it left waiting: approval %s, job %s", a, j)
			}
			// The other one notices nothing.
			if got := s.post(t, "gmx_two", "/mcp/session?tools=all", idTwo, listTools).StatusCode; got != 200 {
				t.Errorf("the other access in its session: %d", got)
			}
			if a, j := s.states(t, approvalTwo, jobTwo); a != approval.Pending || j != jobs.Queued {
				t.Errorf("what the other one left waiting: approval %s, job %s", a, j)
			}
		})
	}
}

// A client that connected with OAuth has the access that it was given, and
// loses it with it.
func TestAReloadEndsTheRemoteClientsOfAnAccess(t *testing.T) {
	all := ownerAccess + "," + readerOne + "," + readerTwo
	for name, next := range map[string]settings{
		"not offered any more": {tokens: all, offered: `"two"`},
		"revoked":              {tokens: ownerAccess + "," + readerTwo, offered: `"two"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := serving(t, settings{tokens: all, offered: `"one","two"`})
			one, _ := s.inst.svc.Authority.Authenticate("gmx_one")
			if _, err := s.inst.db.Exec(`INSERT INTO oauth_token (hash, kind, client, access, expires, family, access_credential, grant_digest)
				VALUES (?1, 'access', 'c', 'one', ?2, 'f', ?3, ?4), ('r', 'refresh', 'c', 'one', ?2, 'f', ?3, ?4)`,
				config.Hash(oauth.Prefix+"remote"), time.Now().Add(time.Hour).Unix(), one.Credential, policy.GrantDigest(one.Grant)); err != nil {
				t.Fatal(err)
			}
			remote, err := s.inst.svc.Authority.Authenticate(oauth.Prefix + "remote")
			if err != nil {
				t.Fatal(err)
			}
			id, jobID := s.waits(t, remote)
			_, ended := s.session(t, oauth.Prefix+"remote")
			s.write(t, next)
			if status, r, raw := s.reload(t, "gmx_owner"); status != 200 || len(r.Restart) != 0 || r.Sessions != 1 {
				t.Errorf("%d %s", status, raw)
			}
			if got := s.works(t, oauth.Prefix+"remote"); got != 401 || !over(ended) {
				t.Errorf("the client: %d", got)
			}
			if a, j := s.states(t, id, jobID); a != approval.Failed || j != jobs.Failed {
				t.Errorf("what it left waiting: approval %s, job %s", a, j)
			}
		})
	}
}

func TestAReloadTakesOnlyTheAccesses(t *testing.T) {
	s := serving(t, settings{tokens: ownerAccess + "," + readerOne, offered: `"one"`})
	one, _ := s.inst.svc.Authority.Authenticate("gmx_one")
	if s.inst.svc.ApprovalsByClient(one) {
		t.Fatal("it may already approve in its client")
	}
	s.write(t, settings{tokens: ownerAccess + "," + readerOne + "," + readerTwo, offered: `"one","two"`, elicit: `"one"`,
		rest: `"audit_retention_days":7,"caps":{"messages_per_hour":1},`})
	status, r, raw := s.reload(t, "gmx_owner")
	if status != 200 || !slices.Equal(r.Added, []string{"A/two"}) || !slices.Equal(r.Restart, []string{"audit_retention_days", "caps"}) {
		t.Errorf("%d %s", status, raw)
	}
	if got := s.works(t, "gmx_two"); got != 200 {
		t.Errorf("the new access: %d", got)
	}
	if !s.inst.svc.ApprovalsByClient(one) || len(s.inst.svc.Accesses()) != 3 {
		t.Error("the lists that go by the accesses are the old ones")
	}
	// They are still waiting the next time.
	if _, r, _ := s.reload(t, "gmx_owner"); len(r.Added) != 0 || len(r.Restart) != 2 {
		t.Errorf("the same file again: %+v", r)
	}
}

func TestAnInvalidFileChangesNothing(t *testing.T) {
	s := serving(t, settings{tokens: ownerAccess + "," + readerOne, offered: `"one"`})
	_, ended := s.session(t, "gmx_one")
	for name, body := range map[string]string{"broken": "{", "not valid": `{"listen":"0.0.0.0:1"}`, "gone": ""} {
		if body == "" {
			_ = os.Remove(s.path)
		} else if err := os.WriteFile(s.path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		status, _, raw := s.reload(t, "gmx_owner")
		if status != 400 || !strings.Contains(raw, "config") {
			t.Errorf("%s: %d %s", name, status, raw)
		}
		if got := s.works(t, "gmx_one"); got != 200 {
			t.Errorf("%s: the access afterwards: %d", name, got)
		}
	}
	select {
	case <-ended:
		t.Error("a session was closed")
	default:
	}
}

func TestOnlyTheOwnerReloads(t *testing.T) {
	s := serving(t, settings{tokens: ownerAccess + "," + readerOne + "," + readerTwo, offered: `"one"`})
	s.write(t, settings{tokens: ownerAccess + "," + readerOne, offered: `"one"`})
	for token, want := range map[string]int{"gmx_one": 403, "gmx_nobody": 401} {
		if status, _, raw := s.reload(t, token); status != want {
			t.Errorf("%s: %d %s", token, status, raw)
		}
	}
	if got := s.works(t, "gmx_two"); got != 200 {
		t.Errorf("it was read all the same: %d", got)
	}
	// What is sent along is not a configuration.
	if res := s.post(t, "gmx_owner", "/admin/reload?config=/etc/passwd", "", `{"config":"/etc/passwd"}`); res.StatusCode != 400 {
		t.Errorf("a path in the request: %d", res.StatusCode)
	}
}

func TestAHangUpSignalReloads(t *testing.T) {
	s := serving(t, settings{tokens: ownerAccess + "," + readerOne + "," + readerTwo, offered: `"one"`})
	ctx, cancel := context.WithCancel(t.Context())
	signals, done := make(chan os.Signal, 1), make(chan struct{})
	go func() { defer close(done); s.inst.reloadOn(ctx, signals) }()
	if err := os.WriteFile(s.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	signals <- syscall.SIGHUP
	s.write(t, settings{tokens: ownerAccess + "," + readerOne, offered: `"one"`})
	signals <- syscall.SIGHUP
	for deadline := time.Now().Add(3 * time.Second); s.works(t, "gmx_two") != 401; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the access still works")
		}
	}
	cancel()
	<-done
}

func TestAReloadSaysWhatBecameOfRemoteClientsAndLists(t *testing.T) {
	all := ownerAccess + "," + readerOne + "," + readerTwo
	s := serving(t, settings{tokens: all, offered: `"one","two"`})
	one, _ := s.inst.svc.Authority.Authenticate("gmx_one")
	if _, err := s.inst.db.Exec(`INSERT INTO oauth_token (hash, kind, client, access, expires, family, access_credential, grant_digest)
		VALUES ('a', 'access', 'c', 'one', ?1, 'f', ?2, ?3), ('r', 'refresh', 'c', 'one', ?1, 'f', ?2, ?3)`, time.Now().Add(time.Hour).Unix(), one.Credential, policy.GrantDigest(one.Grant)); err != nil {
		t.Fatal(err)
	}
	s.write(t, settings{tokens: all, offered: `"two"`, elicit: `"one"`})
	if status, r, raw := s.reload(t, "gmx_owner"); status != 200 || r.Clients != 1 || !slices.Equal(r.Lists, []string{"approvals.elicit", "oauth.accesses"}) || len(r.Changed) != 0 {
		t.Errorf("%d %s", status, raw)
	}
	if _, r, raw := s.reload(t, "gmx_owner"); r.Clients != 0 || len(r.Lists) != 0 {
		t.Errorf("the same file again: %s", raw)
	}
}

// The owner of one tenant is not told the names of another's accesses.
func TestAReloadNamesOnlyTheAccessesOfTheCallersTenant(t *testing.T) {
	for tenant, want := range map[string]int{"A": 0, "B": 1} {
		svc := &app.Service{Reload: func(context.Context) (app.Reloaded, error) {
			return app.Reloaded{Added: []string{"A/x"}, Changed: []string{"A/y"}, Removed: []string{"A/z", "B/w"}}, nil
		}}
		r, err := svc.ReloadAccesses(t.Context(), policy.Grant{Tenant: tenant, Scopes: []string{policy.ScopeAccounts}})
		raw, _ := json.Marshal(r)
		other := map[string]string{"A": "B/", "B": "A/"}[tenant]
		if err != nil || strings.Contains(string(raw), other) || r.Elsewhere != 1+2*want {
			t.Errorf("%s is told %s %v", tenant, raw, err)
		}
	}
}

func TestTheOwnerLetsRemoteClientsIn(t *testing.T) {
	s := serving(t, settings{tokens: ownerAccess + "," + readerOne, offered: `"one"`})
	register := func() int {
		t.Helper()
		res, err := http.Post(s.srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["https://claude.ai/cb"]}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if got := register(); got != 403 {
		t.Errorf("a service that was just started: %d", got)
	}
	for _, c := range []struct {
		token, path, body string
		want, register    int
	}{
		{"gmx_one", "/admin/oauth/open", `{}`, 403, 403}, {"gmx_nobody", "/admin/oauth/open", `{}`, 401, 403},
		{"gmx_owner", "/admin/oauth/open", `{"minutes":61}`, 400, 403}, {"gmx_owner", "/admin/oauth/open", `{"minutes":-1}`, 400, 403},
		{"gmx_owner", "/admin/oauth/open", `{}`, 200, 201}, {"gmx_one", "/admin/oauth/close", ``, 403, 201}, {"gmx_owner", "/admin/oauth/close", ``, 200, 403},
		{"gmx_owner", "/admin/oauth/open", `{"minutes":60}`, 200, 201},
	} {
		res := s.post(t, c.token, c.path, "", c.body)
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != c.want || register() != c.register {
			t.Errorf("%s with %s%s: %d %s, then registering %d", c.token, c.path, c.body, res.StatusCode, raw, register())
		}
	}

	// The command, with the owner's token file beside the configuration.
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, []byte(strings.Replace(string(raw), "127.0.0.1:0", strings.TrimPrefix(s.srv.URL, "http://"), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		err := run(t.Context(), append(args, "--config", s.path), &out, func(string) string { return "" })
		return out.String(), err
	}
	if out, err := run("oauth", "open"); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Errorf("without the owner's token: %s %v", out, err)
	}
	file, err := configfile.TokenPath(s.path, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("gmx_owner\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if out, err := run("oauth", "close"); err != nil || register() != 403 {
		t.Errorf("close: %s %v", out, err)
	}
	if out, err := run("oauth", "open", "--minutes", "5"); err != nil || !strings.Contains(out, "until") || register() != 201 {
		t.Errorf("open: %s %v", out, err)
	}
	for _, args := range [][]string{{"oauth", "open", "--minutes", "0"}, {"oauth", "open", "--minutes", "61"}} {
		if out, err := run(args...); err == nil {
			t.Errorf("%v: %s", args, out)
		}
	}
}

// The owner of another tenant than the one that offers accesses does not open.
func TestOnlyTheTenantThatOffersLetsClientsIn(t *testing.T) {
	gate := &door{}
	svc := &app.Service{OAuthDoor: gate, OAuthTenant: func() string { return "A" }}
	owner := policy.Grant{Name: "owner", Tenant: "B", Scopes: []string{policy.ScopeAccounts}}
	if _, err := svc.OpenOAuth(t.Context(), owner, 10); !errors.Is(err, policy.ErrForbidden) || gate.opened != 0 {
		t.Errorf("%v", err)
	}
	owner.Tenant = "A"
	if _, err := svc.OpenOAuth(t.Context(), owner, 0); err != nil || gate.opened != 10*time.Minute {
		t.Errorf("%v %v", err, gate.opened)
	}
	if _, err := (&app.Service{}).OpenOAuth(t.Context(), owner, 10); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without the oauth block: %v", err)
	}
}

type door struct{ opened time.Duration }

func (d *door) Open(t time.Duration) time.Time { d.opened = t; return time.Time{} }
func (d *door) Shut()                          { d.opened = 0 }

// A terminal that is closed during the start, or during an upgrade, sends the
// signal before anything is served. It must not end the process.
func TestAHangUpDuringTheStartIsSurvived(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no such signal")
	}
	path, _ := writeConfig(t, config.EngineGotd)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	err = serve(t.Context(), cfg, func(string) string { // asked for the credentials, early in the start
		if !asked {
			asked = true
			me, err := os.FindProcess(os.Getpid())
			if err == nil {
				err = me.Signal(syscall.SIGHUP)
			}
			if err != nil {
				t.Error(err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return ""
	}, slog.New(slog.DiscardHandler), nil)
	if !asked || err == nil || !strings.Contains(err.Error(), "TELEGRAM_API_ID") {
		t.Errorf("asked %v: %v", asked, err)
	}
}
