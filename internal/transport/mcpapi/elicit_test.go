package mcpapi_test

import (
	"context"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func gatedWorld(t *testing.T, byClient bool) *World {
	t.Helper()
	w := New(t)
	w.Service.Approvals = approval.New(w.DB, w.Service.Now)
	w.Service.ApprovalsInSaved = true
	w.Service.ApprovalsByClient = func(policy.Principal) bool { return byClient }
	w.Engine.ExtraChats = append(w.Engine.ExtraChats, engine.Chat{ID: "user:500", Kind: "user", Title: "Saved Messages"})
	w.Grants["gated-token"] = policy.Grant{Name: "gated", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeSend},
		SendTo: []string{"user:502", "user:500"}, Approve: []string{"send"}}
	return w
}

func sessionClient(t *testing.T, w *World, answer func() *mcp.ElicitResult, asked *int) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			*asked++
			if !strings.Contains(req.Params.Message, "see you at six") {
				t.Errorf("the prompt: %q", req.Params.Message)
			}
			return answer(), nil
		}})
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: w.Server.URL + "/mcp/session?tools=all", HTTPClient: Client("gated-token")}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestThePersonApprovesInTheirOwnClient(t *testing.T) {
	w := gatedWorld(t, true)
	asked := 0
	s := sessionClient(t, w, func() *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}, &asked)
	got, res := call(t, s, "send", map[string]any{"chat": "user:502", "text": "see you at six"})
	if res.IsError || asked != 1 || got["state"] != "done" || w.Engine.SentTo("user:502") != 1 {
		t.Fatalf("after approving in the client: asked %d, %v, %d sent", asked, got, w.Engine.SentTo("user:502"))
	}
	// A decline drops it.
	got, _ = call(t, sessionClient(t, w, func() *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": false}}
	}, &asked), "send", map[string]any{"chat": "user:502", "text": "see you at six, again"})
	if got["state"] != "denied" || w.Engine.SentTo("user:502") != 1 {
		t.Errorf("after declining: %v", got)
	}
}

func TestWithoutElicitTheClientIsNotAsked(t *testing.T) {
	w := gatedWorld(t, false)
	asked := 0
	s := sessionClient(t, w, func() *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}, &asked)
	got, _ := call(t, s, "send", map[string]any{"chat": "user:502", "text": "see you at six"})
	if asked != 0 || got["state"] != "pending_approval" {
		t.Errorf("asked %d: %v", asked, got)
	}
}

// Who may approve in the client can change while the service runs.
func TestAnAccessThatMayApproveNowIsAskedInItsNextSession(t *testing.T) {
	w := gatedWorld(t, false)
	asked := 0
	yes := func() *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}
	if got, _ := call(t, sessionClient(t, w, yes, &asked), "send", map[string]any{"chat": "user:502", "text": "see you at six"}); got["state"] != "pending_approval" {
		t.Fatalf("before: %v", got)
	}
	w.Service.ApprovalsByClient = func(policy.Principal) bool { return true }
	if got, _ := call(t, sessionClient(t, w, yes, &asked), "send", map[string]any{"chat": "user:502", "text": "see you at six, again"}); got["state"] != "done" || asked != 1 {
		t.Errorf("after: asked %d, %v", asked, got)
	}
}
