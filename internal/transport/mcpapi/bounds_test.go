package mcpapi

import (
	"strconv"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSessionBound(t *testing.T) {
	s := &sessions{open: map[sessionKey]*agent{}}
	for i := 0; i < 10000; i++ {
		s.get(sessionKey{"a", strconv.Itoa(i)})
	}
	if len(s.open) != 1024 {
		t.Fatal(len(s.open))
	}
	for _, a := range s.open {
		a.last = time.Time{}
	}
	s.nextSweep = time.Time{}
	if s.get(sessionKey{"a", "new"}) == nil || len(s.open) != 1 {
		t.Fatal(len(s.open))
	}
}
func TestCatalogMatchesTypedTools(t *testing.T) {
	// A token with a bot and a person, whose sends wait for approval, has
	// every tool.
	svc := &app.Service{Bots: map[engine.Account]bool{{Tenant: "T", User: "bot"}: true}}
	s := server(svc, policy.Grant{Tenant: "T", Accounts: []string{"bot", "me"}, Scopes: policy.Scopes, Approve: []string{"send"}}, everything)
	for name := range s.inputs {
		if !known(name) {
			t.Error(name)
		}
	}
	for name := range catalog {
		if _, ok := s.inputs[name]; !ok {
			t.Error(name)
		}
	}
}

func TestServerCacheBound(t *testing.T) {
	var c serverCache
	build := func() *mcp.Server { return new(mcp.Server) }
	first := c.get("hot", build)
	for i := 0; i < 10000; i++ {
		c.get(strconv.Itoa(i), build)
		if c.get("hot", build) != first {
			t.Fatal("lost hot entry")
		}
	}
	if len(c.entries) != maxServers || c.order.Len() != maxServers {
		t.Fatal(len(c.entries))
	}
}
