package mcpapi_test

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// The server built for one grant is kept for that grant only: two tokens
// that share a name but not their scopes see their own tools.
func TestEachGrantKeepsItsOwnTools(t *testing.T) {
	w := New(t)
	twins := Grants{
		"reads": {Name: "twin", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeRead}, ReadChats: []string{"user:501"}},
		"sends": {Name: "twin", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeSend}, SendTo: []string{"user:502"}},
	}
	srv := httptest.NewServer(httpapi.New(w.Service, twins, mcpapi.New(w.Service), w.DB))
	defer srv.Close()
	other := *w
	other.Server = srv
	for range 2 { // the second time from the cache
		reads, sends := toolNames(t, &other, "reads"), toolNames(t, &other, "sends")
		if !slices.Contains(reads, "read") || slices.Contains(reads, "send") {
			t.Errorf("the reading token's tools: %v", reads)
		}
		if !slices.Contains(sends, "send") || slices.Contains(sends, "read") {
			t.Errorf("the sending token's tools: %v", sends)
		}
	}
}
