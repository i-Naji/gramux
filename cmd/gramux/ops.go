package main

import (
	"slices"

	"github.com/i-Naji/gramux/internal/app"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
)

// ownerToken reads the token of an owner of account's tenant from the
// tokens directory, or returns "".
func ownerToken(path string, cfg *config.Config, account string) string {
	tenants := map[string]bool{}
	for _, a := range cfg.AccountList {
		if a.ID == account {
			tenants[a.Tenant] = true
		}
	}
	for _, t := range cfg.Tokens {
		if !slices.Contains(t.Scopes, app.ScopeAccounts) || !tenants[t.Tenant] || !slices.Contains(t.Accounts, account) {
			continue
		}
		if st, file, _ := configfile.CheckToken(path, t.Name, t.SHA256); st == configfile.TokenMatches {
			if tok, err := configfile.ReadToken(file); err == nil {
				return tok
			}
		}
	}
	return ""
}
