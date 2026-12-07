package mcpapi

import (
	"strconv"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCatalogMatchesTypedTools(t *testing.T) {
	// A token with a bot and a person, whose sends wait for approval, has
	// every tool.
	svc := &app.Service{}
	s := server(svc, app.Grant{Tenant: "T", Accounts: []string{"bot", "me"}, Scopes: app.Scopes}, everything)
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
