package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

// The service built from a configuration with a bot account treats it as a
// bot: its kind shows, its reads come from what it received, and what it
// cannot do yet is refused plainly. No connection to Telegram is made.
func TestAServiceWithABotAccountWiresItAsABot(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--live", "--config", w.cfg, "--account", "main", "--qr", "--chats", "user:1")
	token := filepath.Join(w.home, "bot.token")
	os.WriteFile(token, []byte("1:x"), 0o600)
	w.must("account", "add", "mybot", "--config", w.cfg, "--bot-token-file", token)
	w.must("access", "add", "botagent", "--config", w.cfg, "--account", "mybot", "--chats", "me")
	cfg, err := config.Load(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	srv := httptest.NewServer(inst.handler)
	defer srv.Close()
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"access","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read","arguments":{"chat":"me"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"presses","arguments":{"chat":"me"}}}`,
	), "--url", srv.URL+"/mcp", "--token-file", w.tokenFile("botagent"), "--tools", "core", "--account", "mybot")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := json.Marshal(answers[3]); !strings.Contains(string(r), `"kind":"bot"`) {
		t.Errorf("access: %s", r)
	}
	if r, _ := json.Marshal(answers[4]); !strings.Contains(string(r), "gramux login --account mybot") {
		t.Errorf("read me before pairing: %s", r)
	}
	// A token of bots alone is offered what a bot can do, and nothing else.
	names := toolNames(t, answers[2])
	if !slices.Equal(names, []string{"access", "audit", "chats", "presses", "read", "wait"}) {
		t.Errorf("tools of a read-only bot token: %v", names)
	}
	if r, _ := json.Marshal(answers[5]); !strings.Contains(string(r), "gramux login --account mybot") {
		t.Errorf("presses in me before pairing: %s", r)
	}
}

// With one tenant the file names the bot; with several it says which tenant
// a bot is for.
func TestAccessAddSetsTheBotsOfItsTenant(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--live", "--config", w.cfg, "--account", "main", "--qr", "--chats", "user:1")
	token := filepath.Join(w.home, "bot.token")
	os.WriteFile(token, []byte("1:x"), 0o600)
	w.must("account", "add", "mybot", "--config", w.cfg, "--bot-token-file", token)
	w.must("access", "add", "one", "--config", w.cfg, "--account", "main", "--chats", "me", "--allow-owner", "--owner-bot", "mybot")
	if raw, _ := os.ReadFile(w.cfg); !strings.Contains(string(raw), `"owner_bot": "mybot"`) {
		t.Errorf("with one tenant:\n%s", raw)
	}
	out, err := w.run("account", "add", "guest", "--config", w.cfg, "--tenant", "work", "--qr")
	if err == nil || !strings.Contains(err.Error(), `{"home": "mybot"}`) {
		t.Fatalf("a second tenant beside one bot: %v\n%s", err, out)
	}
	raw, _ := os.ReadFile(w.cfg)
	os.WriteFile(w.cfg, []byte(strings.Replace(string(raw), `"owner_bot": "mybot"`, `"owner_bot": {"home": "mybot"}`, 1)), 0o600)
	w.must("account", "add", "guest", "--config", w.cfg, "--tenant", "work", "--qr")
	w.must("account", "add", "workbot", "--config", w.cfg, "--tenant", "work", "--bot-token-file", token)
	w.must("access", "add", "two", "--config", w.cfg, "--account", "guest", "--chats", "me", "--send-to", "me", "--profile", "reply",
		"--allow-owner", "--owner-bot", "workbot", "--approve", "send", "--approval-bot", "workbot")
	cfg := w.load()
	if bot, _ := cfg.OwnerBot("home"); bot.User != "mybot" {
		t.Errorf("home's owner bot is now %v", bot)
	}
	if bot, _ := cfg.OwnerBot("work"); bot.User != "workbot" {
		t.Errorf("work's owner bot is %v", bot)
	}
	if bot, _ := cfg.ApprovalBot("work"); bot.User != "workbot" {
		t.Errorf("work's approval bot is %v", bot)
	}
}
