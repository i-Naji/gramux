package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type inboxArgs struct {
	Account  string `json:"account" jsonschema:"the Telegram account"`
	Chats    int    `json:"chats,omitempty" jsonschema:"default 10, at most 50"`
	PerChat  int    `json:"per_chat,omitempty" jsonschema:"default 10, at most 50"`
	Muted    bool   `json:"muted,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	outputArgs
}

type markArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Chat    string `json:"chat" jsonschema:"id, such as user:123"`
	As      string `json:"as" jsonschema:"read, unread, mentions_read or reactions_read"`
	UpToID  int    `json:"up_to_id,omitempty" jsonschema:"with read: only up to this message"`
	TopicID int    `json:"topic_id,omitempty" jsonschema:"with read and up_to_id: only this topic"`
}

func inboxTool(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:  "inbox",
		Title: "What is unread",
		Description: "Unread chats, with what others wrote there since the person last read them and what mentions them. Marks " +
			"nothing read." + others,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in inboxArgs) (any, error) {
		return svc.Inbox(ctx, g, in.Account, app.InboxQuery{Chats: in.Chats, PerChat: in.PerChat, Muted: in.Muted, Archived: in.Archived})
	})
}

func markTool(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:  "chat_mark",
		Title: "Mark a chat read or unread",
		Description: "Marks a chat read or unread, or its mentions or reactions seen. The other side learns that their messages" +
			" were read: only when the person asks.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in markArgs) (any, error) {
		return svc.ChatMark(ctx, g, in.Account, in.Chat, app.MarkRequest{As: in.As, UpToID: in.UpToID, TopicID: in.TopicID})
	})
}
