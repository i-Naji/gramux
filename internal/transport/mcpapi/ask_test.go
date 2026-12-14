package mcpapi

import (
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestAskScopeOnly(t *testing.T) {
	for _, set := range []string{"core", "all"} {
		choice, err := chosen(set)
		if err != nil {
			t.Fatal(err)
		}
		box := server(&app.Service{}, policy.Grant{Scopes: []string{policy.ScopeAsk}}, choice)
		if len(box.inputs) != 2 || !box.inputs["ask_owner"].key || !box.inputs["cancel_ask"].key {
			t.Fatalf("%s: %v", set, box.inputs)
		}
	}
}
