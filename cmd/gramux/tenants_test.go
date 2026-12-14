package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/testkit"
)

// The composed service of two tenants: each has its own bots, remote clients
// get an access of the one that offers it, and a session is its opener's.
func TestAServiceOfTwoTenantsKeepsThemApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const tokenA, tokenB = "gmx_a", "gmx_b"
	body := `{"listen":"127.0.0.1:0","database":"service.db","sessions":"sessions","engine":"gotd",
		"owner_bot":{"A":"cards","B":"cards"},"approvals":{"bot":{"B":"spare"}},
		"oauth":{"issuer":"https://gramux.example","accesses":["B/claude"]},
		"accounts":[{"tenant":"A","id":"main"},{"tenant":"A","id":"cards","kind":"bot","bot_token_file":"a"},
			{"tenant":"B","id":"main"},{"tenant":"B","id":"cards","kind":"bot","bot_token_file":"b"},{"tenant":"B","id":"spare","kind":"bot","bot_token_file":"c"}],
		"tokens":[{"name":"claude","sha256":"` + config.Hash(tokenA) + `","tenant":"A","accounts":["main"],"scopes":["chats","research"]},
			{"name":"claude","sha256":"` + config.Hash(tokenB) + `","tenant":"B","accounts":["main"],"scopes":["chats","research"]}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	for tenant, want := range map[string][2]string{"A": {"A/cards", "A/cards"}, "B": {"B/cards", "B/spare"}} {
		if o, a := inst.svc.OwnerBots[tenant], inst.svc.ApprovalBots[tenant]; o.String() != want[0] || a.String() != want[1] {
			t.Errorf("tenant %s: owner bot %s, approval bot %s", tenant, o, a)
		}
	}
	if inst.svc.OAuthTenant() != "B" || inst.live.OnApprovalPress == nil || inst.svc.Identities == nil || inst.svc.BotID == nil {
		t.Errorf("remote clients are asked about in tenant %q", inst.svc.OAuthTenant())
	}
	if w := inst.runner.Handler.(*app.Worker); w.Authority == nil || w.Authority != inst.svc.Authority {
		t.Error("jobs and approvals ask different authorities")
	}

	// A client that was given B's access, with its tokens as OAuth stores them.
	offered := cfg.OAuthAccesses()[0]
	const remote = oauth.Prefix + "remote"
	until := time.Now().Add(time.Hour).Unix()
	if _, err := inst.db.Exec(`INSERT INTO oauth_token (hash, kind, client, access, expires, family, access_credential, grant_digest)
		VALUES (?1, 'access', 'c', 'claude', ?2, 'f', ?3, ?4), ('r', 'refresh', 'c', 'claude', ?2, 'f', ?3, ?4)`, config.Hash(remote), until, offered.Credential, policy.GrantDigest(offered.Grant)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(inst.handler)
	defer srv.Close()
	defer inst.mcp.Close()
	post := func(token, session, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/mcp/session?tools=all", strings.NewReader(body))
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
	res := post(remote, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	id := res.Header.Get("Mcp-Session-Id")
	if res.StatusCode != http.StatusOK || id == "" {
		t.Fatalf("the remote client's session: %d", res.StatusCode)
	}
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	if got := post(remote, id, list).StatusCode; got != http.StatusOK {
		t.Errorf("the remote client: %d", got)
	}
	// Not even the access it stands for.
	for _, token := range []string{tokenA, tokenB} {
		if got := post(token, id, list).StatusCode; got != http.StatusForbidden {
			t.Errorf("another token in its session: %d", got)
		}
	}
	res = post("gmx_nobody", "", list)
	var refused struct {
		Error struct{ Code, Message string }
	}
	if err := json.NewDecoder(res.Body).Decode(&refused); err != nil || res.StatusCode != http.StatusUnauthorized ||
		refused.Error.Code != "unauthorized" || !strings.Contains(res.Header.Get("WWW-Authenticate"), "resource_metadata=") {
		t.Errorf("a token of nobody: %d %+v %v %q", res.StatusCode, refused, err, res.Header.Get("WWW-Authenticate"))
	}
}

// What an owner takes away in the configuration stays away when the old
// configuration comes back, whether the client called meanwhile or not.
func TestARemoteClientDoesNotComeBackWithTheOldConfiguration(t *testing.T) {
	const (
		offered = `"oauth":{"issuer":"https://gramux.example","accesses":["claude","reader"]},`
		swapped = `"oauth":{"issuer":"https://gramux.example","accesses":["reader","claude"]},`
		other   = `"oauth":{"issuer":"https://gramux.example","accesses":["reader"]},`
		remote  = oauth.Prefix + "remote"
	)
	for name, c := range map[string]struct {
		between string
		want    int
	}{
		"nothing changed":        {offered, http.StatusOK},
		"offered in other order": {swapped, http.StatusOK},
		"the block removed":      {"", http.StatusUnauthorized},
		"another access offered": {other, http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			start := func(block string) (*instance, *config.Config) {
				t.Helper()
				body := `{"listen":"127.0.0.1:0","database":"service.db","sessions":"sessions","engine":"gotd","owner_bot":"cards",` + block + `
					"accounts":[{"tenant":"A","id":"main"},{"tenant":"A","id":"cards","kind":"bot","bot_token_file":"a"}],
					"tokens":[{"name":"claude","sha256":"` + config.Hash("gmx_a") + `","tenant":"A","accounts":["main"],"scopes":["chats"]},
						{"name":"reader","sha256":"` + config.Hash("gmx_b") + `","tenant":"A","accounts":["main"],"scopes":["chats"]}]}`
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, err := config.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}
				inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
				if err != nil {
					t.Fatal(err)
				}
				return inst, cfg
			}
			inst, cfg := start(offered)
			p := cfg.OAuthAccesses()[0]
			until := time.Now().Add(time.Hour).Unix()
			if _, err := inst.db.Exec(`INSERT INTO oauth_token (hash, kind, client, access, expires, family, access_credential, grant_digest)
				VALUES (?, 'access', 'c', 'claude', ?, 'f', ?, ?)`, config.Hash(remote), until, p.Credential, policy.GrantDigest(p.Grant)); err != nil {
				t.Fatal(err)
			}
			_ = inst.close()
			inst, _ = start(c.between)
			_ = inst.close()
			inst, _ = start(offered)
			defer inst.close()
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+remote)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rec := httptest.NewRecorder()
			inst.handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("the client afterwards: %d, want %d", rec.Code, c.want)
			}
		})
	}
}

// Who is still let in is settled before anything is served, or nothing is.
func TestAServiceThatCannotLookAtItsClientsDoesNotStart(t *testing.T) {
	path, _ := writeConfig(t, config.EngineFixture)
	db := testkit.DBAt(t, filepath.Join(filepath.Dir(path), "service.db"))
	if _, err := db.Exec(`ALTER TABLE oauth_token RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil); err == nil {
		_ = inst.close()
		t.Error("it started")
	}
}
