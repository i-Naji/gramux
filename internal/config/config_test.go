package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

const valid = `{
  "listen": "127.0.0.1:8787",
  "database": "data/service.db",
  "sessions": "data/sessions",
  "engine": "gotd",
  "accounts": [{"tenant": "home", "id": "main"}],
  "tokens": [
    {"name": "owner", "sha256": "OWNER", "tenant": "home", "accounts": ["main"],
     "scopes": ["research", "join", "deliver", "evidence", "accounts"]},
    {"name": "agent", "sha256": "AGENT", "tenant": "home", "accounts": ["main"],
     "scopes": ["research"], "sources": ["@a_channel"]}
  ]
}`

func write(t *testing.T, body string) string {
	t.Helper()
	body = strings.ReplaceAll(body, "OWNER", config.Hash("owner-secret"))
	body = strings.ReplaceAll(body, "AGENT", config.Hash("agent-secret"))
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestATokenIsKnownOnlyByItsHash(t *testing.T) {
	c, err := config.Load(write(t, valid))
	if err != nil {
		t.Fatal(err)
	}
	g, ok := config.GrantOf(c, "owner-secret")
	if !ok || g.Name != "owner" || g.Tenant != "home" || !g.Can(policy.ScopeDeliver) {
		t.Fatalf("owner grant: %+v %v", g, ok)
	}
	agent, ok := config.GrantOf(c, "agent-secret")
	if !ok || agent.Can(policy.ScopeJoin) || len(agent.Sources) != 1 {
		t.Fatalf("agent grant: %+v %v", agent, ok)
	}
	for _, wrong := range []string{"", "owner", config.Hash("owner-secret"), "owner-secret "} {
		if _, ok := config.GrantOf(c, wrong); ok {
			t.Errorf("%q was accepted as a token", wrong)
		}
	}
	if !c.Accounts()[engine.Account{Tenant: "home", User: "main"}] {
		t.Errorf("accounts: %v", c.Accounts())
	}
}

func TestPathsAreRelativeToTheConfigFile(t *testing.T) {
	path := write(t, valid)
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(path), "data", "service.db"); c.Database != want {
		t.Errorf("database %s, want %s", c.Database, want)
	}
}

func TestAConfigThatWouldMisleadIsRefused(t *testing.T) {
	cases := map[string][2]string{
		"a token written in the file": {`"name": "owner",`, `"name": "owner", "token": "owner-secret",`},
		"a hash that is not SHA-256":  {`"sha256": "OWNER"`, `"sha256": "owner-secret"`},
		"an unknown scope":            {`["research"]`, `["research", "root"]`},
		"a token for an unknown account": {`"accounts": ["main"],
     "scopes": ["research"]`, `"accounts": ["other"], "scopes": ["research"]`},
		"a token without accounts": {`"accounts": ["main"],
     "scopes": ["research"]`, `"accounts": [], "scopes": ["research"]`},
		"an account name with a path":         {`"id": "main"`, `"id": "../main"`},
		"listening beyond this host":          {`127.0.0.1:8787`, `0.0.0.0:8787`},
		"an unknown engine":                   {`"engine": "gotd"`, `"engine": "telethon"`},
		"a source that is not a reference":    {`["@a_channel"]`, `["a_channel"]`},
		"two tokens with one hash":            {`"sha256": "AGENT"`, `"sha256": "OWNER"`},
		"no accounts":                         {`[{"tenant": "home", "id": "main"}]`, `[]`},
		"talking to bots without naming them": {`["research"], "sources"`, `["research", "interact"], "sources"`},
		"a bots list without the scope":       {`["research"], "sources"`, `["research"], "bots": ["@shop_bot"], "sources"`},
		"a bot that is not a username": {`["research"], "sources"`,
			`["research", "interact"], "bots": ["Shop Bot"], "sources"`},
		"an empty bots list": {`["research"], "sources"`, `["research", "interact"], "bots": [], "sources"`},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(valid, edit[0], edit[1], 1)
			if body == valid {
				t.Fatal("the edit did not apply")
			}
			if _, err := config.Load(write(t, body)); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestListeningBeyondThisHostMustBeAskedFor(t *testing.T) {
	body := strings.Replace(valid, `"listen": "127.0.0.1:8787",`, `"listen": "0.0.0.0:8787", "allow_remote": true,`, 1)
	if _, err := config.Load(write(t, body)); err != nil {
		t.Errorf("allow_remote: %v", err)
	}
}

func TestANewTokenMatchesItsHash(t *testing.T) {
	token, hash, err := config.NewToken()
	if err != nil || len(token) < 40 || hash != config.Hash(token) {
		t.Fatalf("token %q hash %q err %v", token, hash, err)
	}
	other, _, _ := config.NewToken()
	if other == token {
		t.Error("two tokens are the same")
	}
}

func TestATokenNamesTheBotsItMayTalkTo(t *testing.T) {
	body := strings.Replace(valid, `["research"], "sources"`, `["research", "interact"], "bots": ["@shop_bot", "*"], "sources"`, 1)
	c, err := config.Load(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := config.GrantOf(c, "agent-secret")
	if !agent.Can(policy.ScopeInteract) || len(agent.Bots) != 2 || agent.Bots[0] != "@shop_bot" {
		t.Errorf("agent grant: %+v", agent)
	}
	if owner, _ := config.GrantOf(c, "owner-secret"); owner.Can(policy.ScopeInteract) || len(owner.Bots) != 0 {
		t.Errorf("owner grant: %+v", owner)
	}
}

// Whether PDFs are read follows the system until the file says.
func TestPDFTextIsOnWhereTheKernelCanLimitIt(t *testing.T) {
	for line, want := range map[string]bool{"": runtime.GOOS == "linux", `"pdf_text": true,`: true, `"pdf_text": false,`: false} {
		c, err := config.Load(write(t, strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd",`+line, 1)))
		if err != nil || c.ReadPDFs() != want {
			t.Errorf("%q: %v %v", line, c, err)
		}
	}
}

func TestTheMirrorIsRefusedWithAWayOut(t *testing.T) {
	_, err := config.Load(write(t, strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "mirror": true,`, 1)))
	if err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("%v", err)
	}
}
