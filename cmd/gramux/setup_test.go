package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/private/privatetest"
)

func TestSetupFixtureNonInteractiveWritesAPrivateReadOnlyInstance(t *testing.T) {
	w := newWorld(t)
	out := w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg)
	contains(t, out, "access         agent (new): read-only; reads user:501", "gramux serve --config", "gramux doctor --config")

	cfg := w.load()
	if cfg.Engine != "fixture" || len(cfg.AccountList) != 1 || cfg.AccountList[0].ID != "U1" {
		t.Fatalf("config %+v", cfg)
	}
	agent := w.token("agent")
	if !slices.Equal(agent.Scopes, []string{"chats", "read"}) || !slices.Equal(agent.ReadChats, []string{"user:501"}) || len(agent.SendTo) != 0 {
		t.Errorf("agent %+v", agent)
	}
	owner := w.token("owner")
	if !slices.Equal(owner.Scopes, []string{"accounts"}) {
		t.Errorf("owner %+v", owner)
	}
	// Relative paths stay relative in the file and resolve beside it.
	raw := fileText(t, w.cfg)
	if !strings.Contains(raw, `"database": "data/gramux.db"`) || strings.Contains(raw, w.home) {
		t.Errorf("file:\n%s", raw)
	}
	if want := filepath.Join(filepath.Dir(w.cfg), "data", "gramux.db"); cfg.Database != want {
		t.Errorf("database %s, want %s", cfg.Database, want)
	}
	// Private files; no token in the configuration or the output.
	privatetest.Want(t, w.cfg)
	privatetest.Want(t, configfile.TokenDir(w.cfg))
	for _, name := range []string{"agent", "owner"} {
		p := w.tokenFile(name)
		privatetest.Want(t, p)
		tok := strings.TrimSpace(fileText(t, p))
		if strings.Contains(raw, tok) || strings.Contains(out, tok) {
			t.Errorf("token %s leaked", name)
		}
	}

	// The same again changes nothing.
	tok := fileText(t, w.tokenFile("agent"))
	fi, _ := os.Stat(w.cfg)
	contains(t, w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg), "agent (unchanged)", "is already as planned")
	if fileText(t, w.cfg) != raw || fileText(t, w.tokenFile("agent")) != tok {
		t.Error("a second setup changed files")
	}
	if fi2, _ := os.Stat(w.cfg); !fi2.ModTime().Equal(fi.ModTime()) || len(backups(t, w.cfg)) != 0 {
		t.Error("a second setup rewrote the configuration")
	}
}

func TestSetupNeverBroadensOrRotatesWithoutBeingAsked(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg)
	before := fileText(t, w.cfg)
	tok := fileText(t, w.tokenFile("agent"))

	out, err := w.run("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502")
	if err == nil || !strings.Contains(err.Error(), "--replace-access") {
		t.Fatalf("broadening without --replace-access: %v\n%s", err, out)
	}
	if fileText(t, w.cfg) != before {
		t.Fatal("refused change wrote the configuration")
	}

	out = w.must("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502", "--replace-access")
	contains(t, out, "agent (updated)")
	if got := w.token("agent").ReadChats; !slices.Equal(got, []string{"user:501", "user:502"}) {
		t.Errorf("read chats %v", got)
	}
	if fileText(t, w.tokenFile("agent")) != tok {
		t.Error("changing permissions rotated the token")
	}
	b := backups(t, w.cfg)
	if len(b) != 1 || fileText(t, b[0]) != before {
		t.Errorf("backup %v", b)
	}

	// A lost token file is not silently replaced.
	os.Remove(w.tokenFile("agent"))
	if _, err := w.run("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502"); err == nil || !strings.Contains(err.Error(), "--rotate") {
		t.Fatalf("missing token without --rotate: %v", err)
	}
	old := w.token("agent").SHA256
	w.must("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502", "--rotate")
	if w.token("agent").SHA256 == old {
		t.Error("rotate kept the hash")
	}
	if configfile.Quote(w.tokenFile("agent")) == "" {
		t.Error("rotated token file")
	}
}

func TestSetupRejectsIncompleteFlagsWithoutWriting(t *testing.T) {
	cases := [][]string{
		{"setup", "--non-interactive"},                                        // which engine
		{"setup", "--non-interactive", "--fixture", "--live"},                 // both
		{"setup", "--non-interactive", "--live"},                              // no account
		{"setup", "--non-interactive", "--live", "--account", "main"},         // no way to authorize
		{"setup", "--non-interactive", "--live", "--account", "main", "--qr"}, // no chats for a live account
		{"setup", "--non-interactive", "--fixture", "--profile", "reply"},     // no recipients
		{"setup", "--non-interactive", "--fixture", "--profile", "research"},  // no sources
		{"setup", "--non-interactive", "--fixture", "--profile", "custom", "--scopes", "accounts"},
		{"setup", "--non-interactive", "--fixture", "--chats", "*"}, // * needs --all-chats
		{"setup", "--non-interactive", "--fixture", "--chats", "../etc"},
		{"setup", "--non-interactive", "--fixture", "--access-name", "../evil"},
		{"setup", "--non-interactive", "--fixture", "--client", "vim"},
		{"setup", "--non-interactive", "--fixture", "--skill"}, // where
		{"setup", "--non-interactive", "--live", "--account", "main", "--tdata", "/nonexistent/tdata", "--chats", "user:1"},
	}
	for _, args := range cases {
		w := newWorld(t)
		out, err := w.run(append(args, "--config", w.cfg)...)
		if err == nil {
			t.Errorf("%v succeeded:\n%s", args, out)
		}
		if _, serr := os.Stat(w.cfg); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%v wrote a configuration", args)
		}
		if _, serr := os.Stat(configfile.TokenDir(w.cfg)); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%v wrote tokens", args)
		}
	}
}

func TestSetupLiveAccountsAndAccessAreExplicit(t *testing.T) {
	w := newWorld(t)
	session := filepath.Join(w.home, "secret dir", "session string.txt")
	os.MkdirAll(filepath.Dir(session), 0o700)
	os.WriteFile(session, []byte("not read by setup"), 0o600)
	tdata := filepath.Join(w.home, "Telegram Desktop", "tdata")
	os.MkdirAll(tdata, 0o700)

	out := w.must("setup", "--non-interactive", "--live", "--config", w.cfg, "--listen", "127.0.0.1:0", "--account", "main", "--qr", "--chats", "user:777")
	contains(t, out, "TELEGRAM_API_ID", "gramux login --account main", "managed login")
	cfg := w.load()
	if cfg.Engine != "gotd" || cfg.AccountList[0].Tenant != "home" || cfg.AccountList[0].Session != nil {
		t.Fatalf("%+v", cfg.AccountList)
	}
	// Another account, in place from a session string; setup reads nothing.
	w.must("account", "add", "work", "--config", w.cfg, "--session-file", session)
	w.must("account", "add", "desk", "--config", w.cfg, "--tdata", tdata, "--tdata-account", "1")
	cfg = w.load()
	if len(cfg.AccountList) != 3 || cfg.AccountList[1].Session.StringFile != session || cfg.AccountList[2].Session.TDataAccount != 1 {
		t.Fatalf("%+v", cfg.AccountList)
	}
	if light := cfg.Light(); !light[accountOf("home", "work")] || light[accountOf("home", "main")] {
		t.Errorf("modes: %v", light)
	}
	if owner := w.token("owner"); !slices.Equal(owner.Accounts, []string{"main", "work", "desk"}) {
		t.Errorf("owner accounts %v", owner.Accounts)
	}
	list := w.must("account", "list", "--config", w.cfg)
	contains(t, list, "home/main", "home/work", "session string file", "light mode")
	if strings.Contains(list, "not read by setup") {
		t.Error("account list showed session material")
	}

	// With several live accounts the agent's are named, never assumed.
	if _, err := w.run("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:1", "--access-name", "second"); err == nil {
		t.Fatal("setup chose a live account by itself")
	}
	w.must("access", "add", "both", "--config", w.cfg, "--account", "main,work", "--chats", "user:1")
	if got := w.token("both").Accounts; !slices.Equal(got, []string{"main", "work"}) {
		t.Errorf("accounts %v", got)
	}
	// A registration of a multi-account access is not bound to one.
	c, buf := w.cli("", false)
	if err := c.run(context.Background(), []string{"mcp", "add", "manual", "--access", "both", "--config", w.cfg}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "--account") {
		t.Errorf("multi-account registration bound to an account:\n%s", buf.String())
	}
	buf.Reset()
	if err := c.run(context.Background(), []string{"mcp", "add", "manual", "--access", "agent", "--config", w.cfg}); err != nil {
		t.Fatal(err)
	}
	contains(t, buf.String(), `"--account"`, `"main"`, "Authorization: Bearer <the contents of")
}

func TestSetupInteractiveFixture(t *testing.T) {
	w := newWorld(t)
	input := strings.Join([]string{
		"2",    // sample chats
		"1",    // read-only
		"",     // chats: user:501
		"n",    // no downloads
		"none", // no clients
		"y",    // write
		"n",    // do not start
	}, "\n") + "\n"
	c, out := w.cli(input, true)
	if err := c.run(context.Background(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out.String(), "What may the agent do?", "will see the chat list", "Write these changes", "Next steps")
	if got := w.token("agent").ReadChats; !slices.Equal(got, []string{"user:501"}) {
		t.Errorf("chats %v", got)
	}
}

func TestSetupInteractiveCancelAndInvalidAnswersWriteNothing(t *testing.T) {
	for name, input := range map[string]string{
		"eof":                "1\n",
		"invalid":            "7\nx\n0\n",
		"declined":           "2\n1\n\nn\nnone\nn\n",
		"every chat refused": "2\n1\n*\nn\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c, out := w.cli(input, true)
			err := c.run(context.Background(), []string{"setup", "--config", w.cfg})
			if err == nil {
				t.Fatalf("setup succeeded:\n%s", out)
			}
			if _, serr := os.Stat(w.cfg); !errors.Is(serr, fs.ErrNotExist) {
				t.Error("wrote a configuration")
			}
		})
	}
}

func TestSetupRegistersClientsAndSkill(t *testing.T) {
	w := newWorld(t)
	codex := w.fakeClient("codex")
	claude := w.fakeClient("claude")
	cursor := filepath.Join(w.home, ".cursor", "mcp.json")
	os.MkdirAll(filepath.Dir(cursor), 0o700)
	os.WriteFile(cursor, []byte(`{"mcpServers":{"github":{"command":"gh-mcp","args":["serve"]}},"theme":"dark"}`), 0o644)

	out := w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg, "--client", "codex,claude,cursor", "--skill")
	contains(t, out, "codex: registered telegram", "claude: registered telegram", "cursor: registered telegram")

	for _, c := range []struct{ state, access string }{{codex, "codex"}, {claude, "claude"}} {
		cmd, args, ok := registered(t, c.state, "telegram")
		if !ok || cmd != w.exe {
			t.Fatalf("%s: %q %v", c.access, cmd, args)
		}
		want := []string{"mcp", "--url", "http://" + w.load().Listen + "/mcp", "--token-file", w.tokenFile(c.access), "--tools", "core", "--account", "U1"}
		if !slices.Equal(args, want) {
			t.Errorf("%s args %q", c.access, args)
		}
	}
	if got := calls(t, claude); !slices.Contains(got, "mcp add --scope user telegram -- "+w.exe+" mcp --url http://"+w.load().Listen+"/mcp --token-file "+w.tokenFile("claude")+" --tools core --account U1") {
		t.Errorf("claude calls %q", got)
	}
	// Cursor keeps everything else.
	var doc map[string]any
	if err := json.Unmarshal([]byte(fileText(t, cursor)), &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if doc["theme"] != "dark" || servers["github"] == nil || servers["telegram"].(map[string]any)["command"] != w.exe {
		t.Errorf("cursor file %v", doc)
	}
	if runtime.GOOS != "windows" && mode(t, cursor) != 0o644 {
		t.Errorf("cursor mode changed to %o", mode(t, cursor))
	}
	// Separate credentials, never the owner's.
	if w.token("codex").SHA256 == w.token("claude").SHA256 {
		t.Error("clients share a token")
	}
	for _, f := range []string{fileText(t, cursor)} {
		if strings.Contains(f, strings.TrimSpace(fileText(t, w.tokenFile("cursor")))) || strings.Contains(f, "owner.token") {
			t.Error("cursor file holds a token or the owner's file")
		}
	}
	for _, d := range []string{".agents/skills/telegram/SKILL.md", ".claude/skills/telegram/SKILL.md", ".claude/skills/telegram/references/messaging.md"} {
		if _, err := os.Stat(filepath.Join(w.home, d)); err != nil {
			t.Error(err)
		}
	}

	// A rerun changes nothing and calls no add or remove.
	before := len(calls(t, codex))
	out = w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--client", "codex,claude,cursor", "--skill")
	contains(t, out, "codex already has telegram registered as it should be", "cursor already has telegram")
	for _, call := range calls(t, codex)[before:] {
		if !strings.HasPrefix(call, "mcp get") {
			t.Errorf("rerun ran %q", call)
		}
	}
}

func TestFirstRunWithNoKnownChatIDs(t *testing.T) {
	w := newWorld(t)
	state := w.fakeClient("codex")
	// Telegram, main, QR, API ID and hash, read only, chat list, no skill, save, no start.
	c, out := w.cli("\n\n\n12345\n"+testAPIHash+"\n\n\nn\ny\nn\n", true)
	if err := c.run(t.Context(), []string{"setup", "--client", "codex", "--config", w.cfg, "--listen", "127.0.0.1:0"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out.String(), "QR code", "chat list and public lookup (no messages)", "gramux login --account main", "include their IDs",
		"An owner bot lets you answer agent questions and permission prompts in Telegram.", "my.telegram.org/apps")
	if strings.Contains(out.String(), testAPIHash) {
		t.Fatal("setup printed the API hash")
	}
	cfg, err := config.Load(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIID != 12345 {
		t.Fatalf("api_id = %d", cfg.APIID)
	}
	if got := strings.TrimSpace(fileText(t, filepath.Join(filepath.Dir(w.cfg), "api_hash"))); got != testAPIHash {
		t.Fatalf("api_hash file holds %q", got)
	}
	if checkPrivateFile(filepath.Join(filepath.Dir(w.cfg), "api_hash")) != fileFine {
		t.Fatal("the api_hash file is not private")
	}
	if strings.Contains(out.String(), "export TELEGRAM_API_ID") {
		t.Fatal("setup still asks for exports after saving the credentials")
	}
	if strings.Contains(out.String(), "Tenant (") || strings.Contains(out.String(), "Accounts the agent may use") {
		t.Fatal("redundant account prompt")
	}
	if _, _, ok := registered(t, state, "telegram"); !ok {
		t.Fatal("missing client registration")
	}
	tok := w.token("codex")
	if !slices.Equal(tok.Scopes, []string{"chats"}) || len(tok.ReadChats) != 0 || len(tok.SendTo) != 0 {
		t.Fatal("unexpected message access")
	}
	w.must("access", "add", "codex", "--account", "main", "--chats", "user:123", "--replace-access", "--config", w.cfg)
	edited := w.token("codex")
	if !slices.Equal(edited.ReadChats, []string{"user:123"}) || edited.SHA256 != tok.SHA256 {
		t.Fatal("expected the existing registration to gain read access to one chat")
	}
}

func TestABotAccountIsAddedWithAPrivateTokenFile(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--live", "--config", w.cfg, "--account", "main", "--qr", "--chats", "user:1")
	token := filepath.Join(w.home, "bot token")
	os.WriteFile(token, []byte("123:abc"), 0o600)
	privatetest.Share(t, token)
	if _, err := w.run("account", "add", "mybot", "--config", w.cfg, "--bot-token-file", token); err == nil || !strings.Contains(err.Error(), private.Advice(token)) {
		t.Fatalf("a token others can read: %v", err)
	}
	if err := private.Protect(token); err != nil {
		t.Fatal(err)
	}
	out := w.must("account", "add", "mybot", "--config", w.cfg, "--bot-token-file", token, "--allow-users", "user:42")
	contains(t, out, "bot, token file", "gramux login --account mybot")
	if strings.Contains(out, "123:abc") || strings.Contains(fileText(t, w.cfg), "123:abc") {
		t.Error("the token leaked")
	}
	cfg := w.load()
	bot := cfg.AccountList[1]
	if !bot.IsBot() || bot.BotToken != token || len(bot.AllowUsers) != 1 || cfg.Light()[accountOf("home", "mybot")] {
		t.Errorf("bot account %+v", bot)
	}
	if owner := w.token("owner"); !slices.Contains(owner.Accounts, "mybot") {
		t.Errorf("the owner cannot pair it: %v", owner.Accounts)
	}
	contains(t, w.must("status", "--config", w.cfg), "home/mybot: bot (token file")
	for _, args := range [][]string{
		{"account", "add", "b2", "--config", w.cfg, "--bot-token-file", token, "--qr"},
		{"account", "add", "b3", "--config", w.cfg, "--allow-users", "user:1", "--qr"},
		{"account", "add", "b4", "--config", w.cfg, "--bot-token-file", token, "--allow-users", "@bob"},
	} {
		if _, err := w.run(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

const testAPIHash = "0123456789abcdef0123456789abcdef"

func TestSetupSavesTheAPICredentialsFromTheEnvironment(t *testing.T) {
	w := newWorld(t)
	w.env["TELEGRAM_API_ID"] = "777"
	w.env["TELEGRAM_API_HASH"] = testAPIHash
	out := w.must("setup", "--live", "--non-interactive", "--config", w.cfg, "--account", "main", "--qr", "--chats", "me", "--listen", "127.0.0.1:0")
	contains(t, out, "id 777 (saved in the configuration)", "API hash written to")
	cfg, err := config.Load(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIID != 777 || cfg.APIHashFile != filepath.Join(filepath.Dir(w.cfg), "api_hash") {
		t.Fatalf("api_id %d, api_hash_file %s", cfg.APIID, cfg.APIHashFile)
	}
	// The service now finds both without the environment.
	creds, err := apiCredentials(cfg, func(string) string { return "" })
	if err != nil || !creds.complete() || creds.ID != 777 || creds.Hash != testAPIHash {
		t.Fatalf("credentials %+v, %v", creds, err)
	}
	// A rerun with the same values writes nothing.
	out = w.must("setup", "--non-interactive", "--config", w.cfg, "--account", "main", "--chats", "me")
	contains(t, out, "id 777 (kept in the configuration); hash kept")
}

func TestSetupRefusesABotTokenAsTheAPIHash(t *testing.T) {
	w := newWorld(t)
	w.env["TELEGRAM_API_ID"] = "777"
	w.env["TELEGRAM_API_HASH"] = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	_, err := w.run("setup", "--live", "--non-interactive", "--config", w.cfg, "--account", "main", "--qr", "--chats", "me")
	if err == nil || !strings.Contains(err.Error(), "bot token") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(w.cfg); err == nil {
		t.Fatal("setup wrote a configuration")
	}
}

func TestAConfigurationUnderAnotherNameIsFoundNotReplaced(t *testing.T) {
	w := newWorld(t)
	other := filepath.Join(w.home, ".config", "gramux", "live.json")
	w.must("setup", "--fixture", "--non-interactive", "--config", other, "--chats", "me")
	def := filepath.Join(w.home, ".config", "gramux", "config.json")

	out, err := w.run("status")
	if err == nil {
		t.Fatal("status passed without the default configuration")
	}
	contains(t, out, "live.json beside it is a Gramux configuration with 1 account", "--config "+configfile.Quote(other))
	if strings.Contains(out, "gramux setup") {
		t.Fatal("status sends the user to setup although a configuration is beside the default")
	}
	if _, err := w.run("serve"); err == nil || !strings.Contains(err.Error(), "live.json beside it") {
		t.Fatalf("serve: %v", err)
	}
	if _, err := w.run("access", "list"); err == nil || !strings.Contains(err.Error(), "live.json beside it") {
		t.Fatalf("access list: %v", err)
	}
	// Setup stops rather than begin a second configuration there.
	if _, err := w.run("setup", "--fixture", "--non-interactive", "--chats", "me"); err == nil || !strings.Contains(err.Error(), "pass --config") {
		t.Fatalf("setup: %v", err)
	}
	if _, err := os.Stat(def); err == nil {
		t.Fatal("setup began a second configuration")
	}
	// Asked, it uses the one that is there.
	c, buf := w.cli("1\n\n\n\n\n\n", true)
	if err := c.run(t.Context(), []string{"setup", "--fixture", "--chats", "me", "--yes"}); err != nil {
		t.Fatalf("%v\n%s", err, buf)
	}
	contains(t, buf.String(), "Use "+other, "Next time, pass --config")
	if _, err := os.Stat(def); err == nil {
		t.Fatal("interactive setup began a second configuration")
	}
	// Named explicitly, a second configuration there would share the other one's
	// tokens, and setup says whose they are rather than asking to delete them.
	_, err = w.run("setup", "--fixture", "--non-interactive", "--config", def, "--chats", "me")
	if err == nil || !strings.Contains(err.Error(), "in live.json, beside this configuration") || strings.Contains(err.Error(), "remove it") {
		t.Fatalf("second configuration: %v", err)
	}
}

func TestAccessGrantAddsOneThingAndKeepsTheRest(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--chats", "me", "--listen", freeAddr(t))
	w.must("access", "add", "helper", "--account", "U1", "--chats", "user:1", "--expires", "2030-01-01T00:00:00Z", "--config", w.cfg)
	before := w.token("helper")

	out := w.must("access", "grant", "helper", "--chats", "user:2", "--send-to", "me", "--allow-files", "--config", w.cfg)
	contains(t, out, "before:", "after:", "Its tools are now")
	after := w.token("helper")
	if !slices.Equal(after.ReadChats, []string{"user:1", "user:2"}) || !slices.Equal(after.SendTo, []string{"me"}) {
		t.Fatalf("after grant: %+v", after)
	}
	if after.ExpiresAt != before.ExpiresAt || after.SHA256 != before.SHA256 {
		t.Fatal("grant lost the expiry or changed the token")
	}

	w.must("access", "ungrant", "helper", "--chats", "user:1", "--files", "--config", w.cfg)
	less := w.token("helper")
	if !slices.Equal(less.ReadChats, []string{"user:2"}) || slices.Contains(less.Scopes, "files") || !slices.Contains(less.Scopes, "send") {
		t.Fatalf("after ungrant: %+v", less)
	}
	if _, err := w.run("access", "grant", "nobody", "--chats", "me", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "no access called nobody") {
		t.Fatalf("grant to a missing access: %v", err)
	}
	if _, err := w.run("access", "grant", "helper", "--config", w.cfg); err == nil {
		t.Fatal("a grant of nothing passed")
	}
}
