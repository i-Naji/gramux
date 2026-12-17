package config

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestBotAccountsAreChecked(t *testing.T) {
	h := Hash("gmx_x")
	conf := func(engine, account string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"` + engine + `","accounts":[` + account + `],
			"tokens":[{"name":"o","sha256":"` + h + `","tenant":"T","accounts":["B"],"scopes":["accounts"]}]}`
	}
	good := `{"tenant":"T","id":"B","kind":"bot","bot_token_file":"bot.token","allow_users":["user:42"]}`
	c, err := Parse([]byte(conf("gotd", good)), "/cfg/config.json")
	if err != nil {
		t.Fatal(err)
	}
	b := c.Bots()
	for a, bot := range b {
		if a.User != "B" || bot.TokenFile != filepath.FromSlash("/cfg/bot.token") || len(bot.AllowUsers) != 1 || bot.AllowUsers[0] != 42 {
			t.Errorf("bot: %v %+v", a, bot)
		}
	}
	if len(b) != 1 || len(c.Light()) != 0 {
		t.Errorf("bots %v light %v", b, c.Light())
	}
	for name, account := range map[string]string{
		"no token":      `{"tenant":"T","id":"B","kind":"bot"}`,
		"light":         `{"tenant":"T","id":"B","kind":"bot","bot_token_file":"t","mode":"light"}`,
		"session":       `{"tenant":"T","id":"B","kind":"bot","bot_token_file":"t","session":{"string_file":"s"}}`,
		"bad user":      `{"tenant":"T","id":"B","kind":"bot","bot_token_file":"t","allow_users":["@bob"]}`,
		"token on user": `{"tenant":"T","id":"B","bot_token_file":"t"}`,
		"unknown kind":  `{"tenant":"T","id":"B","kind":"channel"}`,
	} {
		if _, err := Parse([]byte(conf("gotd", account)), "/cfg/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := Parse([]byte(conf("fixture", good)), "/cfg/config.json"); err == nil || !strings.Contains(err.Error(), "gotd") {
		t.Errorf("a bot on the fixture: %v", err)
	}
}

func TestApprovalsNeedAPairedBotAccount(t *testing.T) {
	h := Hash("gmx_x")
	conf := func(approvals, approve string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + approvals + `
			"accounts":[{"tenant":"T","id":"main"},{"tenant":"T","id":"cards","kind":"bot","bot_token_file":"t"}],
			"tokens":[{"name":"a","sha256":"` + h + `","tenant":"T","accounts":["main"],"scopes":["chats","read","send"],
			"read_chats":["me"],"send_to":["me"]` + approve + `}]}`
	}
	c, err := Parse([]byte(conf(`"approvals":{"bot":"cards","minutes":5},`, `,"approve":["send","delete"],"approve_chats":["me"]`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if bot, ok := c.ApprovalBot("T"); !ok || bot.User != "cards" || c.ApprovalWindow().Minutes() != 5 {
		t.Errorf("approval bot %v %v window %v", bot, ok, c.ApprovalWindow())
	}
	for name, bad := range map[string]string{
		"no approval bot":    conf("", `,"approve":["send"]`),
		"not a bot":          conf(`"approvals":{"bot":"main"},`, `,"approve":["send"]`),
		"unknown action":     conf(`"approvals":{"bot":"cards"},`, `,"approve":["fly"]`),
		"elicit as a switch": conf(`"approvals":{"bot":"cards","elicit":true},`, ""),
		"elicit for nobody":  conf(`"approvals":{"bot":"cards","elicit":["nobody"]},`, ""),
		"chats without what": conf(`"approvals":{"bot":"cards"},`, `,"approve_chats":["me"]`),
	} {
		if _, err := Parse([]byte(bad), "/c/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestTheOwnerScopeNeedsAnOwnerBot(t *testing.T) {
	h := Hash("gmx_x")
	conf := func(top string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + top + `
			"accounts":[{"tenant":"T","id":"main"},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
			"tokens":[{"name":"a","sha256":"` + h + `","tenant":"T","accounts":["main"],"scopes":["chats","owner"]}]}`
	}
	c, err := Parse([]byte(conf(`"owner_bot":"mybot",`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if bot, ok := c.OwnerBot("T"); !ok || bot.User != "mybot" {
		t.Errorf("owner bot %v %v", bot, ok)
	}
	if bot, ok := c.ApprovalBot("T"); !ok || bot.User != "mybot" {
		t.Errorf("approval cards default to the owner bot: %v %v", bot, ok)
	}
	for name, top := range map[string]string{"none": "", "not a bot": `"owner_bot":"main",`} {
		if _, err := Parse([]byte(conf(top)), "/c/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestNamesThatWouldShareAFileAreRefused(t *testing.T) {
	names := fileNames{}
	if err := errors.Join(names.add("home/alice"), names.add("home/alice"), names.add("home/bob")); err != nil {
		t.Error(err)
	}
	if err := names.add("home/Alice"); (err == nil) != (runtime.GOOS == "linux") {
		t.Errorf("only other capitals: %v", err)
	}
}

func TestWebhooksAreChecked(t *testing.T) {
	conf := func(hook string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",
			"accounts":[{"tenant":"T","id":"qr"},{"tenant":"T","id":"desk","session":{"tdata":"x"}},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
			"webhooks":[` + hook + `]}`
	}
	good := `{"name":"n8n","url":"https://example.com/hook","secret_file":"hook.secret","account":"qr","chats":["*"],"kinds":["new"]}`
	c, err := Parse([]byte(conf(good)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.Webhooks[0].SecretFile != filepath.FromSlash("/c/hook.secret") {
		t.Errorf("secret path %q", c.Webhooks[0].SecretFile)
	}
	for name, hook := range map[string]string{
		"plain http elsewhere": `{"name":"a","url":"http://example.com/h","secret_file":"s","account":"qr","chats":["*"]}`,
		"no chats":             `{"name":"a","url":"https://example.com/h","secret_file":"s","account":"qr"}`,
		"no secret":            `{"name":"a","url":"https://example.com/h","account":"qr","chats":["*"]}`,
		"a light account":      `{"name":"a","url":"https://example.com/h","secret_file":"s","account":"desk","chats":["*"]}`,
		"a bot":                `{"name":"a","url":"https://example.com/h","secret_file":"s","account":"mybot","chats":["*"]}`,
		"unknown kind":         `{"name":"a","url":"https://example.com/h","secret_file":"s","account":"qr","chats":["*"],"kinds":["typing"]}`,
		"unknown account":      `{"name":"a","url":"https://example.com/h","secret_file":"s","account":"nope","chats":["*"]}`,
	} {
		if _, err := Parse([]byte(conf(hook)), "/c/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	local := `{"name":"a","url":"http://127.0.0.1:5678/h","secret_file":"s","account":"qr","chats":["user:1"]}`
	if _, err := Parse([]byte(conf(local)), "/c/config.json"); err != nil {
		t.Errorf("http to this machine: %v", err)
	}
}

func TestCapsDefaultForPeopleNotBots(t *testing.T) {
	conf := func(top, acct string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + top + `
			"accounts":[{"tenant":"T","id":"qr"},{"tenant":"T","id":"quiet"` + acct + `},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
			"tokens":[{"name":"a","sha256":"` + Hash("gmx_x") + `","tenant":"T","accounts":["qr"],"scopes":["chats"],"caps":{"messages_per_day":5}}]}`
	}
	c, err := Parse([]byte(conf("", `,"caps":{}`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	got := c.AccountCaps()
	qr, quiet, bot := got[engine.Account{Tenant: "T", User: "qr"}], got[engine.Account{Tenant: "T", User: "quiet"}], got[engine.Account{Tenant: "T", User: "mybot"}]
	if qr != DefaultCaps || !quiet.None() || !bot.None() {
		t.Errorf("caps: qr %+v quiet %+v bot %+v", qr, quiet, bot)
	}
	if g, _ := GrantOf(c, "gmx_x"); g.Caps.PerDay != 5 {
		t.Errorf("token caps %+v", g.Caps)
	}
	c, _ = Parse([]byte(conf(`"caps":{"messages_per_hour":10,"jitter_seconds":2},`, "")), "/c/config.json")
	if qr := c.AccountCaps()[engine.Account{Tenant: "T", User: "qr"}]; qr.PerHour != 10 || qr.PerDay != 0 || qr.JitterSeconds != 2 {
		t.Errorf("instance caps: %+v", qr)
	}
	if _, err := Parse([]byte(conf(`"caps":{"messages_per_hour":-1},`, "")), "/c/config.json"); err == nil {
		t.Error("a negative cap accepted")
	}
}

func TestAnAccessExpiresAndFoldersAreListed(t *testing.T) {
	conf := func(expires string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",
			"accounts":[{"tenant":"T","id":"qr"}],
			"tokens":[{"name":"a","sha256":"` + Hash("gmx_x") + `","tenant":"T","accounts":["qr"],"scopes":["chats","read"],
			"read_chats":["folder:Work 🧰","me"]` + expires + `}]}`
	}
	past, future := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	c, err := Parse([]byte(conf(`,"expires_at":"`+future+`"`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := GrantOf(c, "gmx_x"); !ok || g.Expires.IsZero() || g.ReadChats[0] != "folder:Work 🧰" {
		t.Errorf("before expiry: %+v %v", g, ok)
	}
	c, _ = Parse([]byte(conf(`,"expires_at":"`+past+`"`)), "/c/config.json")
	if _, ok := GrantOf(c, "gmx_x"); ok {
		t.Error("an expired access still works")
	}
	var expired *policy.ExpiredError
	if _, err := c.Authenticate("gmx_x"); !errors.As(err, &expired) || expired.At.Format(time.RFC3339) != past {
		t.Errorf("expired: %v", err)
	}
	if _, err := Parse([]byte(conf(`,"expires_at":"tomorrow"`)), "/c/config.json"); err == nil {
		t.Error("a made-up time accepted")
	}
}

func TestAlertsNeedAnOwnerBotAndPlainLists(t *testing.T) {
	conf := func(top, alert string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + top + `
			"accounts":[{"tenant":"T","id":"qr"},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
			"alerts":[` + alert + `]}`
	}
	good := `{"name":"money","account":"qr","chats":["*"],"keywords":["invoice"],"mentions":true}`
	if _, err := Parse([]byte(conf(`"owner_bot":"mybot",`, good)), "/c/config.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(conf("", good)), "/c/config.json"); err == nil {
		t.Error("an alert without an owner bot accepted")
	}
	for name, alert := range map[string]string{
		"no chats":       `{"name":"a","account":"qr"}`,
		"a bot account":  `{"name":"a","account":"mybot","chats":["*"]}`,
		"a group sender": `{"name":"a","account":"qr","chats":["*"],"from":["chat:5"]}`,
		"an alias":       `{"name":"a","account":"qr","chats":["me"]}`,
	} {
		if _, err := Parse([]byte(conf(`"owner_bot":"mybot",`, alert)), "/c/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestOAuthOffersNamedAgentAccesses(t *testing.T) {
	conf := func(top, oauth string) string {
		return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + top + `
			"accounts":[{"tenant":"T","id":"qr"},{"tenant":"T","id":"mybot","kind":"bot","bot_token_file":"t"}],
			"tokens":[{"name":"claude","sha256":"` + Hash("gmx_a") + `","tenant":"T","accounts":["qr"],"scopes":["chats"]},
			          {"name":"owner","sha256":"` + Hash("gmx_o") + `","tenant":"T","accounts":["qr"],"scopes":["accounts"]}],
			"oauth":` + oauth + `}`
	}
	c, err := Parse([]byte(conf(`"owner_bot":"mybot",`, `{"issuer":"https://gramux.example","accesses":["claude"]}`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.OAuthAccesses(); len(got) != 1 || got[0].Access != "claude" || got[0].Credential != "t:"+Hash("gmx_a") {
		t.Errorf("offered: %+v", got)
	}
	for name, top := range map[string][2]string{
		"no owner bot":   {"", `{"issuer":"https://gramux.example","accesses":["claude"]}`},
		"plain http":     {`"owner_bot":"mybot",`, `{"issuer":"http://gramux.example","accesses":["claude"]}`},
		"the owner":      {`"owner_bot":"mybot",`, `{"issuer":"https://gramux.example","accesses":["owner"]}`},
		"unknown access": {`"owner_bot":"mybot",`, `{"issuer":"https://gramux.example","accesses":["nope"]}`},
		"none offered":   {`"owner_bot":"mybot",`, `{"issuer":"https://gramux.example","accesses":[]}`},
	} {
		if _, err := Parse([]byte(conf(top[0], top[1])), "/c/config.json"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Who may ask the person in its own client is named. A client that connected
// with OAuth stands for an access without being it.
func TestOnlyTheNamedAccessesAskInTheirClient(t *testing.T) {
	c := &Config{Approvals: &Approvals{Elicit: Elicit{"claude", "B/codex"}}}
	for _, x := range []struct {
		tenant, access, credential string
		want                       bool
	}{{"A", "claude", "t:1", true}, {"B", "codex", "t:2", true}, {"A", "codex", "t:3", false}, {"A", "other", "t:4", false}, {"A", "claude", "o:family", false}, {"A", "claude", "", false}} {
		if got := c.Elicits(policy.Principal{Tenant: x.tenant, Access: x.access, Credential: x.credential}); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
	if (&Config{}).Elicits(policy.Principal{Tenant: "A", Access: "claude", Credential: "t:1"}) {
		t.Error("asked without a list")
	}
}
