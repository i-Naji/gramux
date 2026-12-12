package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/diag"
)

// daemon starts gramux serve for w's configuration and stops it when the
// test ends.
func (w *world) daemon(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c, out := w.cli("", false)
	done := make(chan error, 1)
	go func() { done <- c.run(ctx, []string{"serve", "--config", w.cfg}) }()
	t.Cleanup(func() {
		// A speculative dial of the clients' shared transport can leave a
		// connection that never sends a request; the server's shutdown
		// waits five seconds for such a one. Close them first.
		http.DefaultClient.CloseIdleConnections()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve: %v\n%s", err, out)
			}
		case <-time.After(10 * time.Second):
			t.Error("serve did not stop")
		}
	})
	base := diag.BaseURL(w.load().Listen)
	for i := 0; i < 200; i++ {
		if diag.Probe(context.Background(), base, "/readyz", time.Second).Status == diag.OK {
			return base
		}
		select {
		case err := <-done:
			t.Fatalf("serve stopped: %v\n%s", err, out)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatal("serve did not become ready")
	return ""
}

// stdio sends MCP lines through the launcher and returns the answers by id.
func (w *world) stdio(t *testing.T, env map[string]string, lines []string, args ...string) (map[float64]map[string]any, error) {
	t.Helper()
	c, out := w.cli(strings.Join(lines, "\n")+"\n", false)
	saved := c.getenv
	c.getenv = func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return saved(k)
	}
	err := c.run(context.Background(), append([]string{"mcp"}, args...))
	answers := map[float64]map[string]any{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if jerr := json.Unmarshal([]byte(l), &m); jerr != nil {
			t.Fatalf("stdout carries something that is not JSON: %q", l)
		}
		if id, ok := m["id"].(float64); ok {
			answers[id] = m
		}
	}
	return answers, err
}

var mcpHello = []string{
	`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"e2e","version":"0"}}}`,
	`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
}

func toolNames(t *testing.T, answer map[string]any) []string {
	t.Helper()
	res, ok := answer["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", answer)
	}
	var names []string
	for _, tool := range res["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	return names
}

func TestOnboardingEndToEndOnAnIsolatedPort(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))

	// Configured but not running: doctor fails and says how to start it.
	out, err := w.run("doctor", "--config", w.cfg)
	if err == nil {
		t.Fatalf("doctor passed with no service:\n%s", out)
	}
	contains(t, out, "[unavailable]", "gramux serve --config", "[skipped]")
	out = w.must("status", "--config", w.cfg)
	contains(t, out, "account    T1/U1: fixture", "access     agent", "next       gramux serve")

	w.daemon(t)
	out = w.must("status", "--config", w.cfg)
	contains(t, out, "running, storage ready")
	out = w.must("doctor", "--config", w.cfg)
	contains(t, out, "[ok]", "owner owner sees U1", "8 tools for agent", "all read-only", "All required checks passed")
	for _, bad := range []string{"send", "download", "chat_mark"} {
		if strings.Contains(out, " "+bad+",") || strings.HasSuffix(strings.Split(out, "all read-only")[0], bad) {
			t.Errorf("doctor lists %s for read-only access:\n%s", bad, out)
		}
	}

	// The launcher as a client registration starts it.
	reg := []string{"--url", diag.BaseURL(w.load().Listen) + "/mcp", "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1"}
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"chat":"user:501","limit":5}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read","arguments":{"chat":"user:502","limit":5}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"send","arguments":{"chat":"user:501","text":"hi","idempotency_key":"k1"}}}`,
	), reg...)
	if err != nil {
		t.Fatal(err)
	}
	names := toolNames(t, answers[2])
	if !slices.Equal(names, []string{"access", "audit", "chats", "find", "inbox", "read", "search", "wait"}) {
		t.Errorf("tools %v", names)
	}
	read, _ := json.Marshal(answers[3])
	if !strings.Contains(string(read), `\"messages\":[`) || strings.Contains(string(read), `"isError":true`) {
		t.Errorf("read user:501: %s", read)
	}
	denied, _ := json.Marshal(answers[4])
	if !strings.Contains(string(denied), "forbidden") {
		t.Errorf("read outside the grant: %s", denied)
	}
	send, _ := json.Marshal(answers[5])
	if !strings.Contains(string(send), `"error"`) && !strings.Contains(string(send), `"isError":true`) {
		t.Errorf("send without send access was not refused: %s", send)
	}

	// The research profile offers this read-only token nothing.
	answers, _ = w.stdio(t, nil, mcpHello, "--url", reg[1], "--token-file", w.tokenFile("agent"), "--tools", "research")
	if names := toolNames(t, answers[2]); !slices.Equal(names, []string{"access"}) {
		t.Errorf("research tools for a read-only token: %v", names)
	}

	// An unknown credential is refused, by the launcher and by doctor.
	bogus := filepath.Join(w.home, "bogus token")
	os.WriteFile(bogus, []byte("gmx_not-a-real-token\n"), 0o600)
	answers, _ = w.stdio(t, nil, mcpHello[:1], "--url", reg[1], "--token-file", bogus)
	if e, _ := json.Marshal(answers[1]); !strings.Contains(string(e), "answered 401") {
		t.Errorf("bogus token: %s", e)
	}
	out, err = w.run("doctor", "--config", w.cfg, "--token-file", bogus)
	if err == nil {
		t.Fatalf("doctor passed with a bogus token:\n%s", out)
	}
	contains(t, out, "does not hold the token of access agent")

	// The older environment variable still works, after GRAMUX_TOKEN.
	tok := strings.TrimSpace(fileText(t, w.tokenFile("agent")))
	answers, err = w.stdio(t, map[string]string{"TELEGRAM_SERVICE_TOKEN": tok}, mcpHello, "--url", reg[1])
	if err != nil || len(toolNames(t, answers[2])) == 0 {
		t.Errorf("TELEGRAM_SERVICE_TOKEN: %v %v", err, answers)
	}
	answers, _ = w.stdio(t, map[string]string{"GRAMUX_TOKEN": tok, "TELEGRAM_SERVICE_TOKEN": "gmx_wrong"}, mcpHello, "--url", reg[1])
	if len(toolNames(t, answers[2])) == 0 {
		t.Error("GRAMUX_TOKEN does not come before TELEGRAM_SERVICE_TOKEN")
	}

	// New access works at once. Where the service could not be told it needs a
	// restart; doctor says so.
	w.must("access", "add", "reader2", "--config", w.cfg, "--chats", "user:501")
	w.must("doctor", "--config", w.cfg, "--access", "reader2")
	if err := os.Rename(w.tokenFile("owner"), w.tokenFile("owner")+".away"); err != nil {
		t.Fatal(err)
	}
	w.must("access", "add", "reader3", "--config", w.cfg, "--chats", "user:501")
	if err := os.Rename(w.tokenFile("owner")+".away", w.tokenFile("owner")); err != nil {
		t.Fatal(err)
	}
	out, err = w.run("doctor", "--config", w.cfg, "--access", "reader3")
	if err == nil {
		t.Fatalf("doctor passed before restart:\n%s", out)
	}
	contains(t, out, "[unauthorized]", "restart gramux serve")

	// A second daemon on the same address is refused.
	if _, err := w.run("serve", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "already answers") {
		t.Errorf("second serve: %v", err)
	}
}

func TestMcpAddAndRemoveHandleConflictsAndMissingClients(t *testing.T) {
	w := newWorld(t)
	codex := w.fakeClient("codex")
	w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg, "--access-name", "codex")

	// Someone else's telegram entry is left alone.
	os.WriteFile(filepath.Join(codex, "telegram.cmd"), []byte("/usr/local/bin/other-telegram"), 0o644)
	os.WriteFile(filepath.Join(codex, "telegram.args"), []byte("serve\n"), 0o644)
	out, err := w.run("mcp", "add", "codex", "--config", w.cfg)
	if err == nil {
		t.Fatalf("replaced an unrelated entry:\n%s", out)
	}
	if cmd, _, _ := registered(t, codex, "telegram"); cmd != "/usr/local/bin/other-telegram" {
		t.Fatalf("entry changed to %s", cmd)
	}
	// Under another name it coexists.
	w.must("mcp", "add", "codex", "--config", w.cfg, "--name", "telegram-gramux")
	if cmd, _, ok := registered(t, codex, "telegram-gramux"); !ok || cmd != w.exe {
		t.Fatalf("second name: %s", cmd)
	}
	// --replace takes the name over.
	w.must("mcp", "add", "codex", "--config", w.cfg, "--replace")
	if cmd, _, _ := registered(t, codex, "telegram"); cmd != w.exe {
		t.Fatalf("replace: %s", cmd)
	}
	// Repeated add is a no-op; a moved binary updates our own entry.
	out = w.must("mcp", "add", "codex", "--config", w.cfg)
	contains(t, out, "already has telegram registered")
	w.exe = filepath.Join(w.home, "new place", "gramux")
	out = w.must("mcp", "add", "codex", "--config", w.cfg)
	contains(t, out, "codex: updated telegram")
	if cmd, _, _ := registered(t, codex, "telegram"); cmd != w.exe {
		t.Fatalf("update: %s", cmd)
	}
	// Dry run changes nothing.
	out = w.must("mcp", "remove", "codex", "--config", w.cfg, "--dry-run")
	contains(t, out, "codex mcp remove telegram")
	if _, _, ok := registered(t, codex, "telegram"); !ok {
		t.Fatal("dry run removed it")
	}
	// Removal keeps the access; --revoke ends it.
	out = w.must("mcp", "remove", "codex", "--config", w.cfg)
	contains(t, out, "removed telegram", "Access codex and its token are kept")
	if _, _, ok := registered(t, codex, "telegram"); ok {
		t.Fatal("still registered")
	}
	w.must("mcp", "remove", "codex", "--config", w.cfg, "--name", "telegram-gramux", "--revoke")
	if _, err := os.Stat(w.tokenFile("codex")); !os.IsNotExist(err) {
		t.Error("revoke kept the token file")
	}
	for _, tk := range w.load().Tokens {
		if tk.Name == "codex" {
			t.Error("revoke kept the access")
		}
	}
	// Removing what is not there is fine.
	out = w.must("mcp", "remove", "codex", "--config", w.cfg)
	contains(t, out, "nothing to remove")

	// A missing client prints the manual entries.
	w.must("access", "add", "claude", "--config", w.cfg, "--chats", "user:501")
	out, err = w.run("mcp", "add", "claude", "--config", w.cfg)
	if err == nil {
		t.Fatal("added to a client that is not installed")
	}
	contains(t, out, "claude is not on PATH", "[mcp_servers.telegram]", "claude mcp add --scope user telegram --", `"mcpServers"`)
	// The owner's credential is never registered.
	if _, err := w.run("mcp", "add", "codex", "--config", w.cfg, "--access", "owner"); err == nil {
		t.Error("registered the owner's access")
	}
}

func TestMcpCursorMergeAndUnsupportedFile(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg, "--access-name", "cursor")
	file := filepath.Join(w.home, "cursor dir", "mcp.json")
	os.MkdirAll(filepath.Dir(file), 0o700)

	// Comments are not plain JSON: refused, with the manual entry.
	os.WriteFile(file, []byte("// mine\n{\"mcpServers\":{}}"), 0o600)
	out, err := w.run("mcp", "add", "cursor", "--config", w.cfg, "--file", file)
	if err == nil {
		t.Fatal("edited a file with comments")
	}
	contains(t, out, "not plain JSON", `"mcpServers"`)

	os.WriteFile(file, []byte(`{"mcpServers":{"telegram":{"command":"/opt/other","args":[]},"db":{"command":"db"}}}`), 0o600)
	if _, err := w.run("mcp", "add", "cursor", "--config", w.cfg, "--file", file); err == nil {
		t.Fatal("replaced an unrelated telegram entry")
	}
	w.must("mcp", "add", "cursor", "--config", w.cfg, "--file", file, "--name", "tg")
	w.must("mcp", "remove", "cursor", "--config", w.cfg, "--file", file, "--name", "tg")
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	json.Unmarshal([]byte(fileText(t, file)), &doc)
	if doc.MCPServers["db"] == nil || doc.MCPServers["telegram"]["command"] != "/opt/other" || doc.MCPServers["tg"] != nil {
		t.Errorf("file after add and remove: %v", doc.MCPServers)
	}
	if b, _ := filepath.Glob(file + ".bak-*"); len(b) != 2 {
		t.Errorf("backups %v", b)
	}
}

func TestSkillInstallKeepsEditsAndForeignSkills(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, "skills dir")
	out := w.must("skill", "install", "--dir", dir)
	contains(t, out, "written: SKILL.md")
	skillFile := filepath.Join(dir, "telegram", "SKILL.md")
	out = w.must("skill", "install", "--dir", dir)
	contains(t, out, "unchanged:")
	if strings.Contains(out, "written:") {
		t.Errorf("second install wrote files:\n%s", out)
	}
	os.WriteFile(skillFile, []byte("my own notes\n"), 0o644)
	out = w.must("skill", "install", "--dir", dir)
	contains(t, out, "kept (edited since installation): SKILL.md")
	if fileText(t, skillFile) != "my own notes\n" {
		t.Fatal("install replaced an edited file")
	}
	out = w.must("skill", "uninstall", "--dir", dir)
	contains(t, out, "kept (edited since installation): SKILL.md", "removed:")
	if fileText(t, skillFile) != "my own notes\n" {
		t.Fatal("uninstall removed an edited file")
	}
	if _, err := os.Stat(filepath.Join(dir, "telegram", "references")); !os.IsNotExist(err) {
		t.Error("uninstall left the references")
	}
	// A telegram skill that gramux did not install is never touched.
	other := filepath.Join(w.home, "other skills")
	os.MkdirAll(filepath.Join(other, "telegram"), 0o755)
	os.WriteFile(filepath.Join(other, "telegram", "SKILL.md"), []byte("someone else's"), 0o644)
	if _, err := w.run("skill", "install", "--dir", other); err == nil {
		t.Fatal("installed over a foreign skill")
	}
	if _, err := w.run("skill", "uninstall", "--dir", other); err == nil {
		t.Fatal("uninstalled a foreign skill")
	}
	if fileText(t, filepath.Join(other, "telegram", "SKILL.md")) != "someone else's" {
		t.Fatal("foreign skill changed")
	}
	// Client targets resolve under HOME.
	w.must("skill", "install", "--client", "claude,codex")
	for _, p := range []string{".claude/skills/telegram/SKILL.md", ".agents/skills/telegram/agents/openai.yaml"} {
		if _, err := os.Stat(filepath.Join(w.home, p)); err != nil {
			t.Error(err)
		}
	}
}

func TestHelpAndInvalidInput(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{"--help"}, {"help"}, {"help", "setup"}, {"setup", "--help"}, {"doctor", "-h"}, {"mcp", "add", "--help"}, {"version"}} {
		if _, err := w.run(args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	out := w.must("help", "mcp")
	contains(t, out, "stdout carries only the protocol")
	for _, args := range [][]string{{"frobnicate"}, {"help", "frobnicate"}, {"setup", "--bogus"}, {"mcp", "list"}, {"account"}, {"access", "add"}, {"skill", "install"}, {"mcp", "add", "vim", "--config", w.cfg}} {
		if _, err := w.run(args...); err == nil {
			t.Errorf("%v succeeded", args)
		}
	}
	// The launcher's own errors stay off stdout.
	c, outBuf := w.cli("", false)
	var errBuf strings.Builder
	c.errOut = &errBuf
	if err := c.run(context.Background(), []string{"mcp", "--bogus"}); err == nil {
		t.Error("bad launcher flag accepted")
	}
	if outBuf.Len() != 0 {
		t.Errorf("launcher wrote to stdout: %q", outBuf.String())
	}
	// No configuration: commands say how to make one.
	if _, err := w.run("serve", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "gramux setup") {
		t.Errorf("serve without config: %v", err)
	}
}

func TestMeSendsToSavedMessagesAndNowhereElse(t *testing.T) {
	w := newWorld(t)
	out := w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t),
		"--profile", "reply", "--chats", "me,user:501", "--send-to", "me")
	contains(t, out, "sends to me (your Saved Messages")
	if got := w.token("agent").SendTo; !slices.Equal(got, []string{"me"}) {
		t.Fatalf("send_to %v", got)
	}
	w.daemon(t)
	url := diag.BaseURL(w.load().Listen) + "/mcp"
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send","arguments":{"chat":"me","text":"note to self","idempotency_key":"self-1"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send","arguments":{"chat":"user:501","text":"not allowed","idempotency_key":"self-2"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read","arguments":{"chat":"me","limit":3}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read","arguments":{"chat":"user:501","limit":1}}}`,
	), "--url", url, "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
	if err != nil {
		t.Fatal(err)
	}
	sent, _ := json.Marshal(answers[3])
	if !strings.Contains(string(sent), `"state":"done"`) || !strings.Contains(string(sent), "user:500") {
		t.Errorf("send to me: %s", sent)
	}
	denied, _ := json.Marshal(answers[4])
	if !strings.Contains(string(denied), "forbidden") {
		t.Errorf("send to someone else with only me allowed: %s", denied)
	}
	// The policy lets "me" through; the fixture keeps no history for it.
	if r, _ := json.Marshal(answers[5]); strings.Contains(string(r), "forbidden") {
		t.Errorf("read me: %s", r)
	}
	if r, _ := json.Marshal(answers[6]); strings.Contains(string(r), `"isError":true`) {
		t.Errorf("read user:501: %s", r)
	}
	// The instructions tell agents about it.
	init, _ := json.Marshal(answers[1])
	if !strings.Contains(string(init), "me is the person's own Saved Messages") {
		t.Errorf("instructions do not mention me: %s", init)
	}
}

func TestUsernamesWorkInAccessAndCalls(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t),
		"--profile", "reply", "--chats", "@alice", "--send-to", "@alice")
	w.daemon(t)
	url := diag.BaseURL(w.load().Listen) + "/mcp"
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"chat":"@alice","limit":2}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send","arguments":{"chat":"@Alice","text":"hi","idempotency_key":"u-1"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"send","arguments":{"chat":"@shop_bot","text":"no","idempotency_key":"u-2"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read","arguments":{"chat":"user:501","limit":1}}}`,
	), "--url", url, "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []float64{3, 4, 6} {
		if r, _ := json.Marshal(answers[id]); strings.Contains(string(r), `"isError":true`) {
			t.Errorf("call %v: %s", id, r)
		}
	}
	if r, _ := json.Marshal(answers[5]); !strings.Contains(string(r), "forbidden") {
		t.Errorf("send to an unlisted username: %s", r)
	}
}

func TestTheAccessToolDescribesTheTokenWithoutSecrets(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t),
		"--profile", "reply", "--chats", "@alice,me", "--send-to", "me")
	w.daemon(t)
	url := diag.BaseURL(w.load().Listen) + "/mcp"
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"chat":"@alice","limit":1}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"access","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"access","arguments":{"account":"U1"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"access","arguments":{"account":"U9"}}}`,
	), "--url", url, "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
	if r, _ := json.Marshal(answers[5]); strings.Contains(string(r), `"isError":true`) {
		t.Errorf("access with its account: %s", r)
	}
	if r, _ := json.Marshal(answers[6]); !strings.Contains(string(r), `"isError":true`) {
		t.Errorf("access with another account: %s", r)
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(answers[4]["result"].(map[string]any)["structuredContent"])
	var v struct {
		Token    string
		Accounts []struct{ ID, Mode string }
		Scopes   []string
		Read     []struct {
			Chat     string
			Resolved map[string]string
		} `json:"read_chats"`
		Login string
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Token != "agent" || len(v.Accounts) != 1 || v.Accounts[0].ID != "U1" || v.Accounts[0].Mode == "" {
		t.Errorf("access: %s", raw)
	}
	resolved := map[string]string{}
	for _, r := range v.Read {
		resolved[r.Chat] = r.Resolved["U1"]
	}
	if resolved["@alice"] != "user:501" || resolved["me"] != "user:500" {
		t.Errorf("resolved aliases: %s", raw)
	}
	if !strings.Contains(v.Login, "gramux login") {
		t.Errorf("login: %q", v.Login)
	}
	if strings.Contains(string(raw), w.token("agent").SHA256) || strings.Contains(string(raw), strings.TrimSpace(fileText(t, w.tokenFile("agent")))) {
		t.Error("access shows the token or its hash")
	}
}

func TestTheAuditLogFromAgentAndOwner(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t),
		"--profile", "reply", "--chats", "user:501", "--send-to", "user:501")
	w.daemon(t)
	url := diag.BaseURL(w.load().Listen) + "/mcp"
	_, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send","arguments":{"chat":"user:501","text":"the vault code is 4711","idempotency_key":"a-1"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send","arguments":{"chat":"user:502","text":"nope","idempotency_key":"a-2"}}}`,
	), "--url", url, "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
	if err != nil {
		t.Fatal(err)
	}
	// The launcher runs calls side by side: ask the audit once they are done.
	answers, err := w.stdio(t, nil, append(mcpHello,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"audit","arguments":{}}}`,
	), "--url", url, "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
	if err != nil {
		t.Fatal(err)
	}
	own, _ := json.Marshal(answers[5]["result"].(map[string]any)["structuredContent"])
	if !strings.Contains(string(own), `"action":"chat send"`) || !strings.Contains(string(own), `"outcome":"forbidden"`) ||
		strings.Contains(string(own), "4711") {
		t.Errorf("the agent's audit: %s", own)
	}
	out := w.must("audit", "--config", w.cfg)
	contains(t, out, "TIME (UTC)", "agent", "T1/U1", "chat send", "user:501", "done", "forbidden", "user:502")
	if strings.Contains(out, "4711") {
		t.Error("the owner's audit shows message text")
	}
	out = w.must("audit", "--config", w.cfg, "--denied", "--json")
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"outcome":"forbidden"`) {
		t.Errorf("denied as JSON: %s", out)
	}
	if out := w.must("audit", "--config", w.cfg, "--access", "nobody"); !strings.Contains(out, "No entries.") {
		t.Errorf("another access: %s", out)
	}
}
