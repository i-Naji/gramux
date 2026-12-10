package mcpapi

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
)

// aliasFields are the arguments that name a chat and may use an alias.
var aliasFields = []string{"chat", "from"}

// aliases lets a call name a chat as "me", the account's Saved Messages, or
// as "@username": it puts the chat's id in its place before the tool runs.
// When the grant's lists hold aliases, it makes the service resolve them
// for the call's account too, so that every check sees the same chats.
func aliases(svc *app.Service, g app.Grant) mcp.Middleware {
	single := ""
	if len(g.Accounts) == 1 {
		single = g.Accounts[0]
	}
	listed, folders := g.Aliases(), g.Folders()
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok || len(call.Arguments) == 0 {
				return next(ctx, method, req)
			}
			fields := map[string]json.RawMessage{}
			if json.Unmarshal(call.Arguments, &fields) != nil {
				return next(ctx, method, req) // the tool says what is wrong
			}
			named := map[string]string{} // field → alias
			for _, f := range aliasFields {
				var v string
				if raw, ok := fields[f]; ok && json.Unmarshal(raw, &v) == nil && app.IsAlias(v) {
					named[f] = v
				}
			}
			if len(named) == 0 && len(listed) == 0 && len(folders) == 0 {
				return next(ctx, method, req)
			}
			account := single
			if raw, ok := fields["account"]; ok {
				_ = json.Unmarshal(raw, &account)
			}
			if account == "" {
				if len(named) == 0 {
					return next(ctx, method, req)
				}
				result, _, _ := failed(&app.InputError{Field: "account", Problem: "is required to resolve " + firstOf(named)})
				return result, nil
			}
			// The grant's own aliases first: an alias that does not
			// resolve then matches nothing.
			for _, alias := range listed {
				_, _ = svc.ResolveChat(ctx, g, account, alias)
			}
			if len(folders) > 0 {
				svc.ResolveFolders(ctx, g, account)
			}
			for f, alias := range named {
				id, err := svc.ResolveChat(ctx, g, account, alias)
				if err != nil {
					result, _, _ := failed(err)
					return result, nil
				}
				fields[f], _ = json.Marshal(id)
			}
			if len(named) > 0 {
				raw, err := json.Marshal(fields)
				if err != nil {
					return nil, err
				}
				call.Arguments = raw
			}
			return next(ctx, method, req)
		}
	}
}

func firstOf(m map[string]string) string {
	for _, v := range m {
		return v
	}
	return ""
}
