package config_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
)

func TestAccountsConnectOnDemandUnlessToldOtherwise(t *testing.T) {
	c, err := config.Load(write(t, valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Idle() != 20*time.Minute {
		t.Errorf("default idle: %v, want 20m", c.Idle())
	}
	always := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": 0},`, 1)
	if c, err := config.Load(write(t, always)); err != nil || c.Idle() != 0 {
		t.Errorf("idle_minutes 0: %v %v", c, err)
	}
	five := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": 5},`, 1)
	if c, err := config.Load(write(t, five)); err != nil || c.Idle() != 5*time.Minute {
		t.Errorf("idle_minutes 5: %v", err)
	}
	negative := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": -1},`, 1)
	if _, err := config.Load(write(t, negative)); err == nil {
		t.Error("a negative idle time was accepted")
	}
}

func TestAnAccountMayUseAnAuthorizationInPlace(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "session.txt")
	quoted, _ := json.Marshal(elsewhere)
	body := strings.Replace(valid, `"accounts": [{"tenant": "home", "id": "main"}]`,
		`"accounts": [{"tenant": "home", "id": "main", "session": {"tdata": "desktop/tdata", "tdata_account": 1, "passcode_file": "pass.txt"}},
		              {"tenant": "home", "id": "second", "session": {"string_file": `+string(quoted)+`}},
		              {"tenant": "home", "id": "third"}]`, 1)
	path := write(t, body)
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	src := c.SessionSources()
	dir := filepath.Dir(path)
	main := src[engine.Account{Tenant: "home", User: "main"}]
	if main.TData != filepath.Join(dir, "desktop/tdata") || main.TDataAccount != 1 || main.PasscodeFile != filepath.Join(dir, "pass.txt") {
		t.Errorf("main: %+v", main)
	}
	if second := src[engine.Account{Tenant: "home", User: "second"}]; second.StringFile != elsewhere {
		t.Errorf("second: %+v", second)
	}
	if _, ok := src[engine.Account{Tenant: "home", User: "third"}]; ok || len(src) != 2 {
		t.Errorf("an account with its own session file has a source: %+v", src)
	}
	for name, session := range map[string]string{
		"both":                     `{"tdata": "a", "string_file": "b"}`,
		"neither":                  `{}`,
		"a passcode without tdata": `{"string_file": "b", "passcode_file": "p"}`,
		"a negative tdata account": `{"tdata": "a", "tdata_account": -1}`,
	} {
		bad := strings.Replace(valid, `"accounts": [{"tenant": "home", "id": "main"}]`,
			`"accounts": [{"tenant": "home", "id": "main", "session": `+session+`}]`, 1)
		if _, err := config.Load(write(t, bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Without max_file_mb a file may be as large as Telegram allows the account.
func TestDownloadsHaveAFolderAndAnOptionalSizeLimit(t *testing.T) {
	path := write(t, valid)
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.FilesDir() != filepath.Join(filepath.Dir(path), "data", "files") || c.MaxFile() != 0 {
		t.Errorf("defaults: %s %d", c.FilesDir(), c.MaxFile())
	}
	set := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "files": "dl", "max_file_mb": 5,`, 1)
	path = write(t, set)
	if c, err := config.Load(path); err != nil || c.FilesDir() != filepath.Join(filepath.Dir(path), "dl") || c.MaxFile() != 5<<20 {
		t.Errorf("set: %v", err)
	}
	noList := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, `"scopes": ["research", "files"], "sources": ["@a_channel"]}`, 1)
	if _, err := config.Load(write(t, noList)); err == nil {
		t.Error("the files scope without a read_chats list was accepted")
	}
}

// A light account shares a session with an app, so it names one.
func TestALightAccountSharesASession(t *testing.T) {
	body := strings.Replace(valid, `"accounts": [{"tenant": "home", "id": "main"}]`,
		`"accounts": [{"tenant": "home", "id": "main"}, {"tenant": "home", "id": "desktop", "session": {"tdata": "t"}}]`, 1)
	c, err := config.Load(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if light := c.Light(); len(light) != 1 || !light[engine.Account{Tenant: "home", User: "desktop"}] {
		t.Errorf("light accounts: %v", light)
	}
	alone := strings.Replace(valid, `"accounts": [{"tenant": "home", "id": "main"}]`, `"accounts": [{"tenant": "home", "id": "main", "mode": "invalid"}]`, 1)
	if _, err := config.Load(write(t, alone)); err == nil {
		t.Error("an invalid mode was accepted")
	}
}

func TestMetricsListenMustBeALoopbackAddress(t *testing.T) {
	for addr, ok := range map[string]bool{"127.0.0.1:9188": true, "[::1]:9188": true, "localhost:9188": true, "0.0.0.0:9188": false, "10.0.0.5:9188": false, "9188": false} {
		doc := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "metrics_listen": "`+addr+`",`, 1)
		if _, err := config.Load(write(t, doc)); (err == nil) != ok {
			t.Errorf("metrics_listen %q: error %v, want accepted %v", addr, err, ok)
		}
	}
}

// A scope over chats needs the list of those chats, and a list needs its
// scope.
func TestChatScopesAndTheirListsGoTogether(t *testing.T) {
	load := func(scopes, lists string) (*config.Config, error) {
		token := `"scopes": ["research"` + scopes + `], "sources": ["@a_channel"]` + lists + `}`
		return config.Load(write(t, strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, token, 1)))
	}
	const read, send = `, "read_chats": ["user:501", "chat:7"]`, `, "send_to": ["user:5"]`
	for _, scopes := range []string{`, "read", "send"`, `, "read", "send", "mark"`, `, "read", "send", "delete"`, `, "read", "send", "organize"`} {
		c, err := load(scopes, read+send)
		if err != nil {
			t.Errorf("%s with both lists: %v", scopes, err)
			continue
		}
		if g, _ := config.GrantOf(c, "agent-secret"); !slices.Equal(g.ReadChats, []string{"user:501", "chat:7"}) || !slices.Equal(g.SendTo, []string{"user:5"}) {
			t.Errorf("%s: %+v", scopes, g)
		}
	}
	c, err := load(`, "read", "send"`, `, "read_chats": ["*"], "read_blocks": ["user:1", "@Bob_1"], "send_to": ["*"], "send_blocks": ["folder:Work"]`)
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := config.GrantOf(c, "agent-secret"); !slices.Equal(g.ReadBlocks, []string{"user:1", "@Bob_1"}) || !slices.Equal(g.SendBlocks, []string{"folder:Work"}) ||
		g.Readable("user:1") || !g.Readable("user:2") || !g.Sendable("user:2") {
		t.Errorf("blocks: %+v", g)
	}
	// A block stands alone, before there is anything to keep it from.
	if _, err := load(`, "read"`, `, "read_chats": ["*"], "send_blocks": ["user:1"]`); err != nil {
		t.Errorf("a block of sending for one that sends nowhere: %v", err)
	}
	if c, err := load(`, "contacts"`, ""); err != nil {
		t.Errorf("contacts, which needs no list: %v", err)
	} else if g, _ := config.GrantOf(c, "agent-secret"); !g.Can("contacts") {
		t.Errorf("contacts: %+v", g)
	}
	for _, bad := range [][2]string{
		{`, "read"`, ""}, {`, "send"`, ""}, {`, "mark"`, ""}, {`, "delete"`, ""}, {`, "organize"`, ""},
		{"", read}, {"", send},
		{`, "read"`, `, "read_chats": ["alice"]`}, {`, "send"`, `, "send_to": ["bob"]`},
		{`, "read"`, `, "read_chats": ["*"], "read_blocks": ["alice"]`}, {`, "send"`, `, "send_to": ["*"], "send_blocks": ["*"]`},
	} {
		if _, err := load(bad[0], bad[1]); err == nil {
			t.Errorf("accepted: scopes%s lists%s", bad[0], bad[1])
		}
	}
}
