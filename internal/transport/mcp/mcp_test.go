package mcpapi_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/fixture"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
)

func TestAnAgentListsAndReadsChats(t *testing.T) {
	f, err := fixture.Parse(gramux.Fixture)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mcpapi.New(fake.New(f), engine.Account{Tenant: "T1", User: "U1"}))
	defer srv.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	call := func(name string, args map[string]any) (string, bool) {
		res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	if text, failed := call("chats", map[string]any{"unread": true}); failed || !strings.Contains(text, "user:501") {
		t.Errorf("chats: %s", text)
	}
	if text, failed := call("read", map[string]any{"chat": "user:501", "limit": 2}); failed || !strings.Contains(text, "message 4") {
		t.Errorf("read: %s", text)
	}
	if text, failed := call("read", map[string]any{"chat": "user:1"}); !failed {
		t.Errorf("a chat that is not there: %s", text)
	}
}
