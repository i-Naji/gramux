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
			"scopes": []string{"accounts", "interact"},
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
