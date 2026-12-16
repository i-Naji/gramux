package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	"github.com/i-Naji/gramux/internal/private/privatetest"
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
		{"claude", "Bash", bash, "wrong-label", ""},
		{"codex", "Bash", bash, "wrong-index", ""},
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
				case "wrong-label":
					i := 0
					return app.AskView{AskID: 1, State: "answered", Index: &i, Choice: "Allow once"}, nil
				case "wrong-index":
					i := 1
					return app.AskView{AskID: 1, State: "answered", Index: &i, Choice: app.HookAllow}, nil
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
	if strings.Join(w.token("hook").Scopes, ",") != "ask" {
		t.Fatal("bad grant")
	}
	if privatetest.Want(t, w.tokenFile("hook")); t.Failed() {
		t.Fatal("bad grant")
	}
	before := read(claude)
	w.must("hook", "install")
	backups, _ := filepath.Glob(claude + ".bak-*")
	if len(backups) != 1 || read(backups[0]) != original || before != read(claude) || strings.Count(before, "Waiting for the Gramux owner") != 1 || !strings.Contains(read(codex), "hook codex") || !json.Valid([]byte(before)) {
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
	for i, want := range []string{"answered", "expired", "cancelled"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		done := make(chan error, 1)
		var args []string
		if want == "expired" {
			args = []string{"--wait", "500ms"}
		}
		c, out := w.cli(`{"hook_event_name":"PermissionRequest","cwd":"/project","tool_name":"Bash","tool_input":{"command":"echo test"}}`, false)
		go func() {
			done <- c.runHook(ctx, "codex", args, func(string, string) (*hookClient, error) { return session, nil })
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
		switch want {
		case "answered":
			if err := svc.BotStore.KeepPress(ctx, bot, botstore.Press{Chat: "user:42", FromID: "user:42", Message: 1, Data: button}); err != nil {
				t.Fatal(err)
			}
		case "cancelled":
			w.must("hook", "off")
		}
		err := <-done
		switch want {
		case "answered":
			if err != nil || !strings.Contains(out.String(), `"behavior":"allow"`) {
				t.Fatalf("decision: %s %v", out, err)
			}
		case "expired":
			if !errors.Is(err, context.DeadlineExceeded) || out.Len() != 0 {
				t.Fatalf("timeout: %s %v", out, err)
			}
			testkit.Eventually(t, "question expired", func() bool {
				ended, err := svc.BotStore.EndedQuestions(ctx)
				return err == nil && slices.ContainsFunc(ended, func(q botstore.Question) bool {
					return q.Message == i+1 && q.State == "expired"
				})
			})
		case "cancelled":
			if !errors.Is(err, context.Canceled) || out.Len() != 0 {
				t.Fatalf("off: %s %v", out, err)
			}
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

func TestHookCards(t *testing.T) {
	const folder = "\n📁 project\n\n"
	const ask = "❓ <b>Claude asks</b>"
	const command = "🔐 <b>Claude wants to run a command</b>" + folder
	const edit = "🔐 <b>Claude wants to change a file</b>" + folder
	const terminal = "🔐 <b>Claude needs you in the terminal</b>" + folder
	const hint = "\n\nTap a choice, or reply to this message in your own words."
	for _, tc := range []struct{ tool, input, want string }{
		{"Bash", `{"command":"echo سلام <hi>","timeout":100,"description":"Print & exit"}`, command + "<pre>echo سلام &lt;hi&gt;</pre>\ntimeout: 100\nIt says: Print &amp; exit"},
		{"Edit", `{"file_path":"/src/project/a","old_string":"a\nb","new_string":"<c>","replace_all":false}`, edit + "a\n<pre>-a\n-b\n+&lt;c&gt;</pre>"},
		{"Edit", `{"file_path":"/src/project/a","old_string":"a\nb","new_string":"<c>","replace_all":true}`, edit + "a\n<pre>-a\n-b\n+&lt;c&gt;</pre>\nreplace_all: true"},
		{"Write", `{"file_path":"/src/project2/a","content":"hello"}`, edit + "/src/project2/a\n<pre>+hello</pre>"},
		{"NotebookEdit", `{"notebook_path":"n","new_source":"a","cell_id":"c"}`, edit + "n\n<pre>+a</pre>\ncell_id: c"},
		{"apply_patch", `{"command":"*** Begin Patch\n*** Update File: /src/project/a\n-old\n+new\n*** End Patch"}`, edit + "Update File: a\n<pre>-old\n+new</pre>"},
		{"apply_patch", `{"patch":"*** Begin Patch\n*** Delete File: /other/a\n*** Add File: /src/project/<b>\n+hello\n*** End Patch"}`, edit + "Delete File: /other/a\nAdd File: &lt;b&gt;\n<pre>+hello</pre>"},
		{"Read", `{"file_path":"/src/project/lib/file.go"}`, "🔐 <b>Claude wants to use Read</b>" + folder + "file_path: lib/file.go"},
		{"WebFetch", `{"url":"https://example.org/?a&b","prompt":"Read"}`, "🔐 <b>Claude wants to open a web page</b>" + folder + "https://example.org/?a&amp;b\nprompt: Read"},
		{"mcp__docs__read", `{"where":{"page":42},"notes":"a\nb"}`, "🔐 <b>Claude wants to use read of docs</b>" + folder + "notes:\n<pre>a\nb</pre>\nwhere:\npage: 42"},
		{"Other", `{"name":"<x>"}`, "🔐 <b>Claude wants to use Other</b>" + folder + "name: &lt;x&gt;"},
		{"ExitPlanMode", `{"plan":"**Read** <file>"}`, "📋 <b>Claude has a plan</b>" + folder + "<b>Read</b> &lt;file&gt;\n\nApprove lets Claude start the plan. Its own settings decide which commands ask again."},
		{"ExitPlanMode", `{"plan":"## Check 🙂\nRead [notes](https://example.org/a?b&c)"}`, "📋 <b>Claude has a plan</b>" + folder + "<b>Check 🙂</b>\nRead notes (https://example.org/a?b&amp;c)\n\nApprove lets Claude start the plan. Its own settings decide which commands ask again."},
		{"AskUserQuestion", `{"questions":[{"question":"چای یا قهوه؟","options":[{"label":"چای","description":"سبک"},{"label":"قهوه"}]},{"question":"When?","options":[{"label":"Now"}]}]}`, ask + " · 1 of 2" + folder + "<b>چای یا قهوه؟</b>\n1. چای: سبک\n2. قهوه" + hint + "|" + ask + " · 2 of 2" + folder + "<b>When?</b>\n1. Now" + hint},
		{"Bash", `{"command":"` + strings.Repeat("🙂", 2048) + `"}`, terminal + "The request is too long for one message."},
		{"Bash", `{"command":"echo \u202eabc"}`, terminal + "Some characters change how the request reads."},
		{"AskUserQuestion", `{"questions":[{"question":"First?","options":[{"label":"Yes"}]},{"question":"Last?","options":[{"label":"gmx_secret"}]}]}`, terminal + "The request may hold a secret."},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			cwd := "/src/project"
			if runtime.GOOS == "windows" {
				cwd = `C:\src\project`
				drive := strings.NewReplacer("/src/", "C:/src/", "/other/", "C:/other/")
				tc.input = drive.Replace(tc.input)
				tc.want = strings.NewReplacer("/src/project2/a", `C:\src\project2\a`, "/other/a", `C:\other\a`, "lib/file.go", `lib\file.go`).Replace(tc.want)
			}
			cards, err := (hookEvent{Tool: tc.tool, CWD: cwd, Input: json.RawMessage(tc.input)}).cards("claude")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, card := range cards {
				got = append(got, card.body)
				if strings.HasPrefix(tc.want, terminal) != (len(card.options) == 0) {
					t.Fatalf("buttons %v", card.options)
				}
			}
			if strings.Join(got, "|") != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHookPractice(t *testing.T) {
	c, out := newWorld(t).cli("", false)
	n := 0
	err := c.tryHook(t.Context(), "codex", func(_ context.Context, card hookCard) (app.AskView, error) {
		i := []int{0, 1, 1}[n]
		n++
		return app.AskView{AskID: n, State: "answered", Choice: card.options[i], Index: &i}, nil
	})
	if err != nil || n != 3 || strings.Contains(out.String(), "hookSpecificOutput") {
		t.Fatal(out.String(), err)
	}
	contains(t, out.String(), "Press Allow once", "would run the command once", "Press Coffee", `would use your answer "Coffee"`, "Press Reject", "would stay in plan mode")
}

func TestSetupOffersHook(t *testing.T) {
	for _, tc := range []struct {
		input         string
		installed, on bool
	}{{"\n", false, false}, {"y\n\n", true, false}, {"y\ny\n", true, true}} {
		w := hookWorld(t)
		c, out := w.cli(tc.input, true)
		s := &setup{file: w.cfg, regs: []clientReg{{id: "codex"}}}
		if err := c.offerPairedHook(t.Context(), s, c.prompter()); err != nil {
			t.Fatal(err)
		}
		contains(t, out.String(), "y/N", "permission hook for codex")
		if strings.Contains(out.String(), "--config") {
			t.Fatal(out.String())
		}
		state, err := readHookState(w.cfg)
		if err != nil || (state.ID != "") != tc.on {
			t.Fatal(err, state)
		}
		if tc.installed {
			contains(t, out.String(), "gramux hook on\n", "gramux hook test codex\n")
			contains(t, c.hookSummary(w.cfg), "codex", "/hooks")
			data := fileText(t, filepath.Join(w.home, ".codex", "hooks.json"))
			entry, err := hookEntry(runtime.GOOS, w.exe, w.cfg, "codex")
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			contains(t, data, string(want))
		} else if !strings.Contains(c.hookSummary(w.cfg), "no clients") {
			t.Fatal(c.hookSummary(w.cfg))
		}
	}
}

// The filter holds back values, and lets through code and commands that only
// speak of keys and tokens.
func TestWhatLooksLikeASecretIsHeldBack(t *testing.T) {
	for _, s := range []string{
		`curl --token abc123 x`, `tool --api-key=abc`, `API_KEY=abc123 make`, `export DB_PASSWORD="hunter22"`, `password: "hunter22"`,
		`{"token":"abcdef123"}`, `{\"token\": \"abcdef123\"}`, `apiKey = 'abcdef123'`, `password: correcthorse`, `curl -H "Authorization: Bearer x"`,
		`psql postgres://me:hunter2@db/x`, "-----BEGIN RSA PRIVATE KEY-----", "gmx_abc", "tgs_abc", "sk-abcdefgh", "ghp_abc", "github_pat_abc", "--password abc", "SECRET_VALUE=abc", "AKIAABCDEFGHIJKL", "xoxb-1",
		`Connect-Thing -Token abc123`, `New-User -Password "hunter22"`, `$env:API_KEY = "abc123"`, `$env:DB_PASSWORD='hunter22'`,
	} {
		if !hookSecret.MatchString(s) {
			t.Errorf("shown: %s", s)
		}
	}
	for _, s := range []string{
		`key := value`, `for key := range m {`, `token := next()`, `func token(key string) string {`, `TOKEN=$TOKEN make`, `git log --oneline`, `map[key]: value`,
		`token: string`, `if token == "" {`, `key: val`, `the monkey: banana bread`, `grep -rn "password" docs`, `https://example.org:8080/a`, `go test -run TestToken ./...`,
		`$env:API_KEY = $key`, `New-User -Password $secret`, `Get-Item -Path token`,
	} {
		if hookSecret.MatchString(s) {
			t.Errorf("held back: %s", s)
		}
	}
}

// On Windows Codex runs the hook in whatever shell the user has, so one line has
// to suit them all, and Claude Code starts the program itself.
func TestTheHookCommandOnWindows(t *testing.T) {
	command := func(exe, file, client string) map[string]any {
		t.Helper()
		entry, err := hookEntry("windows", exe, file, client)
		if err != nil {
			t.Fatal(err)
		}
		return entry["hooks"].([]any)[0].(map[string]any)
	}
	if got := command(`C:\my bin\gramux.exe`, `C:\c.json`, "claude"); got["command"] != `C:\my bin\gramux.exe` || fmt.Sprint(got["args"]) != `[hook claude --config C:\c.json]` {
		t.Errorf("claude: %v", got)
	}
	if got := command(`C:\bin\gramux.exe`, `C:\c.json`, "codex"); got["command"] != `C:\bin\gramux.exe hook codex --config C:\c.json` {
		t.Errorf("codex: %v", got)
	}
	if got := command(`C:\my bin\gramux.exe`, `C:\it's\c.json`, "codex"); got["command"] != `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -Command "& 'C:\my bin\gramux.exe' hook codex --config 'C:\it''s\c.json'"` {
		t.Errorf("codex: %v", got)
	}
	if _, err := hookEntry("windows", `C:\100%\gramux.exe`, `C:\c.json`, "codex"); err == nil {
		t.Error("a path that a shell would change was taken")
	}
}
