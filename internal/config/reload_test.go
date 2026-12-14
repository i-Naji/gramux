package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/policy"
)

// A reload takes the accesses and what names them, and nothing else.
func TestOnlyTheAccessesOfAnotherConfigurationAreTaken(t *testing.T) {
	parse := func(text string) *config.Config {
		t.Helper()
		c, err := config.Parse([]byte(text), "/c/config.json")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	const now = `{"listen":"127.0.0.1:1","database":"db","sessions":"s","engine":"gotd","owner_bot":"bot",
		"approvals":{"bot":"bot","elicit":["claude"]},"oauth":{"issuer":"https://gramux.example","accesses":["claude"]},
		"accounts":[{"tenant":"T","id":"main"},{"tenant":"T","id":"bot","kind":"bot","bot_token_file":"b"}],
		"tokens":[{"name":"claude","sha256":"HASH","tenant":"T","accounts":["main"],"scopes":["chats"]}]}`
	first := parse(strings.ReplaceAll(now, "HASH", config.Hash("a")))
	claude, err := first.Authenticate("a")
	if err != nil || !first.Elicits(claude) || len(first.OAuthAccesses()) != 1 {
		t.Fatal(err, "the first is not as meant")
	}
	for name, c := range map[string]struct {
		from, to string
		restart  []string
	}{
		"the same":                 {"", "", nil},
		"approvals gone":           {`"approvals":{"bot":"bot","elicit":["claude"]},`, "", []string{"approvals"}},
		"nobody approves":          {`,"elicit":["claude"]`, "", nil},
		"oauth gone":               {`"oauth":{"issuer":"https://gramux.example","accesses":["claude"]},`, "", []string{"oauth"}},
		"another issuer and port":  {`gramux.example`, "other.example", []string{"oauth"}},
		"another address to serve": {`127.0.0.1:1`, "127.0.0.1:2", []string{"listen"}},
	} {
		t.Run(name, func(t *testing.T) {
			next := parse(strings.ReplaceAll(strings.Replace(now, c.from, c.to, 1), "HASH", config.Hash("b")))
			if got := first.NeedsRestart(next); !slices.Equal(got, c.restart) {
				t.Errorf("needs a restart: %v, want %v", got, c.restart)
			}
			got := first.WithAccesses(next)
			p, err := got.Authenticate("b")
			if err != nil || got.Listen != first.Listen || got.OAuth.Issuer != first.OAuth.Issuer {
				t.Errorf("taken: %v %+v", err, got)
			}
			if _, err := got.Authenticate("a"); err != policy.ErrUnknownToken {
				t.Errorf("the old token: %v", err)
			}
			if got.Elicits(p) != next.Elicits(p) || len(got.OAuthAccesses()) != len(next.OAuthAccesses()) {
				t.Error("the lists of accesses are not those of the file")
			}
			if added, changed, removed := first.AccessChanges(next); len(added)+len(removed) != 0 || !slices.Equal(changed, []string{"T/claude"}) {
				t.Errorf("%v %v %v", added, changed, removed)
			}
		})
	}
}
