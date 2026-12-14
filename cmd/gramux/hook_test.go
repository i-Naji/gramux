package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/testkit"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
	"github.com/i-Naji/gramux/internal/transport/mcpapi"
)

func TestHookDecisions(t *testing.T) {
	bash := `{"command":"echo <a> & b"}`
	questions := `{"questions":[{"question":"First?","options":[{"label":"A","description":"alpha"}]},{"question":"Next?","options":[{"label":"B"}]}]}`
	for _, tc := range []struct{ client, tool, input, reply, want string }{
		{"claude", "Bash", bash, "Allow once", "allow"},
		{"codex", "Bash", bash, "Deny", "deny"},
		{"codex", "apply_patch", `{"command":"*** Begin Patch"}`, "Allow once", "allow"},
		{"claude", "ExitPlanMode", `{"plan":"Check <b>"}`, "Approve", "allow"},
		{"claude", "ExitPlanMode", `{"plan":"Check <b>"}`, "Reject", "deny"},
		{"claude", "AskUserQuestion", questions, "both", "allow"},
		{"claude", "AskUserQuestion", strings.Replace(questions, `"question"`, `"multiSelect":true,"question"`, 1), "skip", ""},
		{"codex", "mcp__foo__bar", `{"n":42}`, "Deny", "deny"},
		{"claude", "Bash", bash, "typed", ""},
		{"codex", "Bash", bash, "down", ""},
		{"claude", "Bash", bash, "timeout", ""},
		{"claude", "Bash", `{"command":"echo --token=hide-me"}`, "note", ""},
		{"codex", "Bash", `{"command":"` + strings.Repeat("🙂", 2100) + `"}`, "note", ""},
	} {
		t.Run(tc.client+tc.tool+tc.reply, func(t *testing.T) {
			event := hookEvent{Event: permissionEvent, Tool: tc.tool, Input: json.RawMessage(tc.input), CWD: "/a/b/c"}
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out, err := decideHook(ctx, tc.client, event, func(_ context.Context, c hookCard) (app.AskView, error) {
				calls++
				if strings.Contains(c.body, "hide-me") || strings.Contains(c.body, "<a>") {
					t.Fatal(c.body)
				}
				switch tc.reply {
				case "down":
					return app.AskView{}, errors.New("offline")
				case "timeout":
					cancel()
				case "note":
					if len(c.options) > 0 {
						t.Fatal("offered a decision")
					}
					return app.AskView{}, nil
				case "typed":
					return app.AskView{AskID: 1, State: "answered", Text: "Allow once"}, nil
				case "both":
					if calls == 2 {
						return app.AskView{AskID: 2, State: "answered", Text: "Other"}, nil
					}
				}
				i := 0
				if tc.reply == "Reject" || tc.reply == "Deny" {
					i = 1
				}
				return app.AskView{AskID: calls, State: "answered", Index: &i, Choice: c.options[i]}, nil
			})
			if tc.reply == "skip" && calls != 0 || tc.reply != "skip" && calls == 0 {
				t.Fatalf("calls %d", calls)
			}
			if tc.want == "" {
				if len(out) != 0 {
					t.Errorf("unexpected %s", out)
				}
				return
			}
			if err != nil || !strings.Contains(string(out), `"behavior":"`+tc.want+`"`) {
				t.Fatalf("%s %v", out, err)
			}
			if tc.reply == "both" && (calls != 2 || !strings.Contains(string(out), `"answers":{"First?":"A","Next?":"Other"}`) || !strings.Contains(string(out), `"description":"alpha"`)) {
				t.Fatal(string(out))
			}
			if tc.tool == "ExitPlanMode" && tc.want == "allow" && !strings.Contains(string(out), "updatedInput") {
				t.Fatal(string(out))
			}
			if tc.client == "codex" && strings.Contains(string(out), "updatedInput") {
				t.Fatal(string(out))
			}
		})
	}
}

func TestHookSecrets(t *testing.T) {
	for _, value := range []string{"--password abc", "--token=abc", "MY_KEY=abc", "TOKEN=abc", "SECRET_VALUE=abc", "DB_PASSWORD=abc", "Authorization: Bearer abc", "-----BEGIN RSA PRIVATE KEY-----", "gmx_abc", "sk-abc", "ghp_abc", "github_pat_abc", "AKIAEXAMPLE", "xoxb-abc"} {
		if !hookSecret.MatchString(value) {
			t.Errorf("missed %q", value)
		}
	}
}

func hookWorld(t *testing.T) *world {
	w := newWorld(t)
	w.env[configfile.EnvConfig] = w.cfg
	if err := os.MkdirAll(filepath.Dir(w.cfg), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"listen":"127.0.0.1:0","database":"db","sessions":"s","engine":"gotd","owner_bot":"mybot",
 "accounts":[{"tenant":"T","id":"main"},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
 "tokens":[{"name":"a","sha256":"` + config.Hash("fake") + `","tenant":"T","accounts":["main"],"scopes":["chats"]}]}`
	if err := os.WriteFile(w.cfg, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestHookInstallAndFallback(t *testing.T) {
	w := hookWorld(t)
	claude := filepath.Join(w.home, ".claude", "settings.json")
	w.env["CODEX_HOME"] = filepath.Join(w.home, "other codex")
	codex := filepath.Join(w.env["CODEX_HOME"], "hooks.json")
	original := `{ "keep" : [1, 2], "hooks": { "PermissionRequest": [ {"hooks": [{"command":"unrelated"}]} ],"Stop":[] }}`
	if err := os.MkdirAll(filepath.Dir(claude), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	w.must("hook", "install", "--client", "claude,codex", "--dry-run")
	if read(claude) != original {
		t.Fatal("dry run wrote settings")
	}
	w.must("hook", "install", "--client", "claude,codex")
	if strings.Join(w.token("hook").Scopes, ",") != "ask" || mode(t, w.tokenFile("hook")) != 0600 {
		t.Fatal("bad grant")
	}
	before := read(claude)
	w.must("hook", "install")
	backups, _ := filepath.Glob(claude + ".bak-*")
	if len(backups) != 1 || read(backups[0]) != original || before != read(claude) || strings.Count(before, "hook claude") != 1 || !strings.Contains(read(codex), "hook codex") || !json.Valid([]byte(before)) {
		t.Fatal(before)
	}
	if got := w.must("hook", "status"); got != "off\n" {
		t.Fatal(got)
	}
	for _, input := range []string{"bad", `{"hook_event_name":"Unknown"}`, `{"hook_event_name":"PermissionRequest","cwd":"/a/b","tool_name":"Bash","tool_input":{"command":"ls"}}`} {
		c, out := w.cli(input, false)
		c.errOut = io.Discard
		if err := c.run(t.Context(), []string{"hook", "claude"}); err != nil || out.Len() != 0 {
			t.Fatalf("off: %v %q", err, out)
		}
		w.must("hook", "on", "--for", "1m")
		var diagnostic bytes.Buffer
		c.errOut = &diagnostic
		if err := c.run(t.Context(), []string{"hook", "codex", "--wait", "1s"}); err != nil || out.Len() != 0 || strings.Count(diagnostic.String(), "\n") != 1 {
			t.Fatalf("fallback: %v %q %q", err, out, diagnostic.String())
		}
		w.must("hook", "off")
	}
	w.must("hook", "uninstall")
	if read(claude) != original || strings.Contains(read(codex), "hook codex") {
		t.Fatal(read(claude), read(codex))
	}
	if err := os.WriteFile(codex, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.run("hook", "install"); err == nil || read(codex) != "{" || read(claude) != original {
		t.Fatal("damaged invalid files")
	}
}

func TestHookClosedReader(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if closedHookPipe(w) {
		t.Fatal("early disconnect")
	}
	r.Close()
	if !closedHookPipe(w) {
		t.Fatal("missed disconnect")
	}
}

type hookBot struct {
	app.BotWriter
	sent chan string
	next int
}

func (b *hookBot) SendTo(_ context.Context, _ engine.Account, _ string, _ int64, _ string, o engine.SendOptions) (int, error) {
	b.next++
	b.sent <- o.Buttons[0][0].Data
	return b.next, nil
}

func TestHookRoundTrip(t *testing.T) {
	db := testkit.DB(t)
	if _, err := db.Exec(`INSERT INTO bot_owner (tenant,account,owner_id,paired_at) VALUES ('T','bot',42,1)`); err != nil {
		t.Fatal(err)
	}
	bot := engine.Account{Tenant: "T", User: "bot"}
	writer := &hookBot{sent: make(chan string, 2)}
	auth := grants{"hook": {Name: "hook", Tenant: "T", Accounts: []string{"bot"}, Scopes: []string{policy.ScopeAsk}}}
	svc := &app.Service{Now: time.Now, Authority: auth, Actions: journal.NewStore(db, time.Now), Bots: map[engine.Account]bool{bot: true}, OwnerBots: map[string]engine.Account{"T": bot}, BotWriter: writer, BotStore: botstore.New(db, time.Now)}
	api := mcpapi.New(svc)
	defer api.Close()
	h := httpapi.New(svc, auth, api, db)
	session := &hookClient{"http://localhost/mcp", "hook", &http.Client{Transport: inProcess{h, "hook"}}}
	w := hookWorld(t)
	w.must("hook", "on")
	for i, want := range []string{"answered", "cancelled"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		done := make(chan error, 1)
		c, out := w.cli("", false)
		go func() {
			done <- c.runHook(ctx, "test", []string{"codex"}, func(string, string) (*hookClient, error) { return session, nil })
		}()
		var button string
		select {
		case button = <-writer.sent:
		case err := <-done:
			t.Fatalf("before send: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		var state string
		testkit.Eventually(t, "question stored", func() bool {
			return db.QueryRow("SELECT state FROM owner_question WHERE msg_id=?", i+1).Scan(&state) == nil
		})
		if i == 0 {
			if err := svc.BotStore.KeepPress(ctx, bot, botstore.Press{Chat: "user:42", FromID: "user:42", Message: 1, Data: button}); err != nil {
				t.Fatal(err)
			}
		} else {
			w.must("hook", "off")
		}
		err := <-done
		if i == 0 && (err != nil || !strings.Contains(out.String(), `"behavior":"allow"`)) {
			t.Fatalf("decision: %s %v", out, err)
		}
		if i == 1 && (!errors.Is(err, context.Canceled) || out.Len() != 0) {
			t.Fatalf("off: %s %v", out, err)
		}
		if err := db.QueryRow("SELECT state FROM owner_question WHERE msg_id=?", i+1).Scan(&state); err != nil || state != want {
			t.Fatalf("state %s, want %s, err %v", state, want, err)
		}
	}
}

// A command whose letters are shown in another order than they run is not for a
// button.
func TestACommandInDisguiseIsLeftToTheTerminal(t *testing.T) {
	for _, command := range []string{"echo \u202egpj.exe", "echo \\u202egpj.exe"} {
		e := hookEvent{Event: permissionEvent, CWD: "/a/b", Tool: "Bash", Input: []byte(`{"command":"` + command + `"}`)}
		cards, err := e.cards("claude")
		if err != nil || len(cards) != 1 || len(cards[0].options) != 0 {
			t.Errorf("%q: %+v %v", command, cards, err)
		}
	}
}
