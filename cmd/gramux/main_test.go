package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/jobs"
)

func TestTheDemoShowsACompleteAPartialAndAFailedDelivery(t *testing.T) {
	var out bytes.Buffer
	if err := demo(context.Background(), &out); err != nil {
		t.Fatalf("demo: %v\n%s", err, out.String())
	}
	text := out.String()
	sections := strings.Split(text, "\n== ")
	if len(sections) != 6 {
		t.Fatalf("want an introduction and 5 sections, got %d:\n%s", len(sections), text)
	}
	for i, want := range [][]string{
		{"No network"},
		{"1. Completed", "research: complete", "delivery: sent", "findings: 5", "Aria 2.1 stable release"},
		{"2. Partial", "research: partial", "delivery: sent", "+invC", "approval pending"},
		{"3. Failed delivery", "delivery: failed", "result by pull: 200, 5 findings"},
		{"Boundaries", "calls that name D: 0", "all to T1/U1", "another tenant's token: read 404, start 403"},
		{"A conversation with a bot", "Welcome to Shop", "orders the bot took: 1", "repeated, orders still 1"},
	} {
		for _, w := range want {
			if !strings.Contains(sections[i], w) {
				t.Errorf("section %d lacks %q:\n%s", i, w, sections[i])
			}
		}
	}
	if strings.Contains(sections[3], "Saved Messages of T1/U1 received") && !strings.Contains(sections[3], "received 0") {
		t.Errorf("the failed delivery shows a delivered message:\n%s", sections[3])
	}
}

func writeConfig(t *testing.T, engine string, extra ...map[string]any) (path, token string) {
	t.Helper()
	token, hash, err := config.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"listen": "127.0.0.1:0", "database": "service.db", "sessions": "sessions", "engine": engine,
		"accounts": []map[string]string{{"tenant": "T1", "id": "U1"}},
		"tokens": []map[string]any{{
			"name": "owner", "sha256": hash, "tenant": "T1", "accounts": []string{"U1"},
			"scopes": []string{"research", "join", "deliver", "evidence", "accounts", "interact"},
			"bots":   []string{"@shop_bot"},
		}},
	}
	for _, more := range extra {
		for k, v := range more {
			body[k] = v
		}
	}
	raw, _ := json.Marshal(body)
	path = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, token
}

func TestInstanceOnlyExposesMCPAndAdmin(t *testing.T) {
	path, token := writeConfig(t, config.EngineFixture)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	if err := inst.begin(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := inst.work.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	srv := httptest.NewServer(inst.handler)
	defer srv.Close()

	call := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return res.StatusCode, out
	}
	if status, _ := call("POST", "/v1/jobs", "{}"); status != 404 {
		t.Fatal(status)
	}
	if status, _ := call("GET", "/admin/accounts", ""); status != 200 {
		t.Fatal(status)
	}
}

func TestTheLiveEngineNeedsItsCredentialsFromTheEnvironment(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_API_ID") {
		t.Fatalf("build without credentials: %v", err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "12345", "TELEGRAM_API_HASH": "x"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatalf("build with credentials: %v", err)
	}
	inst.close()
	env["TELEGRAM_API_ID"] = "not-a-number"
	if _, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil); err == nil {
		t.Error("an API id that is not a number was accepted")
	}
}

func TestTheLiveEngineFindsSavedCredentialsWithoutTheEnvironment(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.APIID = 4242
	hashFile := filepath.Join(filepath.Dir(path), "api_hash")
	if cfg.APIHashFile != hashFile {
		t.Fatalf("default hash file %q", cfg.APIHashFile)
	}
	if err := os.WriteFile(hashFile, []byte("0123456789abcdef0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err := build(t.Context(), cfg, func(string) string { return "" }, nil); err == nil || !strings.Contains(err.Error(), "only you can read") {
			t.Fatalf("a hash file others can read: %v", err)
		}
	}
	if err := os.Chmod(hashFile, 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatalf("build with saved credentials: %v", err)
	}
	inst.close()
}

func TestTheTokenCommandPrintsATokenAndItsHash(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"token"}, &out, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	var token, hash string
	for _, line := range strings.Split(out.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "token:  "); ok {
			token = v
		}
		if v, ok := strings.CutPrefix(line, "sha256: "); ok {
			hash = v
		}
	}
	if token == "" || hash != config.Hash(token) {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestQuickstartFromFreshConfig(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample map[string]any
	if err = json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	var token string
	for _, row := range sample["tokens"].([]any) {
		var hash string
		token, hash, err = config.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		row.(map[string]any)["sha256"] = hash
	}
	path := filepath.Join(t.TempDir(), "config.json")
	raw, err = json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	srv := httptest.NewServer(inst.handler)
	defer srv.Close()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"chat":"user:501","limit":5}}}
`)
	var out bytes.Buffer
	if err = bridge(context.Background(), in, &out, srv.URL+"/mcp", token); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"name":"read"`) || !strings.Contains(out.String(), `"messages":[`) {
		t.Fatal(out.String())
	}
}

// A worker that panics outside a job's step is started again after a pause,
// and the rest of the service goes on.
func TestAPanicInTheWorkerDoesNotEndTheService(t *testing.T) {
	var log bytes.Buffer
	i := &instance{log: slog.New(slog.NewTextHandler(&log, nil)), work: app.NewWork(nil), svc: &app.Service{},
		runner: &jobs.Runner{}} // no store: claiming a job panics
	if err := i.begin(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := i.work.Stop(context.Background()); err != nil {
		t.Error(err)
	}
	if n := strings.Count(log.String(), "msg=panic"); n != 1 {
		t.Errorf("%d panics in the log, want one and then a pause:\n%s", n, log.String())
	}
}
