package config_test

import (
	"path/filepath"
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
	body := strings.Replace(valid, `"accounts": [{"tenant": "home", "id": "main"}]`,
		`"accounts": [{"tenant": "home", "id": "main", "session": {"tdata": "desktop/tdata", "tdata_account": 1, "passcode_file": "pass.txt"}},
		              {"tenant": "home", "id": "second", "session": {"string_file": "/abs/session.txt"}},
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
	if second := src[engine.Account{Tenant: "home", User: "second"}]; second.StringFile != "/abs/session.txt" {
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

func TestATokenThatReadsChatsListsThem(t *testing.T) {
	body := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`,
		`"scopes": ["research", "read"], "sources": ["@a_channel"], "read_chats": ["user:501", "chat:7"]}`, 1)
	c, err := config.Load(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := config.GrantOf(c, "agent-secret"); len(g.ReadChats) != 2 || g.ReadChats[0] != "user:501" {
		t.Errorf("read_chats: %+v", g.ReadChats)
	}
	for name, token := range map[string]string{
		"read without a list": `"scopes": ["research", "read"], "sources": ["@a_channel"]}`,
		"a list without read": `"scopes": ["research"], "sources": ["@a_channel"], "read_chats": ["user:1"]}`,
		"an id that is no id": `"scopes": ["research", "read"], "sources": ["@a_channel"], "read_chats": ["alice"]}`,
	} {
		bad := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, token, 1)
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

func TestATokenThatSendsListsItsChats(t *testing.T) {
	ok := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, `"scopes": ["research", "send"], "sources": ["@a_channel"], "send_to": ["user:5"]}`, 1)
	c, err := config.Load(write(t, ok))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := config.GrantOf(c, "agent-secret"); len(g.SendTo) != 1 || g.SendTo[0] != "user:5" {
		t.Errorf("send_to: %+v", g.SendTo)
	}
	for name, token := range map[string]string{
		"send without a list": `"scopes": ["research", "send"], "sources": ["@a_channel"]}`,
		"a list without send": `"scopes": ["research"], "sources": ["@a_channel"], "send_to": ["user:5"]}`,
		"any chat":            `"scopes": ["research", "send"], "sources": ["@a_channel"], "send_to": ["*"]}`,
		"an id that is no id": `"scopes": ["research", "send"], "sources": ["@a_channel"], "send_to": ["bob"]}`,
	} {
		bad := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, token, 1)
		if _, err := config.Load(write(t, bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Each scope that acts on chats needs the list it acts on.
func TestChatScopesNeedTheirLists(t *testing.T) {
	for _, c := range []struct {
		scope, list string
	}{
		{"mark", `"read_chats": ["user:5"]`},
		{"delete", `"send_to": ["user:5"]`},
		{"organize", `"read_chats": ["user:5"]`},
	} {
		with := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`,
			`"scopes": ["research", "read", "send", "`+c.scope+`"], "sources": ["@a_channel"], "read_chats": ["user:5"], "send_to": ["user:5"]}`, 1)
		if _, err := config.Load(write(t, with)); err != nil {
			t.Errorf("%s with its list: %v", c.scope, err)
		}
		without := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`,
			`"scopes": ["research", "`+c.scope+`"], "sources": ["@a_channel"]}`, 1)
		if _, err := config.Load(write(t, without)); err == nil {
			t.Errorf("%s without %s was accepted", c.scope, c.list)
		}
	}
}

func TestTheContactsScopeNeedsNoList(t *testing.T) {
	with := strings.Replace(valid, `"scopes": ["research"], "sources": ["@a_channel"]}`, `"scopes": ["research", "contacts"], "sources": ["@a_channel"]}`, 1)
	c, err := config.Load(write(t, with))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := config.GrantOf(c, "agent-secret"); !g.Can("contacts") {
		t.Errorf("the grant: %+v", g)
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
