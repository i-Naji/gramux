package mcpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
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

func names(tools map[string]*mcp.Tool) string {
	var out []string
	for n := range tools {
		out = append(out, n)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// An agent is offered the everyday tools unless its address asks for more.
func TestAnAgentIsOfferedTheEverydayTools(t *testing.T) {
	w := New(t)
	everyday := "access audit chats download find inbox read search send usage wait"
	if got := names(listed(t, w, OwnerToken, "")); got != everyday {
		t.Errorf("by default: %s", got)
	}
	if got := names(listed(t, w, OwnerToken, "?tools=research,poll_send")); got != "access channel_join poll_send posts_search research_cancel research_result research_start research_status" {
		t.Errorf("a set and a name: %s", got)
	}
	if n := len(listed(t, w, OwnerToken, "?tools=all")); n < 55 {
		t.Errorf("%d tools in all", n)
	}
	// A choice never offers what the token may not do.
	if got := names(listed(t, w, ChatsToken, "?tools=all")); strings.Contains(got, "send") {
		t.Errorf("a token that only lists chats: %s", got)
	}
	// A token with none of the everyday tools gets those it has.
	if got := names(listed(t, w, TalkerToken, "?tools=bots")); got != "access bot_press bot_read bot_send bot_start" {
		t.Errorf("a token for bots: %s", got)
	}
	if res := rpc(t, w, OwnerToken, "POST", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); res.StatusCode != http.StatusOK {
		t.Errorf("no choice: %d", res.StatusCode)
	}
	req, _ := http.NewRequest("POST", w.Server.URL+"/mcp?tools=core,nonsense", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := Client(OwnerToken).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("a set that is none: %d", res.StatusCode)
	}
}

// A token with one account need not name it, and is not asked to.
func TestTheOnlyAccountNeedsNoName(t *testing.T) {
	w := New(t)
	tool := listed(t, w, OwnerToken, "?tools=all")["chat_info"]
	raw, _ := json.Marshal(tool.InputSchema)
	if strings.Contains(string(raw), "account") || strings.Contains(string(raw), "additionalProperties") || !strings.Contains(string(raw), `"required":["chat"]`) {
		t.Errorf("chat_info takes %s", raw)
	}
	s := connect(t, w, OwnerToken)
	for _, args := range []map[string]any{{"chat": "user:501"}, {"chat": "user:501", "account": "U1"}} {
		if _, res := call(t, s, "chat_info", args); res.IsError {
			t.Errorf("%v: %s", args, text(res))
		}
	}
	if _, res := call(t, s, "chat_info", map[string]any{"chat": "user:501", "account": "U9"}); !res.IsError {
		t.Error("another account was taken for the only one")
	}
	// A tool that takes no account is not given one.
	if _, res := call(t, s, "research_status", map[string]any{"job_id": "none"}); !strings.Contains(text(res), "not_found") {
		t.Errorf("research_status: %s", text(res))
	}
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
		_, res := call(t, s, "chat_info", args)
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
		t.Errorf("with two accounts chat_info takes %s", got)
	}
	if got := schema("?account=spare"); strings.Contains(got, "account") {
		t.Errorf("kept to one account chat_info takes %s", got)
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

func (r route) ChatInfo(_ context.Context, a engine.Account, chat string) (engine.ChatInfo, error) {
	*r.seen = a.User
	return engine.ChatInfo{ID: chat}, nil
}

func TestExplicitEmptySelectionAndRequiredKey(t *testing.T) {
	w := New(t)
	// A selection with nothing else the token allows offers access, which
	// says why, and the token's own audit.
	if got := names(listed(t, w, TalkerToken, "?tools=core")); got != "access audit" {
		t.Fatal(got)
	}
	s := connect(t, w, OwnerToken)
	for _, key := range []any{nil, "  "} {
		args := map[string]any{"chat": "user:501", "text": "test"}
		if key != nil {
			args["idempotency_key"] = key
		}
		result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "send", Arguments: args})
		if err != nil || !result.IsError || !strings.Contains(text(result), "idempotency_key") {
			t.Fatalf("%+v %v", result, err)
		}
	}
}
