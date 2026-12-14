package config

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// shared is a configuration of two tenants, A and B, each with a person and
// a bot of the same names, and an access called claude.
func shared(top, tokens string) string {
	return `{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd",` + top + `
		"accounts":[{"tenant":"A","id":"main"},{"tenant":"A","id":"cards","kind":"bot","bot_token_file":"a"},
		            {"tenant":"B","id":"main"},{"tenant":"B","id":"cards","kind":"bot","bot_token_file":"b"},{"tenant":"B","id":"spare","kind":"bot","bot_token_file":"c"}],
		"tokens":[{"name":"claude","sha256":"` + Hash("gmx_a") + `","tenant":"A","accounts":["main"],"scopes":["chats"]},
		          {"name":"claude","sha256":"` + Hash("gmx_b") + `","tenant":"B","accounts":["main"],"scopes":["chats","send"],"send_to":["user:1"]}` + tokens + `]}`
}

func TestAnAccessNameIsUniqueInItsTenant(t *testing.T) {
	if _, err := Parse([]byte(shared("", "")), "/c/config.json"); err != nil {
		t.Fatalf("one name in two tenants: %v", err)
	}
	_, err := Parse([]byte(shared("", `,{"name":"claude","sha256":"`+Hash("gmx_c")+`","tenant":"B","accounts":["main"],"scopes":["chats"]}`)), "/c/config.json")
	if err == nil || !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "B") {
		t.Errorf("one name twice in a tenant: %v", err)
	}
}

func TestOAuthOffersTheAccessesOfOneTenant(t *testing.T) {
	const bots = `"owner_bot":{"A":"cards","B":"cards"},`
	offer := func(accesses string) string {
		return bots + `"oauth":{"issuer":"https://gramux.example","accesses":[` + accesses + `]},`
	}
	c, err := Parse([]byte(shared(offer(`"B/claude"`), "")), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	got := c.OAuthAccesses()
	if len(got) != 1 || got[0].Tenant != "B" || got[0].Access != "claude" || got[0].Credential != "t:"+Hash("gmx_b") || !got[0].Grant.Can("send") {
		t.Errorf("offered: %+v", got)
	}
	extra := `,{"name":"reader","sha256":"` + Hash("gmx_r") + `","tenant":"B","accounts":["main"],"scopes":["chats"]}`
	if c, err = Parse([]byte(shared(offer(`"reader","B/claude"`), extra)), "/c/config.json"); err != nil || len(c.OAuthAccesses()) != 2 || c.OAuthAccesses()[0].Access != "reader" {
		t.Errorf("a name that fits one access: %v", err)
	}
	if c, err = Parse([]byte(shared(offer(`"B/claude","reader","B/claude"`), extra)), "/c/config.json"); err != nil || len(c.OAuthAccesses()) != 2 {
		t.Errorf("an access listed twice is offered once: %v", err)
	}
	for name, bad := range map[string]struct{ accesses, says string }{
		"a name that fits two": {`"claude"`, `"A/claude"`},
		"two tenants":          {`"A/claude","reader"`, "one tenant"},
		"of nobody":            {`"C/claude"`, "C/claude"},
	} {
		if _, err := Parse([]byte(shared(offer(bad.accesses), extra)), "/c/config.json"); err == nil || !strings.Contains(err.Error(), bad.says) || !strings.Contains(err.Error(), "oauth.accesses") {
			t.Errorf("%s: %v", name, err)
		}
	}
	onlyA := `"owner_bot":{"A":"cards"},"oauth":{"issuer":"https://gramux.example","accesses":["B/claude"]},`
	if _, err := Parse([]byte(shared(onlyA, "")), "/c/config.json"); err == nil || !strings.Contains(err.Error(), "tenant B") {
		t.Errorf("no owner bot in the tenant of the accesses: %v", err)
	}
}

func TestEachTenantHasItsOwnBots(t *testing.T) {
	c, err := Parse([]byte(shared(`"owner_bot":{"A":"cards","B":"B/spare"},"approvals":{"bot":{"B":"cards"}},`, "")), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[string][2]string{"A": {"cards", "cards"}, "B": {"spare", "cards"}} {
		owner, _ := c.OwnerBot(tenant)
		cards, _ := c.ApprovalBot(tenant)
		if owner != (engine.Account{Tenant: tenant, User: want[0]}) || cards != (engine.Account{Tenant: tenant, User: want[1]}) {
			t.Errorf("tenant %s: owner bot %v, approval bot %v", tenant, owner, cards)
		}
	}
	for name, bad := range map[string]struct{ top, says string }{
		"one bot for two tenants":     {`"owner_bot":"B/spare",`, `{"B": "spare"}`},
		"a name that fits two":        {`"approvals":{"bot":"cards"},`, `approvals.bot`},
		"a bot of another tenant":     {`"owner_bot":{"A":"B/spare"},`, "B/spare"},
		"a bot only another has":      {`"approvals":{"bot":{"A":"spare"}},`, "spare"},
		"a tenant that is not there":  {`"owner_bot":{"C":"cards"},`, `"C"`},
		"a person":                    {`"owner_bot":{"A":"main"},`, "main"},
		"neither a string nor a map":  {`"owner_bot":["cards"],`, "owner_bot"},
		"an alert of the other":       {`"owner_bot":{"A":"cards"},"alerts":[{"name":"x","account":"B/main","chats":["*"]}],`, "tenant B"},
		"an alert that fits two":      {`"owner_bot":{"A":"cards","B":"cards"},"alerts":[{"name":"x","account":"main","chats":["*"]}],`, "A/main"},
		"a webhook that fits two":     {`"webhooks":[{"name":"x","url":"https://h.example","secret_file":"s","account":"main","chats":["*"]}],`, "A/main"},
		"minutes out of range, a map": {`"approvals":{"bot":{"A":"cards"},"minutes":-1},`, "minutes"},
	} {
		if _, err := Parse([]byte(shared(bad.top, "")), "/c/config.json"); err == nil || !strings.Contains(err.Error(), bad.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An access that waits for approval needs a bot of its own tenant.
	gated := `,{"name":"g","sha256":"` + Hash("gmx_g") + `","tenant":"B","accounts":["main"],"scopes":["chats","send"],"send_to":["user:1"],"approve":["send"]}`
	if _, err := Parse([]byte(shared(`"approvals":{"bot":{"A":"cards"}},`, gated)), "/c/config.json"); err == nil || !strings.Contains(err.Error(), "tenant B") {
		t.Errorf("approval by another tenant's owner: %v", err)
	}
	if _, err := Parse([]byte(shared(`"approvals":{"bot":{"B":"cards"}},`, gated)), "/c/config.json"); err != nil {
		t.Errorf("approval by its own owner: %v", err)
	}
	if _, err := Parse([]byte(shared(`"owner_bot":{"B":"cards"},"alerts":[{"name":"x","account":"B/main","chats":["*"]}],`, "")), "/c/config.json"); err != nil {
		t.Errorf("an alert of the tenant with a bot: %v", err)
	}
}

func TestAStaticTokenHasACredentialOfItsOwn(t *testing.T) {
	c, err := Parse([]byte(shared("", "")), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Authenticate("gmx_b")
	if err != nil || p.Tenant != "B" || p.Access != "claude" || p.Credential != "t:"+Hash("gmx_b") || !p.Expires.IsZero() || !p.Grant.Can("send") {
		t.Fatalf("principal: %+v %v", p, err)
	}
	if g, err := c.Current(context.Background(), "B", p.Credential); err != nil || policy.GrantDigest(g) != policy.GrantDigest(p.Grant) {
		t.Errorf("current: %+v %v", g, err)
	}
	for _, who := range [][2]string{{"A", p.Credential}, {"B", ""}, {"B", "t:"}, {"B", Hash("gmx_b")}, {"B", "o:" + Hash("gmx_b")}, {"B", "t:" + Hash("gone")}} {
		if _, err := c.Current(context.Background(), who[0], who[1]); !errors.Is(err, policy.ErrUnknownToken) {
			t.Errorf("%q is taken for an access: %v", who, err)
		}
	}
	past := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	c, err = Parse([]byte(shared("", `,{"name":"old","sha256":"`+Hash("gmx_old")+`","tenant":"A","accounts":["main"],"scopes":["chats"],"expires_at":"`+past.Format(time.RFC3339)+`"}`)), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	var expired *policy.ExpiredError
	if _, err := c.Authenticate("gmx_old"); !errors.As(err, &expired) || !expired.At.Equal(past) {
		t.Errorf("an expired token: %v", err)
	}
	if _, err := c.Current(context.Background(), "A", "t:"+Hash("gmx_old")); !errors.As(err, &expired) {
		t.Errorf("an expired access is current: %v", err)
	}
	if _, err := c.Authenticate("gmx_nobody"); !errors.Is(err, policy.ErrUnknownToken) {
		t.Errorf("a token of nobody: %v", err)
	}
}
