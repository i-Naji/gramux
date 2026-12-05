// Package mcpapi offers the account's chats as MCP tools.
package mcpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/version"
)

type chatListArgs struct {
	Kind   string `json:"kind,omitempty" jsonschema:"user, bot, group, supergroup or channel"`
	Unread bool   `json:"unread,omitempty"`
	Limit  int    `json:"limit,omitempty" jsonschema:"default 50"`
}

type chatReadArgs struct {
	Chat     string `json:"chat" jsonschema:"id, such as user:123"`
	BeforeID int    `json:"before_id,omitempty" jsonschema:"older than this id"`
	Limit    int    `json:"limit,omitempty" jsonschema:"default 20"`
}

func result(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err // the SDK reports it as the tool's error
	}
	body, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}, StructuredContent: json.RawMessage(body),
	}, nil, nil
}

func or(n, byDefault int) int {
	if n <= 0 {
		return byDefault
	}
	return n
}

// New returns the MCP handler for one account.
func New(eng engine.Chats, a engine.Account) http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: version.Name, Version: version.Version}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "chats",
		Description: "The account's chats, pinned first, then newest, with unread counts.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in chatListArgs) (*mcp.CallToolResult, any, error) {
		return result(eng.Chats(ctx, a, engine.ChatQuery{Kind: in.Kind, Unread: in.Unread, Limit: or(in.Limit, 50)}))
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "read",
		Description: "The newest messages of a chat, oldest first.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in chatReadArgs) (*mcp.CallToolResult, any, error) {
		ms, err := eng.ChatHistory(ctx, a, in.Chat, engine.HistoryQuery{BeforeID: in.BeforeID, Limit: or(in.Limit, 20)})
		return result(map[string]any{"chat": in.Chat, "messages": ms}, err)
	})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}
