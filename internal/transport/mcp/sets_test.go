package mcpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/engine"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// listed connects with a choice of tools and returns what is offered.
func listed(t *testing.T, w *World, token, query string) map[string]*mcp.Tool {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: w.Server.URL + "/mcp" + query, HTTPClient: Client(token), DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer s.Close()
	res, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool
	}
	return out
}

// A token with several accounts uses its first one unless a call names
// another, and the address can keep an agent to one.
func TestAnAgentIsRoutedToAnAccount(t *testing.T) {
	w := New(t)
	two := w.Grants[OwnerToken]
	two.Name, two.Accounts = "two", []string{"U1", "spare"}
	w.Grants["two"] = two
	w.Service.Accounts[engine.Account{Tenant: "T1", User: "spare"}] = true
	asked := func(query string, args map[string]any) (string, *mcp.CallToolResult) {
		if query == "" {
			query = "?tools=all"
		} else if !strings.Contains(query, "tools=") {
			query += "&tools=all"
		}
		t.Helper()
		seen := ""
		w.Service.Chats = route{w.Engine, &seen}
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
		s, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: w.Server.URL + "/mcp" + query, HTTPClient: Client("two"), DisableStandaloneSSE: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		args["chat"] = "user:501"
		_, res := call(t, s, "read", args)
		return seen, res
	}
	for _, c := range []struct {
		query, names, want string
	}{{"", "", ""}, {"", "spare", "spare"}, {"?account=spare", "", "spare"}, {"?tools=all&account=U1", "", "U1"}} {
		args := map[string]any{}
		if c.names != "" {
			args["account"] = c.names
		}
		if got, res := asked(c.query, args); got != c.want {
			t.Errorf("%q naming %q went to %q, want %q: %s", c.query, c.names, got, c.want, text(res))
		}
	}
	// Kept to one account, an agent cannot name the other.
	if got, res := asked("?account=spare", map[string]any{"account": "U1"}); got != "" || !res.IsError {
		t.Errorf("an agent kept to one account used %q", got)
	}
	schema := func(query string) string {
		raw, _ := json.Marshal(listed(t, w, "two", query)["read"].InputSchema)
		return string(raw)
	}
	if got := schema(""); !strings.Contains(got, `"enum":["U1","spare"]`) || !strings.Contains(got, `"required":["account","chat"]`) {
		t.Errorf("with two accounts read takes %s", got)
	}
	if got := schema("?account=spare"); strings.Contains(got, "account") {
		t.Errorf("kept to one account read takes %s", got)
	}
	for _, query := range []string{"?account=U9", "?account=U2"} {
		req, _ := http.NewRequest("POST", w.Server.URL+"/mcp"+query, strings.NewReader(infoCall))
		res, err := Client("two").Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s, an account the token does not have: %d", query, res.StatusCode)
		}
	}
	// When an account is not connected the agent hears which others it has.
	w.Engine.Disconnect(engine.Account{Tenant: "T1", User: "U1"})
	w.Service.Chats = w.Engine
	s := connect(t, w, "two")
	if _, res := call(t, s, "read", map[string]any{"account": "U1", "chat": "user:501"}); !strings.Contains(text(res), "account_not_connected") || !strings.Contains(text(res), "spare") {
		t.Errorf("not connected: %s", text(res))
	}
	if _, res := call(t, s, "read", map[string]any{"account": "U1", "chat": "user:502"}); !res.IsError || strings.Contains(text(res), "spare") {
		t.Errorf("a problem that is not the connection's: %s", text(res))
	}
	if _, res := call(t, connect(t, w, OwnerToken), "read", map[string]any{"chat": "user:501"}); strings.Contains(text(res), "spare") {
		t.Errorf("a token without the other account hears of it: %s", text(res))
	}
}

// route notes the account of the last question about a chat.
type route struct {
	chats
	seen *string
}

func (r route) ChatHistory(_ context.Context, a engine.Account, chat string, _ engine.HistoryQuery) ([]engine.ChatMessage, error) {
	*r.seen = a.User
	return nil, nil
}

// chats is engine.Chats under a name that does not hide its Chats method.
type chats = engine.Chats

const infoCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"account":"U1","chat":"user:501"}}}`
