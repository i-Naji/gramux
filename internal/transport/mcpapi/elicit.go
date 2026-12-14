package mcpapi

import (
	"context"
	"encoding/json"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// elicitApproval asks the person, in their own client, about a write that
// waits for approval, when the client can ask. Their answer decides it, as
// a press on the card would; cancelling leaves it to the card.
func elicitApproval(svc *app.Service, g policy.Grant) func(ctx context.Context, req *mcp.CallToolRequest, v any) any {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"approve": map[string]any{"type": "boolean", "title": "Approve", "description": "Carry out this write"}},
		"required": []string{"approve"}}
	return func(ctx context.Context, req *mcp.CallToolRequest, v any) any {
		raw, err := json.Marshal(v)
		if err != nil || req == nil || req.Session == nil {
			return v
		}
		var st struct {
			State string `json:"state"`
			ID    string `json:"approval_id"`
		}
		if json.Unmarshal(raw, &st) != nil || st.State != app.PendingApproval || st.ID == "" {
			return v
		}
		ip := req.Session.InitializeParams()
		if ip == nil || ip.Capabilities == nil || ip.Capabilities.Elicitation == nil {
			return v
		}
		prompt, err := svc.ApprovalPrompt(ctx, g, st.ID)
		if err != nil {
			return v
		}
		waiting, over := svc.Work.Waiting(ctx) // the person can take minutes
		defer over()
		ask, cancel := context.WithTimeout(waiting, 5*time.Minute)
		defer cancel()
		res, err := req.Session.Elicit(ask, &mcp.ElicitParams{Message: prompt, RequestedSchema: schema})
		if err != nil || res == nil || res.Action == "cancel" {
			return v
		}
		yes := res.Action == "accept" && res.Content["approve"] == true
		view, err := svc.DecideAsClient(ctx, g, st.ID, yes)
		if err != nil {
			return v
		}
		return view
	}
}

// grantKey names a grant whole, so two grants that differ in anything get
// servers of their own.
func grantKey(g policy.Grant) string {
	b, _ := json.Marshal(g)
	return string(b)
}
