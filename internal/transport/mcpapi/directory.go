package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type accountArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
}

type findArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Text    string `json:"q"`
	Limit   int    `json:"limit,omitempty" jsonschema:"default 20, at most 50"`
}

type resolveArgs struct {
	Account  string `json:"account" jsonschema:"the Telegram account"`
	Username string `json:"username"`
}

// directoryTools offers the contacts to a caller with the contacts scope,
// and finding by name to a caller with the chats scope.
func directoryTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if g.Can(policy.ScopeContacts) {
		tool(s, &mcp.Tool{
			Name:        "contacts_list",
			Title:       "List the contacts",
			Description: "The person's contacts by id, name and username.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
		}, func(ctx context.Context, in accountArgs) (any, error) {
			return svc.ContactList(ctx, g, in.Account)
		})
	}
	if !g.Can(policy.ScopeChats) {
		return
	}
	tool(s, &mcp.Tool{
		Name:  "find",
		Title: "Find chats by name",
		Description: "Finds people, bots, groups and channels by name: the person's own first, then public ones, with member " +
			"counts. in_list: the other chat tools reach it. access: what this token may do there (read, send).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in findArgs) (any, error) {
		return svc.FindChats(ctx, g, in.Account, app.FindQuery{Text: in.Text, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "username_resolve",
		Title:       "Look up a username",
		Description: "Who or what has a public username: id, kind and title.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in resolveArgs) (any, error) {
		return svc.ResolveName(ctx, g, in.Account, in.Username)
	})
}
