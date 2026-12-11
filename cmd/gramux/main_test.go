package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"testing"

	"github.com/i-Naji/gramux/internal/config"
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
		{"Boundaries", "calls that name D: 0", "all to T1/U1", "another tenant's token: read 404, start 403",
			"research-only token: start with join 403", "same result over MCP: 5 findings"},
		{"A conversation with a bot", "tools of this token: access, bot_press, bot_read, bot_send, bot_start",
			"Welcome to Shop", "[Plans] [Help]", "(url) Website", "press Plans", "Plans:", "press 1 month",
			`alert "Order created"`, "Order #1", "orders the bot took: 1",
			"a bot that is not on the list: forbidden", "pressing the link button: rejected",
			"the same press again under one key: repeated, orders still 1"},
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

func TestTheLiveEngineNeedsItsCredentialsFromTheEnvironment(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = build(cfg, func(string) string { return "" }, nil)
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_API_ID") {
		t.Fatalf("build without credentials: %v", err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "12345", "TELEGRAM_API_HASH": "x"}
	inst, err := build(cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatalf("build with credentials: %v", err)
	}
	inst.close()
	env["TELEGRAM_API_ID"] = "not-a-number"
	if _, err := build(cfg, func(k string) string { return env[k] }, nil); err == nil {
		t.Error("an API id that is not a number was accepted")
	}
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
